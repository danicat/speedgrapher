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
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/danicat/speedgrapher/internal/app"
	"golang.org/x/term"
)

func defaultPluginDataDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_DATA_DIR")); env != "" {
		return filepath.Abs(filepath.Clean(env))
	}
	if env := strings.TrimSpace(os.Getenv("PLUGIN_DATA")); env != "" {
		return filepath.Abs(filepath.Clean(env))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "antigravity", "plugin_data", "speedgrapher"), nil
}

func runSetup(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprintln(stdout, `Usage:
  speedgrapher setup auth [--data-dir <dir>] --path
  speedgrapher setup auth [--data-dir <dir>] --check
  speedgrapher setup auth [--data-dir <dir>] --init
  speedgrapher setup auth [--data-dir <dir>] --enterprise <project-id> [--location <loc>]
  speedgrapher setup auth [--data-dir <dir>] --set-secret GEMINI_API_KEY`)
		return nil
	}
	if args[0] != "auth" {
		return fmt.Errorf("unknown setup subcommand %q (expected \"auth\")", args[0])
	}
	return runSetupAuth(args[1:], stdin, stdout, stderr)
}

func runSetupAuth(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("setup auth", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		dataDir    string
		printPath  bool
		checkOnly  bool
		initOnly   bool
		enterprise string
		location   string
		setSecret  string
	)
	fs.StringVar(&dataDir, "data-dir", "", "Plugin data directory (default ~/.gemini/antigravity/plugin_data/speedgrapher)")
	fs.BoolVar(&printPath, "path", false, "Print resolved ${PLUGIN_DATA}/.env path and exit")
	fs.BoolVar(&checkOnly, "check", false, "Print secret-free AI authentication status")
	fs.BoolVar(&initOnly, "init", false, "Create a mode-0600 .env template if missing")
	fs.StringVar(&enterprise, "enterprise", "", "Configure Gemini Enterprise / Vertex AI with the given Google Cloud project ID")
	fs.StringVar(&location, "location", "global", "Google Cloud location for Gemini Enterprise / Vertex AI (default global)")
	fs.StringVar(&setSecret, "set-secret", "", "Prompt securely on TTY and write a secret key (GEMINI_API_KEY or GOOGLE_API_KEY) to .env")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(dataDir) == "" {
		var err error
		dataDir, err = defaultPluginDataDir()
		if err != nil {
			return err
		}
	}
	if printPath {
		absDir, err := filepath.Abs(filepath.Clean(dataDir))
		if err != nil {
			return fmt.Errorf("failed to resolve data directory %q: %w", dataDir, err)
		}
		_, _ = fmt.Fprintln(stdout, filepath.Join(absDir, ".env"))
		return nil
	}
	store, err := app.NewStore(dataDir)
	if err != nil {
		return err
	}

	didMutate := false
	if initOnly {
		envPath, created, err := store.InitDotEnvTemplate()
		if err != nil {
			return err
		}
		if created {
			_, _ = fmt.Fprintf(stdout, "Created %s (mode 0600).\n", envPath)
		} else {
			_, _ = fmt.Fprintf(stdout, "%s already exists.\n", envPath)
		}
		didMutate = true
	}

	if strings.TrimSpace(enterprise) != "" {
		if err := store.WriteEnterpriseDotEnv(enterprise, location); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Configured Gemini Enterprise (%s · %s) in %s (mode 0600).\n",
			strings.TrimSpace(enterprise), strings.TrimSpace(location), store.EnvFilePath())
		didMutate = true
	}

	if strings.TrimSpace(setSecret) != "" {
		varName := strings.ToUpper(strings.TrimSpace(setSecret))
		if varName != "GEMINI_API_KEY" && varName != "GOOGLE_API_KEY" {
			return fmt.Errorf("unsupported secret %q (expected GEMINI_API_KEY or GOOGLE_API_KEY)", setSecret)
		}
		secretVal, err := readSecretInput(varName, stdin, stderr)
		if err != nil {
			return err
		}
		if err := store.WriteAPIKeyDotEnv(varName, secretVal); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Saved %s to %s (mode 0600) with GOOGLE_GENAI_USE_ENTERPRISE=false.\n", varName, store.EnvFilePath())
		didMutate = true
	}

	if checkOnly || !didMutate {
		settings, err := store.LoadAISettings()
		if err != nil {
			return err
		}
		summary := app.FormatSummary(settings)
		status := "unconfigured"
		if summary.Configured {
			status = "configured"
		}
		_, _ = fmt.Fprintf(stdout, "status: %s\nbackend: %s\nprovider: %s\nenv_path: %s\n",
			status, summary.Backend, summary.ProviderLabel, summary.EnvPath)
		if summary.Project != "" {
			_, _ = fmt.Fprintf(stdout, "project: %s\nlocation: %s\n", summary.Project, summary.Location)
		}
		if summary.HasAPIKey {
			_, _ = fmt.Fprintf(stdout, "api_key: set (%s)\n", summary.APIKeyMask)
		}
		if summary.Remediation != "" {
			_, _ = fmt.Fprintf(stdout, "next: %s\n", summary.Remediation)
		}
		if !summary.Configured && checkOnly {
			return fmt.Errorf("AI credentials are not configured")
		}
	}
	return nil
}

func readSecretInput(varName string, stdin io.Reader, stderr io.Writer) (string, error) {
	f, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return "", &exitCodeError{
			code: 2,
			err:  fmt.Errorf("--set-secret %s requires an interactive terminal (TTY); refusing to read secrets from non-TTY stdin", varName),
		}
	}
	_, _ = fmt.Fprintf(stderr, "Enter %s (input hidden): ", varName)
	raw, err := term.ReadPassword(int(f.Fd()))
	defer clear(raw)
	_, _ = fmt.Fprintln(stderr)
	if err != nil {
		return "", fmt.Errorf("failed to read %s from terminal: %w", varName, err)
	}
	val := strings.TrimSpace(string(raw))
	if val == "" {
		return "", fmt.Errorf("%s cannot be empty", varName)
	}
	return val, nil
}
