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

// Package app implements the native Antigravity MCP App resource, open tool,
// and app-only backend tools for Speedgrapher.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/danicat/mcp-app-kit/auth"
	"github.com/danicat/mcp-app-kit/auth/gemini"
	"github.com/danicat/mcp-app-kit/bind"
	"github.com/danicat/mcp-app-kit/drafts"
	"github.com/danicat/mcp-app-kit/mcpui"
	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/danicat/mcp-app-kit/scratch"
	"github.com/danicat/mcp-app-kit/settings"
	"github.com/danicat/mcp-app-kit/stdio"
	"github.com/danicat/speedgrapher/internal/audit"
	"github.com/danicat/speedgrapher/internal/vale"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// AppResourceURI is the MCP App UI resource URI served to Antigravity.
	AppResourceURI = "ui://speedgrapher/app.html"
	// AppResourceMIME is the required MIME type for MCP App HTML documents.
	AppResourceMIME = mcpui.AppResourceMIME
	// ImageResourceURITemplate is the MCP ResourceTemplate serving local Markdown images as binary blobs.
	ImageResourceURITemplate = "speedgrapher://image{?path,doc,ws}"
	// ViewMarkdownFileToolName is the opt-in file-viewer entrypoint tool name.
	ViewMarkdownFileToolName = "view_markdown_file"

	maxInlineDataURLCap = 512 * 1024 // 512 KiB threshold for inline dataUrl fallback
)

type boundWorkspace struct {
	WorkspaceDir string
	Worktree     *WorktreeInfo
}

// Config configures the Speedgrapher MCP App package.
type Config struct {
	DataDir       string
	WorkspaceDir  string
	PluginRoot    string
	ValeBinPath   string
	AppHTMLPath   string
	GeminiOptions []gemini.Option
}

type runtimeApp struct {
	server           *mcp.Server
	cfg              Config
	store            *Store
	settings         *settings.Store
	scratch          *scratch.Store
	drafts           *drafts.Store
	authStore        *auth.Store
	provider         *gemini.Provider
	logger           *Logger
	ai               *AIClient
	bind             *bind.Store[boundWorkspace]
	fileLocksMu      sync.Mutex
	fileLocks        map[string]*sync.Mutex
	viewerMu         sync.Mutex
	viewerRegistered bool
}

func (rt *runtimeApp) lockFile(canonicalPath string) func() {
	rt.fileLocksMu.Lock()
	if rt.fileLocks == nil {
		rt.fileLocks = make(map[string]*sync.Mutex)
	}
	mu, ok := rt.fileLocks[canonicalPath]
	if !ok {
		mu = &sync.Mutex{}
		rt.fileLocks[canonicalPath] = mu
	}
	rt.fileLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func writeFileAtomic(canonicalPath string, content []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(canonicalPath); err == nil {
		mode = st.Mode().Perm()
	}
	return pathguard.WriteFileAtomic(canonicalPath, content, mode)
}

// ResolveDataDir resolves Speedgrapher's persistent data directory from flagVal,
// SPEEDGRAPHER_DATA_DIR, PLUGIN_DATA, or the default ~/.gemini/antigravity/plugin_data/speedgrapher path.
func ResolveDataDir(flagVal string) (string, error) {
	envDataDir := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_DATA_DIR"))
	if envDataDir == "" {
		envDataDir = strings.TrimSpace(os.Getenv("PLUGIN_DATA"))
	}
	dataDir, err := stdio.ResolveDataDir(flagVal, envDataDir)
	if err != nil {
		return "", err
	}
	if dataDir != "" {
		return dataDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve default Speedgrapher data directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "antigravity", "plugin_data", "speedgrapher"), nil
}

// NewAuthStore creates Speedgrapher's auth.Store with its full managed key set.
func NewAuthStore(dataDir string, provider auth.Provider) (*auth.Store, error) {
	managedKeys := append(auth.DefaultGeminiManagedKeys(), envGeminiModel, envThinkingLevel)
	return auth.NewStore(auth.StoreOptions{
		DataDir:     dataDir,
		ManagedKeys: managedKeys,
		Provider:    provider,
	})
}

// Register registers the MCP App UI resource, the public open_speedgrapher tool,
// and all app-only tools on server.
func Register(server *mcp.Server, cfg Config) error {
	dataDir, err := ResolveDataDir(cfg.DataDir)
	if err != nil {
		return err
	}

	store, err := NewStore(dataDir)
	if err != nil {
		return err
	}
	provider := gemini.NewProvider(cfg.GeminiOptions...)
	authStore, err := NewAuthStore(dataDir, provider)
	if err != nil {
		return err
	}
	logger := NewLogger(dataDir)
	guard, err := newPathGuardWithPluginRoot(nil, cfg.PluginRoot)
	if err != nil {
		return err
	}
	scratchStore, err := scratch.NewStore(scratch.Options{
		DataDir:   dataDir,
		AppScheme: "speedgrapher",
		Guard:     guard,
	})
	if err != nil {
		return err
	}
	if _, pruneErr := scratchStore.Prune(); pruneErr != nil {
		logger.Warnf("scratch prune failed on startup: %v", pruneErr)
	}
	settingsStore, err := settings.NewStore(settings.Options{
		AppName:    "speedgrapher",
		DataDir:    dataDir,
		PluginRoot: cfg.PluginRoot,
		Defaults:   defaultSettingsMap(),
	})
	if err != nil {
		return err
	}
	draftsStore, err := drafts.NewStore(drafts.Options{
		AppName:    "speedgrapher",
		DataDir:    dataDir,
		PluginRoot: cfg.PluginRoot,
	})
	if err != nil {
		return err
	}
	rt := &runtimeApp{
		server:    server,
		cfg:       cfg,
		store:     store,
		settings:  settingsStore,
		scratch:   scratchStore,
		drafts:    draftsStore,
		authStore: authStore,
		provider:  provider,
		logger:    logger,
		ai:        NewAIClient(authStore, provider, store, logger, cfg.PluginRoot),
		bind: bind.NewStoreWithValidator(bind.Options{
			TTL:        bind.DefaultTTL,
			MaxEntries: 64,
		}, bind.RejectScratchWorkspace(scratchStore.BaseDir(), func(b boundWorkspace) string { return b.WorkspaceDir })),
		fileLocks: make(map[string]*sync.Mutex),
	}

	if err := rt.registerResource(server); err != nil {
		return err
	}
	return rt.registerTools(server)
}

func buildImageResourceURI(rawPath, docPath, workspaceDir string) string {
	q := url.Values{}
	q.Set("path", rawPath)
	if docPath != "" {
		q.Set("doc", docPath)
	}
	if workspaceDir != "" {
		q.Set("ws", workspaceDir)
	}
	return "speedgrapher://image?" + q.Encode()
}

func (rt *runtimeApp) registerResource(server *mcp.Server) error {
	html, err := rt.loadAppHTML()
	if err != nil {
		rt.logger.Errorf("failed to load app HTML: %v", err)
		return err
	}
	if err := mcpui.AddUIResource(server, AppResourceURI, "Speedgrapher", []byte(html), mcpui.ResourceMetaOptions{
		PrefersBorder: mcpui.Bool(false),
	}); err != nil {
		rt.logger.Errorf("failed to register UI resource: %v", err)
		return err
	}

	server.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: ImageResourceURITemplate,
		Name:        "Speedgrapher Local Image",
		Title:       "Local Markdown Image Asset",
		Description: "Serves local Markdown and Hugo images as binary BlobResourceContents.",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		parsed, err := url.Parse(req.Params.URI)
		if err != nil {
			return nil, fmt.Errorf("invalid image resource URI %q: %w", req.Params.URI, err)
		}
		q := parsed.Query()
		rawPath := q.Get("path")
		docPath := q.Get("doc")
		wsPath, err := rt.validateOptionalWorkspace(q.Get("ws"))
		if err != nil {
			rt.logger.Warnf("image resource rejected for %q: %v", rawPath, err)
			return nil, err
		}
		_, rawBytes, mimeType, err := readLocalImageBytesWithGuard(rawPath, docPath, wsPath, rt.cfg.PluginRoot)
		if err != nil {
			rt.logger.Warnf("image resource read failed for %q: %v", rawPath, err)
			return nil, err
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      req.Params.URI,
					MIMEType: mimeType,
					Blob:     rawBytes,
				},
			},
		}, nil
	})

	if rt.scratch != nil {
		if err := rt.scratch.RegisterResourceTemplate(
			server,
			"Speedgrapher Scratch Drafts",
			"Isolated per-session scratch Markdown drafts stored under PLUGIN_DATA/scratch/.",
		); err != nil {
			rt.logger.Errorf("failed to register scratch resource template: %v", err)
			return err
		}
	}
	return nil
}

var validModelIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func (rt *runtimeApp) checkScratchBinding(rawWS string) error {
	trimmed := strings.TrimSpace(rawWS)
	if trimmed == "" || rt.scratch == nil {
		return nil
	}
	normWS := trimmed
	if n, err := normalizeTargetPath(trimmed, "", ""); err == nil && n != "" {
		normWS = n
	}
	return mcpui.ValidateWorkspaceBinding(normWS, rt.scratch.BaseDir())
}

func (rt *runtimeApp) validateOptionalWorkspace(rawWS string) (string, error) {
	if err := rt.checkScratchBinding(rawWS); err != nil {
		return "", err
	}
	ws, err := optionalWorkspaceDir(rawWS)
	if err != nil {
		return "", err
	}
	if err := rt.checkScratchBinding(ws); err != nil {
		return "", err
	}
	return ws, nil
}

func (rt *runtimeApp) validateRequiredWorkspace(rawWS string) (string, error) {
	if err := rt.checkScratchBinding(rawWS); err != nil {
		return "", err
	}
	ws, err := validateWorkspaceDir(rawWS)
	if err != nil {
		return "", err
	}
	if err := rt.checkScratchBinding(ws); err != nil {
		return "", err
	}
	return ws, nil
}

func (rt *runtimeApp) loadAppHTML() (string, error) {
	override := firstNonEmpty(rt.cfg.AppHTMLPath, os.Getenv("SPEEDGRAPHER_APP_HTML"))
	if override != "" {
		data, err := os.ReadFile(override)
		if err != nil {
			return "", fmt.Errorf("failed to read SPEEDGRAPHER_APP_HTML %q: %w", override, err)
		}
		return string(data), nil
	}
	return embeddedAppHTML, nil
}

func emitProgress(ctx context.Context, req *mcp.CallToolRequest, progress, total float64, message string) {
	if req == nil || req.Session == nil || req.Params == nil {
		return
	}
	token := req.Params.GetProgressToken()
	if token == nil {
		return
	}
	_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
		ProgressToken: token,
		Progress:      progress,
		Total:         total,
		Message:       message,
	})
}

func (rt *runtimeApp) registerTools(server *mcp.Server) error {
	openMeta, err := mcpui.ToolMeta(mcpui.ToolMetaOptions{
		ResourceURI: AppResourceURI,
		Visibility:  []string{"model", "app"},
		Entrypoints: []mcpui.Entrypoint{
			{
				Type:                 "aux_pane",
				Title:                "Speedgrapher",
				HideFloatingComposer: true,
			},
		},
	})
	if err != nil {
		return err
	}

	mcp.AddTool(server, &mcp.Tool{
		Name:  "open_speedgrapher",
		Title: "Speedgrapher",
		Description: "Opens the Speedgrapher side-panel Markdown editor with Gunning Fog readability, AI slop detection, Vale grammar linting, SEO/GEO audit, and inline review comments. " +
			"Pass the active workspace directory (and optional Markdown file path, mode, lenses, or bind_token), or call with empty {} to open in unbound mode.",
		Meta: openMeta,
	}, rt.handleOpenSpeedgrapher)

	modelOnlyMeta := mcp.Meta{"ui": map[string]any{"visibility": []string{"model"}}}
	modelAndAppMeta := mcp.Meta{"ui": map[string]any{"visibility": []string{"model", "app"}}}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "speedgrapher_audit",
		Title:       "Speedgrapher Unified Audit",
		Description: "Runs all four Speedgrapher analyzers (Fog, Slop, Vale, SEO/GEO) in parallel and returns per-block heatmap health scores and summary pill metrics.",
		Meta:        modelOnlyMeta,
	}, rt.handleSpeedgrapherAudit)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "speedgrapher_vale_rules",
		Title:       "Speedgrapher Vale Rules & Vocabulary",
		Description: "Lists or updates Vale grammar rules and custom vocabulary terms across global or workspace-local scope (actions: list, set_rule, reset_rule, add_vocab, remove_vocab).",
		Meta:        modelOnlyMeta,
	}, rt.handleSpeedgrapherValeRules)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "speedgrapher_review",
		Title:       "Speedgrapher Review Notes",
		Description: "Lists, adds, resolves, or deletes inline <!-- review(...) --> margin notes in a Markdown file (actions: list, add, resolve, delete).",
		Meta:        modelOnlyMeta,
	}, rt.handleSpeedgrapherReview)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "speedgrapher_draft",
		Title:       "Speedgrapher Scoped Drafts",
		Description: "Lists, loads, saves, or deletes scoped unsaved Markdown drafts under <workspace>/.speedgrapher/drafts/ (when workspace is set) or ${PLUGIN_DATA}/drafts/ (when unbound) (actions: list, load, save, delete).",
		Meta:        modelAndAppMeta,
	}, rt.handleSpeedgrapherDraft)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "speedgrapher_config",
		Title:       "Speedgrapher Non-Secret Settings",
		Description: "Reads, updates, or resets Speedgrapher's non-secret two-tier preferences across global and workspace scopes (actions: get, set, reset). Strictly excludes API keys and credentials.",
		Meta:        modelAndAppMeta,
	}, rt.handleSpeedgrapherConfig)

	auth.RegisterAuthTools(server, rt.authStore)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_wait_workspace_bind",
		Description: "App-only tool: waits for an active workspace to be bound via a single-use bind_token.",
	}, rt.handleAppWaitWorkspaceBind)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_get_state",
		Description: "App-only tool: loads persisted UI state, AI settings summary, and auth status.",
	}, rt.handleAppGetState)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_list_dir",
		Description: "App-only tool: lists directories and Markdown files for the Speedgrapher file picker.",
	}, rt.handleAppListDir)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_open_doc",
		Description: "App-only tool: opens a Markdown document, loads its baseline, and runs all analyzers.",
	}, rt.handleAppOpenDoc)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_create_doc",
		Description: "App-only tool: creates a new Markdown document and runs all analyzers.",
	}, rt.handleAppCreateDoc)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_sync_doc",
		Description: "App-only tool: saves Markdown content to disk (checking for external edit conflicts) and runs all analyzers.",
	}, rt.handleAppSyncDoc)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_poll_doc",
		Description: "App-only tool: polls disk for external edits to the active Markdown document.",
	}, rt.handleAppPollDoc)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_audit_text",
		Description: "App-only tool: audits unsaved in-memory Markdown text.",
	}, rt.handleAppAuditText)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_vale_rules",
		Description: "App-only tool: lists or updates Vale rules and custom vocabulary.",
	}, rt.handleAppValeRules)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_read_image",
		Description: "App-only tool: reads a local Markdown image as a data URL within inline size limits.",
	}, rt.handleAppReadImage)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_ai_rewrite",
		Description: "App-only tool: executes a server-side Gemini or Vertex AI rewrite for target blocks or full document.",
	}, rt.handleAppAIRewrite)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_tournament",
		Description: "App-only tool: generates a 3-Angle Variant Tournament via Gemini or Vertex AI.",
	}, rt.handleAppTournament)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_save_scratch",
		Description: "App-only tool: saves an isolated per-session scratch Markdown draft under PLUGIN_DATA/scratch/ and returns its MCP resource URI.",
	}, rt.handleAppSaveScratch)

	mcpui.AddAppTool(server, &mcp.Tool{
		Name:        "app_test_model",
		Description: "App-only tool: verifies that a specific Gemini model identifier is live and accessible with current credentials.",
	}, rt.handleAppTestModel)

	if err := rt.syncMarkdownFileViewerFromSettings(""); err != nil {
		return err
	}

	return nil
}

// ViewMarkdownFileRef is the opaque host file descriptor passed by Antigravity for type="file" entrypoints.
type ViewMarkdownFileRef struct {
	Name        string `json:"name,omitempty" jsonschema:"Display filename of the Markdown file."`
	ResourceURI string `json:"resourceUri" jsonschema:"Opaque antigravity-file:// resource URI provided by the host."`
}

// ViewMarkdownFileParams specifies inputs for view_markdown_file.
type ViewMarkdownFileParams struct {
	File ViewMarkdownFileRef `json:"file" jsonschema:"Opaque host file reference to open in Speedgrapher."`
}

// ViewMarkdownFileResult is the compact structured result returned by view_markdown_file.
type ViewMarkdownFileResult struct {
	File ViewMarkdownFileRef `json:"file"`
	Mode string              `json:"mode"`
}

func validateAntigravityFileURI(raw string) (string, string, error) {
	uri := strings.TrimSpace(raw)
	if uri == "" {
		return "", "", fmt.Errorf("missing required file.resourceUri")
	}
	if strings.ContainsRune(uri, '\x00') {
		return "", "", fmt.Errorf("invalid file.resourceUri: null byte detected")
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return "", "", fmt.Errorf("invalid file.resourceUri %q: %w", uri, err)
	}
	if !strings.EqualFold(parsed.Scheme, "antigravity-file") {
		return "", "", fmt.Errorf("view_markdown_file only accepts opaque antigravity-file:// resource URIs (got scheme %q)", parsed.Scheme)
	}
	if strings.TrimSpace(parsed.Host) == "" && strings.TrimSpace(parsed.Path) == "" {
		return "", "", fmt.Errorf("invalid file.resourceUri %q: missing resource identifier", uri)
	}
	fallbackName := "document.md"
	if p := strings.Trim(parsed.Path, "/"); p != "" {
		if idx := strings.LastIndex(p, "/"); idx >= 0 {
			p = p[idx+1:]
		}
		if decoded, dErr := url.PathUnescape(p); dErr == nil && strings.TrimSpace(decoded) != "" {
			fallbackName = strings.TrimSpace(decoded)
		} else if strings.TrimSpace(p) != "" {
			fallbackName = strings.TrimSpace(p)
		}
	}
	return uri, fallbackName, nil
}

func (rt *runtimeApp) handleViewMarkdownFile(_ context.Context, _ *mcp.CallToolRequest, in ViewMarkdownFileParams) (*mcp.CallToolResult, ViewMarkdownFileResult, error) {
	uri, fallbackName, err := validateAntigravityFileURI(in.File.ResourceURI)
	if err != nil {
		return nil, ViewMarkdownFileResult{}, err
	}
	name := strings.TrimSpace(in.File.Name)
	if name == "" {
		name = fallbackName
	}
	out := ViewMarkdownFileResult{
		File: ViewMarkdownFileRef{
			Name:        name,
			ResourceURI: uri,
		},
		Mode: "reader",
	}
	return mcpui.TextResult(fmt.Sprintf("Opened %s in Speedgrapher Markdown Viewer.", name)), out, nil
}

func boolSettingFromMap(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

func (rt *runtimeApp) syncMarkdownFileViewerFromSettings(workspaceDir string) error {
	if rt.settings == nil {
		return nil
	}
	snap, err := rt.settings.Load(workspaceDir)
	if err != nil {
		rt.logger.Warnf("failed to load settings for markdownFileViewer sync: %v", err)
		return nil
	}
	return rt.syncMarkdownFileViewerFromSnapshot(snap)
}

func (rt *runtimeApp) syncMarkdownFileViewerFromSnapshot(snap *settings.Snapshot) error {
	if snap == nil {
		return nil
	}
	enabled := boolSettingFromMap(snap.Effective, "markdownFileViewer")
	return rt.syncMarkdownFileViewerTool(enabled)
}

func (rt *runtimeApp) syncMarkdownFileViewerTool(enabled bool) error {
	if rt.server == nil {
		return nil
	}
	rt.viewerMu.Lock()
	defer rt.viewerMu.Unlock()

	if enabled {
		if rt.viewerRegistered {
			return nil
		}
		viewerMeta, err := mcpui.ToolMeta(mcpui.ToolMetaOptions{
			ResourceURI: AppResourceURI,
			Visibility:  []string{"model", "app"},
			Entrypoints: []mcpui.Entrypoint{
				{
					Type:       "file",
					Title:      "Speedgrapher Markdown Viewer",
					Extensions: []string{".md", ".markdown"},
				},
			},
		})
		if err != nil {
			return err
		}
		mcp.AddTool(rt.server, &mcp.Tool{
			Name:        ViewMarkdownFileToolName,
			Title:       "Speedgrapher Markdown Viewer",
			Description: "Opens a Markdown (.md or .markdown) file in Speedgrapher via Antigravity's opaque antigravity-file:// file viewer.",
			Meta:        viewerMeta,
		}, rt.handleViewMarkdownFile)
		rt.viewerRegistered = true
		return nil
	}

	if !rt.viewerRegistered {
		return nil
	}
	rt.server.RemoveTools(ViewMarkdownFileToolName)
	rt.viewerRegistered = false
	return nil
}

func isPathInsideRoot(targetPath, rootDir string) bool {
	if targetPath == "" || rootDir == "" {
		return false
	}
	canonRoot, err := resolveSymlinksWithAncestor(rootDir)
	if err != nil {
		return false
	}
	canonTarget, err := resolveSymlinksWithAncestor(targetPath)
	if err != nil {
		return false
	}
	return pathguard.EnsureConfined([]string{canonRoot}, canonTarget) == nil
}

// OpenParams are the optional inputs for open_speedgrapher.
type OpenParams struct {
	Path      string `json:"path,omitempty" jsonschema:"Optional path to a Markdown (.md or .markdown) file to open in the Speedgrapher side pane."`
	File      string `json:"file,omitempty" jsonschema:"Optional alias for path."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional active workspace or linked Git worktree root directory."`
	BindToken string `json:"bind_token,omitempty" jsonschema:"Optional single-use bind token from a [Speedgrapher · Connect Workspace] request."`
	BindError string `json:"bind_error,omitempty" jsonschema:"Optional plain-English rejection reason when replying to a [Speedgrapher · Connect Workspace] request with no active workspace available."`
	Mode      string   `json:"mode,omitempty" jsonschema:"Optional initial studio mode: 'reader', 'editor', 'reviewer', or 'raw'."`
	DocType   string   `json:"doc_type,omitempty" jsonschema:"Optional SEO profile override: 'auto', 'doc', or 'page'."`
	Keyword   string   `json:"keyword,omitempty" jsonschema:"Optional target SEO keyword."`
	Lenses    []string `json:"lenses,omitempty" jsonschema:"Optional active editorial lenses to display: subset of 'heatmap', 'slop', 'vale', 'fog'."`
}

// OpenResult is the compact structured result returned by open_speedgrapher.
type OpenResult struct {
	NeedsWorkspace bool          `json:"needsWorkspace"`
	BindError      string        `json:"bindError,omitempty"`
	Path           string        `json:"path"`
	WorkspaceDir   string        `json:"workspaceDir"`
	Worktree       *WorktreeInfo `json:"worktree,omitempty"`
	Mode           string        `json:"mode,omitempty"`
	DocType        string        `json:"docType,omitempty"`
	Keyword        string        `json:"keyword,omitempty"`
	Lenses         []string      `json:"lenses,omitempty"`
}

func (rt *runtimeApp) handleOpenSpeedgrapher(_ context.Context, _ *mcp.CallToolRequest, in OpenParams) (*mcp.CallToolResult, OpenResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		rt.logger.Warnf("failed to load UI preferences in open_speedgrapher: %v", err)
		uiState = defaultUIState()
	}

	requestedWorkspace := strings.TrimSpace(in.Workspace)
	requestedPath := firstNonEmpty(in.Path, in.File)
	mode := firstNonEmpty(strings.ToLower(strings.TrimSpace(in.Mode)), uiState.StudioMode, "reader")
	docType := firstNonEmpty(strings.ToLower(strings.TrimSpace(in.DocType)), uiState.DocType, "auto")
	keyword := firstNonEmpty(strings.TrimSpace(in.Keyword), uiState.Keyword)
	lenses, lensErr := normalizeLenses(in.Lenses)
	if lensErr != nil {
		return nil, OpenResult{}, lensErr
	}

	// Explicit bind rejection: fail the pending bind token immediately so the side pane unlocks.
	if tok, bindErr := strings.TrimSpace(in.BindToken), strings.TrimSpace(in.BindError); tok != "" && bindErr != "" {
		if tokErr := bind.ValidateToken(tok); tokErr != nil {
			return nil, OpenResult{}, tokErr
		}
		if failErr := bind.FailBind(rt.bind, tok, bindErr); failErr != nil {
			return nil, OpenResult{}, failErr
		}
		out := OpenResult{
			NeedsWorkspace: true,
			BindError:      bindErr,
			Mode:           mode,
			DocType:        docType,
			Keyword:        keyword,
		}
		return mcpui.TextResult(fmt.Sprintf("Workspace bind request declined: %s", bindErr)), out, nil
	}

	// Unbound cold start ({}): return unbound state without falling back to LastWorkspace or $HOME.
	if requestedWorkspace == "" && requestedPath == "" {
		if in.Lenses != nil {
			uiState.ActiveLenses = lenses
			if saveErr := rt.store.SaveUIState(uiState); saveErr != nil {
				rt.logger.Warnf("failed to persist active lenses in open_speedgrapher: %v", saveErr)
			}
		}
		out := OpenResult{
			NeedsWorkspace: true,
			Path:           "",
			WorkspaceDir:   "",
			Mode:           mode,
			DocType:        docType,
			Keyword:        keyword,
			Lenses:         lenses,
		}
		return mcpui.TextResult("Speedgrapher opened without an active workspace. Click Connect Workspace in the panel or call open_speedgrapher with a workspace directory or Markdown file path."), out, nil
	}

	var workspaceDir string
	if requestedWorkspace != "" {
		if rt.scratch != nil {
			normWS := requestedWorkspace
			if n, nErr := normalizeTargetPath(requestedWorkspace, "", ""); nErr == nil && n != "" {
				normWS = n
			}
			if err := mcpui.ValidateWorkspaceBinding(normWS, rt.scratch.BaseDir()); err != nil {
				rt.logger.Errorf("open_speedgrapher rejected scratch workspace %q: %v", requestedWorkspace, err)
				return nil, OpenResult{}, err
			}
		}
		workspaceDir, err = validateWorkspaceDir(requestedWorkspace)
		if err != nil {
			rt.logger.Errorf("open_speedgrapher workspace error for %q: %v", requestedWorkspace, err)
			return nil, OpenResult{}, err
		}
		if rt.scratch != nil {
			if err := mcpui.ValidateWorkspaceBinding(workspaceDir, rt.scratch.BaseDir()); err != nil {
				rt.logger.Errorf("open_speedgrapher rejected scratch workspace %q: %v", workspaceDir, err)
				return nil, OpenResult{}, err
			}
		}
	}

	resolvedPath := ""
	if requestedPath != "" {
		resolvedPath, err = resolveMarkdownPathWithGuard(requestedPath, "", workspaceDir, rt.cfg.PluginRoot, false)
		if err != nil {
			rt.logger.Errorf("open_speedgrapher failed for %q: %v", requestedPath, err)
			return nil, OpenResult{}, err
		}
		if workspaceDir == "" {
			derivedWS := detectGitTopLevel(filepath.Dir(resolvedPath))
			if derivedWS == "" {
				derivedWS = filepath.Dir(resolvedPath)
			}
			workspaceDir, err = validateWorkspaceDir(derivedWS)
			if err != nil {
				return nil, OpenResult{}, err
			}
			if rt.scratch != nil {
				if err := mcpui.ValidateWorkspaceBinding(workspaceDir, rt.scratch.BaseDir()); err != nil {
					rt.logger.Errorf("open_speedgrapher rejected derived scratch workspace %q: %v", workspaceDir, err)
					return nil, OpenResult{}, err
				}
			}
		}
	}

	wt := detectGitWorktree(workspaceDir)

	if tok := strings.TrimSpace(in.BindToken); tok != "" && workspaceDir != "" {
		if tokErr := bind.ValidateToken(tok); tokErr != nil {
			return nil, OpenResult{}, tokErr
		}
		if fErr := rt.bind.Fulfill(tok, boundWorkspace{WorkspaceDir: workspaceDir, Worktree: wt}); fErr != nil {
			return nil, OpenResult{}, fErr
		}
	}

	if in.Mode != "" || in.Lenses != nil {
		if in.Mode != "" {
			uiState.StudioMode = mode
		}
		if in.Lenses != nil {
			uiState.ActiveLenses = lenses
		}
		if saveErr := rt.store.SaveUIState(uiState); saveErr != nil {
			rt.logger.Warnf("failed to persist UI preferences in open_speedgrapher: %v", saveErr)
		}
	}

	out := OpenResult{
		NeedsWorkspace: false,
		Path:           resolvedPath,
		WorkspaceDir:   workspaceDir,
		Worktree:       wt,
		Mode:           mode,
		DocType:        docType,
		Keyword:        keyword,
		Lenses:         lenses,
	}

	summary := fmt.Sprintf("Opened Speedgrapher side pane for workspace %s. Choose or create a Markdown file in the panel.", workspaceDir)
	if resolvedPath != "" {
		summary = fmt.Sprintf("Opened %s in Speedgrapher side pane (%s mode).", resolvedPath, mode)
	}
	return mcpui.TextResult(summary), out, nil
}

// WaitWorkspaceBindParams specifies inputs for app_wait_workspace_bind.
type WaitWorkspaceBindParams struct {
	BindToken string `json:"bind_token"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// WaitWorkspaceBindResult is returned by app_wait_workspace_bind.
type WaitWorkspaceBindResult struct {
	Bound        bool            `json:"bound"`
	Rejected     bool            `json:"rejected,omitempty"`
	RejectReason string          `json:"rejectReason,omitempty"`
	WorkspaceDir string          `json:"workspaceDir,omitempty"`
	Worktree     *WorktreeInfo   `json:"worktree,omitempty"`
	State        *AppStateResult `json:"state,omitempty"`
}

func (rt *runtimeApp) buildAppState(workspaceDir string) (AppStateResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		return AppStateResult{}, err
	}

	var wt *WorktreeInfo
	needsWorkspace := true
	if workspaceDir != "" {
		needsWorkspace = false
		wt = detectGitWorktree(workspaceDir)
	}
	wsCfg, err := rt.store.LoadWorkspaceConfig(workspaceDir)
	if err != nil {
		rt.logger.Warnf("failed loading workspace config: %v", err)
		wsCfg = defaultWorkspaceConfig(workspaceDir)
	}
	var settingsSnap *settings.Snapshot
	if rt.settings != nil {
		settingsSnap, err = rt.settings.Load(workspaceDir)
		if err != nil {
			rt.logger.Warnf("failed loading two-tier settings: %v", err)
		}
	}
	var draftList []drafts.DraftMeta
	if rt.drafts != nil {
		listed, listErr := rt.drafts.List(workspaceDir)
		if listErr != nil && !errors.Is(listErr, drafts.ErrNotFound) {
			rt.logger.Warnf("failed listing drafts: %v", listErr)
		} else if len(listed) > 0 {
			draftList = listed
		}
	}
	homeDir, _ := os.UserHomeDir()
	settingsPayload := rt.authStore.Settings()
	snap := rt.authStore.Snapshot()

	return AppStateResult{
		NeedsWorkspace:  needsWorkspace,
		UIState:         uiState,
		WorkspaceConfig: wsCfg,
		Settings:        settingsSnap,
		Drafts:          draftList,
		HomeDir:         homeDir,
		EnvPath:         settingsPayload.EnvPath,
		EnvExists:       settingsPayload.EnvExists,
		Auth:            settingsPayload.Auth,
		AISettings:      FormatSummary(settingsPayload, snap, wsCfg),
		WorkspaceDir:    workspaceDir,
		Worktree:        wt,
	}, nil
}

func (rt *runtimeApp) handleAppWaitWorkspaceBind(ctx context.Context, _ *mcp.CallToolRequest, in WaitWorkspaceBindParams) (*mcp.CallToolResult, WaitWorkspaceBindResult, error) {
	tok := strings.TrimSpace(in.BindToken)
	if err := bind.ValidateToken(tok); err != nil {
		return nil, WaitWorkspaceBindResult{}, err
	}
	timeoutMs := in.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 12000
	}
	if timeoutMs < 1000 {
		timeoutMs = 1000
	}
	if timeoutMs > 15000 {
		timeoutMs = 15000
	}

	val, bound, err := rt.bind.Wait(ctx, tok, time.Duration(timeoutMs)*time.Millisecond)
	if err != nil {
		var rej *bind.RejectedError
		if errors.As(err, &rej) {
			return mcpui.TextResult("rejected"), WaitWorkspaceBindResult{
				Bound:        false,
				Rejected:     true,
				RejectReason: rej.Reason,
			}, nil
		}
		return nil, WaitWorkspaceBindResult{}, err
	}
	if !bound {
		return mcpui.TextResult("waiting"), WaitWorkspaceBindResult{Bound: false}, nil
	}
	state, err := rt.buildAppState(val.WorkspaceDir)
	if err != nil {
		return nil, WaitWorkspaceBindResult{}, err
	}
	wt := val.Worktree
	if wt == nil {
		wt = state.Worktree
	}
	return mcpui.TextResult("bound"), WaitWorkspaceBindResult{
		Bound:        true,
		WorkspaceDir: val.WorkspaceDir,
		Worktree:     wt,
		State:        &state,
	}, nil
}

// GetStateParams specifies optional workspace scope for app_get_state.
type GetStateParams struct {
	Workspace string `json:"workspace,omitempty"`
}

// AppStateResult is returned by app_get_state.
type AppStateResult struct {
	NeedsWorkspace  bool               `json:"needsWorkspace"`
	UIState         UIState            `json:"uiState"`
	WorkspaceConfig WorkspaceConfig    `json:"workspaceConfig"`
	Settings        *settings.Snapshot `json:"settings,omitempty"`
	Drafts          []drafts.DraftMeta `json:"drafts,omitempty"`
	HomeDir         string             `json:"homeDir,omitempty"`
	EnvPath         string             `json:"env_path"`
	EnvExists       bool               `json:"env_exists"`
	Auth            auth.Status        `json:"auth"`
	AISettings      AISettingsSummary  `json:"aiSettings"`
	WorkspaceDir    string             `json:"workspaceDir"`
	Worktree        *WorktreeInfo      `json:"worktree,omitempty"`
}

func (rt *runtimeApp) handleAppGetState(_ context.Context, _ *mcp.CallToolRequest, in GetStateParams) (*mcp.CallToolResult, AppStateResult, error) {
	workspaceDir := ""
	if rawWS := strings.TrimSpace(in.Workspace); rawWS != "" {
		if rt.scratch != nil {
			normWS := rawWS
			if n, nErr := normalizeTargetPath(rawWS, "", ""); nErr == nil && n != "" {
				normWS = n
			}
			if err := mcpui.ValidateWorkspaceBinding(normWS, rt.scratch.BaseDir()); err != nil {
				rt.logger.Errorf("app_get_state rejected scratch workspace %q: %v", rawWS, err)
				return nil, AppStateResult{}, err
			}
		}
		var err error
		workspaceDir, err = validateWorkspaceDir(rawWS)
		if err != nil {
			rt.logger.Errorf("app_get_state invalid workspace %q: %v", rawWS, err)
			return nil, AppStateResult{}, err
		}
		if rt.scratch != nil {
			if err := mcpui.ValidateWorkspaceBinding(workspaceDir, rt.scratch.BaseDir()); err != nil {
				rt.logger.Errorf("app_get_state rejected scratch workspace %q: %v", workspaceDir, err)
				return nil, AppStateResult{}, err
			}
		}
	}
	state, err := rt.buildAppState(workspaceDir)
	if err != nil {
		rt.logger.Errorf("app_get_state failed: %v", err)
		return nil, AppStateResult{}, err
	}
	return mcpui.TextResult("ok"), state, nil
}

// UIStatePatch allows partial updates to persisted Layer 3 UI preferences.
type UIStatePatch struct {
	StudioMode        *string  `json:"studioMode,omitempty"`
	ActiveLenses      []string `json:"activeLenses,omitempty"`
	DocType           *string  `json:"docType,omitempty"`
	Keyword           *string  `json:"keyword,omitempty"`
	ThemeMode         *string  `json:"themeMode,omitempty"`
	IncludeLineRanges *bool    `json:"includeLineRanges,omitempty"`
}

// WorkspaceConfigPatch allows partial updates to Layer 2 per-workspace overrides.
type WorkspaceConfigPatch struct {
	ModelOverride *string `json:"modelOverride,omitempty"`
	ThinkingLevel *string `json:"thinkingLevel,omitempty"`
	ValeScope     *string `json:"valeScope,omitempty"`
	DocType       *string `json:"docType,omitempty"`
	Keyword       *string `json:"keyword,omitempty"`
}

// SpeedgrapherConfigParams specifies inputs for speedgrapher_config (actions: get, set, reset).
// Credential fields are kept strictly to fail fast if an agent or untrusted iframe attempts to submit them.
type SpeedgrapherConfigParams struct {
	Action          string                `json:"action" jsonschema:"Config action: 'get', 'set', or 'reset'."`
	Scope           string                `json:"scope,omitempty" jsonschema:"Target settings tier: 'global' (default) or 'workspace'."`
	Workspace       string                `json:"workspace,omitempty" jsonschema:"Optional workspace directory for reading or writing workspace-local overrides."`
	Patch           map[string]any        `json:"patch,omitempty" jsonschema:"Key-value map of non-secret preference updates (for action='set')."`
	Key             string                `json:"key,omitempty" jsonschema:"Single workspace override key to reset (for action='reset')."`
	ResetKey        string                `json:"reset_key,omitempty" jsonschema:"Alias for key when resetting a single workspace override."`
	ResetWorkspace  bool                  `json:"reset_workspace,omitempty" jsonschema:"When true with action='reset', clears all workspace overrides."`
	WorkspaceConfig *WorkspaceConfigPatch `json:"workspaceConfig,omitempty" jsonschema:"Optional workspace preference patch."`
	UI              *UIStatePatch         `json:"ui,omitempty" jsonschema:"Optional UI preference patch."`
	AuthMode        string                `json:"authMode,omitempty"`
	Project         string                `json:"project,omitempty"`
	Location        string                `json:"location,omitempty"`
	APIKey          string                `json:"apiKey,omitempty"`
	ClearAPIKey     bool                  `json:"clearApiKey,omitempty"`
}

// SpeedgrapherConfigResult returns non-secret two-tier settings (effective values + per-key overrides),
// workspace config, UI state, and non-secret AI summary.
type SpeedgrapherConfigResult struct {
	Action          string             `json:"action"`
	AISettings      AISettingsSummary  `json:"aiSettings"`
	WorkspaceConfig WorkspaceConfig    `json:"workspaceConfig"`
	UIState         UIState            `json:"uiState"`
	Settings        *settings.Snapshot `json:"settings,omitempty"`
}

func containsForbiddenCredentialKey(patch map[string]any) bool {
	for k := range patch {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "apikey", "api_key", "clearapikey", "authmode", "auth_mode", "project", "location", "gemini_api_key", "google_api_key", "secret", "token", "password", "credential", "credentials":
			return true
		}
	}
	return false
}

func (rt *runtimeApp) handleSpeedgrapherConfig(_ context.Context, _ *mcp.CallToolRequest, in SpeedgrapherConfigParams) (*mcp.CallToolResult, SpeedgrapherConfigResult, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		return nil, SpeedgrapherConfigResult{}, fmt.Errorf("missing required \"action\" parameter (expected 'get', 'set', or 'reset')")
	}
	if action != "get" && action != "set" && action != "reset" {
		return nil, SpeedgrapherConfigResult{}, fmt.Errorf("invalid action %q for speedgrapher_config (expected 'get', 'set', or 'reset')", in.Action)
	}

	// Strictly reject any credential writes or reads from agents or untrusted iframes (3-Layer Config Boundary).
	if in.APIKey != "" || in.ClearAPIKey || in.AuthMode != "" || in.Project != "" || in.Location != "" || containsForbiddenCredentialKey(in.Patch) {
		return nil, SpeedgrapherConfigResult{}, fmt.Errorf("authentication credentials belong in ${PLUGIN_DATA}/.env, process env, or ADC and cannot be modified via speedgrapher_config")
	}

	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, SpeedgrapherConfigResult{}, err
	}

	uiState, err := rt.store.LoadUIState()
	if err != nil {
		return nil, SpeedgrapherConfigResult{}, err
	}

	wsCfg, err := rt.store.LoadWorkspaceConfig(ws)
	if err != nil {
		wsCfg = defaultWorkspaceConfig(ws)
	}

	var settingsSnap *settings.Snapshot
	switch action {
	case "get":
		if rt.settings != nil {
			settingsSnap, err = rt.settings.Load(ws)
			if err != nil {
				rt.logger.Errorf("speedgrapher_config get error: %v", err)
				return nil, SpeedgrapherConfigResult{}, err
			}
		}

	case "set":
		wsPatch := in.WorkspaceConfig
		if wsPatch != nil && ws == "" {
			return nil, SpeedgrapherConfigResult{}, fmt.Errorf("missing required workspace directory to save workspace settings")
		}
		wsChanged := false
		wsSettingsPatch := map[string]any{}
		if wsPatch != nil {
			if wsPatch.ModelOverride != nil {
				ov := strings.TrimSpace(*wsPatch.ModelOverride)
				if ov != "" && !geminiModelIDRe.MatchString(ov) {
					return nil, SpeedgrapherConfigResult{}, fmt.Errorf("invalid Gemini model identifier %q", ov)
				}
				wsCfg.ModelOverride = ov
				wsSettingsPatch["modelOverride"] = ov
				wsChanged = true
			}
			if wsPatch.ThinkingLevel != nil {
				tl := strings.TrimSpace(*wsPatch.ThinkingLevel)
				if tl == "" {
					wsCfg.ThinkingLevel = ""
				} else {
					wsCfg.ThinkingLevel = normalizeThinkingLevel(tl)
				}
				wsSettingsPatch["thinkingLevel"] = wsCfg.ThinkingLevel
				wsChanged = true
			}
			if wsPatch.ValeScope != nil {
				vs := strings.ToLower(strings.TrimSpace(*wsPatch.ValeScope))
				if vs == "project" || vs == "local" {
					wsCfg.ValeScope = "local"
					wsSettingsPatch["valeScope"] = "local"
					wsChanged = true
				} else if vs == "global" {
					wsCfg.ValeScope = "global"
					wsSettingsPatch["valeScope"] = "global"
					wsChanged = true
				}
			}
			if wsPatch.DocType != nil {
				dt := strings.ToLower(strings.TrimSpace(*wsPatch.DocType))
				if dt == "auto" || dt == "doc" || dt == "page" {
					wsCfg.DocType = dt
					wsSettingsPatch["docType"] = dt
					wsChanged = true
				}
			}
			if wsPatch.Keyword != nil {
				wsCfg.Keyword = strings.TrimSpace(*wsPatch.Keyword)
				wsSettingsPatch["keyword"] = wsCfg.Keyword
				wsChanged = true
			}
		}
		if wsChanged && ws != "" {
			if err := rt.store.SaveWorkspaceConfig(ws, wsCfg); err != nil {
				rt.logger.Errorf("speedgrapher_config workspace config error: %v", err)
				return nil, SpeedgrapherConfigResult{}, err
			}
		}

		uiSettingsPatch := map[string]any{}
		if in.UI != nil {
			if in.UI.StudioMode != nil {
				m := strings.ToLower(strings.TrimSpace(*in.UI.StudioMode))
				if m == "reader" || m == "editor" || m == "reviewer" || m == "raw" {
					uiState.StudioMode = m
					uiSettingsPatch["studioMode"] = m
				}
			}
			if in.UI.ActiveLenses != nil {
				uiState.ActiveLenses = in.UI.ActiveLenses
				lenses := make([]any, len(in.UI.ActiveLenses))
				for i, l := range in.UI.ActiveLenses {
					lenses[i] = l
				}
				uiSettingsPatch["activeLenses"] = lenses
			}
			if in.UI.DocType != nil {
				dt := strings.ToLower(strings.TrimSpace(*in.UI.DocType))
				if dt == "auto" || dt == "doc" || dt == "page" {
					uiState.DocType = dt
					uiSettingsPatch["docType"] = dt
				}
			}
			if in.UI.Keyword != nil {
				uiState.Keyword = strings.TrimSpace(*in.UI.Keyword)
				uiSettingsPatch["keyword"] = uiState.Keyword
			}
			if in.UI.ThemeMode != nil {
				tm := strings.ToLower(strings.TrimSpace(*in.UI.ThemeMode))
				if tm == "" || tm == "light" || tm == "dark" {
					uiState.ThemeMode = tm
					uiSettingsPatch["themeMode"] = tm
				}
			}
			if in.UI.IncludeLineRanges != nil {
				v := *in.UI.IncludeLineRanges
				uiState.IncludeLineRanges = &v
				uiSettingsPatch["includeLineRanges"] = v
			}
			if err := rt.store.SaveUIState(uiState); err != nil {
				rt.logger.Errorf("speedgrapher_config UI error: %v", err)
				return nil, SpeedgrapherConfigResult{}, err
			}
		}

		if rt.settings != nil {
			if len(uiSettingsPatch) > 0 {
				settingsSnap, err = rt.settings.Save(settings.ScopeGlobal, ws, uiSettingsPatch)
				if err != nil {
					rt.logger.Errorf("speedgrapher_config global settings error: %v", err)
					return nil, SpeedgrapherConfigResult{}, err
				}
			}
			if len(wsSettingsPatch) > 0 && ws != "" {
				settingsSnap, err = rt.settings.Save(settings.ScopeWorkspace, ws, wsSettingsPatch)
				if err != nil {
					rt.logger.Errorf("speedgrapher_config workspace settings error: %v", err)
					return nil, SpeedgrapherConfigResult{}, err
				}
			}
			if len(in.Patch) > 0 {
				scope := settings.Scope(strings.ToLower(strings.TrimSpace(in.Scope)))
				if scope == "" {
					scope = settings.ScopeGlobal
				}
				if scope != settings.ScopeGlobal && scope != settings.ScopeWorkspace {
					return nil, SpeedgrapherConfigResult{}, fmt.Errorf("invalid scope %q (expected 'global' or 'workspace')", in.Scope)
				}
				if scope == settings.ScopeWorkspace && ws == "" {
					return nil, SpeedgrapherConfigResult{}, fmt.Errorf("missing required workspace directory for workspace-scoped settings")
				}
				settingsSnap, err = rt.settings.Save(scope, ws, in.Patch)
				if err != nil {
					rt.logger.Errorf("speedgrapher_config patch error: %v", err)
					return nil, SpeedgrapherConfigResult{}, err
				}
			}
			if settingsSnap == nil {
				settingsSnap, err = rt.settings.Load(ws)
				if err != nil {
					rt.logger.Warnf("speedgrapher_config reload settings error: %v", err)
				}
			}
			if err := rt.syncMarkdownFileViewerFromSnapshot(settingsSnap); err != nil {
				rt.logger.Errorf("speedgrapher_config markdownFileViewer sync error: %v", err)
				return nil, SpeedgrapherConfigResult{}, err
			}
		}

	case "reset":
		if ws == "" {
			return nil, SpeedgrapherConfigResult{}, fmt.Errorf("missing required workspace directory to reset workspace overrides")
		}
		if rt.settings != nil {
			resetKey := firstNonEmpty(strings.TrimSpace(in.Key), strings.TrimSpace(in.ResetKey))
			if resetKey != "" && !in.ResetWorkspace {
				settingsSnap, err = rt.settings.ResetWorkspaceKey(ws, resetKey)
				if err != nil {
					rt.logger.Errorf("speedgrapher_config reset key error: %v", err)
					return nil, SpeedgrapherConfigResult{}, err
				}
			} else {
				settingsSnap, err = rt.settings.ResetWorkspace(ws)
				if err != nil {
					rt.logger.Errorf("speedgrapher_config reset workspace error: %v", err)
					return nil, SpeedgrapherConfigResult{}, err
				}
			}
			if err := rt.syncMarkdownFileViewerFromSnapshot(settingsSnap); err != nil {
				rt.logger.Errorf("speedgrapher_config markdownFileViewer sync error: %v", err)
				return nil, SpeedgrapherConfigResult{}, err
			}
		}
	}

	settingsPayload := rt.authStore.Settings()
	snap := rt.authStore.Snapshot()

	return mcpui.TextResult("ok"), SpeedgrapherConfigResult{
		Action:          action,
		AISettings:      FormatSummary(settingsPayload, snap, wsCfg),
		WorkspaceConfig: wsCfg,
		UIState:         uiState,
		Settings:        settingsSnap,
	}, nil
}

// ListDirParams specifies inputs for app_list_dir.
type ListDirParams struct {
	Dir             string `json:"dir,omitempty"`
	CurrentFilePath string `json:"currentFilePath,omitempty"`
	Workspace       string `json:"workspace,omitempty"`
}

func (rt *runtimeApp) handleAppListDir(_ context.Context, _ *mcp.CallToolRequest, in ListDirParams) (*mcp.CallToolResult, map[string]any, error) {
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		rt.logger.Errorf("app_list_dir invalid workspace: %v", err)
		return nil, nil, err
	}

	res, err := listMarkdownDirectoryWithGuard(in.Dir, in.CurrentFilePath, ws, rt.cfg.PluginRoot)
	if err != nil {
		rt.logger.Errorf("app_list_dir failed: %v", err)
		return nil, nil, err
	}
	return mcpui.TextResult("ok"), res, nil
}

// OpenDocParams specifies inputs for app_open_doc.
type OpenDocParams struct {
	Path        string `json:"path"`
	BaseDocPath string `json:"baseDocPath,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	DocType     string `json:"docType,omitempty"`
	Keyword     string `json:"keyword,omitempty"`
}

// DocResult is the payload returned by open, create, and sync operations.
type DocResult struct {
	Conflict        bool               `json:"conflict,omitempty"`
	Path            string             `json:"path"`
	Content         string             `json:"content"`
	BaselineContent string             `json:"baselineContent,omitempty"`
	MtimeMs         float64            `json:"mtimeMs"`
	Size            int64              `json:"size"`
	SavedAt         string             `json:"savedAt,omitempty"`
	DocType         string             `json:"docType"`
	Keyword         string             `json:"keyword"`
	WorkspacePath   string             `json:"workspacePath"`
	Audit           *audit.Result      `json:"audit"`
	Metrics         *audit.PillMetrics `json:"metrics"`
}

func (rt *runtimeApp) runAuditForDoc(ctx context.Context, canonicalPath, content, keyword, docType, workspaceDir string) (*audit.Result, *audit.PillMetrics, error) {
	effectiveDocType := strings.TrimSpace(docType)
	if effectiveDocType == "" {
		effectiveDocType = "auto"
	}
	auditWS := strings.TrimSpace(workspaceDir)
	if canonicalPath != "" && auditWS != "" && !isPathInsideRoot(canonicalPath, auditWS) {
		auditWS = filepath.Dir(canonicalPath)
	}
	res, err := audit.Run(ctx, audit.Params{
		Path:    canonicalPath,
		Text:    content,
		Keyword: strings.TrimSpace(keyword),
		DocType: effectiveDocType,
	}, audit.Config{
		WorkspaceDir: auditWS,
		ValeBinPath:  rt.cfg.ValeBinPath,
	})
	if err != nil {
		return nil, nil, err
	}
	metrics, err := audit.ExtractPillMetrics(content, res)
	if err != nil {
		return nil, nil, err
	}
	return res, metrics, nil
}

func (rt *runtimeApp) handleAppOpenDoc(ctx context.Context, _ *mcp.CallToolRequest, in OpenDocParams) (*mcp.CallToolResult, DocResult, error) {
	if strings.TrimSpace(in.Path) == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"path\" parameter to open document")
	}
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, DocResult{}, err
	}

	canonicalPath, err := resolveMarkdownPathWithGuard(in.Path, in.BaseDocPath, ws, rt.cfg.PluginRoot, false)
	if err != nil {
		rt.logger.Errorf("app_open_doc path error for %q: %v", in.Path, err)
		return nil, DocResult{}, err
	}

	st, err := os.Stat(canonicalPath)
	if err != nil {
		return nil, DocResult{}, fmt.Errorf("failed to stat %q: %w", canonicalPath, err)
	}
	if st.Size() > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document %q is %d bytes, exceeding the %d-byte inline MCP App limit", filepath.Base(canonicalPath), st.Size(), MaxDocBytes)
	}

	rawBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		return nil, DocResult{}, fmt.Errorf("failed to read %q: %w", canonicalPath, err)
	}
	content := string(rawBytes)

	baseline, hasBaseline, bErr := rt.store.ReadBaseline(canonicalPath)
	if bErr != nil {
		rt.logger.Warnf("baseline read error for %q: %v", canonicalPath, bErr)
	}
	if !hasBaseline {
		baseline = content
		if wErr := rt.store.WriteBaseline(canonicalPath, content); wErr != nil {
			rt.logger.Warnf("baseline write error for %q: %v", canonicalPath, wErr)
		}
	}

	docType := firstNonEmpty(strings.TrimSpace(in.DocType), "auto")
	keyword := strings.TrimSpace(in.Keyword)
	auditRes, metrics, err := rt.runAuditForDoc(ctx, canonicalPath, content, keyword, docType, ws)
	if err != nil {
		rt.logger.Errorf("app_open_doc audit error for %q: %v", canonicalPath, err)
		return nil, DocResult{}, err
	}

	return mcpui.TextResult("ok"), DocResult{
		Path:            canonicalPath,
		Content:         content,
		BaselineContent: baseline,
		MtimeMs:         float64(st.ModTime().UnixNano()) / 1e6,
		Size:            st.Size(),
		DocType:         docType,
		Keyword:         keyword,
		WorkspacePath:   ws,
		Audit:           auditRes,
		Metrics:         metrics,
	}, nil
}

// CreateDocParams specifies inputs for app_create_doc.
type CreateDocParams struct {
	Filename    string `json:"filename,omitempty"`
	Path        string `json:"path,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Content     string `json:"content,omitempty"`
	BaseDocPath string `json:"baseDocPath,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	DocType     string `json:"docType,omitempty"`
	Keyword     string `json:"keyword,omitempty"`
}

func (rt *runtimeApp) handleAppCreateDoc(ctx context.Context, _ *mcp.CallToolRequest, in CreateDocParams) (*mcp.CallToolResult, DocResult, error) {
	nameOrPath := firstNonEmpty(in.Filename, in.Path)
	if nameOrPath == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"filename\" or \"path\" parameter to create document")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}

	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, DocResult{}, err
	}

	targetPath, err := resolveNewMarkdownPathWithGuard(nameOrPath, in.Dir, in.BaseDocPath, ws, rt.cfg.PluginRoot)
	if err != nil {
		rt.logger.Errorf("app_create_doc path error for %q: %v", nameOrPath, err)
		return nil, DocResult{}, err
	}

	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, DocResult{}, fmt.Errorf("file already exists on disk: %s", targetPath)
		}
		return nil, DocResult{}, fmt.Errorf("failed to create %q: %w", targetPath, err)
	}
	_, writeErr := f.WriteString(in.Content)
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(targetPath)
		return nil, DocResult{}, fmt.Errorf("failed to write %q: %w", targetPath, writeErr)
	}
	if closeErr != nil {
		return nil, DocResult{}, fmt.Errorf("failed to close %q: %w", targetPath, closeErr)
	}

	canonicalPath, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		canonicalPath = targetPath
	}
	st, err := os.Stat(canonicalPath)
	if err != nil {
		return nil, DocResult{}, fmt.Errorf("failed to stat created file %q: %w", canonicalPath, err)
	}
	if wErr := rt.store.WriteBaseline(canonicalPath, in.Content); wErr != nil {
		rt.logger.Warnf("baseline write error for %q: %v", canonicalPath, wErr)
	}

	docType := firstNonEmpty(strings.TrimSpace(in.DocType), "auto")
	keyword := strings.TrimSpace(in.Keyword)
	auditRes, metrics, err := rt.runAuditForDoc(ctx, canonicalPath, in.Content, keyword, docType, ws)
	if err != nil {
		rt.logger.Errorf("app_create_doc audit error for %q: %v", canonicalPath, err)
		return nil, DocResult{}, err
	}

	return mcpui.TextResult("ok"), DocResult{
		Path:            canonicalPath,
		Content:         in.Content,
		BaselineContent: in.Content,
		MtimeMs:         float64(st.ModTime().UnixNano()) / 1e6,
		Size:            st.Size(),
		DocType:         docType,
		Keyword:         keyword,
		WorkspacePath:   ws,
		Audit:           auditRes,
		Metrics:         metrics,
	}, nil
}

// SyncDocParams specifies inputs for app_sync_doc.
type SyncDocParams struct {
	Path            string  `json:"path"`
	Workspace       string  `json:"workspace,omitempty"`
	Content         string  `json:"content"`
	BaselineContent *string `json:"baselineContent,omitempty"`
	ExpectedMtimeMs float64 `json:"expectedMtimeMs,omitempty"`
	ExpectedContent *string `json:"expectedContent,omitempty"`
	ForceOverwrite  bool    `json:"forceOverwrite,omitempty"`
	WriteToDisk     *bool   `json:"writeToDisk,omitempty"`
	DocType         string  `json:"docType,omitempty"`
	Keyword         string  `json:"keyword,omitempty"`
}

func (rt *runtimeApp) handleAppSyncDoc(ctx context.Context, _ *mcp.CallToolRequest, in SyncDocParams) (*mcp.CallToolResult, DocResult, error) {
	if strings.TrimSpace(in.Path) == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}

	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, DocResult{}, err
	}

	shouldWrite := in.WriteToDisk == nil || *in.WriteToDisk
	canonicalPath, err := resolveMarkdownPathWithGuard(in.Path, "", ws, rt.cfg.PluginRoot, shouldWrite)
	if err != nil {
		return nil, DocResult{}, err
	}

	docType := firstNonEmpty(strings.TrimSpace(in.DocType), "auto")
	keyword := strings.TrimSpace(in.Keyword)

	unlock := rt.lockFile(canonicalPath)
	conflictResult, st, writeErr := func() (*DocResult, os.FileInfo, error) {
		defer unlock()

		// Re-read from disk to guard against concurrent external edits (such as agent <!-- review --> tags).
		if shouldWrite && !in.ForceOverwrite && in.ExpectedMtimeMs > 0 {
			if st, sErr := os.Stat(canonicalPath); sErr == nil {
				diskMtimeMs := float64(st.ModTime().UnixNano()) / 1e6
				if math.Abs(diskMtimeMs-in.ExpectedMtimeMs) >= 1.0 {
					diskBytes, rErr := os.ReadFile(canonicalPath)
					if rErr == nil {
						diskText := strings.ReplaceAll(string(diskBytes), "\r\n", "\n")
						normIncoming := strings.ReplaceAll(in.Content, "\r\n", "\n")
						expectedNorm := ""
						if in.ExpectedContent != nil {
							expectedNorm = strings.ReplaceAll(*in.ExpectedContent, "\r\n", "\n")
						}
						if diskText != normIncoming && (in.ExpectedContent == nil || diskText != expectedNorm) {
							return &DocResult{
								Conflict:      true,
								Path:          canonicalPath,
								Content:       string(diskBytes),
								MtimeMs:       diskMtimeMs,
								Size:          st.Size(),
								DocType:       docType,
								Keyword:       keyword,
								WorkspacePath: ws,
							}, st, nil
						}
					}
				}
			}
		}

		if shouldWrite {
			existingBytes, rErr := os.ReadFile(canonicalPath)
			if rErr != nil || string(existingBytes) != in.Content {
				if err := writeFileAtomic(canonicalPath, []byte(in.Content)); err != nil {
					return nil, nil, fmt.Errorf("failed to write %q: %w", canonicalPath, err)
				}
			}
		}

		st, err := os.Stat(canonicalPath)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to stat %q: %w", canonicalPath, err)
		}
		return nil, st, nil
	}()
	if writeErr != nil {
		return nil, DocResult{}, writeErr
	}
	if conflictResult != nil {
		auditRes, metrics, aErr := rt.runAuditForDoc(ctx, canonicalPath, conflictResult.Content, keyword, docType, ws)
		if aErr != nil {
			return nil, DocResult{}, aErr
		}
		baseline, _, _ := rt.store.ReadBaseline(canonicalPath)
		conflictResult.BaselineContent = baseline
		conflictResult.Audit = auditRes
		conflictResult.Metrics = metrics
		return mcpui.TextResult("conflict"), *conflictResult, nil
	}

	baselineToSave := in.Content
	if in.BaselineContent != nil {
		baselineToSave = *in.BaselineContent
	}
	if wErr := rt.store.WriteBaseline(canonicalPath, baselineToSave); wErr != nil {
		rt.logger.Warnf("baseline write error for %q: %v", canonicalPath, wErr)
	}

	auditRes, metrics, err := rt.runAuditForDoc(ctx, canonicalPath, in.Content, keyword, docType, ws)
	if err != nil {
		rt.logger.Errorf("app_sync_doc audit error for %q: %v", canonicalPath, err)
		return nil, DocResult{}, err
	}

	return mcpui.TextResult("ok"), DocResult{
		Path:            canonicalPath,
		Content:         in.Content,
		BaselineContent: baselineToSave,
		MtimeMs:         float64(st.ModTime().UnixNano()) / 1e6,
		Size:            st.Size(),
		SavedAt:         time.Now().UTC().Format(time.RFC3339),
		DocType:         docType,
		Keyword:         keyword,
		WorkspacePath:   ws,
		Audit:           auditRes,
		Metrics:         metrics,
	}, nil
}

// PollDocParams specifies inputs for app_poll_doc.
type PollDocParams struct {
	Path            string  `json:"path"`
	Workspace       string  `json:"workspace,omitempty"`
	KnownMtimeMs    float64 `json:"knownMtimeMs,omitempty"`
	CurrentContent  *string `json:"currentContent,omitempty"`
	HasPendingDiffs bool    `json:"hasPendingDiffs,omitempty"`
	DocType         string  `json:"docType,omitempty"`
	Keyword         string  `json:"keyword,omitempty"`
}

// PollDocResult is returned by app_poll_doc.
type PollDocResult struct {
	Changed         bool               `json:"changed"`
	Path            string             `json:"path"`
	MtimeMs         float64            `json:"mtimeMs,omitempty"`
	Size            int64              `json:"size,omitempty"`
	Content         string             `json:"content,omitempty"`
	BaselineContent string             `json:"baselineContent,omitempty"`
	Audit           *audit.Result      `json:"audit,omitempty"`
	Metrics         *audit.PillMetrics `json:"metrics,omitempty"`
}

func (rt *runtimeApp) handleAppPollDoc(ctx context.Context, _ *mcp.CallToolRequest, in PollDocParams) (*mcp.CallToolResult, PollDocResult, error) {
	if strings.TrimSpace(in.Path) == "" {
		return nil, PollDocResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, PollDocResult{}, err
	}

	canonicalPath, err := resolveMarkdownPathWithGuard(in.Path, "", ws, rt.cfg.PluginRoot, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && isAllowedMarkdownExt(in.Path) {
			return mcpui.TextResult("ok"), PollDocResult{Changed: false, Path: strings.TrimSpace(in.Path)}, nil
		}
		return nil, PollDocResult{}, err
	}
	st, err := os.Stat(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return mcpui.TextResult("ok"), PollDocResult{Changed: false, Path: canonicalPath}, nil
		}
		return nil, PollDocResult{}, fmt.Errorf("failed to stat %q: %w", canonicalPath, err)
	}
	if st.Size() > MaxDocBytes {
		return nil, PollDocResult{}, fmt.Errorf("document %q exceeds %d-byte limit", filepath.Base(canonicalPath), MaxDocBytes)
	}

	rawBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		return nil, PollDocResult{}, fmt.Errorf("failed to read %q: %w", canonicalPath, err)
	}
	diskContent := string(rawBytes)
	normDisk := strings.ReplaceAll(diskContent, "\r\n", "\n")
	diskMtimeMs := float64(st.ModTime().UnixNano()) / 1e6

	baseline, hasBaseline, _ := rt.store.ReadBaseline(canonicalPath)
	hasUnreconciledBaseline := !in.HasPendingDiffs && hasBaseline && strings.ReplaceAll(baseline, "\r\n", "\n") != normDisk

	if !hasUnreconciledBaseline && in.KnownMtimeMs > 0 && math.Abs(diskMtimeMs-in.KnownMtimeMs) < 1.0 {
		return mcpui.TextResult("ok"), PollDocResult{
			Changed: false,
			Path:    canonicalPath,
			MtimeMs: diskMtimeMs,
			Size:    st.Size(),
		}, nil
	}

	if in.CurrentContent != nil && !hasUnreconciledBaseline {
		normMem := strings.ReplaceAll(*in.CurrentContent, "\r\n", "\n")
		if sha256.Sum256([]byte(normDisk)) == sha256.Sum256([]byte(normMem)) {
			return mcpui.TextResult("ok"), PollDocResult{
				Changed: false,
				Path:    canonicalPath,
				MtimeMs: diskMtimeMs,
				Size:    st.Size(),
			}, nil
		}
	}

	docType := firstNonEmpty(strings.TrimSpace(in.DocType), "auto")
	keyword := strings.TrimSpace(in.Keyword)
	auditRes, metrics, err := rt.runAuditForDoc(ctx, canonicalPath, diskContent, keyword, docType, ws)
	if err != nil {
		return nil, PollDocResult{}, err
	}

	out := PollDocResult{
		Changed: true,
		Path:    canonicalPath,
		MtimeMs: diskMtimeMs,
		Size:    st.Size(),
		Content: diskContent,
		Audit:   auditRes,
		Metrics: metrics,
	}
	if hasBaseline {
		out.BaselineContent = baseline
	}
	return mcpui.TextResult("ok"), out, nil
}

// AuditTextParams specifies inputs for app_audit_text.
type AuditTextParams struct {
	Text      string `json:"text,omitempty"`
	Path      string `json:"path,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	DocType   string `json:"docType,omitempty"`
	Keyword   string `json:"keyword,omitempty"`
}

// AuditTextResult is returned by app_audit_text.
type AuditTextResult struct {
	Audit   *audit.Result      `json:"audit"`
	Metrics *audit.PillMetrics `json:"metrics"`
}

func startProgressHeartbeat(ctx context.Context, req *mcp.CallToolRequest, message string) func() {
	if req == nil || req.Session == nil || req.Params == nil || req.Params.GetProgressToken() == nil {
		return func() {}
	}
	emitProgress(ctx, req, 10, 100, message)
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		pct := 25.0
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if pct < 90 {
					pct += 10
				}
				emitProgress(ctx, req, pct, 100, message)
			}
		}
	}()
	return func() {
		close(done)
	}
}

func (rt *runtimeApp) handleAppAuditText(ctx context.Context, req *mcp.CallToolRequest, in AuditTextParams) (*mcp.CallToolResult, AuditTextResult, error) {
	if in.Text == "" && strings.TrimSpace(in.Path) == "" {
		return nil, AuditTextResult{}, fmt.Errorf("audit requires either \"text\" or a valid file \"path\"")
	}
	if len(in.Text) > MaxDocBytes {
		return nil, AuditTextResult{}, fmt.Errorf("text (%d bytes) exceeds %d-byte limit", len(in.Text), MaxDocBytes)
	}
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, AuditTextResult{}, err
	}

	canonicalPath := ""
	if strings.TrimSpace(in.Path) != "" {
		resolved, err := resolveMarkdownPathWithGuard(in.Path, "", ws, rt.cfg.PluginRoot, false)
		if err != nil {
			return nil, AuditTextResult{}, err
		}
		st, err := os.Stat(resolved)
		if err != nil {
			return nil, AuditTextResult{}, fmt.Errorf("failed to stat %q: %w", resolved, err)
		}
		if st.Size() > MaxDocBytes {
			return nil, AuditTextResult{}, fmt.Errorf("document %q is %d bytes, exceeding the %d-byte limit", filepath.Base(resolved), st.Size(), MaxDocBytes)
		}
		canonicalPath = resolved
	}

	auditText := in.Text
	if canonicalPath != "" && auditText == "" {
		fileBytes, rErr := os.ReadFile(canonicalPath)
		if rErr != nil {
			return nil, AuditTextResult{}, fmt.Errorf("failed to read %q: %w", canonicalPath, rErr)
		}
		auditText = string(fileBytes)
	}
	if canonicalPath == "" && auditText == "" {
		auditText = "\n"
	}

	stopProgress := startProgressHeartbeat(ctx, req, "Auditing prose (fog, slop, vale, seo)…")
	defer stopProgress()

	auditRes, metrics, err := rt.runAuditForDoc(ctx, canonicalPath, auditText, in.Keyword, in.DocType, ws)
	if err != nil {
		rt.logger.Errorf("app_audit_text failed: %v", err)
		return nil, AuditTextResult{}, err
	}
	emitProgress(ctx, req, 100, 100, "Audit complete")
	return mcpui.TextResult("ok"), AuditTextResult{Audit: auditRes, Metrics: metrics}, nil
}

// AppValeRulesParams wraps vale.ValeRuleActionParams with workspace scope.
type AppValeRulesParams struct {
	vale.ValeRuleActionParams
	Workspace string `json:"workspace,omitempty"`
}

func (rt *runtimeApp) handleAppValeRules(_ context.Context, _ *mcp.CallToolRequest, in AppValeRulesParams) (*mcp.CallToolResult, *vale.ValeConfigState, error) {
	ws, err := rt.validateRequiredWorkspace(in.Workspace)
	if err != nil {
		return nil, nil, err
	}

	res, err := vale.ManageRules(in.ValeRuleActionParams, vale.Config{
		WorkspaceDir: ws,
		ValeBinPath:  rt.cfg.ValeBinPath,
	})
	if err != nil {
		rt.logger.Errorf("app_vale_rules failed: %v", err)
		return nil, nil, err
	}
	return mcpui.TextResult("ok"), res, nil
}

// ReadImageParams specifies inputs for app_read_image.
type ReadImageParams struct {
	Path           string `json:"path"`
	DocPath        string `json:"docPath,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	IncludeDataURL bool   `json:"includeDataUrl,omitempty"`
}

// ReadImageResult is returned by app_read_image.
type ReadImageResult struct {
	ResourceURI string `json:"resourceUri"`
	DataURL     string `json:"dataUrl,omitempty"`
	MimeType    string `json:"mimeType"`
	Size        int64  `json:"size"`
}

func (rt *runtimeApp) handleAppReadImage(_ context.Context, _ *mcp.CallToolRequest, in ReadImageParams) (*mcp.CallToolResult, ReadImageResult, error) {
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, ReadImageResult{}, err
	}

	_, rawBytes, mimeType, err := readLocalImageBytesWithGuard(in.Path, in.DocPath, ws, rt.cfg.PluginRoot)
	if err != nil {
		rt.logger.Warnf("app_read_image failed for %q: %v", in.Path, err)
		return nil, ReadImageResult{}, err
	}
	resURI := buildImageResourceURI(in.Path, in.DocPath, ws)
	size := int64(len(rawBytes))
	out := ReadImageResult{
		ResourceURI: resURI,
		MimeType:    mimeType,
		Size:        size,
	}
	// Prefer MCP ResourceTemplate BlobResourceContents for large images; return dataUrl only on explicit fallback or small assets.
	if in.IncludeDataURL || size <= maxInlineDataURLCap {
		out.DataURL = fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(rawBytes))
	}
	return mcpui.TextResult("ok"), out, nil
}

func (rt *runtimeApp) handleAppAIRewrite(ctx context.Context, req *mcp.CallToolRequest, in RewriteParams) (*mcp.CallToolResult, *RewriteResult, error) {
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, nil, err
	}
	in.Workspace = ws

	stopProgress := startProgressHeartbeat(ctx, req, "Generating AI rewrite…")
	defer stopProgress()

	res, err := rt.ai.Rewrite(ctx, in)
	if err != nil {
		rt.logger.Errorf("app_ai_rewrite failed: %v", err)
		return nil, nil, err
	}
	emitProgress(ctx, req, 100, 100, "Rewrite ready")
	return mcpui.TextResult("ok"), res, nil
}

func (rt *runtimeApp) handleAppTournament(ctx context.Context, req *mcp.CallToolRequest, in TournamentParams) (*mcp.CallToolResult, *TournamentResult, error) {
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, nil, err
	}
	in.Workspace = ws

	stopProgress := startProgressHeartbeat(ctx, req, "Generating 3-Angle Variant Tournament…")
	defer stopProgress()

	res, err := rt.ai.Tournament(ctx, in)
	if err != nil {
		rt.logger.Errorf("app_tournament failed: %v", err)
		return nil, nil, err
	}
	emitProgress(ctx, req, 100, 100, "Tournament ready")
	return mcpui.TextResult("ok"), res, nil
}

// SaveScratchParams specifies inputs for app_save_scratch.
type SaveScratchParams struct {
	SessionID string `json:"session_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Content   string `json:"content"`
}

// SaveScratchResult is returned by app_save_scratch.
type SaveScratchResult struct {
	SessionID   string `json:"sessionId"`
	Name        string `json:"name"`
	ResourceURI string `json:"resourceUri"`
	Bytes       int64  `json:"bytes"`
}

func sanitizeScratchMarkdownName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "untitled.md", nil
	}
	if strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("invalid scratch filename: null byte detected")
	}
	name = strings.ReplaceAll(name, "\\", "/")
	if strings.Contains(name, "/") || name == "." || name == ".." {
		return "", fmt.Errorf("invalid scratch filename %q: path separators and traversal segments are not allowed", raw)
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case "":
		name += ".md"
	case ".md", ".markdown":
		// keep as-is
	default:
		name = strings.TrimSuffix(name, filepath.Ext(name)) + ".md"
	}
	return name, nil
}

func (rt *runtimeApp) handleAppSaveScratch(_ context.Context, _ *mcp.CallToolRequest, in SaveScratchParams) (*mcp.CallToolResult, SaveScratchResult, error) {
	if rt.scratch == nil {
		return nil, SaveScratchResult{}, fmt.Errorf("scratch store is not initialized")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, SaveScratchResult{}, fmt.Errorf("scratch content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}
	name, err := sanitizeScratchMarkdownName(in.Name)
	if err != nil {
		return nil, SaveScratchResult{}, err
	}

	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" {
		sess, err := rt.scratch.NewSession()
		if err != nil {
			rt.logger.Errorf("app_save_scratch new session failed: %v", err)
			return nil, SaveScratchResult{}, err
		}
		sessionID = sess.ID
	}

	meta, err := rt.scratch.WriteFile(sessionID, name, []byte(in.Content), "text/markdown; charset=utf-8")
	if err != nil {
		rt.logger.Errorf("app_save_scratch write failed: %v", err)
		return nil, SaveScratchResult{}, err
	}
	return mcpui.TextResult("ok"), SaveScratchResult{
		SessionID:   meta.SessionID,
		Name:        meta.Name,
		ResourceURI: meta.URI,
		Bytes:       meta.Size,
	}, nil
}

// SpeedgrapherDraftParams specifies inputs for speedgrapher_draft (actions: list, load, save, delete).
type SpeedgrapherDraftParams struct {
	Action    string `json:"action" jsonschema:"Draft action: 'list', 'load', 'save', or 'delete'."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional workspace directory. When set, operates on <workspace>/.speedgrapher/drafts/; when omitted, operates on ${PLUGIN_DATA}/drafts/."`
	ID        string `json:"id,omitempty" jsonschema:"Draft identifier (required for load and delete; optional for save)."`
	Title     string `json:"title,omitempty" jsonschema:"Optional draft title used to derive a filename when saving without an explicit id."`
	Content   string `json:"content,omitempty" jsonschema:"Markdown content to save (used with action='save')."`
}

// SpeedgrapherDraftResult is returned by speedgrapher_draft.
type SpeedgrapherDraftResult struct {
	Action  string             `json:"action"`
	OK      bool               `json:"ok,omitempty"`
	Drafts  []drafts.DraftMeta `json:"drafts,omitempty"`
	Draft   *drafts.DraftMeta  `json:"draft,omitempty"`
	Content string             `json:"content,omitempty"`
}

func resolveDraftName(id, title string) string {
	if trimmedID := strings.TrimSpace(id); trimmedID != "" {
		return trimmedID
	}
	rawTitle := strings.ToLower(strings.TrimSpace(title))
	if rawTitle != "" {
		var b strings.Builder
		lastDash := false
		for _, r := range rawTitle {
			switch {
			case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
				b.WriteRune(r)
				lastDash = false
			case r == '-' || r == '_' || r == ' ':
				if b.Len() > 0 && !lastDash {
					b.WriteByte('-')
					lastDash = true
				}
			}
		}
		slug := strings.Trim(b.String(), "-")
		if slug != "" {
			if len(slug) > 64 {
				slug = strings.TrimRight(slug[:64], "-")
			}
			return slug + ".md"
		}
	}
	return "untitled.md"
}

func (rt *runtimeApp) handleSpeedgrapherDraft(_ context.Context, _ *mcp.CallToolRequest, in SpeedgrapherDraftParams) (*mcp.CallToolResult, SpeedgrapherDraftResult, error) {
	if rt.drafts == nil {
		return nil, SpeedgrapherDraftResult{}, fmt.Errorf("drafts store is not initialized")
	}
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		return nil, SpeedgrapherDraftResult{}, fmt.Errorf("missing required \"action\" parameter (expected 'list', 'load', 'save', or 'delete')")
	}
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, SpeedgrapherDraftResult{}, err
	}

	switch action {
	case "list":
		listed, err := rt.drafts.List(ws)
		if err != nil && !errors.Is(err, drafts.ErrNotFound) {
			rt.logger.Errorf("speedgrapher_draft list failed: %v", err)
			return nil, SpeedgrapherDraftResult{}, err
		}
		if listed == nil {
			listed = []drafts.DraftMeta{}
		}
		return mcpui.TextResult("ok"), SpeedgrapherDraftResult{Action: action, Drafts: listed}, nil

	case "save":
		if len(in.Content) > MaxDocBytes {
			return nil, SpeedgrapherDraftResult{}, fmt.Errorf("draft content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
		}
		name := resolveDraftName(in.ID, in.Title)
		meta, err := rt.drafts.Save(ws, name, []byte(in.Content))
		if err != nil {
			rt.logger.Errorf("speedgrapher_draft save failed for %q: %v", name, err)
			return nil, SpeedgrapherDraftResult{}, err
		}
		return mcpui.TextResult("ok"), SpeedgrapherDraftResult{Action: action, OK: true, Draft: &meta}, nil

	case "load":
		id := strings.TrimSpace(in.ID)
		if id == "" {
			return nil, SpeedgrapherDraftResult{}, fmt.Errorf("missing required \"id\" parameter")
		}
		data, meta, err := rt.drafts.Load(ws, id)
		if err != nil {
			rt.logger.Warnf("speedgrapher_draft load failed for %q: %v", id, err)
			return nil, SpeedgrapherDraftResult{}, err
		}
		return mcpui.TextResult("ok"), SpeedgrapherDraftResult{Action: action, OK: true, Draft: &meta, Content: string(data)}, nil

	case "delete":
		id := strings.TrimSpace(in.ID)
		if id == "" {
			return nil, SpeedgrapherDraftResult{}, fmt.Errorf("missing required \"id\" parameter")
		}
		if err := rt.drafts.Delete(ws, id); err != nil {
			rt.logger.Warnf("speedgrapher_draft delete failed for %q: %v", id, err)
			return nil, SpeedgrapherDraftResult{}, err
		}
		return mcpui.TextResult("ok"), SpeedgrapherDraftResult{Action: action, OK: true}, nil

	default:
		return nil, SpeedgrapherDraftResult{}, fmt.Errorf("invalid action %q for speedgrapher_draft (expected 'list', 'load', 'save', or 'delete')", in.Action)
	}
}

// TestModelParams specifies inputs for app_test_model.
type TestModelParams struct {
	ModelID string `json:"model_id"`
}

// TestModelResult is returned by app_test_model.
type TestModelResult struct {
	OK        bool         `json:"ok"`
	Model     string       `json:"model,omitempty"`
	Backend   auth.Backend `json:"backend,omitempty"`
	Detail    string       `json:"detail,omitempty"`
	LatencyMs int64        `json:"latencyMs,omitempty"`
}

func (rt *runtimeApp) handleAppTestModel(ctx context.Context, _ *mcp.CallToolRequest, in TestModelParams) (*mcp.CallToolResult, TestModelResult, error) {
	modelID := strings.TrimSpace(in.ModelID)
	if modelID == "" {
		msg := "missing required \"model_id\" parameter"
		return mcpui.TextResult(msg), TestModelResult{
			OK:     false,
			Detail: msg,
		}, nil
	}
	if !validModelIDRe.MatchString(modelID) {
		msg := fmt.Sprintf("invalid model_id %q: only letters, digits, '.', '_', and '-' are allowed", modelID)
		return mcpui.TextResult(msg), TestModelResult{
			OK:     false,
			Model:  modelID,
			Detail: msg,
		}, nil
	}
	testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	res, err := rt.provider.TestModel(testCtx, rt.authStore.Snapshot(), modelID)
	if err != nil {
		rt.logger.Warnf("app_test_model failed for %q: %v", modelID, err)
		return mcpui.TextResult(err.Error()), TestModelResult{
			OK:        false,
			Model:     firstNonEmpty(res.Model, modelID),
			Backend:   res.Backend,
			Detail:    err.Error(),
			LatencyMs: res.LatencyMS,
		}, nil
	}
	return mcpui.TextResult(firstNonEmpty(res.Detail, "ok")), TestModelResult{
		OK:        true,
		Model:     res.Model,
		Backend:   res.Backend,
		Detail:    res.Detail,
		LatencyMs: res.LatencyMS,
	}, nil
}
