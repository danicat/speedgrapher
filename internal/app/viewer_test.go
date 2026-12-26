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
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danicat/mcp-app-kit/mcpui"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectViewerTestServer(t *testing.T, dataDir string, listChangedCount *atomic.Int32) (*mcp.ClientSession, func()) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "speedgrapher-test", Version: "0.0.1"}, nil)
	if err := Register(server, Config{
		DataDir:     dataDir,
		ValeBinPath: createFakeVale(t),
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- server.Run(ctx, serverTransport)
	}()

	caps := &mcp.ClientCapabilities{}
	caps.AddExtension(mcpui.UIExtensionID, map[string]any{})
	client := mcp.NewClient(&mcp.Implementation{Name: "viewer-test-client", Version: "0.0.1"}, &mcp.ClientOptions{
		Capabilities: caps,
		ToolListChangedHandler: func(_ context.Context, _ *mcp.ToolListChangedRequest) {
			if listChangedCount != nil {
				listChangedCount.Add(1)
			}
		},
	})
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatalf("client.Connect failed: %v", err)
	}

	cleanup := func() {
		_ = session.Close()
		cancel()
		select {
		case <-serverDone:
		case <-time.After(2 * time.Second):
		}
	}
	return session, cleanup
}

func findToolByName(t *testing.T, session *mcp.ClientSession, name string) *mcp.Tool {
	t.Helper()
	res, err := session.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name == name {
			return tool
		}
	}
	return nil
}

func waitForCount(t *testing.T, counter *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if counter.Load() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for notifications/tools/list_changed count >= %d (got %d)", want, counter.Load())
}

func TestMarkdownFileViewerOptInLifecycle(t *testing.T) {
	dataDir := t.TempDir()
	isolateAppTestEnv(t, dataDir)

	var listChanged atomic.Int32
	session, cleanup := connectViewerTestServer(t, dataDir, &listChanged)
	defer cleanup()

	// 1. Default OFF: view_markdown_file must NOT appear in tools/list.
	if tool := findToolByName(t, session, ViewMarkdownFileToolName); tool != nil {
		t.Fatalf("expected %s to be absent by default, but found it in tools/list", ViewMarkdownFileToolName)
	}

	// 2. Toggle ON via speedgrapher_config -> registers tool + emits notifications/tools/list_changed.
	saveRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action": "set",
			"scope":  "global",
			"patch":  map[string]any{"markdownFileViewer": true},
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config(ON) failed: %v", err)
	}
	if saveRes.IsError {
		var msg string
		for _, c := range saveRes.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				msg += tc.Text
			}
		}
		t.Fatalf("speedgrapher_config(ON) returned tool error: %s", msg)
	}
	waitForCount(t, &listChanged, 1)

	viewerTool := findToolByName(t, session, ViewMarkdownFileToolName)
	if viewerTool == nil {
		t.Fatalf("expected %s to be registered after enabling markdownFileViewer", ViewMarkdownFileToolName)
	}

	// Verify exact Antigravity file entrypoint _meta.
	metaBytes, err := json.Marshal(viewerTool.Meta)
	if err != nil {
		t.Fatalf("failed to marshal viewer tool _meta: %v", err)
	}
	var metaMap map[string]any
	if err := json.Unmarshal(metaBytes, &metaMap); err != nil {
		t.Fatalf("failed to unmarshal viewer tool _meta: %v", err)
	}
	uiMeta, ok := metaMap["ui"].(map[string]any)
	if !ok || uiMeta["resourceUri"] != AppResourceURI {
		t.Fatalf("unexpected _meta.ui: %#v", metaMap["ui"])
	}
	agMeta, ok := metaMap["com.google.antigravity/ui"].(map[string]any)
	if !ok {
		t.Fatalf("missing _meta['com.google.antigravity/ui']: %#v", metaMap)
	}
	entrypoints, ok := agMeta["entrypoints"].([]any)
	if !ok || len(entrypoints) != 1 {
		t.Fatalf("expected 1 file entrypoint, got: %#v", agMeta["entrypoints"])
	}
	ep, ok := entrypoints[0].(map[string]any)
	if !ok || ep["type"] != "file" || ep["title"] != "Speedgrapher Markdown Viewer" {
		t.Fatalf("unexpected entrypoint metadata: %#v", ep)
	}
	exts, ok := ep["extensions"].([]any)
	if !ok || len(exts) != 2 || exts[0] != ".md" || exts[1] != ".markdown" {
		t.Fatalf("expected extensions [.md .markdown], got: %#v", ep["extensions"])
	}

	// 3. Call view_markdown_file with an opaque antigravity-file:// URI (zero host disk I/O).
	callRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: ViewMarkdownFileToolName,
		Arguments: map[string]any{
			"file": map[string]any{
				"name":        "guide.md",
				"resourceUri": "antigravity-file://550e8400-e29b-41d4-a716-446655440000/guide.md",
			},
		},
	})
	if err != nil {
		t.Fatalf("view_markdown_file call failed: %v", err)
	}
	if callRes.IsError {
		t.Fatalf("view_markdown_file returned error: %+v", callRes.Content)
	}
	scBytes, err := json.Marshal(callRes.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent failed: %v", err)
	}
	var out ViewMarkdownFileResult
	if err := json.Unmarshal(scBytes, &out); err != nil {
		t.Fatalf("unmarshal structuredContent failed: %v", err)
	}
	if out.File.Name != "guide.md" || out.File.ResourceURI != "antigravity-file://550e8400-e29b-41d4-a716-446655440000/guide.md" || out.Mode != "reader" {
		t.Fatalf("unexpected view_markdown_file result: %+v", out)
	}

	// 4. Reject non-antigravity-file:// URIs without touching disk.
	for _, badURI := range []string{"", "file:///etc/passwd", "/tmp/secret.md", "https://example.com/a.md"} {
		badRes, badErr := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: ViewMarkdownFileToolName,
			Arguments: map[string]any{
				"file": map[string]any{
					"name":        "bad.md",
					"resourceUri": badURI,
				},
			},
		})
		if badErr == nil && (badRes == nil || !badRes.IsError) {
			t.Fatalf("expected error for non-antigravity-file URI %q, got success: %+v", badURI, badRes)
		}
	}

	// 5. Restarting server with persisted markdownFileViewer=true registers tool immediately on startup.
	session2, cleanup2 := connectViewerTestServer(t, dataDir, nil)
	if tool := findToolByName(t, session2, ViewMarkdownFileToolName); tool == nil {
		cleanup2()
		t.Fatalf("expected %s to persist across server restart when enabled", ViewMarkdownFileToolName)
	}
	cleanup2()

	// 6. Toggle OFF via speedgrapher_config -> unregisters tool + emits notifications/tools/list_changed.
	offRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "speedgrapher_config",
		Arguments: map[string]any{
			"action": "set",
			"scope":  "global",
			"patch":  map[string]any{"markdownFileViewer": false},
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_config(OFF) failed: %v", err)
	}
	if offRes.IsError {
		t.Fatalf("speedgrapher_config(OFF) returned tool error: %+v", offRes.Content)
	}
	waitForCount(t, &listChanged, 2)

	if tool := findToolByName(t, session, ViewMarkdownFileToolName); tool != nil {
		t.Fatalf("expected %s to be removed after disabling markdownFileViewer", ViewMarkdownFileToolName)
	}
}

func TestValidateAntigravityFileURI(t *testing.T) {
	uri, name, err := validateAntigravityFileURI("antigravity-file://abc-123/notes%20final.md")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if uri != "antigravity-file://abc-123/notes%20final.md" || name != "notes final.md" {
		t.Fatalf("unexpected parsed result: uri=%q name=%q", uri, name)
	}

	if _, _, err := validateAntigravityFileURI("file:///etc/passwd"); err == nil || !strings.Contains(err.Error(), "antigravity-file://") {
		t.Fatalf("expected antigravity-file:// rejection error, got: %v", err)
	}
}
