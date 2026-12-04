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

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func setupTestMCPApp(t *testing.T, roots []*mcp.Root, valeBin string) (*mcp.ClientSession, *runtimeApp, func()) {
	t.Helper()
	dataDir := t.TempDir()
	wsDir := t.TempDir()

	server := mcp.NewServer(&mcp.Implementation{Name: "speedgrapher-test", Version: "test"}, nil)
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rt := &runtimeApp{
		cfg: Config{
			DataDir:      dataDir,
			WorkspaceDir: wsDir,
			PluginRoot:   filepath.Join("..", ".."),
			ValeBinPath:  valeBin,
		},
		store:  store,
		logger: NewLogger(dataDir),
		ai:     NewAIClient(store, NewLogger(dataDir), filepath.Join("..", "..")),
	}
	rt.registerResource(server)
	rt.registerTools(server)

	ctx, cancel := context.WithCancel(context.Background())
	clientTransport, serverTransport := mcp.NewInMemoryTransports()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Run(ctx, serverTransport)
	}()

	var clientOpts *mcp.ClientOptions
	if roots != nil {
		clientOpts = &mcp.ClientOptions{
			Capabilities: &mcp.ClientCapabilities{
				RootsV2: &mcp.RootCapabilities{},
			},
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0"}, clientOpts)
	if roots != nil {
		client.AddRoots(roots...)
	}
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatalf("client.Connect: %v", err)
	}

	cleanup := func() {
		_ = session.Close()
		cancel()
		<-errCh
	}
	return session, rt, cleanup
}

func decodeStructured(t *testing.T, res *mcp.CallToolResult, dst any) {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool returned error: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent: %v", err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("unmarshal structuredContent (%s): %v", string(raw), err)
	}
}

func TestAppResourceAndToolMetadata(t *testing.T) {
	session, _, cleanup := setupTestMCPApp(t, nil, filepath.Join(t.TempDir(), "missing-vale"))
	defer cleanup()

	ctx := context.Background()

	resList, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	if len(resList.Resources) != 1 || resList.Resources[0].URI != AppResourceURI {
		t.Fatalf("unexpected resources: %+v", resList.Resources)
	}

	readRes, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: AppResourceURI})
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if len(readRes.Contents) != 1 {
		t.Fatalf("expected 1 resource content, got %d", len(readRes.Contents))
	}
	c := readRes.Contents[0]
	if c.MIMEType != AppResourceMIME {
		t.Errorf("MIME type = %q, want %q", c.MIMEType, AppResourceMIME)
	}
	if !strings.Contains(c.Text, "<div id=\"block-canvas\"") {
		t.Errorf("embedded HTML missing expected app shell markup")
	}
	contentUIMeta, _ := c.Meta["ui"].(map[string]any)
	if pb, ok := contentUIMeta["prefersBorder"].(bool); !ok || pb {
		t.Errorf("ReadResource Contents[0].Meta[ui].prefersBorder = %+v, want false", c.Meta)
	}

	toolsRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tl := range toolsRes.Tools {
		byName[tl.Name] = tl
	}

	if byName["app_review_comments"] != nil {
		t.Errorf("dead tool app_review_comments should not be registered")
	}

	openTool := byName["open_speedgrapher"]
	if openTool == nil {
		t.Fatalf("open_speedgrapher tool not registered")
	}
	if legacyURI, _ := openTool.Meta["ui/resourceUri"].(string); legacyURI != AppResourceURI {
		t.Errorf("open_speedgrapher _meta[ui/resourceUri] = %q, want %q", legacyURI, AppResourceURI)
	}
	openUI, _ := openTool.Meta["ui"].(map[string]any)
	openVis, _ := openUI["visibility"].([]any)
	if len(openVis) != 2 || openVis[0] != "model" || openVis[1] != "app" {
		t.Errorf("open_speedgrapher visibility = %+v, want [model app]", openUI)
	}
	agUI, _ := openTool.Meta["com.google.antigravity/ui"].(map[string]any)
	entrypoints, _ := agUI["entrypoints"].([]any)
	if len(entrypoints) != 1 {
		t.Fatalf("expected 1 aux_pane entrypoint, got %+v", openTool.Meta)
	}
	ep0, _ := entrypoints[0].(map[string]any)
	if ep0["type"] != "aux_pane" {
		t.Errorf("entrypoint type = %v, want aux_pane", ep0["type"])
	}

	appTool := byName["app_open_doc"]
	if appTool == nil {
		t.Fatalf("app_open_doc not registered")
	}
	uiMeta, _ := appTool.Meta["ui"].(map[string]any)
	vis, _ := uiMeta["visibility"].([]any)
	if len(vis) != 1 || vis[0] != "app" {
		t.Errorf("app_open_doc visibility = %+v, want [app]", uiMeta)
	}
}

func TestOpenSpeedgrapherEmptyArgsAndWorkspaceResolution(t *testing.T) {
	ctx := context.Background()
	rootA := t.TempDir()
	canonA, _ := filepath.EvalSymlinks(rootA)
	docInA := filepath.Join(rootA, "guide.md")
	if err := os.WriteFile(docInA, []byte("# Guide\n\nHello world.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	canonDocA, _ := filepath.EvalSymlinks(docInA)

	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()
	canonCfgWS, _ := filepath.EvalSymlinks(rt.cfg.WorkspaceDir)

	// 1. Empty {} before any persisted lastFile falls back to configured WorkspaceDir.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher {}: %v", err)
	}
	var openOut OpenResult
	decodeStructured(t, res, &openOut)
	if openOut.WorkspaceDir != canonCfgWS {
		t.Errorf("WorkspaceDir = %q, want %q", openOut.WorkspaceDir, canonCfgWS)
	}
	if openOut.Path != "" {
		t.Errorf("expected empty initial Path, got %q", openOut.Path)
	}

	// 2. Open explicit file inside PluginRoot-like directory and verify {} restores it (no blacklisting).
	simPluginRoot := t.TempDir()
	rt.cfg.PluginRoot = simPluginRoot
	simPluginDoc := filepath.Join(simPluginRoot, "docs.md")
	if err := os.WriteFile(simPluginDoc, []byte("# Plugin Doc\n\nRestores cleanly.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	canonSimPluginDoc, _ := filepath.EvalSymlinks(simPluginDoc)

	resPlugin, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{"path": simPluginDoc},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher plugin doc: %v", err)
	}
	var pluginOut OpenResult
	decodeStructured(t, resPlugin, &pluginOut)
	if pluginOut.Path != canonSimPluginDoc {
		t.Fatalf("pluginOut.Path = %q, want %q", pluginOut.Path, canonSimPluginDoc)
	}

	resPluginRestore, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("restore plugin doc {}: %v", err)
	}
	var pluginRestoreOut OpenResult
	decodeStructured(t, resPluginRestore, &pluginRestoreOut)
	if pluginRestoreOut.Path != canonSimPluginDoc {
		t.Errorf("expected restored pluginRoot lastFile %q, got %q", canonSimPluginDoc, pluginRestoreOut.Path)
	}

	// 3. Open explicit file in rootA with mode, then verify subsequent {} call restores it and updates workspace.
	res2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{"path": docInA, "workspace": rootA, "mode": "editor"},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher with path: %v", err)
	}
	var openOut2 OpenResult
	decodeStructured(t, res2, &openOut2)
	if openOut2.Path != canonDocA || openOut2.Mode != "editor" || openOut2.WorkspaceDir != canonA {
		t.Fatalf("unexpected openOut2: %+v", openOut2)
	}

	res3, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("second open_speedgrapher {}: %v", err)
	}
	var openOut3 OpenResult
	decodeStructured(t, res3, &openOut3)
	if openOut3.Path != canonDocA {
		t.Errorf("expected restored lastFile %q, got %q", canonDocA, openOut3.Path)
	}
}

func TestAppDocLifecycleConflictCommentsImagesSettingsAndAI(t *testing.T) {
	ctx := context.Background()
	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	workDir := t.TempDir()
	docPath := filepath.Join(workDir, "draft.md")
	initialMD := "# Draft\n\nWe shipped Tail Sampling for Go services.\n"
	if err := os.WriteFile(docPath, []byte(initialMD), 0644); err != nil {
		t.Fatal(err)
	}

	// Create a valid tiny PNG, a 1 MiB hero PNG (> 512 KiB), and an oversized PNG (> MaxImageBytes).
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	imgPath := filepath.Join(workDir, "diagram.png")
	if err := os.WriteFile(imgPath, pngBytes, 0644); err != nil {
		t.Fatal(err)
	}
	heroImgPath := filepath.Join(workDir, "hero.png")
	heroBytes := make([]byte, 1024*1024)
	copy(heroBytes, pngBytes)
	if err := os.WriteFile(heroImgPath, heroBytes, 0644); err != nil {
		t.Fatal(err)
	}
	bigImgPath := filepath.Join(workDir, "huge.png")
	if err := os.WriteFile(bigImgPath, make([]byte, MaxImageBytes+1), 0644); err != nil {
		t.Fatal(err)
	}
	nonMarkdownPath := filepath.Join(workDir, "secrets.env")
	if err := os.WriteFile(nonMarkdownPath, []byte("TOKEN=abc\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. app_open_doc
	openRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_open_doc",
		Arguments: map[string]any{"path": docPath},
	})
	if err != nil {
		t.Fatalf("app_open_doc: %v", err)
	}
	var docOut DocResult
	decodeStructured(t, openRes, &docOut)
	if docOut.Content != initialMD || docOut.Metrics == nil || docOut.Audit == nil {
		t.Fatalf("unexpected app_open_doc output: %+v", docOut)
	}

	// 2. Concurrent external disk edit -> app_sync_doc detects conflict without overwriting disk.
	externalMD := "# Draft\n\nWe shipped Tail Sampling for Go services.\n<!-- review: Cite p99 impact. -->\n"
	if err := os.WriteFile(docPath, []byte(externalMD), 0644); err != nil {
		t.Fatal(err)
	}
	syncRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_sync_doc",
		Arguments: map[string]any{
			"path":            docOut.Path,
			"content":         "# Draft\n\nLocal stale edit.\n",
			"expectedMtimeMs": docOut.MtimeMs - 5000,
			"expectedContent": initialMD,
		},
	})
	if err != nil {
		t.Fatalf("app_sync_doc conflict check: %v", err)
	}
	var syncOut DocResult
	decodeStructured(t, syncRes, &syncOut)
	if !syncOut.Conflict || syncOut.Content != externalMD {
		t.Fatalf("expected conflict with external content preserved, got %+v", syncOut)
	}

	// 3. app_poll_doc rejects non-Markdown files and detects changes on valid Markdown files.
	badPollRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_poll_doc",
		Arguments: map[string]any{
			"path": nonMarkdownPath,
		},
	})
	if err == nil && !badPollRes.IsError {
		t.Fatalf("expected app_poll_doc to reject non-Markdown file %q", nonMarkdownPath)
	}

	pollRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_poll_doc",
		Arguments: map[string]any{
			"path":         docOut.Path,
			"knownMtimeMs": docOut.MtimeMs - 5000,
		},
	})
	if err != nil {
		t.Fatalf("app_poll_doc: %v", err)
	}
	var pollOut PollDocResult
	decodeStructured(t, pollRes, &pollOut)
	if !pollOut.Changed || pollOut.Content != externalMD {
		t.Fatalf("expected changed=true from poll, got %+v", pollOut)
	}

	// 4. app_audit_text runs with workspaceDir context and rejects non-Markdown paths.
	badAuditRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_audit_text",
		Arguments: map[string]any{
			"path": nonMarkdownPath,
		},
	})
	if err == nil && !badAuditRes.IsError {
		t.Fatalf("expected app_audit_text to reject non-Markdown path %q", nonMarkdownPath)
	}
	if !isBlockedSystemPath("/etc/passwd") || !isBlockedSystemPath("/Users/demo/.ssh/id_rsa") || !isBlockedSystemPath("/Users/demo/.aws/credentials") {
		t.Errorf("expected isBlockedSystemPath to block /etc/passwd, .ssh, and .aws paths")
	}
	if got := redactSecrets("failed with key=AIzaSyTestSecretKeyValue123456 and Bearer secretToken99"); strings.Contains(got, "AIzaSy") || strings.Contains(got, "secretToken99") {
		t.Errorf("redactSecrets leaked credentials: %q", got)
	}

	auditTextRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_audit_text",
		Arguments: map[string]any{
			"text":         "# Unsaved Draft\n\nPlain prose explains what the code does.\n",
			"workspaceDir": workDir,
			"docType":      "doc",
		},
	})
	if err != nil {
		t.Fatalf("app_audit_text: %v", err)
	}
	var auditTextOut AuditTextResult
	decodeStructured(t, auditTextRes, &auditTextOut)
	if auditTextOut.Audit == nil || auditTextOut.Metrics == nil {
		t.Fatalf("unexpected app_audit_text output: %+v", auditTextOut)
	}

	// 5. app_list_dir & app_read_image + MCP ResourceTemplate BlobResourceContents (including 1 MiB hero PNG)
	dirRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_list_dir",
		Arguments: map[string]any{"dir": workDir},
	})
	if err != nil {
		t.Fatalf("app_list_dir: %v", err)
	}
	if dirRes.IsError {
		t.Fatalf("app_list_dir failed: %+v", dirRes.Content)
	}

	imgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_read_image",
		Arguments: map[string]any{"path": "diagram.png", "docPath": docOut.Path},
	})
	if err != nil {
		t.Fatalf("app_read_image: %v", err)
	}
	var imgOut ReadImageResult
	decodeStructured(t, imgRes, &imgOut)
	if !strings.HasPrefix(imgOut.DataURL, "data:image/png;base64,") || !strings.HasPrefix(imgOut.ResourceURI, "speedgrapher://image?") {
		t.Errorf("unexpected image result: %+v", imgOut)
	}

	heroRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_read_image",
		Arguments: map[string]any{"path": "hero.png", "docPath": docOut.Path},
	})
	if err != nil {
		t.Fatalf("app_read_image hero.png: %v", err)
	}
	var heroOut ReadImageResult
	decodeStructured(t, heroRes, &heroOut)
	if heroOut.Size != int64(len(heroBytes)) || heroOut.DataURL != "" || !strings.HasPrefix(heroOut.ResourceURI, "speedgrapher://image?") {
		t.Errorf("expected hero.png >512KiB to return resourceUri without bloated inline dataUrl, got size=%d hasDataUrl=%v uri=%q", heroOut.Size, heroOut.DataURL != "", heroOut.ResourceURI)
	}

	// Read hero.png via the MCP ResourceTemplate as binary BlobResourceContents.
	blobRes, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: heroOut.ResourceURI})
	if err != nil {
		t.Fatalf("ReadResource(%q): %v", heroOut.ResourceURI, err)
	}
	if len(blobRes.Contents) != 1 || blobRes.Contents[0].MIMEType != "image/png" || len(blobRes.Contents[0].Blob) != len(heroBytes) {
		t.Errorf("unexpected BlobResourceContents for hero.png: %d items", len(blobRes.Contents))
	}

	// Explicit inline fallback still works when host lacks serverResources.
	heroInlineRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_read_image",
		Arguments: map[string]any{"path": "hero.png", "docPath": docOut.Path, "includeDataUrl": true},
	})
	if err != nil {
		t.Fatalf("app_read_image hero.png inline fallback: %v", err)
	}
	var heroInlineOut ReadImageResult
	decodeStructured(t, heroInlineRes, &heroInlineOut)
	if !strings.HasPrefix(heroInlineOut.DataURL, "data:image/png;base64,") {
		t.Errorf("expected inline fallback dataUrl for hero.png")
	}

	// Also verify Hugo ref named params and Hugo assets/ local image resolution.
	hugoRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(hugoRoot, "hugo.toml"), []byte("title = 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hugoRoot, "content", "posts", "part-1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hugoRoot, "assets", "images"), 0755); err != nil {
		t.Fatal(err)
	}
	part1Path := filepath.Join(hugoRoot, "content", "posts", "part-1", "index.md")
	if err := os.WriteFile(part1Path, []byte("# Part 1\n\nBody.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	assetImg := filepath.Join(hugoRoot, "assets", "images", "arch.png")
	if err := os.WriteFile(assetImg, pngBytes, 0644); err != nil {
		t.Fatal(err)
	}
	resolvedRef, err := normalizeTargetPath(`{{< ref path="/posts/part-1#setup" >}}`, part1Path, hugoRoot)
	if err != nil {
		t.Fatalf("normalizeTargetPath Hugo ref: %v", err)
	}
	canonPart1, _ := filepath.EvalSymlinks(part1Path)
	canonRef, _ := filepath.EvalSymlinks(resolvedRef)
	if canonRef != canonPart1 {
		t.Errorf("Hugo ref resolved to %q, want %q", canonRef, canonPart1)
	}
	assetDataURL, assetMime, _, err := readImageAsDataURL("/images/arch.png", part1Path, hugoRoot)
	if err != nil || assetMime != "image/png" || !strings.HasPrefix(assetDataURL, "data:image/png;base64,") {
		t.Errorf("Hugo assets image failed: mime=%q err=%v", assetMime, err)
	}
	if _, _, _, err := readImageAsDataURL("https://example.com/pic.png", part1Path, hugoRoot); err == nil {
		t.Errorf("expected remote https image to be rejected by local-only readImageAsDataURL")
	}

	bigImgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_read_image",
		Arguments: map[string]any{"path": "huge.png", "docPath": docOut.Path},
	})
	if err == nil && !bigImgRes.IsError {
		t.Fatalf("expected huge.png to fail maxImageBytes check")
	}

	// 6. 3-Layer Config Boundary: iframe credential writes are rejected; Layer 1 env auth + Layer 2 workspace overrides + Layer 3 UI prefs work.
	t.Setenv("GEMINI_API_KEY", "AIzaSyTestKeySecret12345")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")

	badCredRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_settings",
		Arguments: map[string]any{
			"apiKey": "AIzaSyForbiddenFromIframe99",
		},
	})
	if err == nil && !badCredRes.IsError {
		t.Fatalf("expected app_save_settings to reject API key writes from iframe")
	}

	saveRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_settings",
		Arguments: map[string]any{
			"workspaceDir": workDir,
			"workspace": map[string]any{
				"modelOverride": "gemini-4-hydrogen",
				"thinkingLevel": "LOW",
				"valeScope":     "project",
				"docType":       "doc",
				"keyword":       "tail sampling",
			},
			"ui": map[string]any{
				"studioMode":        "reviewer",
				"activeLenses":      []string{"heatmap", "slop"},
				"docType":           "doc",
				"keyword":           "tail sampling",
				"includeLineRanges": true,
			},
		},
	})
	if err != nil {
		t.Fatalf("app_save_settings: %v", err)
	}
	var saveOut SaveAppSettingsResult
	decodeStructured(t, saveRes, &saveOut)
	if !saveOut.AISettings.Configured || !saveOut.AISettings.HasAPIKey || saveOut.WorkspaceConfig.ModelOverride != "gemini-4-hydrogen" || saveOut.WorkspaceConfig.ValeScope != "local" {
		t.Fatalf("expected Layer 1 env auth + Layer 2 workspace override: %+v / %+v", saveOut.AISettings, saveOut.WorkspaceConfig)
	}

	stateRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_state: %v", err)
	}
	var stateOut AppStateResult
	decodeStructured(t, stateRes, &stateOut)
	if stateOut.UIState.StudioMode != "reviewer" || stateOut.UIState.Keyword != "tail sampling" {
		t.Errorf("unexpected restored UIState: %+v", stateOut.UIState)
	}

	// Verify logger never logs API keys and test app_ai_rewrite + app_tournament with stub HTTP transport.
	rt.ai.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rawBody, _ := io.ReadAll(req.Body)
			var payloadJSON map[string]any
			_ = json.Unmarshal(rawBody, &payloadJSON)
			var responseText string
			if strings.Contains(string(rawBody), "3-Angle Variant Tournament") {
				responseText = `{"angles":[{"id":"concise","label":"Sharp & Concise","rationale":"Tight","raw":"We cut tail latency 40%."},{"id":"story","label":"Storytelling & Voice","rationale":"Concrete","raw":"Tail sampling saved our p99."},{"id":"metrics","label":"Metrics & Technical Depth","rationale":"Quantified","raw":"Across 140 services, tail sampling cut volume 62%."}]}`
			} else {
				responseText = `{"proposals":[{"id":"b-1","newRaw":"Rewritten sentence.","summary":"Clearer phrasing"}]}`
			}
			body, _ := json.Marshal(map[string]any{
				"candidates": []map[string]any{
					{
						"finishReason": "STOP",
						"content": map[string]any{
							"parts": []map[string]any{{"text": responseText}},
						},
					},
				},
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(string(body))),
				Header:     make(http.Header),
			}, nil
		}),
	}

	rewriteRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_ai_rewrite",
		Arguments: map[string]any{
			"skill":       "readability",
			"instruction": "Tighten prose",
			"targetBlocks": []map[string]any{
				{"id": "b-1", "startLine": 3, "endLine": 3, "type": "paragraph", "raw": "Original sentence."},
			},
		},
	})
	if err != nil {
		t.Fatalf("app_ai_rewrite: %v", err)
	}
	var rewriteOut RewriteResult
	decodeStructured(t, rewriteRes, &rewriteOut)
	if len(rewriteOut.Proposals) != 1 || rewriteOut.Proposals[0].NewRaw != "Rewritten sentence." {
		t.Fatalf("unexpected rewrite output: %+v", rewriteOut)
	}

	tourneyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_tournament",
		Arguments: map[string]any{
			"passage": "Original sentence.",
		},
	})
	if err != nil {
		t.Fatalf("app_tournament: %v", err)
	}
	var tourneyOut TournamentResult
	decodeStructured(t, tourneyRes, &tourneyOut)
	if len(tourneyOut.Angles) != 3 {
		t.Fatalf("expected 3 tournament angles, got %+v", tourneyOut)
	}

	if logBytes, err := os.ReadFile(rt.logger.logPath); err == nil {
		if strings.Contains(string(logBytes), "AIzaSyTestKeySecret12345") {
			t.Errorf("API key leaked into server log")
		}
	}
}

func TestAuthStatusParityWithADCQuotaProject(t *testing.T) {
	ctx := context.Background()
	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	tmpDir := t.TempDir()
	adcPath := filepath.Join(tmpDir, "adc.json")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCP_PROJECT", "")
	t.Setenv("CLOUDSDK_CONFIG", tmpDir)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	// Valid ADC with quota_project_id: Settings status and runtime validator must match.
	validADC := `{"client_id":"cid","client_secret":"csec","refresh_token":"rtok","quota_project_id":"demo-studio-project"}`
	if err := os.WriteFile(adcPath, []byte(validADC), 0600); err != nil {
		t.Fatal(err)
	}

	stateRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_state: %v", err)
	}
	var stateOut AppStateResult
	decodeStructured(t, stateRes, &stateOut)
	if !stateOut.AISettings.Configured || stateOut.AISettings.AuthMode != "vertex" || stateOut.AISettings.Project != "demo-studio-project" {
		t.Fatalf("expected Settings to resolve ADC quota_project_id, got %+v", stateOut.AISettings)
	}

	aiSettings, err := rt.store.LoadAISettingsForWorkspace("")
	if err != nil {
		t.Fatal(err)
	}
	validated, err := rt.ai.validateConfigured(aiSettings)
	if err != nil {
		t.Fatalf("expected runtime validateConfigured to succeed identically: %v", err)
	}
	if validated.Project != stateOut.AISettings.Project || validated.AuthMode != stateOut.AISettings.AuthMode {
		t.Fatalf("Settings (%+v) and runtime (%+v) diverged", stateOut.AISettings, validated)
	}

	// Malformed ADC file: both Settings and runtime must report unconfigured.
	if err := os.WriteFile(adcPath, []byte(`{"client_id":"only"}`), 0600); err != nil {
		t.Fatal(err)
	}
	stateResBad, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_state (bad ADC): %v", err)
	}
	var stateOutBad AppStateResult
	decodeStructured(t, stateResBad, &stateOutBad)
	if stateOutBad.AISettings.Configured {
		t.Fatalf("expected malformed ADC to report Configured=false, got %+v", stateOutBad.AISettings)
	}
	if _, err := rt.ai.validateConfigured(aiSettings); err == nil {
		t.Fatalf("expected runtime validateConfigured to reject malformed ADC")
	}
}

func TestAppSyncDocSkipsWriteWhenUnchanged(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	t.Setenv("SPEEDGRAPHER_ALLOWED_ROOTS", workDir)
	docPath := filepath.Join(workDir, "index.md")
	initialMD := "# Idle Check\n\nPlain prose that should not be rewritten on idle sync.\n"
	if err := os.WriteFile(docPath, []byte(initialMD), 0644); err != nil {
		t.Fatal(err)
	}
	// Backdate mtime so any accidental os.WriteFile advances it unmistakably.
	oldTime := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(docPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()
	syncRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_sync_doc",
		Arguments: map[string]any{
			"path":            docPath,
			"workspaceDir":    workDir,
			"content":         initialMD,
			"expectedMtimeMs": float64(oldTime.UnixNano()) / 1e6,
			"expectedContent": initialMD,
		},
	})
	if err != nil {
		t.Fatalf("app_sync_doc unchanged: %v", err)
	}
	var syncOut DocResult
	decodeStructured(t, syncRes, &syncOut)
	if syncOut.Conflict {
		t.Fatalf("unexpected conflict on unchanged sync: %+v", syncOut)
	}
	st, err := os.Stat(docPath)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(oldTime) {
		t.Fatalf("expected mtime to stay %v when content is unchanged, got %v", oldTime, st.ModTime())
	}
}
