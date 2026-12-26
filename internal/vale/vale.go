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

package vale

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	hugoLinkDestRe  = regexp.MustCompile(`(?s)\]\(\s*\{\{.*?\}\}\s*\)`)
	hugoShortcodeRe = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
)

// maskHugoShortcodesForVale masks Hugo shortcodes in Markdown link destinations and standalone
// shortcodes while preserving exact byte lengths, line numbers, and column offsets so Vale's
// Goldmark parser treats `[label]({{< ref "..." >}})` as a standard Markdown link and ignores
// standalone `{{ ... }}` shortcodes.
func maskHugoShortcodesForVale(text string) string {
	masked := hugoLinkDestRe.ReplaceAllStringFunc(text, func(m string) string {
		if len(m) <= 3 {
			return m
		}
		var b strings.Builder
		b.Grow(len(m))
		b.WriteString("](")
		for i := 2; i < len(m)-1; i++ {
			if m[i] == '\n' {
				b.WriteByte('\n')
			} else {
				b.WriteByte('a')
			}
		}
		b.WriteByte(')')
		return b.String()
	})
	masked = hugoShortcodeRe.ReplaceAllStringFunc(masked, func(m string) string {
		var b strings.Builder
		b.Grow(len(m))
		for i := 0; i < len(m); i++ {
			if m[i] == '\n' {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		}
		return b.String()
	})
	return masked
}

// Config holds configuration options for the Vale tool.
type Config struct {
	WorkspaceDir string
	ValeBinPath  string // Optional custom path to vale binary
}

var (
	executablePathFunc = os.Executable
	lookPathFunc       = findAccessibleInPath
	userHomeDirFunc    = os.UserHomeDir
)

func isExecutableBinary(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("vale binary not found at %q: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("vale binary path is a directory: %q", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("vale binary at %q is not executable", path)
	}
	return nil
}

func findAccessibleInPath(binName string) (string, error) {
	if p, err := exec.LookPath(binName); err == nil {
		if f, openErr := os.Open(p); openErr == nil {
			_ = f.Close()
			return p, nil
		}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		candidate, err := exec.LookPath(filepath.Join(dir, binName))
		if err != nil {
			continue
		}
		if f, openErr := os.Open(candidate); openErr == nil {
			_ = f.Close()
			return candidate, nil
		}
	}

	exeName := binName
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(exeName), ".exe") {
		exeName += ".exe"
	}
	fallbackDirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if homeDir, err := userHomeDirFunc(); err == nil && homeDir != "" {
		fallbackDirs = append(fallbackDirs, filepath.Join(homeDir, "go", "bin"))
	}
	for _, dir := range fallbackDirs {
		candidate := filepath.Join(dir, exeName)
		if isExecutableBinary(candidate) == nil {
			if f, openErr := os.Open(candidate); openErr == nil {
				_ = f.Close()
				return candidate, nil
			}
		}
	}

	return "", fmt.Errorf("executable %q not found in PATH", binName)
}

// resolveValeBinary locates the vale executable deterministically.
// If customBinPath is provided, it verifies the binary exists and is executable.
// Otherwise, it resolves "vale" from the system PATH (or standard install locations) and fails fast if not installed.
func resolveValeBinary(customBinPath string) (string, error) {
	if customBinPath != "" {
		absPath, err := filepath.Abs(customBinPath)
		if err != nil {
			return "", fmt.Errorf("failed to resolve custom vale binary path %q: %w", customBinPath, err)
		}
		if err := isExecutableBinary(absPath); err != nil {
			return "", err
		}
		return absPath, nil
	}

	valePath, err := lookPathFunc("vale")
	if err != nil {
		return "", fmt.Errorf("vale binary not found in PATH (%w); install Vale via 'brew install vale' or 'go install github.com/errata-ai/vale/v3/cmd/vale@latest'", err)
	}
	absPath, err := filepath.Abs(valePath)
	if err != nil {
		return "", fmt.Errorf("failed to resolve absolute path for vale binary %q: %w", valePath, err)
	}
	return absPath, nil
}

func checkValeDir(dir string) (string, string, bool) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", false
	}
	iniCandidate := filepath.Join(absDir, ".vale.ini")
	if info, err := os.Stat(iniCandidate); err == nil && !info.IsDir() {
		stylesDir := filepath.Join(absDir, "styles")
		if sInfo, sErr := os.Stat(stylesDir); sErr == nil && sInfo.IsDir() {
			return iniCandidate, iniCandidate, true
		}
		return "", fmt.Sprintf("%s (missing styles/ directory)", iniCandidate), false
	}
	return "", iniCandidate, false
}

// resolveGlobalAndLocalValeConfigs returns the global plugin .vale.ini path (if available)
// and the local workspace/file .vale.ini path (if available).
func resolveGlobalAndLocalValeConfigs(searchDirs ...string) (globalIni string, localIni string, err error) {
	var checked []string
	seen := make(map[string]bool)

	recordChecked := func(entry string) {
		if entry != "" && !seen[entry] {
			seen[entry] = true
			checked = append(checked, entry)
		}
	}

	checkCandidateDir := func(dir string) (string, bool) {
		found, entry, ok := checkValeDir(dir)
		if ok {
			return found, true
		}
		recordChecked(entry)
		return "", false
	}

	stopRoot := ""
	if len(searchDirs) >= 2 && strings.TrimSpace(searchDirs[1]) != "" {
		stopRoot = resolveValeStopRoot(strings.TrimSpace(searchDirs[1]))
	} else if homeDir, hErr := userHomeDirFunc(); hErr == nil && homeDir != "" {
		stopRoot = homeDir
	}

	for _, dir := range searchDirs {
		if dir == "" {
			continue
		}
		if found, findErr := findValeConfigUp(dir, stopRoot); findErr == nil {
			localIni = found
			break
		}
		if absDir, absErr := filepath.Abs(dir); absErr == nil {
			_, entry, _ := checkValeDir(absDir)
			recordChecked(entry)
		}
	}

	if localIni == "" {
		if cwd, cwdErr := os.Getwd(); cwdErr == nil {
			if found, findErr := findValeConfigUp(cwd, stopRoot); findErr == nil {
				localIni = found
			} else if absCwd, absErr := filepath.Abs(cwd); absErr == nil {
				_, entry, _ := checkValeDir(absCwd)
				recordChecked(entry)
			}
		}
	}

	// 1. Check writable user-global Vale config in PLUGIN_DATA/vale first (if initialized).
	for _, envKey := range []string{"SPEEDGRAPHER_DATA_DIR", "PLUGIN_DATA"} {
		if dataDir := strings.TrimSpace(os.Getenv(envKey)); dataDir != "" {
			if found, ok := checkCandidateDir(filepath.Join(dataDir, "vale")); ok {
				globalIni = found
				break
			}
		}
	}

	// 2. Check read-only PLUGIN_ROOT for bundled .vale.ini + styles/.
	if globalIni == "" {
		for _, envKey := range []string{"SPEEDGRAPHER_PLUGIN_ROOT", "PLUGIN_ROOT"} {
			if pluginRoot := strings.TrimSpace(os.Getenv(envKey)); pluginRoot != "" {
				if found, ok := checkCandidateDir(pluginRoot); ok {
					globalIni = found
					break
				}
			}
		}
	}

	if globalIni == "" {
		if exePath, exeErr := executablePathFunc(); exeErr == nil && exePath != "" {
			if absExePath, absErr := filepath.Abs(exePath); absErr == nil {
				exeDir := filepath.Dir(absExePath)
				if found, ok := checkCandidateDir(exeDir); ok {
					globalIni = found
				} else {
					parentDir := filepath.Dir(exeDir)
					if parentDir != exeDir {
						if foundParent, okParent := checkCandidateDir(parentDir); okParent {
							globalIni = foundParent
						}
					}
				}
			}
		}
	}

	if globalIni == "" {
		if homeDir, homeErr := userHomeDirFunc(); homeErr == nil && homeDir != "" {
			pluginDir := filepath.Join(homeDir, ".gemini", "config", "plugins", "speedgrapher")
			if found, ok := checkCandidateDir(pluginDir); ok {
				globalIni = found
			}
		}
	}

	if localIni == "" && globalIni == "" {
		return "", "", fmt.Errorf("no valid .vale.ini with styles/ directory found (checked: %s)", strings.Join(checked, ", "))
	}
	return globalIni, localIni, nil
}

// resolveValeStopRoot returns the enclosing Git repository root if dir is a subdirectory
// of a Git repo, otherwise dir itself, so upward .vale.ini traversal stays bounded to the
// project root and never escapes to parent/system directories (CWE-426).
func resolveValeStopRoot(dir string) string {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	curr := absDir
	for {
		if _, statErr := os.Stat(filepath.Join(curr, ".git")); statErr == nil {
			return curr
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return absDir
		}
		curr = parent
	}
}

// findValeConfigUp searches for a valid .vale.ini (with adjacent styles/ directory)
// starting from startDir and walking up parent directories, bounded by stopRoot so it
// never escapes the active workspace or $HOME boundary (CWE-426).
func findValeConfigUp(startDir string, stopRoot ...string) (string, error) {
	absDir, err := filepath.Abs(startDir)
	if err != nil {
		return "", fmt.Errorf("could not resolve absolute path for %q: %w", startDir, err)
	}
	canonStart, _ := resolveSymlinksWithAncestor(absDir)
	var canonBound string
	if len(stopRoot) > 0 && strings.TrimSpace(stopRoot[0]) != "" {
		if b, bErr := resolveSymlinksWithAncestor(stopRoot[0]); bErr == nil {
			if rel, rErr := filepath.Rel(b, canonStart); rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				canonBound = filepath.Clean(b)
			}
		}
	}
	var checked []string
	currDir := absDir
	for {
		if found, entry, ok := checkValeDir(currDir); ok {
			return found, nil
		} else if entry != "" {
			checked = append(checked, entry)
		}
		if canonBound != "" {
			canonCurr, _ := resolveSymlinksWithAncestor(currDir)
			if filepath.Clean(canonCurr) == canonBound {
				break
			}
		}
		parent := filepath.Dir(currDir)
		if parent == currDir {
			break
		}
		currDir = parent
	}
	return "", fmt.Errorf(".vale.ini with styles/ directory not found (checked: %s)", strings.Join(checked, ", "))
}

// Register registers the vale tool with the server.
func Register(server *mcp.Server, cfg ...Config) {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "vale",
		Description: "Executes Vale static analysis for style and grammar. Prioritizes project-specific .vale.ini if present in the workspace.",
		Meta: mcp.Meta{
			"ui": map[string]any{
				"visibility": []string{"model"},
			},
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest, input ValeParams) (*mcp.CallToolResult, *ValeResult, error) {
		return Handler(ctx, req, input, c)
	})
}

// ValeParams defines the input parameters for the vale tool.
type ValeParams struct {
	Text string `json:"text,omitempty" jsonschema:"The text to analyze."`
	Path string `json:"path,omitempty" jsonschema:"Optional absolute path to a file to analyze. If provided and text is empty, the file content will be read."`
}

// ValeResult defines the structured output for the vale tool.
type ValeResult struct {
	Output     string `json:"output"`
	ConfigPath string `json:"config_path,omitempty"`
}

// Analyze runs the Vale linter directly.
func Analyze(ctx context.Context, input ValeParams, cfg ...Config) (*ValeResult, error) {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	_, res, err := valeHandler(ctx, nil, input, c)
	return res, err
}

// Handler executes the vale tool logic.
func Handler(ctx context.Context, req *mcp.CallToolRequest, input ValeParams, cfg ...Config) (*mcp.CallToolResult, *ValeResult, error) {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	return valeHandler(ctx, req, input, c)
}

// confineValeInputPath validates and confines input.Path for valeHandler inside WorkspaceDir
// (or an Antigravity linked worktree under ~/.gemini/antigravity/worktrees) when bound, or
// inside $HOME when unbound, rejecting path traversal and symlink escapes (CWE-22).
func confineValeInputPath(rawPath, workspaceDir string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", fmt.Errorf("empty path")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("invalid path %q: null byte detected", rawPath)
	}

	g, err := pathguard.New(pathguard.Config{
		DenyPatterns: append(pathguard.DefaultDenyPatterns(), "/dev"),
	})
	if err != nil {
		return "", fmt.Errorf("failed to initialize path guard: %w", err)
	}

	ws := strings.TrimSpace(workspaceDir)
	if ws != "" {
		canonWS, err := g.ResolveRoot(ws)
		if err != nil {
			return "", fmt.Errorf("workspace directory validation failed for %q: %w", ws, err)
		}
		candidate := trimmed
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(canonWS, candidate)
		}
		canonTarget, err := resolveSymlinksWithAncestor(candidate)
		if err != nil {
			return "", fmt.Errorf("failed to resolve file %q: %w", rawPath, err)
		}
		rel, err := filepath.Rel(canonWS, canonTarget)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			if rel == "." {
				return canonWS, nil
			}
			return g.ResolveModeRead(canonWS, "", rel)
		}
		// Permit files inside linked Antigravity worktrees under $HOME/.gemini/antigravity/worktrees.
		if home, hErr := userHomeDirFunc(); hErr == nil && home != "" {
			wtRoot := filepath.Join(home, ".gemini", "antigravity", "worktrees")
			if canonWT, wtErr := g.ResolveRoot(wtRoot); wtErr == nil {
				wtRel, wtRelErr := filepath.Rel(canonWT, canonTarget)
				if wtRelErr == nil && wtRel != ".." && !strings.HasPrefix(wtRel, ".."+string(filepath.Separator)) && !filepath.IsAbs(wtRel) {
					return g.ResolveModeRead(canonWT, "", wtRel)
				}
			}
		}
		return "", fmt.Errorf("access denied: path %q is outside workspace %q", rawPath, canonWS)
	}

	candidate := trimmed
	if !filepath.IsAbs(candidate) && candidate != "~" && !strings.HasPrefix(candidate, "~/") && !strings.HasPrefix(candidate, `~\`) {
		absPath, err := filepath.Abs(candidate)
		if err != nil {
			return "", fmt.Errorf("failed to resolve file path %q: %w", rawPath, err)
		}
		candidate = absPath
	}
	canonTarget, err := resolveSymlinksWithAncestor(candidate)
	if err != nil {
		return "", fmt.Errorf("failed to resolve file %q: %w", rawPath, err)
	}
	return g.ResolveModeRead("", "", canonTarget)
}

func valeHandler(ctx context.Context, _ *mcp.CallToolRequest, input ValeParams, cfg Config) (*mcp.CallToolResult, *ValeResult, error) {
	text := input.Text
	var targetFileDir string

	if input.Path != "" {
		filePath, err := confineValeInputPath(input.Path, cfg.WorkspaceDir)
		if err != nil {
			return nil, nil, err
		}
		targetFileDir = filepath.Dir(filePath)

		if text == "" {
			data, err := os.ReadFile(filePath)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to read file %q: %w", filePath, err)
			}
			text = string(data)
		}
	} else if text == "" {
		return nil, nil, fmt.Errorf("either text or path must be provided")
	}

	valePath, err := resolveValeBinary(cfg.ValeBinPath)
	if err != nil {
		return nil, nil, err
	}

	globalIni, localIni, err := resolveGlobalAndLocalValeConfigs(targetFileDir, cfg.WorkspaceDir)
	if err != nil {
		return nil, nil, fmt.Errorf("vale config error: %w", err)
	}
	iniPath := localIni
	if iniPath == "" {
		iniPath = globalIni
	}

	if strings.TrimSpace(text) == "" {
		return nil, &ValeResult{Output: `{"stdin.md": []}`, ConfigPath: iniPath}, nil
	}

	execIniPath := iniPath
	if globalIni != "" && localIni != "" && filepath.Clean(globalIni) != filepath.Clean(localIni) {
		mergedIni, cleanup, mergeErr := buildMergedValeConfig(globalIni, localIni)
		if mergeErr != nil {
			return nil, nil, fmt.Errorf("failed to merge global and local vale configs: %w", mergeErr)
		}
		defer cleanup()
		execIniPath = mergedIni
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, valePath, "--no-exit", "--config", execIniPath, "--ext", ".md", "--output=JSON")
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(maskHugoShortcodesForVale(text))
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("vale execution timed out or cancelled: %w", ctx.Err())
		}
		return nil, nil, fmt.Errorf("vale execution failed: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}

	outBytes := stdout.Bytes()
	if !json.Valid(outBytes) {
		return nil, nil, fmt.Errorf("vale returned invalid JSON: %s (stderr: %s)", strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()))
	}

	return nil, &ValeResult{Output: stdout.String(), ConfigPath: iniPath}, nil
}
