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
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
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

func setupTestMCPAppWithUI(t *testing.T, roots []*mcp.Root, valeBin string, advertiseUI bool) (*mcp.ClientSession, *runtimeApp, func()) {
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
		store:      store,
		logger:     NewLogger(dataDir),
		ai:         NewAIClient(store, NewLogger(dataDir), filepath.Join("..", ".."), nil),
		bind:       newBindRendezvous(),
	}
	rt.registerResource(server)
	rt.registerTools(server)

	ctx, cancel := context.WithCancel(context.Background())
	clientTransport, serverTransport := mcp.NewInMemoryTransports()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Run(ctx, serverTransport)
	}()

	caps := &mcp.ClientCapabilities{}
	if roots != nil {
		caps.RootsV2 = &mcp.RootCapabilities{}
	}
	if advertiseUI {
		caps.AddExtension(uiExtensionKey, map[string]any{})
	}
	clientOpts := &mcp.ClientOptions{Capabilities: caps}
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

func setupTestMCPApp(t *testing.T, roots []*mcp.Root, valeBin string) (*mcp.ClientSession, *runtimeApp, func()) {
	t.Helper()
	return setupTestMCPAppWithUI(t, roots, valeBin, true)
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
	if _, ok := contentUIMeta["csp"].(map[string]any); !ok {
		t.Errorf("ReadResource Contents[0].Meta[ui].csp missing: %+v", c.Meta)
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
	if hfc, ok := ep0["hideFloatingComposer"].(bool); !ok || !hfc {
		t.Errorf("entrypoint hideFloatingComposer = %v, want true", ep0["hideFloatingComposer"])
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

	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	// 1. Empty {} launch returns unbound state with zero LastWorkspace/$HOME fallback.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher {}: %v", err)
	}
	var openOut OpenResult
	decodeStructured(t, res, &openOut)
	if !openOut.NeedsWorkspace || openOut.WorkspaceDir != "" || openOut.Path != "" {
		t.Fatalf("expected unbound state on {}, got %+v", openOut)
	}

	// 2. Open explicit file in rootA with mode.
	res2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{"path": docInA, "workspace": rootA, "mode": "editor"},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher with path: %v", err)
	}
	var openOut2 OpenResult
	decodeStructured(t, res2, &openOut2)
	if openOut2.NeedsWorkspace || openOut2.Path != canonDocA || openOut2.Mode != "editor" || openOut2.WorkspaceDir != canonA {
		t.Fatalf("unexpected openOut2: %+v", openOut2)
	}

	// 3. Subsequent empty {} call STILL returns unbound state (stateless per request).
	res3, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("second open_speedgrapher {}: %v", err)
	}
	var openOut3 OpenResult
	decodeStructured(t, res3, &openOut3)
	if !openOut3.NeedsWorkspace || openOut3.WorkspaceDir != "" || openOut3.Path != "" {
		t.Fatalf("expected stateless unbound state on second {}, got %+v", openOut3)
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
		Arguments: map[string]any{"path": docPath, "workspace": workDir},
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
			"workspace":       workDir,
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
			"path":      nonMarkdownPath,
			"workspace": workDir,
		},
	})
	if err == nil && !badPollRes.IsError {
		t.Fatalf("expected app_poll_doc to reject non-Markdown file %q", nonMarkdownPath)
	}

	pollRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_poll_doc",
		Arguments: map[string]any{
			"path":         docOut.Path,
			"workspace":    workDir,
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
			"path":      nonMarkdownPath,
			"workspace": workDir,
		},
	})
	if err == nil && !badAuditRes.IsError {
		t.Fatalf("expected app_audit_text to reject non-Markdown path %q", nonMarkdownPath)
	}
	if !isBlockedSystemPath("/etc/passwd") || !isBlockedSystemPath("/Users/demo/.ssh/id_rsa") || !isBlockedSystemPath("/Users/demo/.aws/credentials") || !isBlockedSystemPath("/Users/demo/.azure/config") || !isBlockedSystemPath("/Users/demo/Library/Keychains/login.keychain") {
		t.Errorf("expected isBlockedSystemPath to block /etc/passwd, .ssh, .aws, .azure, and Keychains paths")
	}
	if got := redactSecrets("failed with key=AIzaSyTestSecretKeyValue123456 and Bearer secretToken99"); strings.Contains(got, "AIzaSy") || strings.Contains(got, "secretToken99") {
		t.Errorf("redactSecrets leaked credentials: %q", got)
	}

	auditTextRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_audit_text",
		Arguments: map[string]any{
			"text":      "# Unsaved Draft\n\nPlain prose explains what the code does.\n",
			"workspace": workDir,
			"docType":   "doc",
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
		Arguments: map[string]any{"dir": workDir, "workspace": workDir},
	})
	if err != nil {
		t.Fatalf("app_list_dir: %v", err)
	}
	if dirRes.IsError {
		t.Fatalf("app_list_dir failed: %+v", dirRes.Content)
	}

	imgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_read_image",
		Arguments: map[string]any{"path": "diagram.png", "docPath": docOut.Path, "workspace": workDir},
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
		Arguments: map[string]any{"path": "hero.png", "docPath": docOut.Path, "workspace": workDir},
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
		Arguments: map[string]any{"path": "hero.png", "docPath": docOut.Path, "workspace": workDir, "includeDataUrl": true},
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
		Arguments: map[string]any{"path": "huge.png", "docPath": docOut.Path, "workspace": workDir},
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
			"workspace": workDir,
			"workspaceConfig": map[string]any{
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
			if strings.Contains(string(rawBody), "3 genuinely contrasting editorial angles") {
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
			"workspace":   workDir,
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
	if len(rewriteOut.Proposals) != 1 || rewriteOut.Proposals[0].NewRaw != "Rewritten sentence." || rewriteOut.AuthMode != "apikey" {
		t.Fatalf("unexpected rewrite output: %+v", rewriteOut)
	}

	tourneyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_tournament",
		Arguments: map[string]any{
			"workspace": workDir,
			"passage":   "Original sentence.",
		},
	})
	if err != nil {
		t.Fatalf("app_tournament: %v", err)
	}
	var tourneyOut TournamentResult
	decodeStructured(t, tourneyRes, &tourneyOut)
	if len(tourneyOut.Angles) != 3 || tourneyOut.AuthMode != "apikey" {
		t.Fatalf("expected 3 tournament angles with apikey authMode, got %+v", tourneyOut)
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

	// Valid ADC with quota_project_id alone must NOT silently bypass first-launch setup when .env and explicit project are absent.
	validADC := `{"client_id":"cid","client_secret":"csec","refresh_token":"rtok","quota_project_id":"demo-studio-project"}`
	if err := os.WriteFile(adcPath, []byte(validADC), 0600); err != nil {
		t.Fatal(err)
	}

	stateResInit, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_state (initial): %v", err)
	}
	var stateOutInit AppStateResult
	decodeStructured(t, stateResInit, &stateOutInit)
	if stateOutInit.AISettings.Configured || stateOutInit.AISettings.Project != "" {
		t.Fatalf("expected ADC quota_project_id alone to stay unconfigured without explicit project, got %+v", stateOutInit.AISettings)
	}

	// Explicit enterprise config in .env + valid ADC: Settings status and runtime validator must match.
	cfgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_configure_enterprise_auth",
		Arguments: map[string]any{
			"project":  "demo-studio-project",
			"location": "global",
		},
	})
	if err != nil || cfgRes.IsError {
		t.Fatalf("app_configure_enterprise_auth: err=%v res=%+v", err, cfgRes)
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
		t.Fatalf("expected Settings to resolve explicit enterprise project + ADC, got %+v", stateOut.AISettings)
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
			"workspace":       workDir,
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

func TestUICapabilityGate(t *testing.T) {
	ctx := context.Background()
	nonUISession, _, cleanup := setupTestMCPAppWithUI(t, nil, "", false)
	defer cleanup()

	// Public model tool open_speedgrapher remains callable by non-UI (CLI) clients.
	openRes, err := nonUISession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{},
	})
	if err != nil || openRes.IsError {
		t.Fatalf("expected open_speedgrapher to succeed for non-UI client, got err=%v res=%+v", err, openRes)
	}

	// All app-only tools must reject clients that did not advertise io.modelcontextprotocol/ui.
	for _, toolName := range []string{
		"app_get_state",
		"app_get_settings",
		"app_save_settings",
		"app_list_dir",
		"app_open_doc",
		"app_create_doc",
		"app_sync_doc",
		"app_poll_doc",
		"app_audit_text",
		"app_vale_rules",
		"app_read_image",
		"app_ai_rewrite",
		"app_tournament",
		"app_wait_workspace_bind",
		"app_configure_enterprise_auth",
		"app_refresh_auth",
	} {
		res, callErr := nonUISession.CallTool(ctx, &mcp.CallToolParams{
			Name:      toolName,
			Arguments: map[string]any{},
		})
		if callErr == nil && !res.IsError {
			t.Errorf("expected %s to reject non-UI client", toolName)
		}
	}
}

func TestConnectWorkspaceBindTokenRendezvous(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsDir := t.TempDir()
	canonWS, _ := filepath.EvalSymlinks(wsDir)

	// 1. Wait-then-fulfill with instant wakeup.
	token1 := "bind_tok_alpha_123456"
	type waitOut struct {
		res *mcp.CallToolResult
		err error
	}
	ch := make(chan waitOut, 1)
	go func() {
		r, e := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "app_wait_workspace_bind",
			Arguments: map[string]any{
				"bind_token": token1,
				"timeout_ms": 5000,
			},
		})
		ch <- waitOut{res: r, err: e}
	}()

	time.Sleep(50 * time.Millisecond)
	openRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_speedgrapher",
		Arguments: map[string]any{
			"workspace":  wsDir,
			"bind_token": token1,
		},
	})
	if err != nil || openRes.IsError {
		t.Fatalf("open_speedgrapher fulfill failed: err=%v res=%+v", err, openRes)
	}

	got := <-ch
	if got.err != nil {
		t.Fatalf("app_wait_workspace_bind failed: %v", got.err)
	}
	var bindOut WaitWorkspaceBindResult
	decodeStructured(t, got.res, &bindOut)
	if !bindOut.Bound || bindOut.WorkspaceDir != canonWS || bindOut.State == nil || bindOut.State.NeedsWorkspace {
		t.Fatalf("unexpected bindOut: %+v", bindOut)
	}

	// Single-use: waiting again with token1 must not re-return the consumed slot.
	replayRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_wait_workspace_bind",
		Arguments: map[string]any{
			"bind_token": token1,
			"timeout_ms": 1000,
		},
	})
	if err != nil {
		t.Fatalf("replay wait failed: %v", err)
	}
	var replayOut WaitWorkspaceBindResult
	decodeStructured(t, replayRes, &replayOut)
	if replayOut.Bound {
		t.Fatalf("expected consumed token to be single-use, got bound=true")
	}

	// 2. Fulfill-then-wait returns immediately.
	token2 := "bind_tok_beta_987654"
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_speedgrapher",
		Arguments: map[string]any{
			"workspace":  wsDir,
			"bind_token": token2,
		},
	}); err != nil {
		t.Fatalf("fulfill token2: %v", err)
	}
	waitRes2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_wait_workspace_bind",
		Arguments: map[string]any{
			"bind_token": token2,
			"timeout_ms": 2000,
		},
	})
	if err != nil {
		t.Fatalf("wait token2: %v", err)
	}
	var bindOut2 WaitWorkspaceBindResult
	decodeStructured(t, waitRes2, &bindOut2)
	if !bindOut2.Bound || bindOut2.WorkspaceDir != canonWS {
		t.Fatalf("expected immediate bind on fulfill-then-wait, got %+v", bindOut2)
	}

	// 3. Invalid bind_token is rejected.
	badRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_wait_workspace_bind",
		Arguments: map[string]any{
			"bind_token": "bad tok!",
		},
	})
	if err == nil && !badRes.IsError {
		t.Fatalf("expected invalid bind_token to be rejected")
	}
}

func TestGitWorktreeDetectionAndLayer2RepoInheritance(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	baseDir := t.TempDir()
	primaryDir := filepath.Join(baseDir, "myrepo")
	linkedDir := filepath.Join(baseDir, "myrepo-linked")
	if err := os.MkdirAll(primaryDir, 0755); err != nil {
		t.Fatal(err)
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit(primaryDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(primaryDir, "README.md"), []byte("# Primary\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(primaryDir, "add", "README.md")
	runGit(primaryDir, "commit", "-m", "initial")
	runGit(primaryDir, "worktree", "add", "-b", "feat/worktree-test", linkedDir)

	// Primary checkout reports IsLinked=false.
	primRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{"workspace": primaryDir},
	})
	if err != nil {
		t.Fatalf("open primary: %v", err)
	}
	var primOut OpenResult
	decodeStructured(t, primRes, &primOut)
	if primOut.Worktree == nil || primOut.Worktree.IsLinked || primOut.Worktree.Repo != "myrepo" || primOut.Worktree.Branch != "main" {
		t.Fatalf("unexpected primary worktree info: %+v", primOut.Worktree)
	}

	// Save Layer 2 workspace override in primary checkout.
	saveRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_settings",
		Arguments: map[string]any{
			"workspace": primaryDir,
			"workspaceConfig": map[string]any{
				"modelOverride": "gemini-4-hydrogen",
				"keyword":       "worktree-inherited",
			},
		},
	})
	if err != nil || saveRes.IsError {
		t.Fatalf("save primary workspace settings failed: err=%v res=%+v", err, saveRes)
	}

	// Linked worktree reports IsLinked=true AND inherits Layer 2 config from primary repo!
	linkRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{"workspace": linkedDir},
	})
	if err != nil {
		t.Fatalf("app_get_state linked: %v", err)
	}
	var linkState AppStateResult
	decodeStructured(t, linkRes, &linkState)
	if linkState.Worktree == nil || !linkState.Worktree.IsLinked || linkState.Worktree.Repo != "myrepo" || linkState.Worktree.Branch != "feat/worktree-test" {
		t.Fatalf("unexpected linked worktree info: %+v", linkState.Worktree)
	}
	if linkState.WorkspaceConfig.Keyword != "worktree-inherited" || linkState.WorkspaceConfig.ModelOverride != "gemini-4-hydrogen" {
		t.Fatalf("expected linked worktree to inherit Layer 2 repo config, got %+v", linkState.WorkspaceConfig)
	}
}

func TestLayer1DotEnvOpenEnvAndPreferencesPath(t *testing.T) {
	ctx := context.Background()
	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCP_PROJECT", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing-adc.json"))

	// 1. app_configure_enterprise_auth writes ${PLUGIN_DATA}/.env with mode 0600 and reloads in-process.
	cfgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_configure_enterprise_auth",
		Arguments: map[string]any{
			"project":  "demo-enterprise-proj",
			"location": "global",
		},
	})
	if err != nil {
		t.Fatalf("app_configure_enterprise_auth: %v", err)
	}
	var cfgOut SettingsOutput
	decodeStructured(t, cfgRes, &cfgOut)
	wantEnvPath := filepath.Join(rt.cfg.DataDir, ".env")
	if !cfgOut.Saved || !cfgOut.EnvExists || cfgOut.EnvPath != wantEnvPath || cfgOut.Auth.Project != "demo-enterprise-proj" {
		t.Fatalf("unexpected app_configure_enterprise_auth output: %+v", cfgOut)
	}
	st, err := os.Stat(wantEnvPath)
	if err != nil {
		t.Fatalf("stat .env: %v", err)
	}
	if st.Mode().Perm() != 0600 {
		t.Errorf(".env mode = %o, want 0600", st.Mode().Perm())
	}

	// 1b. app_refresh_auth with expected_backend="gemini_api" fails fast when .env is configured for enterprise.
	mismatchRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_refresh_auth",
		Arguments: map[string]any{
			"expected_backend": "gemini_api",
		},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth mismatch: %v", err)
	}
	var mismatchOut AuthProbeResult
	decodeStructured(t, mismatchRes, &mismatchOut)
	if mismatchOut.OK || mismatchOut.Backend != "gemini_enterprise" {
		t.Fatalf("expected backend mismatch failure, got %+v", mismatchOut)
	}

	// 2. Writing GOOGLE_GENAI_USE_ENTERPRISE=false + GEMINI_API_KEY into ${PLUGIN_DATA}/.env hot-reloads via app_refresh_auth.
	rt.ai.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"models":[{"name":"models/gemini-4-hydrogen"}]}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	if err := os.WriteFile(wantEnvPath, []byte("GOOGLE_GENAI_USE_ENTERPRISE=false\nGEMINI_API_KEY=AIzaSyFromDotEnv123456\n"), 0600); err != nil {
		t.Fatal(err)
	}
	refreshRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_refresh_auth",
		Arguments: map[string]any{
			"expected_backend": "gemini_api",
		},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth api key: %v", err)
	}
	var refreshOut AuthProbeResult
	decodeStructured(t, refreshRes, &refreshOut)
	if !refreshOut.OK || refreshOut.Backend != "gemini_api" || !refreshOut.AISettings.Configured {
		t.Fatalf("expected successful gemini_api probe, got %+v", refreshOut)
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
	if !stateOut.AISettings.Configured || stateOut.AISettings.EnvPath != wantEnvPath || stateOut.AISettings.Backend != "gemini_api" {
		t.Fatalf("expected Layer 1 auth from .env, got %+v", stateOut.AISettings)
	}
	if !stateOut.EnvExists || stateOut.EnvPath != wantEnvPath || !stateOut.Auth.Configured || stateOut.Auth.Backend != "gemini_api" {
		t.Fatalf("expected app_get_state to include enriched env_path/env_exists/auth, got %+v", stateOut)
	}
	if !stateOut.NeedsWorkspace {
		t.Errorf("expected NeedsWorkspace=true when workspace is omitted in app_get_state")
	}

	// 3. ${PLUGIN_DATA}/.env is strictly the single source of truth: ambient process env does NOT override .env.
	t.Setenv("GEMINI_API_KEY", "AIzaSyFromProcessEnv999")
	stateRes2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_state (ambient env ignored when .env exists): %v", err)
	}
	var stateOut2 AppStateResult
	decodeStructured(t, stateRes2, &stateOut2)
	if stateOut2.AISettings.CredentialSource != wantEnvPath || stateOut2.AISettings.APIKeyMask != "••••3456" {
		t.Fatalf("expected .env single-source-of-truth over ambient env, got source=%q mask=%q", stateOut2.AISettings.CredentialSource, stateOut2.AISettings.APIKeyMask)
	}

	// 4. Layer 3 preferences persist to ${PLUGIN_DATA}/preferences.json (including when UI injects workspace: "").
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_settings",
		Arguments: map[string]any{
			"workspace": "",
			"ui": map[string]any{
				"studioMode": "editor",
				"themeMode":  "dark",
			},
		},
	}); err != nil || res.IsError {
		t.Fatalf("app_save_settings UI-only: err=%v res=%+v", err, res)
	}
	prefsPath := filepath.Join(rt.cfg.DataDir, "preferences.json")
	if _, err := os.Stat(prefsPath); err != nil {
		t.Fatalf("expected Layer 3 preferences at %s: %v", prefsPath, err)
	}
}

func TestPathConfinementAndSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	boundWS := t.TempDir()
	outsideWS := t.TempDir()
	outsideDoc := filepath.Join(outsideWS, "secret.md")
	if err := os.WriteFile(outsideDoc, []byte("# Secret\n"), 0644); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(boundWS, "escape.md")
	if err := os.Symlink(outsideDoc, escapeLink); err != nil {
		t.Skipf("symlink creation unsupported: %v", err)
	}

	// Direct outside path rejected.
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_open_doc",
		Arguments: map[string]any{"path": outsideDoc, "workspace": boundWS},
	}); err == nil && !res.IsError {
		t.Fatalf("expected app_open_doc to block path outside bound workspace")
	}

	// Symlink escaping bound workspace rejected.
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_open_doc",
		Arguments: map[string]any{"path": escapeLink, "workspace": boundWS},
	}); err == nil && !res.IsError {
		t.Fatalf("expected app_open_doc to block symlink escaping bound workspace")
	}

	// Listing outside directory rejected.
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_list_dir",
		Arguments: map[string]any{"dir": outsideWS, "workspace": boundWS},
	}); err == nil && !res.IsError {
		t.Fatalf("expected app_list_dir to block directory outside bound workspace")
	}

	// Creating doc inside symlinked dir escaping bound workspace rejected.
	escapeDir := filepath.Join(boundWS, "escapedir")
	if err := os.Symlink(outsideWS, escapeDir); err == nil {
		if res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "app_create_doc",
			Arguments: map[string]any{"filename": "new.md", "dir": escapeDir, "workspace": boundWS},
		}); err == nil && !res.IsError {
			t.Fatalf("expected app_create_doc to block symlinked directory escaping bound workspace")
		}
	}
}

func TestAppAuthToolsGetSettingsConfigureAndProbe(t *testing.T) {
	ctx := context.Background()
	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	t.Setenv("GEMINI_API_KEY", "AIzaSyAmbientShouldNotPassProbe12345")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCP_PROJECT", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing-adc.json"))

	wantEnvPath := filepath.Join(rt.cfg.DataDir, ".env")

	// 1. app_get_settings reports env_exists=false before .env is created.
	getRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_settings",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_settings: %v", err)
	}
	var settingsOut SettingsOutput
	decodeStructured(t, getRes, &settingsOut)
	if settingsOut.EnvExists || settingsOut.EnvPath != wantEnvPath {
		t.Fatalf("expected env_exists=false and env_path=%q, got %+v", wantEnvPath, settingsOut)
	}

	// 2. app_refresh_auth fails fast unconditionally when ${PLUGIN_DATA}/.env is missing.
	missingRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_refresh_auth",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth (missing .env): %v", err)
	}
	var missingOut AuthProbeResult
	decodeStructured(t, missingRes, &missingOut)
	if missingOut.OK || missingOut.EnvExists || missingOut.EnvPath != wantEnvPath {
		t.Fatalf("expected fail-fast when .env is missing, got %+v", missingOut)
	}

	// 3. app_configure_enterprise_auth rejects invalid workspace before mutating .env.
	badWSRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_configure_enterprise_auth",
		Arguments: map[string]any{
			"workspace": "/etc/passwd",
			"project":   "valid-proj-id",
			"location":  "global",
		},
	})
	if err == nil && !badWSRes.IsError {
		t.Fatalf("expected app_configure_enterprise_auth to reject invalid workspace")
	}
	if _, statErr := os.Stat(wantEnvPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .env not to be written when workspace validation fails")
	}

	// 4. Configure injectable AuthProbe and verify save + app_get_settings + probe success + secret redaction.
	probeCalls := 0
	var probeErr error
	rt.ai.authProbe = func(_ context.Context, summary AISettingsSummary, settings AISettings) error {
		probeCalls++
		return probeErr
	}

	validWS := t.TempDir()
	cfgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_configure_enterprise_auth",
		Arguments: map[string]any{
			"workspace": validWS,
			"project":   "demo-enterprise-proj",
			"location":  "us-central1",
		},
	})
	if err != nil {
		t.Fatalf("app_configure_enterprise_auth: %v", err)
	}
	var cfgOut SettingsOutput
	decodeStructured(t, cfgRes, &cfgOut)
	if !cfgOut.Saved || !cfgOut.EnvExists || cfgOut.Auth.Project != "demo-enterprise-proj" || cfgOut.Auth.Location != "us-central1" {
		t.Fatalf("unexpected SettingsOutput from configure: %+v", cfgOut)
	}
	if probeCalls != 0 {
		t.Fatalf("app_configure_enterprise_auth must save only without probing, got %d probe calls", probeCalls)
	}

	// app_get_settings reflects newly saved .env.
	getRes2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_settings",
		Arguments: map[string]any{"workspace": validWS},
	})
	if err != nil {
		t.Fatalf("app_get_settings after configure: %v", err)
	}
	var settingsOut2 SettingsOutput
	decodeStructured(t, getRes2, &settingsOut2)
	if !settingsOut2.EnvExists || settingsOut2.Auth.Project != "demo-enterprise-proj" || settingsOut2.Auth.Location != "us-central1" {
		t.Fatalf("unexpected app_get_settings after configure: %+v", settingsOut2)
	}

	// Write API key .env and run injectable probe success.
	const secretKey = "custom-raw-secret-key-987654"
	if err := os.WriteFile(wantEnvPath, []byte("GOOGLE_GENAI_USE_ENTERPRISE=false\nGEMINI_API_KEY="+secretKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	okRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_refresh_auth",
		Arguments: map[string]any{
			"workspace":        validWS,
			"expected_backend": "gemini_api",
		},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth success: %v", err)
	}
	var okOut AuthProbeResult
	decodeStructured(t, okRes, &okOut)
	if !okOut.OK || okOut.Backend != "gemini_api" || !okOut.EnvExists || !okOut.Auth.Configured || probeCalls != 1 {
		t.Fatalf("expected injectable probe success (calls=%d), got %+v", probeCalls, okOut)
	}

	// Injectable probe failure must redact settings.APIKey, Bearer tokens, and AIza... keys.
	probeErr = fmt.Errorf("upstream rejected %s with Bearer superSecretBearer99 and AIzaShortKey123", secretKey)
	failRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_refresh_auth",
		Arguments: map[string]any{
			"workspace":        validWS,
			"expected_backend": "gemini_api",
		},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth failure: %v", err)
	}
	var failOut AuthProbeResult
	decodeStructured(t, failRes, &failOut)
	if failOut.OK {
		t.Fatalf("expected probe failure, got %+v", failOut)
	}
	for _, leak := range []string{secretKey, "superSecretBearer99", "AIzaShortKey123"} {
		if strings.Contains(failOut.Message, leak) {
			t.Errorf("app_refresh_auth leaked secret %q in message: %q", leak, failOut.Message)
		}
	}
	if !strings.Contains(failOut.Message, "[REDACTED]") {
		t.Errorf("expected [REDACTED] marker in probe error message, got %q", failOut.Message)
	}
}
