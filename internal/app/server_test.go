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
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/danicat/mcp-app-kit/auth"
	"github.com/danicat/mcp-app-kit/auth/gemini"
	"github.com/danicat/mcp-app-kit/bind"
	"github.com/danicat/mcp-app-kit/drafts"
	"github.com/danicat/mcp-app-kit/mcpui"
	"github.com/danicat/mcp-app-kit/scratch"
	"github.com/danicat/mcp-app-kit/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/genai"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func createFakeVale(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	fakeVale := filepath.Join(tmpDir, "fake-vale")
	if runtime.GOOS == "windows" {
		fakeVale += ".bat"
		if err := os.WriteFile(fakeVale, []byte("@echo {}\n"), 0755); err != nil {
			t.Fatalf("failed to write fake vale: %v", err)
		}
	} else {
		if err := os.WriteFile(fakeVale, []byte("#!/bin/sh\necho \"{}\"\n"), 0755); err != nil {
			t.Fatalf("failed to write fake vale: %v", err)
		}
	}
	return fakeVale
}

func isolateAppTestEnv(t *testing.T, dataDir string) {
	t.Helper()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("CLOUDSDK_CONFIG", filepath.Join(fakeHome, ".config", "gcloud"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(fakeHome, "missing-adc.json"))
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GCP_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_LOCATION", "")
	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "")
	t.Setenv("GOOGLE_GENAI_USE_ENTERPRISE", "")
	t.Setenv("PLUGIN_DATA", dataDir)
	t.Setenv("SPEEDGRAPHER_DATA_DIR", dataDir)
	t.Setenv(EnvAllowedRoots, "")
}

func newHermeticBlockHTTPClient() *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("hermetic test guard: blocked unexpected outbound HTTP request to %s", req.URL.String())
		}),
	}
}

func setupTestMCPAppWithUI(t *testing.T, roots []*mcp.Root, valeBin string, advertiseUI bool, geminiOpts ...gemini.Option) (*mcp.ClientSession, *runtimeApp, func()) {
	t.Helper()
	if valeBin == "" {
		valeBin = createFakeVale(t)
	}
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	isolateAppTestEnv(t, dataDir)

	server := mcp.NewServer(&mcp.Implementation{Name: "speedgrapher-test", Version: "test"}, nil)
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if len(geminiOpts) == 0 {
		geminiOpts = []gemini.Option{gemini.WithHTTPClient(newHermeticBlockHTTPClient())}
	}
	provider := gemini.NewProvider(geminiOpts...)
	authStore, err := NewAuthStore(dataDir, provider)
	if err != nil {
		t.Fatalf("NewAuthStore: %v", err)
	}
	logger := NewLogger(dataDir)
	pluginRoot := filepath.Join("..", "..")
	guard, err := newPathGuardWithPluginRoot(nil, pluginRoot)
	if err != nil {
		t.Fatalf("newPathGuardWithPluginRoot: %v", err)
	}
	scratchStore, err := scratch.NewStore(scratch.Options{
		DataDir:   dataDir,
		AppScheme: "speedgrapher",
		Guard:     guard,
	})
	if err != nil {
		t.Fatalf("scratch.NewStore: %v", err)
	}
	settingsStore, err := settings.NewStore(settings.Options{
		AppName:    "speedgrapher",
		DataDir:    dataDir,
		PluginRoot: pluginRoot,
		Defaults:   defaultSettingsMap(),
	})
	if err != nil {
		t.Fatalf("settings.NewStore: %v", err)
	}
	draftsStore, err := drafts.NewStore(drafts.Options{
		AppName:    "speedgrapher",
		DataDir:    dataDir,
		PluginRoot: pluginRoot,
	})
	if err != nil {
		t.Fatalf("drafts.NewStore: %v", err)
	}
	rt := &runtimeApp{
		cfg: Config{
			DataDir:       dataDir,
			WorkspaceDir:  wsDir,
			PluginRoot:    pluginRoot,
			ValeBinPath:   valeBin,
			GeminiOptions: geminiOpts,
		},
		store:     store,
		settings:  settingsStore,
		scratch:   scratchStore,
		drafts:    draftsStore,
		authStore: authStore,
		provider:  provider,
		logger:    logger,
		ai:        NewAIClient(authStore, provider, store, logger, pluginRoot),
		bind: bind.NewStoreWithValidator(bind.Options{
			TTL:        bind.DefaultTTL,
			MaxEntries: 64,
		}, bind.RejectScratchWorkspace(scratchStore.BaseDir(), func(b boundWorkspace) string { return b.WorkspaceDir })),
	}
	if err := rt.registerResource(server); err != nil {
		t.Fatalf("registerResource: %v", err)
	}
	if err := rt.registerTools(server); err != nil {
		t.Fatalf("registerTools: %v", err)
	}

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
		caps.AddExtension(mcpui.UIExtensionID, map[string]any{})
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

func setupTestMCPApp(t *testing.T, roots []*mcp.Root, valeBin string, geminiOpts ...gemini.Option) (*mcp.ClientSession, *runtimeApp, func()) {
	t.Helper()
	return setupTestMCPAppWithUI(t, roots, valeBin, true, geminiOpts...)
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
	openUI, _ := openTool.Meta["ui"].(map[string]any)
	if uri, _ := openUI["resourceUri"].(string); uri != AppResourceURI {
		t.Errorf("open_speedgrapher _meta[ui].resourceUri = %q, want %q", uri, AppResourceURI)
	}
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

	// 6. 3-Layer Config Boundary: iframe credential writes are rejected; Layer 1 .env auth + Layer 2 workspace overrides + Layer 3 UI prefs work.
	if err := os.WriteFile(rt.authStore.EnvPath(), []byte("GOOGLE_GENAI_USE_ENTERPRISE=false\nGEMINI_API_KEY=AIzaSyTestKeySecret12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	badCredRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action": "set",
			"apiKey": "AIzaSyForbiddenFromIframe99",
		},
	})
	if err == nil && !badCredRes.IsError {
		t.Fatalf("expected speedgrapher_config to reject API key writes")
	}

	saveRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "set",
			"workspace": workDir,
			"workspaceConfig": map[string]any{
				"modelOverride": "fake-model-alpha",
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
		t.Fatalf("speedgrapher_config: %v", err)
	}
	var saveOut SpeedgrapherConfigResult
	decodeStructured(t, saveRes, &saveOut)
	if !saveOut.AISettings.Configured || !saveOut.AISettings.HasAPIKey || saveOut.WorkspaceConfig.ModelOverride != "fake-model-alpha" || saveOut.WorkspaceConfig.ValeScope != "local" {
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
	stubClient := &http.Client{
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
							"role":  "model",
							"parts": []map[string]any{{"text": responseText}},
						},
					},
				},
			})
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(string(body))),
				Header:     hdr,
			}, nil
		}),
	}
	rt.provider = gemini.NewProvider(gemini.WithHTTPClient(stubClient))
	rt.ai.provider = rt.provider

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
	if err := os.WriteFile(adcPath, []byte(validADC), 0o600); err != nil {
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
	if stateOutInit.AISettings.Configured || stateOutInit.AISettings.Project != "" || stateOutInit.Auth.Backend != auth.BackendNone {
		t.Fatalf("expected ADC quota_project_id alone to stay unconfigured without explicit project, got %+v", stateOutInit.AISettings)
	}

	// Explicit enterprise config in .env: Settings status and runtime validator must match.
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
	if !stateOut.AISettings.Configured || stateOut.AISettings.AuthMode != "vertex" || stateOut.AISettings.Project != "demo-studio-project" || stateOut.Auth.Backend != auth.BackendEnterprise {
		t.Fatalf("expected Settings to resolve explicit enterprise project, got %+v / %+v", stateOut.AISettings, stateOut.Auth)
	}

	_, validated, err := rt.ai.resolveConfig("")
	if err != nil {
		t.Fatalf("expected runtime resolveConfig to succeed identically: %v", err)
	}
	if validated.Project != stateOut.AISettings.Project || validated.AuthMode != stateOut.AISettings.AuthMode {
		t.Fatalf("Settings (%+v) and runtime (%+v) diverged", stateOut.AISettings, validated)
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
		"app_save_scratch",
		"app_test_model",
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
	token1 := "bind_tok_alpha_1234567890"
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
	token2 := "bind_tok_beta_9876543210"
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
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "set",
			"workspace": primaryDir,
			"workspaceConfig": map[string]any{
				"modelOverride": "fake-model-alpha",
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
	if linkState.WorkspaceConfig.Keyword != "worktree-inherited" || linkState.WorkspaceConfig.ModelOverride != "fake-model-alpha" {
		t.Fatalf("expected linked worktree to inherit Layer 2 repo config, got %+v", linkState.WorkspaceConfig)
	}
}

func TestLayer1DotEnvOpenEnvAndPreferencesPath(t *testing.T) {
	ctx := context.Background()
	stubHTTP := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"models":[{"name":"models/fake-model-alpha"}]}`)),
				Header:     hdr,
			}, nil
		}),
	}
	session, rt, cleanup := setupTestMCPApp(t, nil, "", gemini.WithHTTPClient(stubHTTP))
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
	var cfgOut auth.SettingsPayload
	decodeStructured(t, cfgRes, &cfgOut)
	wantEnvPath := filepath.Join(rt.cfg.DataDir, ".env")
	if !cfgOut.EnvExists || cfgOut.EnvPath != wantEnvPath || cfgOut.Auth.Project != "demo-enterprise-proj" || cfgOut.Auth.Backend != auth.BackendEnterprise {
		t.Fatalf("unexpected app_configure_enterprise_auth output: %+v", cfgOut)
	}
	st, err := os.Stat(wantEnvPath)
	if err != nil {
		t.Fatalf("stat .env: %v", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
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
	if !mismatchRes.IsError {
		t.Fatalf("expected backend mismatch failure, got %+v", mismatchRes)
	}

	// 2. Writing GOOGLE_GENAI_USE_ENTERPRISE=false + GEMINI_API_KEY into ${PLUGIN_DATA}/.env hot-reloads via app_refresh_auth.
	if err := os.WriteFile(wantEnvPath, []byte("GOOGLE_GENAI_USE_ENTERPRISE=false\nGEMINI_API_KEY=AIzaSyFromDotEnv123456\n"), 0o600); err != nil {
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
	var refreshOut auth.SettingsPayload
	decodeStructured(t, refreshRes, &refreshOut)
	if !refreshOut.Auth.Configured || refreshOut.Auth.Backend != auth.BackendAPIKey || !refreshOut.EnvExists {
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
	if !stateOut.EnvExists || stateOut.EnvPath != wantEnvPath || !stateOut.Auth.Configured || stateOut.Auth.Backend != auth.BackendAPIKey {
		t.Fatalf("expected app_get_state to include enriched env_path/env_exists/auth, got %+v", stateOut)
	}
	if !stateOut.NeedsWorkspace {
		t.Errorf("expected NeedsWorkspace=true when workspace is omitted in app_get_state")
	}

	// 3. ${PLUGIN_DATA}/.env is strictly the single source of truth: ambient process env does NOT override .env.
	t.Setenv("GEMINI_API_KEY", "AIzaSyFromProcessEnv999")
	if gotKey := rt.authStore.Snapshot().Get(auth.EnvGeminiAPIKey); gotKey != "AIzaSyFromDotEnv123456" {
		t.Fatalf("expected .env single-source-of-truth over ambient env, got different key")
	}

	// 4. Layer 3 preferences persist to ${PLUGIN_DATA}/preferences.json (including when UI injects workspace: "").
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "set",
			"workspace": "",
			"ui": map[string]any{
				"studioMode": "editor",
				"themeMode":  "dark",
			},
		},
	}); err != nil || res.IsError {
		t.Fatalf("speedgrapher_config UI-only: err=%v res=%+v", err, res)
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
	probeCalls := 0
	var probeErr error
	session, rt, cleanup := setupTestMCPApp(t, nil, "", gemini.WithProbeFunc(func(_ context.Context, _ *genai.Client) error {
		probeCalls++
		return probeErr
	}))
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
	var settingsOut auth.SettingsPayload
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
	if !missingRes.IsError {
		t.Fatalf("expected fail-fast error when .env is missing, got %+v", missingRes)
	}

	// 3. app_configure_enterprise_auth saves without probing.
	cfgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_configure_enterprise_auth",
		Arguments: map[string]any{
			"project":  "demo-enterprise-proj",
			"location": "us-central1",
		},
	})
	if err != nil {
		t.Fatalf("app_configure_enterprise_auth: %v", err)
	}
	var cfgOut auth.SettingsPayload
	decodeStructured(t, cfgRes, &cfgOut)
	if !cfgOut.EnvExists || cfgOut.Auth.Project != "demo-enterprise-proj" || cfgOut.Auth.Location != "us-central1" {
		t.Fatalf("unexpected SettingsPayload from configure: %+v", cfgOut)
	}
	if probeCalls != 0 {
		t.Fatalf("app_configure_enterprise_auth must save only without probing, got %d probe calls", probeCalls)
	}

	// app_get_settings reflects newly saved .env.
	getRes2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_settings",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_settings after configure: %v", err)
	}
	var settingsOut2 auth.SettingsPayload
	decodeStructured(t, getRes2, &settingsOut2)
	if !settingsOut2.EnvExists || settingsOut2.Auth.Project != "demo-enterprise-proj" || settingsOut2.Auth.Location != "us-central1" {
		t.Fatalf("unexpected app_get_settings after configure: %+v", settingsOut2)
	}

	// 4. Write API key .env and run injectable probe success.
	const secretKey = "custom-raw-secret-key-987654"
	if err := os.WriteFile(wantEnvPath, []byte("GOOGLE_GENAI_USE_ENTERPRISE=false\nGEMINI_API_KEY="+secretKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	okRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_refresh_auth",
		Arguments: map[string]any{
			"expected_backend": "gemini_api",
		},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth success: %v", err)
	}
	var okOut auth.SettingsPayload
	decodeStructured(t, okRes, &okOut)
	if !okOut.EnvExists || !okOut.Auth.Configured || okOut.Auth.Backend != auth.BackendAPIKey || probeCalls != 1 {
		t.Fatalf("expected injectable probe success (calls=%d), got %+v", probeCalls, okOut)
	}

	// 5. Injectable probe failure returns a clean secret-free category error (never echoes raw secrets).
	probeErr = fmt.Errorf("upstream rejected %s with Bearer superSecretBearer99 and AIzaShortKey123", secretKey)
	failRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_refresh_auth",
		Arguments: map[string]any{
			"expected_backend": "gemini_api",
		},
	})
	if err != nil {
		t.Fatalf("app_refresh_auth failure: %v", err)
	}
	if !failRes.IsError {
		t.Fatalf("expected probe failure IsError=true, got %+v", failRes)
	}
	var errMsg string
	for _, c := range failRes.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			errMsg += tc.Text
		}
	}
	for _, leak := range []string{secretKey, "superSecretBearer99", "AIzaShortKey123"} {
		if strings.Contains(errMsg, leak) {
			t.Errorf("app_refresh_auth leaked secret %q in message: %q", leak, errMsg)
		}
	}
}

func TestUnboundHomeReadWriteAndConfinement(t *testing.T) {
	ctx := context.Background()
	tmpHome := t.TempDir()
	setTestHomeDir(t, tmpHome)
	t.Setenv(EnvAllowedRoots, "")

	canonHome, err := filepath.EvalSymlinks(tmpHome)
	if err != nil {
		canonHome = filepath.Clean(tmpHome)
	}

	notesDir := filepath.Join(tmpHome, "Notes")
	if err := os.MkdirAll(notesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pluginRoot := filepath.Join(tmpHome, "plugin-install")
	if err := os.MkdirAll(pluginRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	pluginDoc := filepath.Join(pluginRoot, "README.md")
	if err := os.WriteFile(pluginDoc, []byte("# Plugin Docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	outsideDir := t.TempDir()
	outsideDoc := filepath.Join(outsideDir, "outside.md")
	if err := os.WriteFile(outsideDoc, []byte("# Outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()
	setTestHomeDir(t, tmpHome)
	t.Setenv(EnvAllowedRoots, "")
	rt.cfg.PluginRoot = pluginRoot

	// 1. Unbound app_list_dir with empty workspace and empty dir defaults to $HOME and blocks parentDir above $HOME.
	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_list_dir",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("unbound app_list_dir {}: %v", err)
	}
	var listOut map[string]any
	decodeStructured(t, listRes, &listOut)
	if listOut["currentDir"] != canonHome {
		t.Fatalf("unbound app_list_dir currentDir = %v, want %q", listOut["currentDir"], canonHome)
	}
	if parent, _ := listOut["parentDir"].(string); parent != "" {
		t.Fatalf("expected empty parentDir at $HOME root, got %q", parent)
	}

	// Navigating above $HOME must be rejected when unbound.
	if above := filepath.Dir(canonHome); above != canonHome {
		aboveRes, callErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "app_list_dir",
			Arguments: map[string]any{"dir": above},
		})
		if callErr == nil && !aboveRes.IsError {
			t.Fatalf("expected app_list_dir above $HOME (%q) to be rejected", above)
		}
	}

	// 2. Unbound app_create_doc inside $HOME writes real file and returns canonical path.
	createRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_create_doc",
		Arguments: map[string]any{
			"filename": "standup.md",
			"dir":      notesDir,
			"content":  "# Standup\n\nInitial notes.\n",
		},
	})
	if err != nil {
		t.Fatalf("unbound app_create_doc: %v", err)
	}
	var created DocResult
	decodeStructured(t, createRes, &created)
	wantPath := filepath.Join(canonHome, "Notes", "standup.md")
	if created.Path != wantPath {
		t.Fatalf("unbound app_create_doc path = %q, want %q", created.Path, wantPath)
	}

	// 3. Unbound app_open_doc & app_sync_doc inside $HOME succeed.
	openRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_open_doc",
		Arguments: map[string]any{"path": created.Path},
	})
	if err != nil {
		t.Fatalf("unbound app_open_doc: %v", err)
	}
	var opened DocResult
	decodeStructured(t, openRes, &opened)
	if opened.Path != wantPath || opened.Content != "# Standup\n\nInitial notes.\n" {
		t.Fatalf("unexpected unbound app_open_doc output: %+v", opened)
	}

	updatedMD := "# Standup\n\nUpdated notes.\n"
	syncRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_sync_doc",
		Arguments: map[string]any{
			"path":    created.Path,
			"content": updatedMD,
		},
	})
	if err != nil {
		t.Fatalf("unbound app_sync_doc: %v", err)
	}
	var synced DocResult
	decodeStructured(t, syncRes, &synced)
	if synced.Path != wantPath || synced.Content != updatedMD {
		t.Fatalf("unexpected unbound app_sync_doc output: %+v", synced)
	}
	diskBytes, err := os.ReadFile(wantPath)
	if err != nil || string(diskBytes) != updatedMD {
		t.Fatalf("disk content mismatch after unbound sync: err=%v got=%q", err, string(diskBytes))
	}

	// 4. Paths outside $HOME are rejected in unbound mode.
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"app_list_dir", map[string]any{"dir": outsideDir}},
		{"app_open_doc", map[string]any{"path": outsideDoc}},
		{"app_create_doc", map[string]any{"filename": "nope.md", "dir": outsideDir, "content": "# No\n"}},
		{"app_sync_doc", map[string]any{"path": outsideDoc, "content": "# Nope\n"}},
	} {
		res, callErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      tc.tool,
			Arguments: tc.args,
		})
		if callErr == nil && !res.IsError {
			t.Errorf("expected unbound %s outside $HOME to be rejected", tc.tool)
		}
	}

	// 5. PluginRoot read-only protection: reads allowed, writes rejected.
	pluginOpenRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_open_doc",
		Arguments: map[string]any{"path": pluginDoc},
	})
	if err != nil || pluginOpenRes.IsError {
		t.Fatalf("expected unbound read inside PluginRoot to succeed, got err=%v res=%+v", err, pluginOpenRes)
	}
	if res, callErr := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_sync_doc",
		Arguments: map[string]any{"path": pluginDoc, "content": "# Tampered\n"},
	}); callErr == nil && !res.IsError {
		t.Fatalf("expected unbound app_sync_doc inside PluginRoot to be rejected")
	}
	if res, callErr := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_create_doc",
		Arguments: map[string]any{"filename": "tamper.md", "dir": pluginRoot, "content": "# Tamper\n"},
	}); callErr == nil && !res.IsError {
		t.Fatalf("expected unbound app_create_doc inside PluginRoot to be rejected")
	}
}

func TestConnectWorkspaceBindErrorRejection(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	const reason = "No active workspace is attached to this conversation."

	// 1. Wait-then-reject wakes up immediately with structured rejection (not an MCP tool error).
	token1 := "bind_rej_alpha_1234567890"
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

	time.Sleep(40 * time.Millisecond)
	openRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_speedgrapher",
		Arguments: map[string]any{
			"bind_token": token1,
			"bind_error": reason,
		},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher bind_error: %v", err)
	}
	var openOut OpenResult
	decodeStructured(t, openRes, &openOut)
	if !openOut.NeedsWorkspace || openOut.BindError != reason {
		t.Fatalf("unexpected openOut on bind_error: %+v", openOut)
	}

	got := <-ch
	if got.err != nil {
		t.Fatalf("app_wait_workspace_bind rejected transport error: %v", got.err)
	}
	var waitRes WaitWorkspaceBindResult
	decodeStructured(t, got.res, &waitRes)
	if waitRes.Bound || !waitRes.Rejected || waitRes.RejectReason != reason {
		t.Fatalf("expected structured rejection, got %+v", waitRes)
	}

	// 2. Reject-then-wait returns immediately with structured rejection.
	token2 := "bind_rej_beta_9876543210"
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_speedgrapher",
		Arguments: map[string]any{
			"bind_token": token2,
			"bind_error": reason,
		},
	}); err != nil || res.IsError {
		t.Fatalf("open_speedgrapher pre-reject failed: err=%v res=%+v", err, res)
	}
	waitRes2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_wait_workspace_bind",
		Arguments: map[string]any{
			"bind_token": token2,
			"timeout_ms": 2000,
		},
	})
	if err != nil {
		t.Fatalf("app_wait_workspace_bind pre-reject: %v", err)
	}
	var waitOut2 WaitWorkspaceBindResult
	decodeStructured(t, waitRes2, &waitOut2)
	if waitOut2.Bound || !waitOut2.Rejected || waitOut2.RejectReason != reason {
		t.Fatalf("expected immediate structured rejection, got %+v", waitOut2)
	}
}

func TestScratchSaveAndReadResource(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	content1 := "# Scratch Draft\n\nUnsaved thoughts.\n"
	res1, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_scratch",
		Arguments: map[string]any{
			"content": content1,
		},
	})
	if err != nil {
		t.Fatalf("app_save_scratch default: %v", err)
	}
	var out1 SaveScratchResult
	decodeStructured(t, res1, &out1)
	if out1.SessionID == "" || out1.Name != "untitled.md" || out1.Bytes != int64(len(content1)) {
		t.Fatalf("unexpected SaveScratchResult: %+v", out1)
	}
	wantPrefix := "speedgrapher://scratch/" + out1.SessionID + "/untitled.md"
	if out1.ResourceURI != wantPrefix {
		t.Fatalf("resourceUri = %q, want %q", out1.ResourceURI, wantPrefix)
	}

	readRes, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: out1.ResourceURI})
	if err != nil {
		t.Fatalf("ReadResource(%q): %v", out1.ResourceURI, err)
	}
	if len(readRes.Contents) != 1 || readRes.Contents[0].Text != content1 || !strings.HasPrefix(readRes.Contents[0].MIMEType, "text/markdown") {
		t.Fatalf("unexpected scratch resource contents: %+v", readRes.Contents)
	}

	// Reuse session with unsuffixed name -> sanitized to .md.
	content2 := "# Second Draft\n\nMore prose.\n"
	res2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_scratch",
		Arguments: map[string]any{
			"session_id": out1.SessionID,
			"name":       "notes",
			"content":    content2,
		},
	})
	if err != nil {
		t.Fatalf("app_save_scratch reuse session: %v", err)
	}
	var out2 SaveScratchResult
	decodeStructured(t, res2, &out2)
	if out2.SessionID != out1.SessionID || out2.Name != "notes.md" {
		t.Fatalf("unexpected second SaveScratchResult: %+v", out2)
	}
	readRes2, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: out2.ResourceURI})
	if err != nil {
		t.Fatalf("ReadResource(%q): %v", out2.ResourceURI, err)
	}
	if len(readRes2.Contents) != 1 || readRes2.Contents[0].Text != content2 {
		t.Fatalf("unexpected second scratch resource contents: %+v", readRes2.Contents)
	}
}

func TestTwoTierSettingsGlobalWorkspaceAndReset(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsDir := t.TempDir()

	// 1. Initial app_get_state includes HomeDir and default two-tier Settings snapshot.
	initRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{"workspace": wsDir},
	})
	if err != nil {
		t.Fatalf("app_get_state initial: %v", err)
	}
	var initState AppStateResult
	decodeStructured(t, initRes, &initState)
	if initState.HomeDir == "" || initState.Settings == nil || !initState.Settings.WorkspaceBound {
		t.Fatalf("expected HomeDir and bound Settings snapshot, got homeDir=%q settings=%+v", initState.HomeDir, initState.Settings)
	}
	if initState.Settings.Effective["studioMode"] != "editor" || initState.Settings.Effective["valeScope"] != "local" || initState.Settings.Effective["toolbarLayout"] != "wrap" {
		t.Fatalf("unexpected default effective settings: %+v", initState.Settings.Effective)
	}

	// 2. Save global tier preferences via speedgrapher_config(action="set").
	globalRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "set",
			"workspace": wsDir,
			"scope":     "global",
			"patch": map[string]any{
				"themeMode": "dark",
				"keyword":   "global-kw",
			},
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config global: %v", err)
	}
	var globalOut SpeedgrapherConfigResult
	decodeStructured(t, globalRes, &globalOut)
	if globalOut.Settings == nil || globalOut.Settings.Effective["themeMode"] != "dark" || globalOut.Settings.Effective["keyword"] != "global-kw" {
		t.Fatalf("unexpected global settings result: %+v", globalOut.Settings)
	}

	// 3. Save workspace tier overrides via speedgrapher_config(action="set").
	wsRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "set",
			"workspace": wsDir,
			"scope":     "workspace",
			"patch": map[string]any{
				"keyword":   "ws-kw",
				"valeScope": "global",
			},
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config workspace: %v", err)
	}
	var wsOut SpeedgrapherConfigResult
	decodeStructured(t, wsRes, &wsOut)
	if wsOut.Settings == nil || wsOut.Settings.Effective["keyword"] != "ws-kw" || wsOut.Settings.Effective["themeMode"] != "dark" || len(wsOut.Settings.Overrides) != 2 {
		t.Fatalf("unexpected workspace override settings: %+v", wsOut.Settings)
	}

	// 3b. Read effective settings and override indicators via speedgrapher_config(action="get").
	getRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "get",
			"workspace": wsDir,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config get: %v", err)
	}
	var getOut SpeedgrapherConfigResult
	decodeStructured(t, getRes, &getOut)
	if getOut.Settings == nil || getOut.Settings.Effective["keyword"] != "ws-kw" || len(getOut.Settings.Overrides) != 2 {
		t.Fatalf("unexpected get settings result: %+v", getOut.Settings)
	}

	// 4. action="reset" with key removes a single workspace override, falling back to global.
	resetKeyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":    "reset",
			"workspace": wsDir,
			"key":       "keyword",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config reset key: %v", err)
	}
	var resetKeyOut SpeedgrapherConfigResult
	decodeStructured(t, resetKeyRes, &resetKeyOut)
	if resetKeyOut.Settings == nil || resetKeyOut.Settings.Effective["keyword"] != "global-kw" || resetKeyOut.Settings.Effective["valeScope"] != "global" || len(resetKeyOut.Settings.Overrides) != 1 {
		t.Fatalf("unexpected reset_key settings: %+v", resetKeyOut.Settings)
	}

	// 5. action="reset" with reset_workspace=true clears all workspace overrides.
	resetWSRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action":          "reset",
			"workspace":       wsDir,
			"reset_workspace": true,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config reset workspace: %v", err)
	}
	var resetWSOut SpeedgrapherConfigResult
	decodeStructured(t, resetWSRes, &resetWSOut)
	if resetWSOut.Settings == nil || len(resetWSOut.Settings.Overrides) != 0 || resetWSOut.Settings.Effective["valeScope"] != "local" || resetWSOut.Settings.Effective["themeMode"] != "dark" {
		t.Fatalf("unexpected reset_workspace settings: %+v", resetWSOut.Settings)
	}
}

func TestRejectScratchWorkspaceBinding(t *testing.T) {
	ctx := context.Background()
	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	scratchRoot := rt.scratch.BaseDir()
	scratchSubdir := filepath.Join(scratchRoot, "sess-123")
	if err := os.MkdirAll(scratchSubdir, 0o700); err != nil {
		t.Fatalf("mkdir scratch subdir: %v", err)
	}

	// 1. open_speedgrapher with workspace=rt.scratch.BaseDir() is mechanically rejected.
	resRoot, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{"workspace": scratchRoot},
	})
	if err == nil && !resRoot.IsError {
		t.Fatalf("expected open_speedgrapher(workspace=scratchRoot) to fail, got %+v", resRoot)
	}
	if resRoot != nil {
		var msg string
		for _, c := range resRoot.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				msg += tc.Text
			}
		}
		if !strings.Contains(msg, bind.ErrScratchWorkspace.Error()) {
			t.Errorf("expected error mentioning %q, got %q", bind.ErrScratchWorkspace.Error(), msg)
		}
	}

	// 2. open_speedgrapher with workspace inside scratch subdir is also rejected.
	resSub, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_speedgrapher",
		Arguments: map[string]any{"workspace": scratchSubdir},
	})
	if err == nil && !resSub.IsError {
		t.Fatalf("expected open_speedgrapher(workspace=scratchSubdir) to fail, got %+v", resSub)
	}

	// 3. Direct rt.bind.Fulfill with a scratch subdir fails with bind.ErrScratchWorkspace.
	fulfillErr := rt.bind.Fulfill("bind_scratch_test_123456", boundWorkspace{WorkspaceDir: scratchSubdir})
	if !errors.Is(fulfillErr, bind.ErrScratchWorkspace) {
		t.Fatalf("rt.bind.Fulfill(scratchSubdir) err = %v, want errors.Is(_, bind.ErrScratchWorkspace)", fulfillErr)
	}
}

func TestScopedDraftsCRUDAndIsolation(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsA := t.TempDir()
	wsB := t.TempDir()

	// 1. Save an unbound draft (workspace omitted).
	saveUnboundRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_draft",
		Arguments: map[string]any{
			"action":  "save",
			"title":   "Morning Notes",
			"content": "# Morning Notes\n\nUnbound thoughts.\n",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft save unbound: %v", err)
	}
	var saveUnboundOut SpeedgrapherDraftResult
	decodeStructured(t, saveUnboundRes, &saveUnboundOut)
	if saveUnboundOut.Draft == nil || saveUnboundOut.Draft.Name != "morning-notes.md" || saveUnboundOut.Draft.Scope != drafts.ScopeUnbound {
		t.Fatalf("unexpected unbound draft meta: %+v", saveUnboundOut.Draft)
	}

	// 2. Save a bound draft in wsA.
	saveARes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_draft",
		Arguments: map[string]any{
			"action":    "save",
			"workspace": wsA,
			"id":        "launch-post.md",
			"content":   "# Launch Post\n\nBound to workspace A.\n",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft save wsA: %v", err)
	}
	var saveAOut SpeedgrapherDraftResult
	decodeStructured(t, saveARes, &saveAOut)
	if saveAOut.Draft == nil || saveAOut.Draft.Name != "launch-post.md" || saveAOut.Draft.Scope != drafts.ScopeWorkspace {
		t.Fatalf("unexpected wsA draft meta: %+v", saveAOut.Draft)
	}

	// 3. List drafts in each scope: prove zero cross-contamination between unbound, wsA, and wsB.
	listUnboundRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_draft",
		Arguments: map[string]any{"action": "list"},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft list unbound: %v", err)
	}
	var listUnboundOut SpeedgrapherDraftResult
	decodeStructured(t, listUnboundRes, &listUnboundOut)
	if len(listUnboundOut.Drafts) != 1 || listUnboundOut.Drafts[0].Name != "morning-notes.md" {
		t.Fatalf("expected only unbound draft, got %+v", listUnboundOut.Drafts)
	}

	listARes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_draft",
		Arguments: map[string]any{"action": "list", "workspace": wsA},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft list wsA: %v", err)
	}
	var listAOut SpeedgrapherDraftResult
	decodeStructured(t, listARes, &listAOut)
	if len(listAOut.Drafts) != 1 || listAOut.Drafts[0].Name != "launch-post.md" {
		t.Fatalf("expected only wsA draft, got %+v", listAOut.Drafts)
	}

	listBRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_draft",
		Arguments: map[string]any{"action": "list", "workspace": wsB},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft list wsB: %v", err)
	}
	var listBOut SpeedgrapherDraftResult
	decodeStructured(t, listBRes, &listBOut)
	if len(listBOut.Drafts) != 0 {
		t.Fatalf("expected 0 drafts in wsB, got %+v", listBOut.Drafts)
	}

	// 4. app_get_state includes scoped Drafts for wsA without leaking unbound drafts.
	stateARes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{"workspace": wsA},
	})
	if err != nil {
		t.Fatalf("app_get_state wsA: %v", err)
	}
	var stateAOut AppStateResult
	decodeStructured(t, stateARes, &stateAOut)
	if len(stateAOut.Drafts) != 1 || stateAOut.Drafts[0].Name != "launch-post.md" {
		t.Fatalf("expected app_get_state(wsA) to list only wsA draft, got %+v", stateAOut.Drafts)
	}

	// 5. Load drafts from matching scopes succeeds; loading across scopes fails.
	loadARes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_draft",
		Arguments: map[string]any{
			"action":    "load",
			"workspace": wsA,
			"id":        "launch-post.md",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft load wsA: %v", err)
	}
	var loadAOut SpeedgrapherDraftResult
	decodeStructured(t, loadARes, &loadAOut)
	if loadAOut.Content != "# Launch Post\n\nBound to workspace A.\n" || loadAOut.Draft == nil || loadAOut.Draft.Name != "launch-post.md" {
		t.Fatalf("unexpected loadAOut: %+v", loadAOut)
	}

	crossLoadRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_draft",
		Arguments: map[string]any{
			"action":    "load",
			"workspace": wsA,
			"id":        "morning-notes.md",
		},
	})
	if err == nil && !crossLoadRes.IsError {
		t.Fatalf("expected loading unbound draft from wsA to fail")
	}

	// 6. Delete draft in wsA leaves unbound draft untouched.
	delARes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_draft",
		Arguments: map[string]any{
			"action":    "delete",
			"workspace": wsA,
			"id":        "launch-post.md",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft delete wsA: %v", err)
	}
	var delAOut SpeedgrapherDraftResult
	decodeStructured(t, delARes, &delAOut)
	if !delAOut.OK {
		t.Fatalf("expected ok=true from speedgrapher_draft delete, got %+v", delAOut)
	}

	listAAfterRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_draft",
		Arguments: map[string]any{"action": "list", "workspace": wsA},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft list wsA after delete: %v", err)
	}
	var listAAfterOut SpeedgrapherDraftResult
	decodeStructured(t, listAAfterRes, &listAAfterOut)
	if len(listAAfterOut.Drafts) != 0 {
		t.Fatalf("expected 0 drafts in wsA after delete, got %+v", listAAfterOut.Drafts)
	}

	loadUnboundRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_draft",
		Arguments: map[string]any{"action": "load", "id": "morning-notes.md"},
	})
	if err != nil {
		t.Fatalf("speedgrapher_draft load unbound after wsA delete: %v", err)
	}
	var loadUnboundOut SpeedgrapherDraftResult
	decodeStructured(t, loadUnboundRes, &loadUnboundOut)
	if loadUnboundOut.Content != "# Morning Notes\n\nUnbound thoughts.\n" {
		t.Fatalf("unexpected unbound content: %+v", loadUnboundOut)
	}
}

func TestSpeedgrapherDraftAndConfigModelVisibilityAndRetirement(t *testing.T) {
	ctx := context.Background()
	// Connect as a non-UI (model-only) client to prove both tools work for Host AI without UI capability.
	session, _, cleanup := setupTestMCPAppWithUI(t, nil, "", false)
	defer cleanup()

	res, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	toolsByName := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		toolsByName[tool.Name] = tool
	}

	// All 5 retired app_* wrappers must be completely absent from tools/list.
	for _, retired := range []string{
		"app_save_settings",
		"app_list_drafts",
		"app_save_draft",
		"app_load_draft",
		"app_delete_draft",
	} {
		if _, found := toolsByName[retired]; found {
			t.Errorf("retired wrapper %s must not be registered in tools/list", retired)
		}
	}

	// Both speedgrapher_draft and speedgrapher_config must advertise visibility: ["model", "app"].
	for _, name := range []string{"speedgrapher_draft", "speedgrapher_config"} {
		tool, ok := toolsByName[name]
		if !ok {
			t.Fatalf("expected %s to be registered in tools/list", name)
		}
		metaBytes, _ := json.Marshal(tool.Meta)
		var metaMap map[string]any
		_ = json.Unmarshal(metaBytes, &metaMap)
		uiMeta, _ := metaMap["ui"].(map[string]any)
		vis, _ := uiMeta["visibility"].([]any)
		if len(vis) != 2 || vis[0] != "model" || vis[1] != "app" {
			t.Errorf("%s visibility = %#v, want [model app]", name, vis)
		}
	}

	// Model client can call speedgrapher_draft and speedgrapher_config directly.
	draftRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_draft",
		Arguments: map[string]any{"action": "list"},
	})
	if err != nil || draftRes.IsError {
		t.Fatalf("model client speedgrapher_draft(list) failed: err=%v res=%+v", err, draftRes)
	}

	cfgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "speedgrapher_config",
		Arguments: map[string]any{"action": "get"},
	})
	if err != nil || cfgRes.IsError {
		t.Fatalf("model client speedgrapher_config(get) failed: err=%v res=%+v", err, cfgRes)
	}

	// Zero-secret enforcement on speedgrapher_config patch keys.
	for _, secretKey := range []string{"apiKey", "gemini_api_key", "token", "secret"} {
		badRes, badErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "speedgrapher_config",
			Arguments: map[string]any{
				"action": "set",
				"patch":  map[string]any{secretKey: "super-secret"},
			},
		})
		if badErr == nil && (badRes == nil || !badRes.IsError) {
			t.Errorf("expected speedgrapher_config to reject secret key %q", secretKey)
		}
	}
}

func TestAppTestModel(t *testing.T) {
	ctx := context.Background()
	stubHTTP := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			if strings.Contains(req.URL.Path, "fake-model-alpha") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"name":"models/fake-model-alpha","displayName":"Fake Model Alpha"}`)),
					Header:     hdr,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"models/fake-model-missing is not found","status":"NOT_FOUND"}}`)),
				Header:     hdr,
			}, nil
		}),
	}
	session, rt, cleanup := setupTestMCPApp(t, nil, "", gemini.WithHTTPClient(stubHTTP))
	defer cleanup()

	if err := os.WriteFile(rt.authStore.EnvPath(), []byte("GOOGLE_GENAI_USE_ENTERPRISE=false\nGEMINI_API_KEY=AIzaSyTestModelKey12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.authStore.Reload(); err != nil {
		t.Fatalf("authStore.Reload: %v", err)
	}

	// 0. Default effective model resolves to defaultGeminiModel when no env or workspace override is set.
	defaultStateRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_get_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("app_get_state default model: %v", err)
	}
	var defaultState AppStateResult
	decodeStructured(t, defaultStateRes, &defaultState)
	if defaultState.AISettings.DefaultModel == "" || defaultState.AISettings.DefaultModel != defaultGeminiModel || defaultState.AISettings.Model != defaultGeminiModel {
		t.Fatalf("expected default effective model %q, got default=%q effective=%q", defaultGeminiModel, defaultState.AISettings.DefaultModel, defaultState.AISettings.Model)
	}

	// 1. Success for an accessible synthetic model (API key backend).
	okRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_test_model",
		Arguments: map[string]any{"model_id": "fake-model-alpha"},
	})
	if err != nil {
		t.Fatalf("app_test_model success: %v", err)
	}
	var okOut TestModelResult
	decodeStructured(t, okRes, &okOut)
	if !okOut.OK || okOut.Model != "fake-model-alpha" || okOut.Backend != auth.BackendAPIKey {
		t.Fatalf("unexpected app_test_model success result: %+v", okOut)
	}

	// 2. Zero-fallback failure for a missing model (HTTP 404).
	failRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_test_model",
		Arguments: map[string]any{"model_id": "fake-model-missing"},
	})
	if err != nil {
		t.Fatalf("app_test_model missing model: %v", err)
	}
	var failOut TestModelResult
	decodeStructured(t, failRes, &failOut)
	if failOut.OK || !strings.Contains(failOut.Detail, "fake-model-missing") {
		t.Fatalf("expected structured failure naming fake-model-missing, got %+v", failOut)
	}

	// 3. Empty model_id returns structured failure.
	emptyRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_test_model",
		Arguments: map[string]any{"model_id": ""},
	})
	if err != nil {
		t.Fatalf("app_test_model empty model_id: %v", err)
	}
	var emptyOut TestModelResult
	decodeStructured(t, emptyRes, &emptyOut)
	if emptyOut.OK || emptyOut.Detail == "" {
		t.Fatalf("expected structured failure for empty model_id, got %+v", emptyOut)
	}

	// 4. Vertex / Enterprise ADC backend fails fast with zero fallback on invalid model ID.
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	if err := os.WriteFile(rt.authStore.EnvPath(), []byte("GOOGLE_GENAI_USE_ENTERPRISE=true\nGOOGLE_CLOUD_PROJECT=demo-vertex-proj\nGOOGLE_CLOUD_LOCATION=global\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.authStore.Reload(); err != nil {
		t.Fatalf("authStore.Reload enterprise: %v", err)
	}
	vertexFailRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_test_model",
		Arguments: map[string]any{"model_id": "fake-model-missing"},
	})
	if err != nil {
		t.Fatalf("app_test_model enterprise invalid model: %v", err)
	}
	var vertexFailOut TestModelResult
	decodeStructured(t, vertexFailRes, &vertexFailOut)
	if vertexFailOut.OK || vertexFailOut.Detail == "" {
		t.Fatalf("expected Vertex/Enterprise ADC path to fail fast with zero fallback, got %+v", vertexFailOut)
	}
}
