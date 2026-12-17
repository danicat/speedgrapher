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
	"encoding/json"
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

	"github.com/danicat/speedgrapher/internal/audit"
	"github.com/danicat/speedgrapher/internal/tools/vale"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// AppResourceURI is the MCP App UI resource URI served to Antigravity.
	AppResourceURI = "ui://speedgrapher/app.html"
	// AppResourceMIME is the required MIME type for MCP App HTML documents.
	AppResourceMIME = "text/html;profile=mcp-app"
	// ImageResourceURITemplate is the MCP ResourceTemplate serving local Markdown images as binary blobs.
	ImageResourceURITemplate = "speedgrapher://image{?path,doc,ws}"

	maxResourceBytes    = 10 * 1024 * 1024 // 10 MiB
	maxInlineDataURLCap = 512 * 1024       // 512 KiB threshold for inline dataUrl fallback

	uiExtensionKey    = "io.modelcontextprotocol/ui"
	bindTokenTTL      = 60 * time.Second
	bindTokenMaxSlots = 64
)

var (
	appOnlyMeta = mcp.Meta{
		"ui": map[string]any{
			"visibility": []string{"app"},
		},
	}
	bindTokenRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)
)

type bindSlot struct {
	token        string
	workspaceDir string
	worktree     *WorktreeInfo
	fulfilled    bool
	expiresAt    time.Time
	ready        chan struct{}
}

type bindRendezvous struct {
	mu    sync.Mutex
	slots map[string]*bindSlot
}

func newBindRendezvous() *bindRendezvous {
	return &bindRendezvous{
		slots: make(map[string]*bindSlot),
	}
}

func validateBindToken(raw string) (string, error) {
	tok := strings.TrimSpace(raw)
	if !bindTokenRe.MatchString(tok) {
		return "", fmt.Errorf("invalid bind_token: must be 8-128 URL-safe characters")
	}
	return tok, nil
}

func (r *bindRendezvous) pruneLocked(now time.Time) {
	for k, slot := range r.slots {
		if now.After(slot.expiresAt) {
			delete(r.slots, k)
		}
	}
}

func (r *bindRendezvous) evictEarliestLocked() {
	var oldestKey string
	var oldestTime time.Time
	for k, slot := range r.slots {
		if oldestKey == "" || slot.expiresAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = slot.expiresAt
		}
	}
	if oldestKey != "" {
		delete(r.slots, oldestKey)
	}
}

func (r *bindRendezvous) fulfill(token, workspaceDir string, wt *WorktreeInfo) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slots == nil {
		r.slots = make(map[string]*bindSlot)
	}
	r.pruneLocked(now)
	if slot, ok := r.slots[token]; ok {
		slot.workspaceDir = workspaceDir
		slot.worktree = wt
		slot.expiresAt = now.Add(bindTokenTTL)
		if !slot.fulfilled {
			slot.fulfilled = true
			close(slot.ready)
		}
		return
	}
	if len(r.slots) >= bindTokenMaxSlots {
		r.evictEarliestLocked()
	}
	ch := make(chan struct{})
	close(ch)
	r.slots[token] = &bindSlot{
		token:        token,
		workspaceDir: workspaceDir,
		worktree:     wt,
		fulfilled:    true,
		expiresAt:    now.Add(bindTokenTTL),
		ready:        ch,
	}
}

func (r *bindRendezvous) wait(ctx context.Context, token string, timeout time.Duration) (string, *WorktreeInfo, bool) {
	now := time.Now()
	r.mu.Lock()
	if r.slots == nil {
		r.slots = make(map[string]*bindSlot)
	}
	r.pruneLocked(now)
	slot, ok := r.slots[token]
	if ok && slot.fulfilled {
		ws := slot.workspaceDir
		wt := slot.worktree
		delete(r.slots, token)
		r.mu.Unlock()
		return ws, wt, true
	}
	if !ok {
		if len(r.slots) >= bindTokenMaxSlots {
			r.evictEarliestLocked()
		}
		slot = &bindSlot{
			token:     token,
			expiresAt: now.Add(bindTokenTTL),
			ready:     make(chan struct{}),
		}
		r.slots[token] = slot
	}
	ch := slot.ready
	r.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-ch:
		r.mu.Lock()
		defer r.mu.Unlock()
		if cur, exists := r.slots[token]; exists && cur.fulfilled {
			ws := cur.workspaceDir
			wt := cur.worktree
			delete(r.slots, token)
			return ws, wt, true
		}
		return "", nil, false
	case <-timer.C:
		return "", nil, false
	case <-ctx.Done():
		return "", nil, false
	}
}

// Config configures the Speedgrapher MCP App package.
type Config struct {
	DataDir      string
	WorkspaceDir string
	PluginRoot   string
	ValeBinPath  string
	AppHTMLPath  string
}

type runtimeApp struct {
	cfg         Config
	store       *Store
	logger      *Logger
	ai          *AIClient
	bind        *bindRendezvous
	fileLocksMu sync.Mutex
	fileLocks   map[string]*sync.Mutex
}

func (rt *runtimeApp) rendezvous() *bindRendezvous {
	if rt.bind == nil {
		rt.bind = newBindRendezvous()
	}
	return rt.bind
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

func requireUICapability(req *mcp.CallToolRequest) error {
	if req == nil || req.Session == nil {
		return fmt.Errorf("access denied: tool requires MCP UI capability (%s)", uiExtensionKey)
	}
	initParams := req.Session.InitializeParams()
	if initParams == nil || initParams.Capabilities == nil {
		return fmt.Errorf("access denied: tool requires MCP UI capability (%s)", uiExtensionKey)
	}
	caps := initParams.Capabilities
	if _, ok := caps.Extensions[uiExtensionKey]; ok {
		return nil
	}
	if _, ok := caps.Experimental[uiExtensionKey]; ok {
		return nil
	}
	return fmt.Errorf("access denied: client did not advertise %s capability", uiExtensionKey)
}

func writeFileAtomic(canonicalPath string, content []byte) error {
	mode := os.FileMode(0644)
	if st, err := os.Stat(canonicalPath); err == nil {
		mode = st.Mode().Perm()
	}
	dir := filepath.Dir(canonicalPath)
	tmp, err := os.CreateTemp(dir, ".speedgrapher-sync-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to set permissions on temp file: %w", err)
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, canonicalPath); err != nil {
		return fmt.Errorf("failed to replace %q atomically: %w", canonicalPath, err)
	}
	cleanup = false
	return nil
}

// Register registers the MCP App UI resource, the public open_speedgrapher tool,
// and all app-only tools on server.
func Register(server *mcp.Server, cfg Config) error {
	dataDir := strings.TrimSpace(cfg.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv("SPEEDGRAPHER_DATA_DIR"))
	}
	if dataDir == "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("failed to resolve default Speedgrapher data directory: %w", err)
		}
		dataDir = filepath.Join(cfgDir, "speedgrapher")
	}

	store, err := NewStore(dataDir)
	if err != nil {
		return err
	}
	logger := NewLogger(dataDir)
	rt := &runtimeApp{
		cfg:       cfg,
		store:     store,
		logger:    logger,
		ai:        NewAIClient(store, logger, cfg.PluginRoot),
		bind:      newBindRendezvous(),
		fileLocks: make(map[string]*sync.Mutex),
	}

	_ = store.ReloadDotEnv()
	go rt.ai.PrewarmAuth()

	rt.registerResource(server)
	rt.registerTools(server)
	return nil
}

func appResourceMeta() mcp.Meta {
	return mcp.Meta{
		"ui": map[string]any{
			"prefersBorder": false,
			"csp": map[string]any{
				"connectDomains":  []string{},
				"resourceDomains": []string{},
			},
		},
	}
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

func (rt *runtimeApp) registerResource(server *mcp.Server) {
	server.AddResource(&mcp.Resource{
		URI:         AppResourceURI,
		Name:        "Speedgrapher",
		Title:       "Speedgrapher Markdown Studio",
		Description: "Self-contained Speedgrapher side-pane Markdown editor and editorial diagnostics UI.",
		MIMEType:    AppResourceMIME,
		Meta:        appResourceMeta(),
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		html, err := rt.loadAppHTML()
		if err != nil {
			rt.logger.Errorf("failed to load app HTML: %v", err)
			return nil, err
		}
		if len(html) == 0 {
			err := fmt.Errorf("embedded Speedgrapher UI bundle is empty")
			rt.logger.Errorf("%v", err)
			return nil, err
		}
		if len(html) >= maxResourceBytes {
			err := fmt.Errorf("Speedgrapher UI bundle (%d bytes) exceeds 10 MiB limit", len(html))
			rt.logger.Errorf("%v", err)
			return nil, err
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      req.Params.URI,
					MIMEType: AppResourceMIME,
					Text:     html,
					Meta:     appResourceMeta(),
				},
			},
		}, nil
	})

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
		wsPath, err := validateWorkspaceDir(q.Get("ws"))
		if err != nil {
			rt.logger.Warnf("image resource rejected for %q: %v", rawPath, err)
			return nil, err
		}
		_, rawBytes, mimeType, err := readLocalImageBytes(rawPath, docPath, wsPath)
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

func okTextResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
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

func (rt *runtimeApp) registerTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:  "open_speedgrapher",
		Title: "Speedgrapher",
		Description: "Opens the Speedgrapher side-panel Markdown editor with Gunning Fog readability, AI slop detection, Vale grammar linting, SEO/GEO audit, and inline review comments. " +
			"Pass the active workspace directory (and optional Markdown file path or bind_token), or call with empty {} to open in unbound Connect Workspace mode.",
		Meta: mcp.Meta{
			"ui": map[string]any{
				"resourceUri": AppResourceURI,
				"visibility":  []string{"model", "app"},
			},
			"ui/resourceUri": AppResourceURI,
			"com.google.antigravity/ui": map[string]any{
				"entrypoints": []map[string]any{
					{
						"type":                 "aux_pane",
						"title":                "Speedgrapher",
						"hideFloatingComposer": true,
					},
				},
			},
		},
	}, rt.handleOpenSpeedgrapher)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_wait_workspace_bind",
		Description: "App-only tool: waits for an active workspace to be bound via a single-use bind_token.",
		Meta:        appOnlyMeta,
	}, rt.handleAppWaitWorkspaceBind)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_configure_enterprise_auth",
		Description: "App-only tool: writes Gemini Enterprise / Vertex AI project and location to ${PLUGIN_DATA}/.env (mode 0600) and reloads in-process.",
		Meta:        appOnlyMeta,
	}, rt.handleAppConfigureEnterpriseAuth)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_refresh_auth",
		Description: "App-only tool: reloads ${PLUGIN_DATA}/.env, checks the expected backend, and runs a 15-second live Gemini Models API probe.",
		Meta:        appOnlyMeta,
	}, rt.handleAppRefreshAuth)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_get_state",
		Description: "App-only tool: loads persisted UI state, AI settings summary, and workspace roots.",
		Meta:        appOnlyMeta,
	}, rt.handleAppGetState)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_save_settings",
		Description: "App-only tool: persists AI settings and side-pane UI preferences under PLUGIN_DATA.",
		Meta:        appOnlyMeta,
	}, rt.handleAppSaveSettings)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_list_dir",
		Description: "App-only tool: lists directories and Markdown files for the Speedgrapher file picker.",
		Meta:        appOnlyMeta,
	}, rt.handleAppListDir)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_open_doc",
		Description: "App-only tool: opens a Markdown document, loads its baseline, and runs all analyzers.",
		Meta:        appOnlyMeta,
	}, rt.handleAppOpenDoc)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_create_doc",
		Description: "App-only tool: creates a new Markdown document and runs all analyzers.",
		Meta:        appOnlyMeta,
	}, rt.handleAppCreateDoc)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_sync_doc",
		Description: "App-only tool: saves Markdown content to disk (checking for external edit conflicts) and runs all analyzers.",
		Meta:        appOnlyMeta,
	}, rt.handleAppSyncDoc)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_poll_doc",
		Description: "App-only tool: polls disk for external edits to the active Markdown document.",
		Meta:        appOnlyMeta,
	}, rt.handleAppPollDoc)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_audit_text",
		Description: "App-only tool: audits unsaved in-memory Markdown text.",
		Meta:        appOnlyMeta,
	}, rt.handleAppAuditText)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_vale_rules",
		Description: "App-only tool: lists or updates Vale rules and custom vocabulary.",
		Meta:        appOnlyMeta,
	}, rt.handleAppValeRules)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_read_image",
		Description: "App-only tool: reads a local Markdown image as a data URL within inline size limits.",
		Meta:        appOnlyMeta,
	}, rt.handleAppReadImage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_ai_rewrite",
		Description: "App-only tool: executes a server-side Gemini or Vertex AI rewrite for target blocks or full document.",
		Meta:        appOnlyMeta,
	}, rt.handleAppAIRewrite)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "app_tournament",
		Description: "App-only tool: generates a 3-Angle Variant Tournament via Gemini or Vertex AI.",
		Meta:        appOnlyMeta,
	}, rt.handleAppTournament)
}

// queryClientRoots returns configured SPEEDGRAPHER_ALLOWED_ROOTS directories.
// Deprecated MCP roots/list (SEP-2577) is intentionally not queried.
func (rt *runtimeApp) queryClientRoots(_ context.Context, _ *mcp.CallToolRequest) []string {
	return configuredAllowedRoots()
}

func isPathInsideRoot(targetPath, rootDir string) bool {
	if targetPath == "" || rootDir == "" {
		return false
	}
	canonTarget, err := resolveSymlinksWithAncestor(targetPath)
	if err != nil {
		canonTarget = filepath.Clean(targetPath)
	}
	canonRoot, err := resolveSymlinksWithAncestor(rootDir)
	if err != nil {
		canonRoot = filepath.Clean(rootDir)
	}
	rel, err := filepath.Rel(canonRoot, canonTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// OpenParams are the optional inputs for open_speedgrapher.
type OpenParams struct {
	Path      string `json:"path,omitempty" jsonschema:"Optional path to a Markdown (.md or .markdown) file to open in the Speedgrapher side pane."`
	File      string `json:"file,omitempty" jsonschema:"Optional alias for path."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional active workspace or linked Git worktree root directory."`
	BindToken string `json:"bind_token,omitempty" jsonschema:"Optional single-use bind token from a [Speedgrapher · Connect Workspace] request."`
	Mode      string `json:"mode,omitempty" jsonschema:"Optional initial studio mode: 'reader', 'editor', 'reviewer', or 'raw'."`
	DocType   string `json:"doc_type,omitempty" jsonschema:"Optional SEO profile override: 'auto', 'doc', or 'page'."`
	Keyword   string `json:"keyword,omitempty" jsonschema:"Optional target SEO keyword."`
}

// OpenResult is the compact structured result returned by open_speedgrapher.
type OpenResult struct {
	NeedsWorkspace bool          `json:"needsWorkspace"`
	Path           string        `json:"path"`
	WorkspaceDir   string        `json:"workspaceDir"`
	Worktree       *WorktreeInfo `json:"worktree,omitempty"`
	Mode           string        `json:"mode,omitempty"`
	DocType        string        `json:"docType,omitempty"`
	Keyword        string        `json:"keyword,omitempty"`
	Roots          []string      `json:"roots,omitempty"`
}

func (rt *runtimeApp) handleOpenSpeedgrapher(ctx context.Context, req *mcp.CallToolRequest, in OpenParams) (*mcp.CallToolResult, OpenResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		rt.logger.Warnf("failed to load UI preferences in open_speedgrapher: %v", err)
		uiState = defaultUIState()
	}

	roots := rt.queryClientRoots(ctx, req)
	requestedWorkspace := strings.TrimSpace(in.Workspace)
	requestedPath := firstNonEmpty(in.Path, in.File)
	mode := firstNonEmpty(strings.ToLower(strings.TrimSpace(in.Mode)), uiState.StudioMode, "reader")
	docType := firstNonEmpty(strings.ToLower(strings.TrimSpace(in.DocType)), uiState.DocType, "auto")
	keyword := firstNonEmpty(strings.TrimSpace(in.Keyword), uiState.Keyword)

	// Unbound cold start ({}): return unbound state without falling back to LastWorkspace or $HOME.
	if requestedWorkspace == "" && requestedPath == "" {
		out := OpenResult{
			NeedsWorkspace: true,
			Path:           "",
			WorkspaceDir:   "",
			Mode:           mode,
			DocType:        docType,
			Keyword:        keyword,
			Roots:          roots,
		}
		return okTextResult("Speedgrapher opened without an active workspace. Click Connect Workspace in the panel or call open_speedgrapher with a workspace directory or Markdown file path."), out, nil
	}

	var workspaceDir string
	if requestedWorkspace != "" {
		workspaceDir, err = validateWorkspaceDir(requestedWorkspace)
		if err != nil {
			rt.logger.Errorf("open_speedgrapher workspace error for %q: %v", requestedWorkspace, err)
			return nil, OpenResult{}, err
		}
	}

	resolvedPath := ""
	if requestedPath != "" {
		resolvedPath, err = resolveMarkdownEntryPath(requestedPath, "", workspaceDir)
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
		}
	}

	wt, _ := detectGitWorktree(workspaceDir)

	if strings.TrimSpace(in.BindToken) != "" && workspaceDir != "" {
		tok, tokErr := validateBindToken(in.BindToken)
		if tokErr != nil {
			return nil, OpenResult{}, tokErr
		}
		rt.rendezvous().fulfill(tok, workspaceDir, wt)
	}

	if in.Mode != "" {
		uiState.StudioMode = mode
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
		Roots:          roots,
	}

	summary := fmt.Sprintf("Opened Speedgrapher side pane for workspace %s. Choose or create a Markdown file in the panel.", workspaceDir)
	if resolvedPath != "" {
		summary = fmt.Sprintf("Opened %s in Speedgrapher side pane (%s mode).", resolvedPath, mode)
	}
	return okTextResult(summary), out, nil
}

// WaitWorkspaceBindParams specifies inputs for app_wait_workspace_bind.
type WaitWorkspaceBindParams struct {
	BindToken string `json:"bind_token"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// WaitWorkspaceBindResult is returned by app_wait_workspace_bind.
type WaitWorkspaceBindResult struct {
	Bound        bool            `json:"bound"`
	WorkspaceDir string          `json:"workspaceDir,omitempty"`
	Worktree     *WorktreeInfo   `json:"worktree,omitempty"`
	State        *AppStateResult `json:"state,omitempty"`
}

func (rt *runtimeApp) buildAppState(ctx context.Context, req *mcp.CallToolRequest, workspaceDir string) (AppStateResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		return AppStateResult{}, err
	}
	roots := rt.queryClientRoots(ctx, req)

	var wt *WorktreeInfo
	needsWorkspace := true
	if workspaceDir != "" {
		needsWorkspace = false
		wt, _ = detectGitWorktree(workspaceDir)
	}
	wsCfg, err := rt.store.LoadWorkspaceConfig(workspaceDir)
	if err != nil {
		rt.logger.Warnf("failed loading workspace config: %v", err)
		wsCfg = defaultWorkspaceConfig(workspaceDir)
	}
	aiSettings, err := rt.store.LoadAISettingsForWorkspace(workspaceDir)
	if err != nil {
		return AppStateResult{}, err
	}

	return AppStateResult{
		NeedsWorkspace:  needsWorkspace,
		UIState:         uiState,
		WorkspaceConfig: wsCfg,
		AISettings:      FormatSummary(aiSettings),
		WorkspaceDir:    workspaceDir,
		Worktree:        wt,
		Roots:           roots,
	}, nil
}

func (rt *runtimeApp) handleAppWaitWorkspaceBind(ctx context.Context, req *mcp.CallToolRequest, in WaitWorkspaceBindParams) (*mcp.CallToolResult, WaitWorkspaceBindResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, WaitWorkspaceBindResult{}, err
	}
	tok, err := validateBindToken(in.BindToken)
	if err != nil {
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

	ws, wt, bound := rt.rendezvous().wait(ctx, tok, time.Duration(timeoutMs)*time.Millisecond)
	if !bound {
		return okTextResult("waiting"), WaitWorkspaceBindResult{Bound: false}, nil
	}
	state, err := rt.buildAppState(ctx, req, ws)
	if err != nil {
		return nil, WaitWorkspaceBindResult{}, err
	}
	if wt == nil {
		wt = state.Worktree
	}
	return okTextResult("bound"), WaitWorkspaceBindResult{
		Bound:        true,
		WorkspaceDir: ws,
		Worktree:     wt,
		State:        &state,
	}, nil
}

// ConfigureEnterpriseAuthParams specifies non-secret Gemini Enterprise settings for app_configure_enterprise_auth.
type ConfigureEnterpriseAuthParams struct {
	Workspace    string `json:"workspace,omitempty"`
	WorkspaceDir string `json:"workspaceDir,omitempty"`
	Project      string `json:"project"`
	Location     string `json:"location,omitempty"`
}

// ConfigureEnterpriseAuthResult is returned by app_configure_enterprise_auth.
type ConfigureEnterpriseAuthResult struct {
	Saved      bool              `json:"saved"`
	EnvPath    string            `json:"envPath"`
	Message    string            `json:"message"`
	AISettings AISettingsSummary `json:"aiSettings"`
}

func (rt *runtimeApp) handleAppConfigureEnterpriseAuth(_ context.Context, req *mcp.CallToolRequest, in ConfigureEnterpriseAuthParams) (*mcp.CallToolResult, ConfigureEnterpriseAuthResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, ConfigureEnterpriseAuthResult{}, err
	}
	if err := rt.store.WriteEnterpriseDotEnv(in.Project, in.Location); err != nil {
		return nil, ConfigureEnterpriseAuthResult{}, err
	}
	ws := firstNonEmpty(in.Workspace, in.WorkspaceDir)
	settings, err := rt.store.LoadAISettingsForWorkspace(ws)
	if err != nil {
		return nil, ConfigureEnterpriseAuthResult{}, err
	}
	summary := FormatSummary(settings)
	return okTextResult("saved"), ConfigureEnterpriseAuthResult{
		Saved:      true,
		EnvPath:    rt.store.EnvFilePath(),
		Message:    fmt.Sprintf("Saved Gemini Enterprise config (%s · %s). Click Test to verify connection.", strings.TrimSpace(in.Project), firstNonEmpty(strings.TrimSpace(in.Location), defaultVertexLocation)),
		AISettings: summary,
	}, nil
}

// RefreshAuthParams specifies options for app_refresh_auth.
type RefreshAuthParams struct {
	Workspace       string `json:"workspace,omitempty"`
	WorkspaceDir    string `json:"workspaceDir,omitempty"`
	ExpectedBackend string `json:"expected_backend,omitempty"`
}

func (rt *runtimeApp) handleAppRefreshAuth(ctx context.Context, req *mcp.CallToolRequest, in RefreshAuthParams) (*mcp.CallToolResult, AuthProbeResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, AuthProbeResult{}, err
	}
	ws := firstNonEmpty(in.Workspace, in.WorkspaceDir)
	res, err := rt.ai.ProbeAuth(ctx, ws, in.ExpectedBackend)
	if err != nil {
		return nil, AuthProbeResult{}, err
	}
	return okTextResult("ok"), *res, nil
}

// GetStateParams specifies optional workspace scope for app_get_state.
type GetStateParams struct {
	Workspace    string `json:"workspace,omitempty"`
	WorkspaceDir string `json:"workspaceDir,omitempty"`
}

// AppStateResult is returned by app_get_state.
type AppStateResult struct {
	NeedsWorkspace  bool              `json:"needsWorkspace"`
	UIState         UIState           `json:"uiState"`
	WorkspaceConfig WorkspaceConfig   `json:"workspaceConfig"`
	AISettings      AISettingsSummary `json:"aiSettings"`
	WorkspaceDir    string            `json:"workspaceDir"`
	Worktree        *WorktreeInfo     `json:"worktree,omitempty"`
	Roots           []string          `json:"roots,omitempty"`
}

func (rt *runtimeApp) handleAppGetState(ctx context.Context, req *mcp.CallToolRequest, in GetStateParams) (*mcp.CallToolResult, AppStateResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, AppStateResult{}, err
	}
	rawWS := firstNonEmpty(in.Workspace, in.WorkspaceDir)
	workspaceDir := ""
	if rawWS != "" {
		var err error
		workspaceDir, err = validateWorkspaceDir(rawWS)
		if err != nil {
			rt.logger.Errorf("app_get_state invalid workspace %q: %v", rawWS, err)
			return nil, AppStateResult{}, err
		}
	}
	state, err := rt.buildAppState(ctx, req, workspaceDir)
	if err != nil {
		rt.logger.Errorf("app_get_state failed: %v", err)
		return nil, AppStateResult{}, err
	}
	return okTextResult("ok"), state, nil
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

// SaveAppSettingsParams combines Layer 2 workspace overrides and Layer 3 UI preference updates.
// Workspace may be either a workspace path string (injected by UI transport) or a WorkspaceConfigPatch object.
type SaveAppSettingsParams struct {
	SaveSettingsParams
	WorkspacePath string        `json:"workspacePath,omitempty"`
	WorkspaceDir  string        `json:"workspaceDir,omitempty"`
	SaveAI        bool          `json:"saveAi,omitempty"`
	Workspace     any           `json:"workspace,omitempty"`
	UI            *UIStatePatch `json:"ui,omitempty"`
}

// SaveAppSettingsResult returns updated AI summary, workspace config, and UI state.
type SaveAppSettingsResult struct {
	AISettings      AISettingsSummary `json:"aiSettings"`
	WorkspaceConfig WorkspaceConfig   `json:"workspaceConfig"`
	UIState         UIState           `json:"uiState"`
}

func (rt *runtimeApp) handleAppSaveSettings(_ context.Context, req *mcp.CallToolRequest, in SaveAppSettingsParams) (*mcp.CallToolResult, SaveAppSettingsResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, SaveAppSettingsResult{}, err
	}
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		return nil, SaveAppSettingsResult{}, err
	}

	// Strictly reject any credential writes from the untrusted MCP App iframe (3-Layer Config Boundary).
	if in.APIKey != "" || in.ClearAPIKey || in.AuthMode != "" || in.Project != "" || in.Location != "" {
		return nil, SaveAppSettingsResult{}, fmt.Errorf("authentication credentials belong in ${PLUGIN_DATA}/.env, process env, or ADC and cannot be modified from the UI")
	}

	var wsPatch *WorkspaceConfigPatch
	wsFromField := ""
	switch v := in.Workspace.(type) {
	case string:
		wsFromField = strings.TrimSpace(v)
	case map[string]any:
		raw, mErr := json.Marshal(v)
		if mErr != nil {
			return nil, SaveAppSettingsResult{}, fmt.Errorf("invalid workspace settings payload: %w", mErr)
		}
		var patch WorkspaceConfigPatch
		if uErr := json.Unmarshal(raw, &patch); uErr != nil {
			return nil, SaveAppSettingsResult{}, fmt.Errorf("invalid workspace settings payload: %w", uErr)
		}
		wsPatch = &patch
	case nil:
	default:
		return nil, SaveAppSettingsResult{}, fmt.Errorf("invalid workspace parameter type")
	}

	rawWS := firstNonEmpty(in.WorkspaceDir, in.WorkspacePath, wsFromField)
	ws := ""
	if rawWS != "" {
		ws, err = validateWorkspaceDir(rawWS)
		if err != nil {
			return nil, SaveAppSettingsResult{}, err
		}
	}

	wantsWorkspaceWrite := wsPatch != nil || in.Model != "" || in.ModelOverride != "" || in.ResetModelOverride || in.ThinkingLevel != ""
	if wantsWorkspaceWrite && ws == "" {
		return nil, SaveAppSettingsResult{}, fmt.Errorf("missing required workspace directory to save workspace settings")
	}

	wsCfg, err := rt.store.LoadWorkspaceConfig(ws)
	if err != nil {
		wsCfg = defaultWorkspaceConfig(ws)
	}
	wsChanged := false
	if wsPatch != nil {
		if wsPatch.ModelOverride != nil {
			ov := strings.TrimSpace(*wsPatch.ModelOverride)
			if ov != "" && !geminiModelIDRe.MatchString(ov) {
				return nil, SaveAppSettingsResult{}, fmt.Errorf("invalid Gemini model identifier %q", ov)
			}
			wsCfg.ModelOverride = ov
			wsChanged = true
		}
		if wsPatch.ThinkingLevel != nil {
			tl := strings.TrimSpace(*wsPatch.ThinkingLevel)
			if tl == "" {
				wsCfg.ThinkingLevel = ""
			} else {
				wsCfg.ThinkingLevel = normalizeThinkingLevel(tl)
			}
			wsChanged = true
		}
		if wsPatch.ValeScope != nil {
			vs := strings.ToLower(strings.TrimSpace(*wsPatch.ValeScope))
			if vs == "project" || vs == "local" {
				wsCfg.ValeScope = "local"
				wsChanged = true
			} else if vs == "global" {
				wsCfg.ValeScope = "global"
				wsChanged = true
			}
		}
		if wsPatch.DocType != nil {
			dt := strings.ToLower(strings.TrimSpace(*wsPatch.DocType))
			if dt == "auto" || dt == "doc" || dt == "page" {
				wsCfg.DocType = dt
				wsChanged = true
			}
		}
		if wsPatch.Keyword != nil {
			wsCfg.Keyword = strings.TrimSpace(*wsPatch.Keyword)
			wsChanged = true
		}
	}
	if in.Model != "" || in.ModelOverride != "" || in.ResetModelOverride || in.ThinkingLevel != "" {
		if in.ResetModelOverride {
			wsCfg.ModelOverride = ""
			wsChanged = true
		} else if ov := firstNonEmpty(in.ModelOverride, in.Model); ov != "" {
			if !geminiModelIDRe.MatchString(ov) {
				return nil, SaveAppSettingsResult{}, fmt.Errorf("invalid Gemini model identifier %q", ov)
			}
			wsCfg.ModelOverride = ov
			wsChanged = true
		}
		if in.ThinkingLevel != "" {
			wsCfg.ThinkingLevel = normalizeThinkingLevel(in.ThinkingLevel)
			wsChanged = true
		}
	}
	if wsChanged && ws != "" {
		if err := rt.store.SaveWorkspaceConfig(ws, wsCfg); err != nil {
			rt.logger.Errorf("app_save_settings workspace config error: %v", err)
			return nil, SaveAppSettingsResult{}, err
		}
	}

	if in.UI != nil {
		if in.UI.StudioMode != nil {
			m := strings.ToLower(strings.TrimSpace(*in.UI.StudioMode))
			if m == "reader" || m == "editor" || m == "reviewer" || m == "raw" {
				uiState.StudioMode = m
			}
		}
		if in.UI.ActiveLenses != nil {
			uiState.ActiveLenses = in.UI.ActiveLenses
		}
		if in.UI.DocType != nil {
			dt := strings.ToLower(strings.TrimSpace(*in.UI.DocType))
			if dt == "auto" || dt == "doc" || dt == "page" {
				uiState.DocType = dt
			}
		}
		if in.UI.Keyword != nil {
			uiState.Keyword = strings.TrimSpace(*in.UI.Keyword)
		}
		if in.UI.ThemeMode != nil {
			tm := strings.ToLower(strings.TrimSpace(*in.UI.ThemeMode))
			if tm == "" || tm == "light" || tm == "dark" {
				uiState.ThemeMode = tm
			}
		}
		if in.UI.IncludeLineRanges != nil {
			v := *in.UI.IncludeLineRanges
			uiState.IncludeLineRanges = &v
		}
		if err := rt.store.SaveUIState(uiState); err != nil {
			rt.logger.Errorf("app_save_settings UI error: %v", err)
			return nil, SaveAppSettingsResult{}, err
		}
	}

	curAI, err := rt.store.LoadAISettingsForWorkspace(ws)
	if err != nil {
		return nil, SaveAppSettingsResult{}, err
	}

	return okTextResult("ok"), SaveAppSettingsResult{
		AISettings:      FormatSummary(curAI),
		WorkspaceConfig: wsCfg,
		UIState:         uiState,
	}, nil
}

// ListDirParams specifies inputs for app_list_dir.
type ListDirParams struct {
	Dir             string `json:"dir,omitempty"`
	CurrentFilePath string `json:"currentFilePath,omitempty"`
	Workspace       string `json:"workspace,omitempty"`
	WorkspaceDir    string `json:"workspaceDir,omitempty"`
}

func (rt *runtimeApp) handleAppListDir(_ context.Context, req *mcp.CallToolRequest, in ListDirParams) (*mcp.CallToolResult, map[string]any, error) {
	if err := requireUICapability(req); err != nil {
		return nil, nil, err
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		rt.logger.Errorf("app_list_dir invalid workspace: %v", err)
		return nil, nil, err
	}

	res, err := listMarkdownDirectory(in.Dir, in.CurrentFilePath, ws)
	if err != nil {
		rt.logger.Errorf("app_list_dir failed: %v", err)
		return nil, nil, err
	}
	return okTextResult("ok"), res, nil
}

// OpenDocParams specifies inputs for app_open_doc.
type OpenDocParams struct {
	Path         string `json:"path"`
	BaseDocPath  string `json:"baseDocPath,omitempty"`
	Workspace    string `json:"workspace,omitempty"`
	WorkspaceDir string `json:"workspaceDir,omitempty"`
	DocType      string `json:"docType,omitempty"`
	Keyword      string `json:"keyword,omitempty"`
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

func (rt *runtimeApp) handleAppOpenDoc(ctx context.Context, req *mcp.CallToolRequest, in OpenDocParams) (*mcp.CallToolResult, DocResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, DocResult{}, err
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"path\" parameter to open document")
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, DocResult{}, err
	}

	canonicalPath, err := resolveMarkdownEntryPath(in.Path, in.BaseDocPath, ws)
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

	return okTextResult("ok"), DocResult{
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
	Filename     string `json:"filename,omitempty"`
	Path         string `json:"path,omitempty"`
	Dir          string `json:"dir,omitempty"`
	Content      string `json:"content,omitempty"`
	BaseDocPath  string `json:"baseDocPath,omitempty"`
	Workspace    string `json:"workspace,omitempty"`
	WorkspaceDir string `json:"workspaceDir,omitempty"`
	DocType      string `json:"docType,omitempty"`
	Keyword      string `json:"keyword,omitempty"`
}

func (rt *runtimeApp) handleAppCreateDoc(ctx context.Context, req *mcp.CallToolRequest, in CreateDocParams) (*mcp.CallToolResult, DocResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, DocResult{}, err
	}
	nameOrPath := firstNonEmpty(in.Filename, in.Path)
	if nameOrPath == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"filename\" or \"path\" parameter to create document")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}

	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, DocResult{}, err
	}

	targetPath, err := resolveNewMarkdownPath(nameOrPath, in.Dir, in.BaseDocPath, ws)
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

	return okTextResult("ok"), DocResult{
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
	WorkspaceDir    string  `json:"workspaceDir,omitempty"`
	Content         string  `json:"content"`
	BaselineContent *string `json:"baselineContent,omitempty"`
	ExpectedMtimeMs float64 `json:"expectedMtimeMs,omitempty"`
	ExpectedContent *string `json:"expectedContent,omitempty"`
	ForceOverwrite  bool    `json:"forceOverwrite,omitempty"`
	WriteToDisk     *bool   `json:"writeToDisk,omitempty"`
	DocType         string  `json:"docType,omitempty"`
	Keyword         string  `json:"keyword,omitempty"`
}

func (rt *runtimeApp) handleAppSyncDoc(ctx context.Context, req *mcp.CallToolRequest, in SyncDocParams) (*mcp.CallToolResult, DocResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, DocResult{}, err
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}

	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, DocResult{}, err
	}

	canonicalPath, err := resolveMarkdownEntryPath(in.Path, "", ws)
	if err != nil {
		return nil, DocResult{}, err
	}

	shouldWrite := in.WriteToDisk == nil || *in.WriteToDisk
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
		return okTextResult("conflict"), *conflictResult, nil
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

	return okTextResult("ok"), DocResult{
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
	WorkspaceDir    string  `json:"workspaceDir,omitempty"`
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

func (rt *runtimeApp) handleAppPollDoc(ctx context.Context, req *mcp.CallToolRequest, in PollDocParams) (*mcp.CallToolResult, PollDocResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, PollDocResult{}, err
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, PollDocResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, PollDocResult{}, err
	}

	canonicalPath, err := resolveMarkdownEntryPath(in.Path, "", ws)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && isAllowedMarkdownExt(in.Path) {
			return okTextResult("ok"), PollDocResult{Changed: false, Path: strings.TrimSpace(in.Path)}, nil
		}
		return nil, PollDocResult{}, err
	}
	st, err := os.Stat(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return okTextResult("ok"), PollDocResult{Changed: false, Path: canonicalPath}, nil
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
		return okTextResult("ok"), PollDocResult{
			Changed: false,
			Path:    canonicalPath,
			MtimeMs: diskMtimeMs,
			Size:    st.Size(),
		}, nil
	}

	if in.CurrentContent != nil && !hasUnreconciledBaseline {
		normMem := strings.ReplaceAll(*in.CurrentContent, "\r\n", "\n")
		if sha256.Sum256([]byte(normDisk)) == sha256.Sum256([]byte(normMem)) {
			return okTextResult("ok"), PollDocResult{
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
	return okTextResult("ok"), out, nil
}

// AuditTextParams specifies inputs for app_audit_text.
type AuditTextParams struct {
	Text         string `json:"text,omitempty"`
	Path         string `json:"path,omitempty"`
	Workspace    string `json:"workspace,omitempty"`
	WorkspaceDir string `json:"workspaceDir,omitempty"`
	DocType      string `json:"docType,omitempty"`
	Keyword      string `json:"keyword,omitempty"`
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
	if err := requireUICapability(req); err != nil {
		return nil, AuditTextResult{}, err
	}
	if in.Text == "" && strings.TrimSpace(in.Path) == "" {
		return nil, AuditTextResult{}, fmt.Errorf("audit requires either \"text\" or a valid file \"path\"")
	}
	if len(in.Text) > MaxDocBytes {
		return nil, AuditTextResult{}, fmt.Errorf("text (%d bytes) exceeds %d-byte limit", len(in.Text), MaxDocBytes)
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, AuditTextResult{}, err
	}

	canonicalPath := ""
	if strings.TrimSpace(in.Path) != "" {
		resolved, err := resolveMarkdownEntryPath(in.Path, "", ws)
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
	return okTextResult("ok"), AuditTextResult{Audit: auditRes, Metrics: metrics}, nil
}

// AppValeRulesParams wraps vale.ValeRuleActionParams with workspace scope.
type AppValeRulesParams struct {
	vale.ValeRuleActionParams
	Workspace    string `json:"workspace,omitempty"`
	WorkspaceDir string `json:"workspaceDir,omitempty"`
}

func (rt *runtimeApp) handleAppValeRules(_ context.Context, req *mcp.CallToolRequest, in AppValeRulesParams) (*mcp.CallToolResult, *vale.ValeConfigState, error) {
	if err := requireUICapability(req); err != nil {
		return nil, nil, err
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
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
	return okTextResult("ok"), res, nil
}

// ReadImageParams specifies inputs for app_read_image.
type ReadImageParams struct {
	Path           string `json:"path"`
	DocPath        string `json:"docPath,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	WorkspaceDir   string `json:"workspaceDir,omitempty"`
	IncludeDataURL bool   `json:"includeDataUrl,omitempty"`
}

// ReadImageResult is returned by app_read_image.
type ReadImageResult struct {
	ResourceURI string `json:"resourceUri"`
	DataURL     string `json:"dataUrl,omitempty"`
	MimeType    string `json:"mimeType"`
	Size        int64  `json:"size"`
}

func (rt *runtimeApp) handleAppReadImage(_ context.Context, req *mcp.CallToolRequest, in ReadImageParams) (*mcp.CallToolResult, ReadImageResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, ReadImageResult{}, err
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, ReadImageResult{}, err
	}

	_, rawBytes, mimeType, err := readLocalImageBytes(in.Path, in.DocPath, ws)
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
	return okTextResult("ok"), out, nil
}

func (rt *runtimeApp) handleAppAIRewrite(ctx context.Context, req *mcp.CallToolRequest, in RewriteParams) (*mcp.CallToolResult, *RewriteResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, nil, err
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, nil, err
	}
	in.WorkspaceDir = ws

	stopProgress := startProgressHeartbeat(ctx, req, "Generating AI rewrite…")
	defer stopProgress()

	res, err := rt.ai.Rewrite(ctx, in)
	if err != nil {
		rt.logger.Errorf("app_ai_rewrite failed: %v", err)
		return nil, nil, err
	}
	emitProgress(ctx, req, 100, 100, "Rewrite ready")
	return okTextResult("ok"), res, nil
}

func (rt *runtimeApp) handleAppTournament(ctx context.Context, req *mcp.CallToolRequest, in TournamentParams) (*mcp.CallToolResult, *TournamentResult, error) {
	if err := requireUICapability(req); err != nil {
		return nil, nil, err
	}
	ws, err := validateWorkspaceDir(firstNonEmpty(in.Workspace, in.WorkspaceDir))
	if err != nil {
		return nil, nil, err
	}
	in.WorkspaceDir = ws

	stopProgress := startProgressHeartbeat(ctx, req, "Generating 3-Angle Variant Tournament…")
	defer stopProgress()

	res, err := rt.ai.Tournament(ctx, in)
	if err != nil {
		rt.logger.Errorf("app_tournament failed: %v", err)
		return nil, nil, err
	}
	emitProgress(ctx, req, 100, 100, "Tournament ready")
	return okTextResult("ok"), res, nil
}
