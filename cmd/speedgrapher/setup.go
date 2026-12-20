// Copyright 2026 Google LLC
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
	"fmt"
	"io"
	"strings"

	"github.com/danicat/mcp-app-kit/auth"
	"github.com/danicat/mcp-app-kit/auth/gemini"
	"github.com/danicat/speedgrapher/internal/app"
)

func resolvePluginDataDir(flagVal string) (string, error) {
	return app.ResolveDataDir(flagVal)
}

func runSetup(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprintln(stdout, `Usage:
  speedgrapher setup auth [--data-dir <dir>] --path
  speedgrapher setup auth [--data-dir <dir>] --check
  speedgrapher setup auth [--data-dir <dir>] --init
  speedgrapher setup auth [--data-dir <dir>] --enterprise <project-id> [--location <loc>]`)
		return nil
	}
	if args[0] != "auth" {
		return fmt.Errorf("unknown setup subcommand %q (expected \"auth\")", args[0])
	}
	return runSetupAuth(ctx, args[1:], stdout, stderr)
}

func extractDataDirFlag(args []string) (string, []string, error) {
	var dataDir string
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--data-dir" || arg == "-data-dir":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("flag needs an argument: %s", arg)
			}
			i++
			dataDir = args[i]
		case strings.HasPrefix(arg, "--data-dir="):
			dataDir = strings.TrimPrefix(arg, "--data-dir=")
		case strings.HasPrefix(arg, "-data-dir="):
			dataDir = strings.TrimPrefix(arg, "-data-dir=")
		default:
			rest = append(rest, arg)
		}
	}
	return dataDir, rest, nil
}

func runSetupAuth(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	dataDirFlag, cliArgs, err := extractDataDirFlag(args)
	if err != nil {
		return err
	}
	dataDir, err := app.ResolveDataDir(dataDirFlag)
	if err != nil {
		return err
	}
	authStore, err := app.NewAuthStore(dataDir, gemini.NewProvider())
	if err != nil {
		return err
	}
	return auth.RunSetupCLI(ctx, cliArgs, auth.SetupCLIConfig{
		PluginName: "speedgrapher",
		Store:      authStore,
		Stdout:     stdout,
		Stderr:     stderr,
	})
}
