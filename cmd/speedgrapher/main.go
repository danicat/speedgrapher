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

// Package main is the entry point for the speedgrapher CLI and MCP server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/danicat/speedgrapher/internal/app"
	"github.com/danicat/speedgrapher/internal/audit"
	"github.com/danicat/speedgrapher/internal/tools/fog"
	"github.com/danicat/speedgrapher/internal/tools/seo"
	"github.com/danicat/speedgrapher/internal/tools/slop"
	"github.com/danicat/speedgrapher/internal/tools/vale"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const defaultVersion = "dev"

var (
	version         = defaultVersion
	valeBinOverride string
	readBuildInfo   = debug.ReadBuildInfo
)

func init() {
	if version == defaultVersion || version == "" {
		version = resolveVersionFromBuildInfo(version)
	}
}

func resolveVersionFromBuildInfo(fallback string) string {
	info, ok := readBuildInfo()
	if !ok || info == nil {
		if fallback != "" {
			return fallback
		}
		return defaultVersion
	}

	if info.Main.Version != "" && info.Main.Version != "(devel)" && info.Main.Version != defaultVersion {
		return info.Main.Version
	}

	var revision string
	var modified bool
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			if setting.Value == "true" {
				modified = true
			}
		}
	}

	if revision != "" {
		if len(revision) > 7 {
			revision = revision[:7]
		}
		if modified {
			return fmt.Sprintf("devel (%s-dirty)", revision)
		}
		return fmt.Sprintf("devel (%s)", revision)
	}

	if fallback != "" {
		return fallback
	}
	return defaultVersion
}

type auditParams struct {
	Path    string `json:"path,omitempty"`
	Text    string `json:"text,omitempty"`
	Keyword string `json:"keyword,omitempty"`
	DocType string `json:"doc_type,omitempty"`
}

// BlockHealthTelemetry holds unified per-block readability, slop, and Vale health metrics.
type BlockHealthTelemetry = audit.BlockHealthTelemetry

type auditResult = audit.Result

const usageText = `Usage:
  speedgrapher [mcp] [--data-dir <dir>] [--plugin-root <dir>]  Run MCP server over stdio
  speedgrapher setup auth [flags]                              Configure or check local AI credentials
  speedgrapher audit ['<json>']                                Run all analyzers (fog, slop, vale, seo)
  speedgrapher call <fog|slop|vale|vale_rules|seo> ['<json>']  Invoke a single analyzer or rule manager
  speedgrapher version                                         Print version
`

func main() {
	os.Exit(runMain())
}

func runMain() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

type mcpServerOptions struct {
	dataDir    string
	pluginRoot string
}

func parseMCPArgs(args []string) (mcpServerOptions, error) {
	var opts mcpServerOptions
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--data-dir" || arg == "--data_dir":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("flag %s requires a value", arg)
			}
			i++
			opts.dataDir = args[i]
		case strings.HasPrefix(arg, "--data-dir="):
			opts.dataDir = strings.TrimPrefix(arg, "--data-dir=")
		case strings.HasPrefix(arg, "--data_dir="):
			opts.dataDir = strings.TrimPrefix(arg, "--data_dir=")
		case arg == "--plugin-root" || arg == "--plugin_root":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("flag %s requires a value", arg)
			}
			i++
			opts.pluginRoot = args[i]
		case strings.HasPrefix(arg, "--plugin-root="):
			opts.pluginRoot = strings.TrimPrefix(arg, "--plugin-root=")
		case strings.HasPrefix(arg, "--plugin_root="):
			opts.pluginRoot = strings.TrimPrefix(arg, "--plugin_root=")
		default:
			positional = append(positional, arg)
		}
	}
	if len(positional) > 0 {
		return opts, fmt.Errorf("unexpected arguments for mcp: %v", positional)
	}
	return opts, nil
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runMCPServerWithOptions(ctx, mcpServerOptions{})
	}

	switch args[0] {
	case "mcp":
		opts, err := parseMCPArgs(args[1:])
		if err != nil {
			return err
		}
		return runMCPServerWithOptions(ctx, opts)
	case "version", "--version", "-version", "-v":
		_, _ = fmt.Fprintln(stdout, version)
		return nil
	case "help", "--help", "-help", "-h":
		_, _ = fmt.Fprint(stdout, usageText)
		return nil
	case "audit":
		return runAudit(ctx, args[1:], stdin, stdout)
	case "setup":
		return runSetup(args[1:], stdin, stdout, stderr)
	case "call":
		return runCall(ctx, args[1:], stdin, stdout)
	default:
		if strings.HasPrefix(args[0], "-") {
			return fmt.Errorf("unknown flag: %s", args[0])
		}
		return fmt.Errorf("unknown command: %s", args[0])
	}
}

func resolveWorkspaceDir() (string, error) {
	if ws := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_WORKSPACE")); ws != "" {
		return filepath.Abs(filepath.Clean(ws))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to determine current working directory: %w", err)
	}
	return cwd, nil
}

func resolveMCPWorkspaceDir() (string, error) {
	if ws := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_WORKSPACE")); ws != "" {
		return filepath.Abs(filepath.Clean(ws))
	}
	return "", nil
}

func newSpeedgrapherMCPServer(workspaceDir, valeBin string, opts ...mcpServerOptions) (*mcp.Server, error) {
	var cfgOpts mcpServerOptions
	if len(opts) > 0 {
		cfgOpts = opts[0]
	}

	server := mcp.NewServer(&mcp.Implementation{
		Name:    "speedgrapher",
		Version: version,
	}, nil)

	fog.Register(server, fog.Config{WorkspaceDir: workspaceDir})
	slop.Register(server, slop.Config{WorkspaceDir: workspaceDir})
	seo.Register(server, seo.Config{WorkspaceDir: workspaceDir})
	vale.Register(server, vale.Config{WorkspaceDir: workspaceDir, ValeBinPath: valeBin})

	pluginRoot := strings.TrimSpace(cfgOpts.pluginRoot)
	if pluginRoot == "" {
		pluginRoot = strings.TrimSpace(os.Getenv("SPEEDGRAPHER_PLUGIN_ROOT"))
	}
	if err := app.Register(server, app.Config{
		DataDir:      cfgOpts.dataDir,
		WorkspaceDir: workspaceDir,
		PluginRoot:   pluginRoot,
		ValeBinPath:  valeBin,
	}); err != nil {
		return nil, err
	}

	return server, nil
}

func runMCPServer(ctx context.Context, customTransport ...mcp.Transport) error {
	return runMCPServerWithOptions(ctx, mcpServerOptions{}, customTransport...)
}

func runMCPServerWithOptions(ctx context.Context, opts mcpServerOptions, customTransport ...mcp.Transport) error {
	workspaceDir, err := resolveMCPWorkspaceDir()
	if err != nil {
		return err
	}

	server, err := newSpeedgrapherMCPServer(workspaceDir, valeBinOverride, opts)
	if err != nil {
		return err
	}

	var transport mcp.Transport = &mcp.StdioTransport{MaxLineLength: -1}
	if len(customTransport) > 0 && customTransport[0] != nil {
		transport = customTransport[0]
	}

	return server.Run(ctx, transport)
}

func readJSONPayload(args []string, stdin io.Reader) ([]byte, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("unexpected extra arguments: %v", args[1:])
	}
	if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
		return []byte(args[0]), nil
	}
	if stdin == nil {
		return nil, fmt.Errorf("missing JSON input payload")
	}
	data, err := io.ReadAll(stdin)
	if err != nil {
		return nil, fmt.Errorf("failed to read JSON input from stdin: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, fmt.Errorf("missing JSON input payload")
	}
	return data, nil
}

func buildBlockHealthTelemetry(fogRes *fog.FogResult, slopRes *slop.SlopResult, valeRes *vale.ValeResult) ([]BlockHealthTelemetry, error) {
	return audit.BuildBlockHealthTelemetry(fogRes, slopRes, valeRes)
}

func runAudit(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	payload, err := readJSONPayload(args, stdin)
	if err != nil {
		return fmt.Errorf("audit input error: %w", err)
	}

	var params auditParams
	if err := json.Unmarshal(payload, &params); err != nil {
		return fmt.Errorf("failed to parse audit JSON payload: %w", err)
	}

	workspaceDir, err := resolveWorkspaceDir()
	if err != nil {
		return err
	}

	if params.Text == "" && params.Path == "" {
		return fmt.Errorf("audit requires non-empty 'text' or 'path' in JSON input")
	}

	text := params.Text
	var absPath string
	if params.Path != "" {
		targetPath := params.Path
		if !filepath.IsAbs(targetPath) {
			targetPath = filepath.Join(workspaceDir, targetPath)
		}
		resolved, absErr := filepath.Abs(filepath.Clean(targetPath))
		if absErr != nil {
			return fmt.Errorf("failed to resolve path %s: %w", params.Path, absErr)
		}
		absPath = resolved
		if text == "" {
			data, readErr := os.ReadFile(absPath)
			if readErr != nil {
				return fmt.Errorf("failed to read file %s: %w", absPath, readErr)
			}
			text = string(data)
		}
	}

	res, err := audit.Run(ctx, audit.Params{
		Text:    text,
		Path:    absPath,
		Keyword: params.Keyword,
		DocType: params.DocType,
	}, audit.Config{
		WorkspaceDir: workspaceDir,
		ValeBinPath:  valeBinOverride,
	})
	if err != nil {
		return err
	}

	return writeJSON(stdout, res)
}

func runCall(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: speedgrapher call <fog|slop|vale|vale_rules|seo> ['<json>']")
	}

	toolName := args[0]
	switch toolName {
	case "fog", "slop", "vale", "vale_rules", "seo":
	default:
		return fmt.Errorf("unknown tool %q (expected fog, slop, vale, vale_rules, or seo)", toolName)
	}

	payload, err := readJSONPayload(args[1:], stdin)
	if err != nil {
		return fmt.Errorf("call %s input error: %w", toolName, err)
	}

	workspaceDir, err := resolveWorkspaceDir()
	if err != nil {
		return err
	}

	switch toolName {
	case "fog":
		var params fog.FogParams
		if err := json.Unmarshal(payload, &params); err != nil {
			return fmt.Errorf("invalid JSON for fog: %w", err)
		}
		res, err := fog.Analyze(params, fog.Config{WorkspaceDir: workspaceDir})
		if err != nil {
			return err
		}
		return writeJSON(stdout, res)

	case "slop":
		var params slop.SlopParams
		if err := json.Unmarshal(payload, &params); err != nil {
			return fmt.Errorf("invalid JSON for slop: %w", err)
		}
		res, err := slop.Analyze(params, slop.Config{WorkspaceDir: workspaceDir})
		if err != nil {
			return err
		}
		return writeJSON(stdout, res)

	case "vale":
		var params vale.ValeParams
		if err := json.Unmarshal(payload, &params); err != nil {
			return fmt.Errorf("invalid JSON for vale: %w", err)
		}
		res, err := vale.Analyze(ctx, params, vale.Config{
			WorkspaceDir: workspaceDir,
			ValeBinPath:  valeBinOverride,
		})
		if err != nil {
			return err
		}
		return writeJSON(stdout, res)

	case "vale_rules":
		var params vale.ValeRuleActionParams
		if err := json.Unmarshal(payload, &params); err != nil {
			return fmt.Errorf("invalid JSON for vale_rules: %w", err)
		}
		res, err := vale.ManageRules(params, vale.Config{
			WorkspaceDir: workspaceDir,
			ValeBinPath:  valeBinOverride,
		})
		if err != nil {
			return err
		}
		return writeJSON(stdout, res)

	case "seo":
		var params seo.SEOParams
		if err := json.Unmarshal(payload, &params); err != nil {
			return fmt.Errorf("invalid JSON for seo: %w", err)
		}
		res, err := seo.Analyze(ctx, params, seo.Config{WorkspaceDir: workspaceDir})
		if err != nil {
			return err
		}
		return writeJSON(stdout, res)

	default:
		return fmt.Errorf("unknown tool %q (expected fog, slop, vale, vale_rules, or seo)", toolName)
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
