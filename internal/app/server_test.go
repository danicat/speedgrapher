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

	toolsRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tl := range toolsRes.Tools {
		byName[tl.Name] = tl
	}

	openTool := byName["open_speedgrapher"]
	if openTool == nil {
		t.Fatalf("open_speedgrapher tool not registered")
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

	// Create a valid tiny PNG alongside the Markdown file.
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	imgPath := filepath.Join(workDir, "diagram.png")
	if err := os.WriteFile(imgPath, pngBytes, 0644); err != nil {
		t.Fatal(err)
	}
	// Also test > 512 KiB image rejection.
	bigImgPath := filepath.Join(workDir, "huge.png")
	if err := os.WriteFile(bigImgPath, make([]byte, MaxImageBytes+1), 0644); err != nil {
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

	// 3. app_review_comments reads fresh from disk and resolves comment cleanly.
	revRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_review_comments",
		Arguments: map[string]any{
			"path":   docOut.Path,
			"action": "list",
		},
	})
	if err != nil {
		t.Fatalf("app_review_comments list: %v", err)
	}
	var revOut AppReviewCommentsResult
	decodeStructured(t, revRes, &revOut)
	if len(revOut.Comments) != 1 || !strings.Contains(revOut.Comments[0].Text, "Cite p99 impact.") {
		t.Fatalf("expected 1 review comment, got %+v", revOut.Comments)
	}

	// 4. app_poll_doc detects change against stale knownMtimeMs.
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

	// 5. app_list_dir & app_read_image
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
	if !strings.HasPrefix(imgOut.DataURL, "data:image/png;base64,") {
		t.Errorf("unexpected image dataUrl: %q", imgOut.DataURL)
	}

	bigImgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "app_read_image",
		Arguments: map[string]any{"path": "huge.png", "docPath": docOut.Path},
	})
	if err == nil && !bigImgRes.IsError {
		t.Fatalf("expected huge.png to fail maxImageBytes check")
	}

	// 6. app_save_settings + app_get_state + AI mock transport
	saveRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "app_save_settings",
		Arguments: map[string]any{
			"saveAi":        true,
			"authMode":      "apikey",
			"apiKey":        "AIzaSyTestKeySecret12345",
			"model":         "gemini-4-hydrogen",
			"thinkingLevel": "LOW",
			"ui": map[string]any{
				"studioMode":   "reviewer",
				"activeLenses": []string{"heatmap", "slop"},
				"docType":      "doc",
				"keyword":      "tail sampling",
			},
		},
	})
	if err != nil {
		t.Fatalf("app_save_settings: %v", err)
	}
	var saveOut SaveAppSettingsResult
	decodeStructured(t, saveRes, &saveOut)
	if !saveOut.AISettings.Configured || !saveOut.AISettings.HasAPIKey {
		t.Fatalf("expected AI settings configured: %+v", saveOut.AISettings)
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
