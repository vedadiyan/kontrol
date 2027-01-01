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

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const rest = "listen: {address: '127.0.0.1:0'}\nadmin: {address: '127.0.0.1:1'}\nshutdown: {delay: 0s}\n"
	valid := write("valid.yaml", rest+"routes: [{match: /, flow: [{type: inject}]}]")
	invalid := write("invalid.yaml", "routes: [{match: /, flow: [{type: x}]}]")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"-version"}, 0, ""},
		{[]string{"-x"}, 2, "flag provided but not defined"},
		{[]string{"-config", valid, "-check"}, 0, "is valid"},
		{[]string{"-config", invalid, "-check"}, 1, "unknown type"},
		{[]string{"-config", invalid}, 1, "unknown type"},
		{[]string{"-config", valid, "-rollbacks"}, 1, "no store"},
		{[]string{"-config", valid, "-retry", "all"}, 1, "no store"},
		{[]string{"-config", filepath.Join(dir, "missing")}, 1, "missing"},
	} {
		out := new(strings.Builder)
		if code := run(ctx, test.args, out, out); code != test.code || !strings.Contains(out.String(), test.want) {
			t.Errorf("%v: got %d, %s", test.args, code, out)
		}
	}
}

func TestBuildVersion(t *testing.T) {
	defer func(before string) { version = before }(version)
	version = "v1.2.3"
	if got := buildVersion(); got != "v1.2.3" {
		t.Errorf("got %s", got)
	}
	version = ""
	if got := buildVersion(); got == "" || got == "v1.2.3" {
		t.Errorf("without a version of the build: got %q", got)
	}
}
