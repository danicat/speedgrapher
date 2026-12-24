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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danicat/speedgrapher/internal/vale"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestModelVisibleParityToolsRegistration(t *testing.T) {
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	toolsRes, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := make(map[string]*mcp.Tool, len(toolsRes.Tools))
	for _, tl := range toolsRes.Tools {
		byName[tl.Name] = tl
	}

	for _, name := range []string{"speedgrapher_audit", "speedgrapher_vale_rules", "speedgrapher_review"} {
		tl := byName[name]
		if tl == nil {
			t.Fatalf("expected model-visible tool %q to be registered", name)
		}
		uiMeta, _ := tl.Meta["ui"].(map[string]any)
		vis, _ := uiMeta["visibility"].([]any)
		if len(vis) != 1 || vis[0] != "model" {
			t.Errorf("tool %q visibility = %+v, want [model]", name, uiMeta)
		}
	}

	for _, appOnly := range []string{"app_ai_rewrite", "app_tournament", "app_test_model", "app_wait_workspace_bind"} {
		tl := byName[appOnly]
		if tl == nil {
			t.Fatalf("expected app-only tool %q to be registered", appOnly)
		}
		uiMeta, _ := tl.Meta["ui"].(map[string]any)
		vis, _ := uiMeta["visibility"].([]any)
		if len(vis) != 1 || vis[0] != "app" {
			t.Errorf("app-only tool %q visibility = %+v, want [app]", appOnly, uiMeta)
		}
	}
}

func TestSpeedgrapherAuditTool(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsDir := t.TempDir()
	outsideDir := t.TempDir()
	docPath := filepath.Join(wsDir, "post.md")
	outsideDoc := filepath.Join(outsideDir, "secret.md")
	nonMD := filepath.Join(wsDir, "notes.txt")
	for p, body := range map[string]string{
		docPath:    "# Release Guide\n\nWe utilize clean examples to keep technical prose readable.\n",
		outsideDoc: "# Outside\n\nShould be blocked.\n",
		nonMD:      "not markdown\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Inline text audit
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_audit",
		Arguments: map[string]any{
			"text":     "# Draft\n\nPlain sentences keep readers moving forward.\n",
			"doc_type": "doc",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_audit text: %v", err)
	}
	var out AuditTextResult
	decodeStructured(t, res, &out)
	if out.Audit == nil || out.Metrics == nil || out.Audit.Fog == nil || out.Audit.Slop == nil || out.Audit.SEO == nil {
		t.Fatalf("expected full audit + metrics payload, got %+v", out)
	}
	if len(out.Audit.Blocks) != 2 {
		t.Errorf("expected 2 audited blocks, got %d", len(out.Audit.Blocks))
	}

	// 2. File path inside bound workspace
	res2, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_audit",
		Arguments: map[string]any{
			"path":      docPath,
			"workspace": wsDir,
			"doc_type":  "doc",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_audit path: %v", err)
	}
	var out2 AuditTextResult
	decodeStructured(t, res2, &out2)
	if out2.Metrics == nil || out2.Metrics.Words < 8 {
		t.Errorf("expected file word metrics, got %+v", out2.Metrics)
	}

	// 3. Error & confinement checks
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"empty input", map[string]any{}},
		{"non-markdown file", map[string]any{"path": nonMD, "workspace": wsDir}},
		{"path outside workspace", map[string]any{"path": outsideDoc, "workspace": wsDir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "speedgrapher_audit",
				Arguments: tc.args,
			})
			if err == nil && !r.IsError {
				t.Fatalf("expected error for %s, got success", tc.name)
			}
		})
	}
}

func TestSpeedgrapherValeRulesTool(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wsDir, "styles", "Google"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsDir, "styles", "config", "vocabularies", "Speedgrapher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, ".vale.ini"), []byte("StylesPath = styles\nMinAlertLevel = suggestion\nVocab = Speedgrapher\n\n[*.md]\nBasedOnStyles = Vale, Google\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "styles", "Google", "We.yml"), []byte("extends: existence\nmessage: \"Avoid we\"\nlevel: warning\ntokens:\n  - we\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "styles", "config", "vocabularies", "Speedgrapher", "accept.txt"), []byte("Speedgrapher\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. List rules
	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_vale_rules",
		Arguments: map[string]any{
			"action":    "list",
			"scope":     "local",
			"workspace": wsDir,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_vale_rules list: %v", err)
	}
	var state vale.ValeConfigState
	decodeStructured(t, listRes, &state)
	if len(state.Rules) == 0 || len(state.VocabTerms) != 1 {
		t.Fatalf("unexpected initial vale state: rules=%d vocab=%v", len(state.Rules), state.VocabTerms)
	}

	// 2. Add vocabulary term
	addRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_vale_rules",
		Arguments: map[string]any{
			"action":           "add_vocab",
			"scope":            "local",
			"workspace":        wsDir,
			"term":             "Antigravity",
			"case_insensitive": true,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_vale_rules add_vocab: %v", err)
	}
	var afterAdd vale.ValeConfigState
	decodeStructured(t, addRes, &afterAdd)
	if len(afterAdd.VocabTerms) != 2 {
		t.Errorf("expected 2 vocab terms after add_vocab, got %v", afterAdd.VocabTerms)
	}

	// 3. Error cases: local scope without workspace, blocked workspace
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"local without workspace", map[string]any{"action": "list", "scope": "local"}},
		{"blocked workspace", map[string]any{"action": "list", "scope": "local", "workspace": "/etc"}},
		{"unknown action", map[string]any{"action": "bogus", "scope": "local", "workspace": wsDir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "speedgrapher_vale_rules",
				Arguments: tc.args,
			})
			if err == nil && !r.IsError {
				t.Fatalf("expected error for %s, got success", tc.name)
			}
		})
	}
}

func TestSpeedgrapherReviewTool(t *testing.T) {
	ctx := context.Background()
	session, _, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsDir := t.TempDir()
	outsideDir := t.TempDir()
	docPath := filepath.Join(wsDir, "article.md")
	outsideDoc := filepath.Join(outsideDir, "outside.md")
	nonMD := filepath.Join(wsDir, "config.yaml")

	initial := "# Title\n\nFirst paragraph with a claim.\n<!-- review: Cite benchmark source. -->\n\nSecond paragraph.\n"
	if err := os.WriteFile(docPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideDoc, []byte("# Outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonMD, []byte("key: value\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. List existing review note
	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_review",
		Arguments: map[string]any{
			"action":    "list",
			"path":      docPath,
			"workspace": wsDir,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_review list: %v", err)
	}
	var listed SpeedgrapherReviewResult
	decodeStructured(t, listRes, &listed)
	if listed.Count != 1 || listed.Notes[0].Line != 4 || listed.Notes[0].Body != "Cite benchmark source." {
		t.Fatalf("unexpected initial review notes: %+v", listed)
	}

	// 2. Add a new review note after line 6 with quote and unsafe --> sequence
	addRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_review",
		Arguments: map[string]any{
			"action":    "add",
			"path":      docPath,
			"workspace": wsDir,
			"line":      6,
			"quote":     "Second paragraph.",
			"body":      "Tighten transition --> keep it short.",
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_review add: %v", err)
	}
	var added SpeedgrapherReviewResult
	decodeStructured(t, addRes, &added)
	if added.Count != 2 {
		t.Fatalf("expected 2 review notes after add, got %+v", added)
	}
	addedID := added.Notes[1].ID
	if !strings.HasPrefix(addedID, "rev-") || added.Notes[1].Quote != "Second paragraph." {
		t.Errorf("unexpected added note metadata: %+v", added.Notes[1])
	}

	// 3. Resolve the newly added note by ID
	resolveRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_review",
		Arguments: map[string]any{
			"action":    "resolve",
			"path":      docPath,
			"workspace": wsDir,
			"id":        addedID,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_review resolve: %v", err)
	}
	var resolved SpeedgrapherReviewResult
	decodeStructured(t, resolveRes, &resolved)
	if resolved.Count != 1 || resolved.Notes[0].Line != 4 {
		t.Fatalf("expected 1 note remaining after resolve, got %+v", resolved)
	}

	// 4. Delete the original plain note by line number
	delRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "speedgrapher_review",
		Arguments: map[string]any{
			"action":    "delete",
			"path":      docPath,
			"workspace": wsDir,
			"line":      4,
		},
	})
	if err != nil {
		t.Fatalf("speedgrapher_review delete: %v", err)
	}
	var deleted SpeedgrapherReviewResult
	decodeStructured(t, delRes, &deleted)
	if deleted.Count != 0 {
		t.Fatalf("expected 0 notes remaining after delete, got %+v", deleted)
	}

	// 5. Error & path confinement checks
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"invalid action", map[string]any{"action": "noop", "path": docPath, "workspace": wsDir}},
		{"add missing body", map[string]any{"action": "add", "path": docPath, "workspace": wsDir, "line": 1}},
		{"add out-of-range line", map[string]any{"action": "add", "path": docPath, "workspace": wsDir, "line": 999, "body": "hi"}},
		{"resolve missing id and line", map[string]any{"action": "resolve", "path": docPath, "workspace": wsDir}},
		{"resolve unknown id", map[string]any{"action": "resolve", "path": docPath, "workspace": wsDir, "id": "rev-missing"}},
		{"path outside workspace", map[string]any{"action": "list", "path": outsideDoc, "workspace": wsDir}},
		{"non-markdown file", map[string]any{"action": "list", "path": nonMD, "workspace": wsDir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "speedgrapher_review",
				Arguments: tc.args,
			})
			if err == nil && !r.IsError {
				t.Fatalf("expected error for %s, got success", tc.name)
			}
		})
	}
}

func TestOpenSpeedgrapherLensesParam(t *testing.T) {
	ctx := context.Background()
	session, rt, cleanup := setupTestMCPApp(t, nil, "")
	defer cleanup()

	wsDir := t.TempDir()
	docPath := filepath.Join(wsDir, "README.md")
	if err := os.WriteFile(docPath, []byte("# Hello\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_speedgrapher",
		Arguments: map[string]any{
			"workspace": wsDir,
			"path":      docPath,
			"mode":      "editor",
			"lenses":    []string{"heatmap", "vale", "heatmap"},
		},
	})
	if err != nil {
		t.Fatalf("open_speedgrapher with lenses: %v", err)
	}
	var openOut OpenResult
	decodeStructured(t, res, &openOut)
	if len(openOut.Lenses) != 2 || openOut.Lenses[0] != "heatmap" || openOut.Lenses[1] != "vale" {
		t.Fatalf("unexpected openOut.Lenses: %+v", openOut.Lenses)
	}

	uiState, err := rt.store.LoadUIState()
	if err != nil {
		t.Fatalf("LoadUIState: %v", err)
	}
	if len(uiState.ActiveLenses) != 2 || uiState.ActiveLenses[0] != "heatmap" || uiState.ActiveLenses[1] != "vale" {
		t.Errorf("persisted ActiveLenses = %v, want [heatmap vale]", uiState.ActiveLenses)
	}

	badRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "open_speedgrapher",
		Arguments: map[string]any{
			"workspace": wsDir,
			"lenses":    []string{"bogus"},
		},
	})
	if err == nil && !badRes.IsError {
		t.Fatal("expected invalid lens name to fail fast")
	}
}
