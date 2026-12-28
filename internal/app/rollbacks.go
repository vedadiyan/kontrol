// Copyright (c) 2025 Pouya Vedadiyan. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/pipeline"
	"github.com/vedadiyan/kontrol/internal/store"
)

// buriedRollback is what is printed about rollbacks that were given up. It does not
// contain tokens.
type buriedRollback struct {
	Id      string    `json:"id"`
	Route   string    `json:"route"`
	Created time.Time `json:"created"`
	Filters []string  `json:"filters"`
}

// commandTimeout limits the time of a command.
const commandTimeout = 30 * time.Second

// openJournal returns the journal of a configuration.
func openJournal(cfg *config.Config) (store.Store, error) {
	if !cfg.Store.IsShared() {
		return nil, errors.New("the configuration has no store with jetstream or redis")
	}
	return cfg.OpenStore()
}

// ListRollbacks prints the rollbacks that were given up, as lines of JSON.
func ListRollbacks(ctx context.Context, cfg *config.Config, output io.Writer) error {
	storage, err := openJournal(cfg)
	if err != nil {
		return err
	}
	defer storage.Close()
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	found, err := storage.Journal().Buried(ctx)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	for _, id := range slices.Sorted(maps.Keys(found)) {
		route, filters, created := pipeline.RouteOf(found[id])
		if err := encoder.Encode(buriedRollback{Id: id, Route: route, Created: created, Filters: filters}); err != nil {
			return err
		}
	}
	return nil
}

// RetryRollbacks lets the running pods try rollbacks again that were given up. The id
// can be "all".
func RetryRollbacks(ctx context.Context, cfg *config.Config, id string, output io.Writer) error {
	storage, err := openJournal(cfg)
	if err != nil {
		return err
	}
	defer storage.Close()
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	journal := storage.Journal()
	found, err := journal.Buried(ctx)
	if err != nil {
		return err
	}
	if _, ok := found[id]; !ok && id != "all" {
		return fmt.Errorf("no rollback with the id %q was given up", id)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if id != "all" && id != name {
			continue
		}
		data, err := pipeline.Renewed(found[name])
		if err == nil {
			err = journal.Revive(ctx, name, data)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		fmt.Fprintf(output, "%s will be tried again\n", name)
	}
	return nil
}
