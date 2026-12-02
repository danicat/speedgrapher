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
	"strings"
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
	listRootsTimeout    = 2 * time.Second
)

var appOnlyMeta = mcp.Meta{
	"ui": map[string]any{
		"visibility": []string{"app"},
	},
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
	cfg    Config
	store  *Store
	logger *Logger
	ai     *AIClient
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
		cfg:    cfg,
		store:  store,
		logger: logger,
		ai:     NewAIClient(store, logger, cfg.PluginRoot),
	}

	rt.registerResource(server)
	rt.registerTools(server)
	return nil
}

func appResourceMeta() mcp.Meta {
	return mcp.Meta{
		"ui": map[string]any{
			"prefersBorder": false,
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
		wsPath := q.Get("ws")
		if wsPath == "" {
			uiState, _ := rt.store.LoadUIState()
			wsPath = rt.resolveWorkspace("", nil, uiState)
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
			"Pass a Markdown file path to open it directly, or call with empty {} to restore the previous session or browse files.",
		Meta: mcp.Meta{
			"ui": map[string]any{
				"resourceUri": AppResourceURI,
				"visibility":  []string{"model", "app"},
			},
			"ui/resourceUri": AppResourceURI,
			"com.google.antigravity/ui": map[string]any{
				"entrypoints": []map[string]any{
					{"type": "aux_pane", "title": "Speedgrapher"},
				},
			},
		},
	}, rt.handleOpenSpeedgrapher)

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

func (rt *runtimeApp) queryClientRoots(ctx context.Context, req *mcp.CallToolRequest) []string {
	if req == nil || req.Session == nil {
		return nil
	}
	initParams := req.Session.InitializeParams()
	if initParams == nil || initParams.Capabilities == nil || initParams.Capabilities.RootsV2 == nil {
		return nil
	}
	if initParams.ProtocolVersion >= "2026-07-28" {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, listRootsTimeout)
	defer cancel()
	res, err := req.Session.ListRoots(rctx, &mcp.ListRootsParams{})
	if err != nil {
		rt.logger.Warnf("ListRoots failed: %v", err)
		return nil
	}
	if res == nil || len(res.Roots) == 0 {
		return nil
	}
	var dirs []string
	for _, r := range res.Roots {
		if r == nil || r.URI == "" {
			continue
		}
		if strings.HasPrefix(r.URI, "file://") {
			if p, err := fileURIToPath(r.URI); err == nil {
				if st, sErr := os.Stat(p); sErr == nil && st.IsDir() {
					if canon, cErr := filepath.EvalSymlinks(p); cErr == nil {
						p = canon
					}
					dirs = append(dirs, p)
				}
			}
		}
	}
	return dirs
}

func isPathInsideRoot(targetPath, rootDir string) bool {
	if targetPath == "" || rootDir == "" {
		return false
	}
	canonTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		canonTarget = filepath.Clean(targetPath)
	}
	canonRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		canonRoot = filepath.Clean(rootDir)
	}
	rel, err := filepath.Rel(canonRoot, canonTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (rt *runtimeApp) resolveWorkspace(explicit string, roots []string, uiState UIState) string {
	candidates := []string{explicit}
	candidates = append(candidates, roots...)
	candidates = append(candidates, rt.cfg.WorkspaceDir, os.Getenv("SPEEDGRAPHER_WORKSPACE"), uiState.LastWorkspace)
	for _, cand := range candidates {
		trimmed := strings.TrimSpace(cand)
		if trimmed == "" {
			continue
		}
		if norm, err := normalizeTargetPath(trimmed, "", ""); err == nil && norm != "" {
			if st, sErr := os.Stat(norm); sErr == nil && st.IsDir() {
				if canon, cErr := filepath.EvalSymlinks(norm); cErr == nil {
					return canon
				}
				return norm
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return ""
}

// OpenParams are the optional inputs for open_speedgrapher.
type OpenParams struct {
	Path      string `json:"path,omitempty" jsonschema:"Optional path to a Markdown (.md or .markdown) file to open in the Speedgrapher side pane."`
	File      string `json:"file,omitempty" jsonschema:"Optional alias for path."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional workspace root directory."`
	Mode      string `json:"mode,omitempty" jsonschema:"Optional initial studio mode: 'reader', 'editor', 'reviewer', or 'raw'."`
	DocType   string `json:"doc_type,omitempty" jsonschema:"Optional SEO profile override: 'auto', 'doc', or 'page'."`
	Keyword   string `json:"keyword,omitempty" jsonschema:"Optional target SEO keyword."`
}

// OpenResult is the compact structured result returned by open_speedgrapher.
type OpenResult struct {
	Path         string   `json:"path"`
	WorkspaceDir string   `json:"workspaceDir"`
	Mode         string   `json:"mode,omitempty"`
	DocType      string   `json:"docType,omitempty"`
	Keyword      string   `json:"keyword,omitempty"`
	RecentFiles  []string `json:"recentFiles,omitempty"`
	Roots        []string `json:"roots,omitempty"`
}

func (rt *runtimeApp) handleOpenSpeedgrapher(ctx context.Context, req *mcp.CallToolRequest, in OpenParams) (*mcp.CallToolResult, OpenResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		rt.logger.Warnf("failed to load UI state in open_speedgrapher: %v", err)
		uiState = defaultUIState()
	}

	roots := rt.queryClientRoots(ctx, req)
	workspaceDir := rt.resolveWorkspace(in.Workspace, roots, uiState)

	requestedPath := firstNonEmpty(in.Path, in.File)
	resolvedPath := ""
	if requestedPath != "" {
		resolvedPath, err = resolveMarkdownEntryPath(requestedPath, "", workspaceDir)
		if err != nil {
			rt.logger.Errorf("open_speedgrapher failed for %q: %v", requestedPath, err)
			return nil, OpenResult{}, err
		}
		wsToSave := workspaceDir
		if wsToSave == "" || !isPathInsideRoot(resolvedPath, wsToSave) {
			if len(roots) == 0 {
				wsToSave = filepath.Dir(resolvedPath)
			}
		}
		if updated, recErr := rt.store.RecordOpenedFile(resolvedPath, wsToSave); recErr == nil {
			uiState = updated
		}
	} else if uiState.LastFile != "" && isRegularFile(uiState.LastFile) && isAllowedMarkdownExt(uiState.LastFile) {
		if len(roots) == 0 {
			resolvedPath = uiState.LastFile
		} else {
			for _, root := range roots {
				if isPathInsideRoot(uiState.LastFile, root) {
					resolvedPath = uiState.LastFile
					break
				}
			}
		}
	}

	mode := firstNonEmpty(strings.ToLower(strings.TrimSpace(in.Mode)), uiState.StudioMode, "reader")
	docType := firstNonEmpty(strings.ToLower(strings.TrimSpace(in.DocType)), uiState.DocType, "auto")
	keyword := firstNonEmpty(strings.TrimSpace(in.Keyword), uiState.Keyword)

	if in.Mode != "" || in.DocType != "" || in.Keyword != "" || (workspaceDir != "" && workspaceDir != uiState.LastWorkspace) {
		uiState.StudioMode = mode
		uiState.DocType = docType
		uiState.Keyword = keyword
		if workspaceDir != "" {
			uiState.LastWorkspace = workspaceDir
		}
		if saveErr := rt.store.SaveUIState(uiState); saveErr != nil {
			rt.logger.Warnf("failed to persist UI state in open_speedgrapher: %v", saveErr)
		}
	}

	out := OpenResult{
		Path:         resolvedPath,
		WorkspaceDir: workspaceDir,
		Mode:         mode,
		DocType:      docType,
		Keyword:      keyword,
		RecentFiles:  uiState.RecentFiles,
		Roots:        roots,
	}

	summary := fmt.Sprintf("Opened Speedgrapher side pane (workspace: %s). Choose or create a Markdown file in the panel.", firstNonEmpty(workspaceDir, "home"))
	if resolvedPath != "" {
		summary = fmt.Sprintf("Opened %s in Speedgrapher side pane (%s mode).", resolvedPath, mode)
	}
	return okTextResult(summary), out, nil
}

// AppStateResult is returned by app_get_state.
type AppStateResult struct {
	UIState         UIState           `json:"uiState"`
	WorkspaceConfig WorkspaceConfig   `json:"workspaceConfig"`
	AISettings      AISettingsSummary `json:"aiSettings"`
	WorkspaceDir    string            `json:"workspaceDir"`
	HomeDir         string            `json:"homeDir"`
	Roots           []string          `json:"roots,omitempty"`
}

func (rt *runtimeApp) handleAppGetState(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, AppStateResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		rt.logger.Errorf("app_get_state failed loading UI state: %v", err)
		return nil, AppStateResult{}, err
	}
	roots := rt.queryClientRoots(ctx, req)
	workspaceDir := rt.resolveWorkspace("", roots, uiState)
	wsCfg, err := rt.store.LoadWorkspaceConfig(workspaceDir)
	if err != nil {
		rt.logger.Warnf("app_get_state failed loading workspace config: %v", err)
		wsCfg = defaultWorkspaceConfig(workspaceDir)
	}
	aiSettings, err := rt.store.LoadAISettingsForWorkspace(workspaceDir)
	if err != nil {
		rt.logger.Errorf("app_get_state failed loading AI settings: %v", err)
		return nil, AppStateResult{}, err
	}
	homeDir, _ := os.UserHomeDir()

	return okTextResult("ok"), AppStateResult{
		UIState:         uiState,
		WorkspaceConfig: wsCfg,
		AISettings:      FormatSummary(aiSettings),
		WorkspaceDir:    workspaceDir,
		HomeDir:         homeDir,
		Roots:           roots,
	}, nil
}

// UIStatePatch allows partial updates to persisted Layer 3 UI preferences.
type UIStatePatch struct {
	LastFile          *string  `json:"lastFile,omitempty"`
	LastWorkspace     *string  `json:"lastWorkspace,omitempty"`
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
type SaveAppSettingsParams struct {
	SaveSettingsParams
	WorkspaceDir string                `json:"workspaceDir,omitempty"`
	SaveAI       bool                  `json:"saveAi,omitempty"`
	Workspace    *WorkspaceConfigPatch `json:"workspace,omitempty"`
	UI           *UIStatePatch         `json:"ui,omitempty"`
}

// SaveAppSettingsResult returns updated AI summary, workspace config, and UI state.
type SaveAppSettingsResult struct {
	AISettings      AISettingsSummary `json:"aiSettings"`
	WorkspaceConfig WorkspaceConfig   `json:"workspaceConfig"`
	UIState         UIState           `json:"uiState"`
}

func (rt *runtimeApp) handleAppSaveSettings(ctx context.Context, req *mcp.CallToolRequest, in SaveAppSettingsParams) (*mcp.CallToolResult, SaveAppSettingsResult, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		return nil, SaveAppSettingsResult{}, err
	}
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

	// Strictly reject any credential writes from the untrusted MCP App iframe (3-Layer Config Boundary).
	if in.APIKey != "" || in.ClearAPIKey || in.AuthMode != "" || in.Project != "" || in.Location != "" {
		return nil, SaveAppSettingsResult{}, fmt.Errorf("authentication credentials belong in mcp_config.json env or shell ADC and cannot be modified from the UI")
	}

	wsCfg, err := rt.store.LoadWorkspaceConfig(ws)
	if err != nil {
		wsCfg = defaultWorkspaceConfig(ws)
	}
	wsChanged := false
	if in.Workspace != nil {
		if in.Workspace.ModelOverride != nil {
			ov := strings.TrimSpace(*in.Workspace.ModelOverride)
			if ov != "" && !geminiModelIDRe.MatchString(ov) {
				return nil, SaveAppSettingsResult{}, fmt.Errorf("invalid Gemini model identifier %q", ov)
			}
			wsCfg.ModelOverride = ov
			wsChanged = true
		}
		if in.Workspace.ThinkingLevel != nil {
			tl := strings.TrimSpace(*in.Workspace.ThinkingLevel)
			if tl == "" {
				wsCfg.ThinkingLevel = ""
			} else {
				wsCfg.ThinkingLevel = normalizeThinkingLevel(tl)
			}
			wsChanged = true
		}
		if in.Workspace.ValeScope != nil {
			vs := strings.ToLower(strings.TrimSpace(*in.Workspace.ValeScope))
			if vs == "project" || vs == "local" {
				wsCfg.ValeScope = "local"
				wsChanged = true
			} else if vs == "global" {
				wsCfg.ValeScope = "global"
				wsChanged = true
			}
		}
		if in.Workspace.DocType != nil {
			dt := strings.ToLower(strings.TrimSpace(*in.Workspace.DocType))
			if dt == "auto" || dt == "doc" || dt == "page" {
				wsCfg.DocType = dt
				wsChanged = true
			}
		}
		if in.Workspace.Keyword != nil {
			wsCfg.Keyword = strings.TrimSpace(*in.Workspace.Keyword)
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
		if in.UI.LastFile != nil {
			uiState.LastFile = strings.TrimSpace(*in.UI.LastFile)
		}
		if in.UI.LastWorkspace != nil {
			uiState.LastWorkspace = strings.TrimSpace(*in.UI.LastWorkspace)
		}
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
	WorkspaceDir    string `json:"workspaceDir,omitempty"`
}

func (rt *runtimeApp) handleAppListDir(ctx context.Context, req *mcp.CallToolRequest, in ListDirParams) (*mcp.CallToolResult, map[string]any, error) {
	uiState, err := rt.store.LoadUIState()
	if err != nil {
		uiState = defaultUIState()
	}
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

	res, err := listMarkdownDirectory(in.Dir, in.CurrentFilePath, ws)
	if err != nil {
		rt.logger.Errorf("app_list_dir failed: %v", err)
		return nil, nil, err
	}
	res["recentFiles"] = uiState.RecentFiles
	return okTextResult("ok"), res, nil
}

// OpenDocParams specifies inputs for app_open_doc.
type OpenDocParams struct {
	Path         string `json:"path"`
	BaseDocPath  string `json:"baseDocPath,omitempty"`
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
	if strings.TrimSpace(in.Path) == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"path\" parameter to open document")
	}
	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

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

	if _, recErr := rt.store.RecordOpenedFile(canonicalPath, ws); recErr != nil {
		rt.logger.Warnf("failed to persist last opened file %q: %v", canonicalPath, recErr)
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
	WorkspaceDir string `json:"workspaceDir,omitempty"`
	DocType      string `json:"docType,omitempty"`
	Keyword      string `json:"keyword,omitempty"`
}

func (rt *runtimeApp) handleAppCreateDoc(ctx context.Context, req *mcp.CallToolRequest, in CreateDocParams) (*mcp.CallToolResult, DocResult, error) {
	nameOrPath := firstNonEmpty(in.Filename, in.Path)
	if nameOrPath == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"filename\" or \"path\" parameter to create document")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}

	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

	targetPath, err := resolveNewMarkdownPath(nameOrPath, in.Dir, in.BaseDocPath, ws)
	if err != nil {
		rt.logger.Errorf("app_create_doc path error for %q: %v", nameOrPath, err)
		return nil, DocResult{}, err
	}

	if err := os.WriteFile(targetPath, []byte(in.Content), 0644); err != nil {
		return nil, DocResult{}, fmt.Errorf("failed to create %q: %w", targetPath, err)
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

	if _, recErr := rt.store.RecordOpenedFile(canonicalPath, ws); recErr != nil {
		rt.logger.Warnf("failed to persist created file %q: %v", canonicalPath, recErr)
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
	if strings.TrimSpace(in.Path) == "" {
		return nil, DocResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	if len(in.Content) > MaxDocBytes {
		return nil, DocResult{}, fmt.Errorf("document content (%d bytes) exceeds %d-byte limit", len(in.Content), MaxDocBytes)
	}

	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

	canonicalPath, err := resolveMarkdownEntryPath(in.Path, "", ws)
	if err != nil {
		return nil, DocResult{}, err
	}

	shouldWrite := in.WriteToDisk == nil || *in.WriteToDisk
	docType := firstNonEmpty(strings.TrimSpace(in.DocType), "auto")
	keyword := strings.TrimSpace(in.Keyword)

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
						auditRes, metrics, aErr := rt.runAuditForDoc(ctx, canonicalPath, string(diskBytes), keyword, docType, ws)
						if aErr != nil {
							return nil, DocResult{}, aErr
						}
						baseline, _, _ := rt.store.ReadBaseline(canonicalPath)
						return okTextResult("conflict"), DocResult{
							Conflict:        true,
							Path:            canonicalPath,
							Content:         string(diskBytes),
							BaselineContent: baseline,
							MtimeMs:         diskMtimeMs,
							Size:            st.Size(),
							DocType:         docType,
							Keyword:         keyword,
							WorkspacePath:   ws,
							Audit:           auditRes,
							Metrics:         metrics,
						}, nil
					}
				}
			}
		}
	}

	if shouldWrite {
		if err := os.WriteFile(canonicalPath, []byte(in.Content), 0644); err != nil {
			return nil, DocResult{}, fmt.Errorf("failed to write %q: %w", canonicalPath, err)
		}
	}

	baselineToSave := in.Content
	if in.BaselineContent != nil {
		baselineToSave = *in.BaselineContent
	}
	if wErr := rt.store.WriteBaseline(canonicalPath, baselineToSave); wErr != nil {
		rt.logger.Warnf("baseline write error for %q: %v", canonicalPath, wErr)
	}

	st, err := os.Stat(canonicalPath)
	if err != nil {
		return nil, DocResult{}, fmt.Errorf("failed to stat %q: %w", canonicalPath, err)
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
	if strings.TrimSpace(in.Path) == "" {
		return nil, PollDocResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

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
	if in.Text == "" && strings.TrimSpace(in.Path) == "" {
		return nil, AuditTextResult{}, fmt.Errorf("audit requires either \"text\" or a valid file \"path\"")
	}
	if len(in.Text) > MaxDocBytes {
		return nil, AuditTextResult{}, fmt.Errorf("text (%d bytes) exceeds %d-byte limit", len(in.Text), MaxDocBytes)
	}
	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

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

// AppValeRulesParams wraps vale.ValeRuleActionParams with optional workspaceDir.
type AppValeRulesParams struct {
	vale.ValeRuleActionParams
	WorkspaceDir string `json:"workspaceDir,omitempty"`
}

func (rt *runtimeApp) handleAppValeRules(ctx context.Context, req *mcp.CallToolRequest, in AppValeRulesParams) (*mcp.CallToolResult, *vale.ValeConfigState, error) {
	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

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

func (rt *runtimeApp) handleAppReadImage(ctx context.Context, req *mcp.CallToolRequest, in ReadImageParams) (*mcp.CallToolResult, ReadImageResult, error) {
	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	ws := rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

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
	stopProgress := startProgressHeartbeat(ctx, req, "Generating AI rewrite…")
	defer stopProgress()

	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	in.WorkspaceDir = rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

	res, err := rt.ai.Rewrite(ctx, in)
	if err != nil {
		rt.logger.Errorf("app_ai_rewrite failed: %v", err)
		return nil, nil, err
	}
	emitProgress(ctx, req, 100, 100, "Rewrite ready")
	return okTextResult("ok"), res, nil
}

func (rt *runtimeApp) handleAppTournament(ctx context.Context, req *mcp.CallToolRequest, in TournamentParams) (*mcp.CallToolResult, *TournamentResult, error) {
	stopProgress := startProgressHeartbeat(ctx, req, "Generating 3-Angle Variant Tournament…")
	defer stopProgress()

	uiState, _ := rt.store.LoadUIState()
	roots := rt.queryClientRoots(ctx, req)
	in.WorkspaceDir = rt.resolveWorkspace(in.WorkspaceDir, roots, uiState)

	res, err := rt.ai.Tournament(ctx, in)
	if err != nil {
		rt.logger.Errorf("app_tournament failed: %v", err)
		return nil, nil, err
	}
	emitProgress(ctx, req, 100, 100, "Tournament ready")
	return okTextResult("ok"), res, nil
}
