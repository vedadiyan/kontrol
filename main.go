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

// Command kontrol is a sidecar proxy. It runs next to an application in the same pod
// and handles authentication, filtering and routing for it, as described in a YAML
// file.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"

	"github.com/vedadiyan/kontrol/internal/app"
	"github.com/vedadiyan/kontrol/internal/config"
	"github.com/vedadiyan/kontrol/internal/filters/cache"
)

// defaultPath is where a ConfigMap is usually mounted.
const defaultPath = "/etc/kontrol/kontrol.yaml"

// version is the version of a release. The build sets it.
var version string

// main runs the command.
func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the command and returns the exit code.
func run(ctx context.Context, args []string, stdout io.Writer, stderr io.Writer) int {
	flags := flag.NewFlagSet("kontrol", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", defaultPath, "path of the configuration")
	check := flags.Bool("check", false, "check the configuration and exit")
	showVersion := flags.Bool("version", false, "print the version and exit")
	list := flags.Bool("rollbacks", false, "list the rollbacks that were given up and exit")
	retry := flags.String("retry", "", "try a rollback again that was given up, or \"all\", and exit")
	if err := flags.Parse(args); err != nil {
		return 2
	}

	if *showVersion {
		fmt.Fprintln(stdout, buildVersion())
		return 0
	}
	cfg, err := config.Load(*path)
	if err == nil && *check {
		_, err = cfg.Build(&config.Resources{Cache: cache.NewMemory(cfg.CacheBytes), Logger: slog.New(slog.DiscardHandler)})
		if err == nil {
			fmt.Fprintf(stdout, "%s is valid\n", *path)
			return 0
		}
	}
	if err == nil {
		switch {
		case *list:
			{
				err = app.ListRollbacks(ctx, cfg, stdout)
			}
		case *retry != "":
			{
				err = app.RetryRollbacks(ctx, cfg, *retry, stdout)
			}
		default:
			{
				err = app.Run(ctx, *path, cfg, stdout)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "kontrol: %v\n", err)
		return 1
	}
	return 0
}

// buildVersion returns the version of the release, or the one that Go knows.
func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
