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

package server

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

const (
	// recoverTimeout limits the time for listing the records.
	recoverTimeout = 10 * time.Second
	// maxRecoverInterval is the longest pause between two searches.
	maxRecoverInterval = 10 * time.Second
)

// recover looks for rollbacks that nobody works on, until the server ends.
func (s *Server) recover() {
	for {
		pause := maxRecoverInterval
		if current := s.acquire(); current != nil {
			pause = min(pause, current.rollback.Lease/2)
			s.recoverAll(current)
			current.users.Add(-1)
		}
		// With different pauses, several pods do not search at the same time.
		timer := time.NewTimer(pause/2 + rand.N(pause/2))
		select {
		case <-timer.C:
		case <-s.ctx.Done():
			{
				timer.Stop()
				return
			}
		}
	}
}

// recoverAll continues all rollbacks that nobody works on.
func (s *Server) recoverAll(current *router) {
	ctx, cancel := context.WithTimeout(s.ctx, recoverTimeout)
	defer cancel()
	ids, err := s.options.journal.Unleased(ctx)
	if err != nil {
		if s.ctx.Err() == nil {
			s.options.logger.Warn("store is not available", "error", err)
		}
		return
	}
	for _, id := range ids {
		state := &pipeline.State{BufferLimit: current.bufferBytes, Journal: s.options.journal}
		state.Policy = pipeline.RollbackPolicy{Attempts: current.rollback.Attempts, Interval: current.rollback.Interval, Lease: current.rollback.Lease, MaxAge: current.rollback.MaxAge, Done: func(filter string, result pipeline.RollbackResult, err error) {
			s.rolledBack(state.Route, filter, result, err)
		}}
		started := s.run(current, func(limit context.Context) {
			if _, err := state.Recover(limit, id, func(key string) *pipeline.Rollback { return current.built.Rollbacks[key] }); err != nil && limit.Err() == nil {
				s.options.logger.Error("rollback of another pod cannot be continued", "saga", id, "error", err)
			}
		})
		if !started {
			return
		}
	}
}
