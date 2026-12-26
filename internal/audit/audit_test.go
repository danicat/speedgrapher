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

package audit

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danicat/speedgrapher/internal/fog"
	"github.com/danicat/speedgrapher/internal/seo"
	"github.com/danicat/speedgrapher/internal/slop"
	"github.com/danicat/speedgrapher/internal/vale"
)

func createFakeVale(t *testing.T, output string, exitCode int) string {
	t.Helper()
	tmpDir := t.TempDir()
	bin := filepath.Join(tmpDir, "fake-vale")
	if runtime.GOOS == "windows" {
		bin += ".bat"
		script := "@echo off\r\necho " + output + "\r\nexit /b " + string(rune('0'+exitCode)) + "\r\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatalf("write fake vale: %v", err)
		}
		return bin
	}
	script := "#!/bin/sh\nprintf '%s\\n' '" + output + "'\nexit " + string(rune('0'+exitCode)) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake vale: %v", err)
	}
	return bin
}

func TestBuildBlockHealthTelemetry_BoundariesAndTints(t *testing.T) {
	t.Run("nil or empty fog returns empty slice", func(t *testing.T) {
		got, err := BuildBlockHealthTelemetry(nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("expected non-nil empty slice, got %#v", got)
		}
		got2, err := BuildBlockHealthTelemetry(&fog.FogResult{}, nil, nil)
		if err != nil || len(got2) != 0 {
			t.Fatalf("expected empty slice for empty paragraphs, got %#v err=%v", got2, err)
		}
	})

	t.Run("exemptions, penalties, line bounds, floor clamping, and tint ladder", func(t *testing.T) {
		fogRes := &fog.FogResult{
			Paragraphs: []fog.ParagraphFog{
				// 0: Heading with high fog -> exempt -> 100.0 pristine
				{BlockIndex: 0, BlockType: "heading", StartLine: 1, EndLine: 1, TotalWords: 12, FogIndex: 24.0},
				// 1: Short paragraph (7 words < 8) with high fog -> exempt -> 100.0 pristine
				{BlockIndex: 1, BlockType: "paragraph", StartLine: 3, EndLine: 3, TotalWords: 7, FogIndex: 24.0},
				// 2: 8-word paragraph at exact fog 16.0 boundary -> no penalty -> 100.0 pristine
				{BlockIndex: 2, BlockType: "paragraph", StartLine: 5, EndLine: 5, TotalWords: 8, FogIndex: 16.0},
				// 3: 8-word paragraph with fog 17.0 -> 100 - 2.2 = 97.8 -> clean (NOT pristine because fog > 16)
				{BlockIndex: 3, BlockType: "paragraph", StartLine: 7, EndLine: 8, TotalWords: 8, FogIndex: 17.0},
				// 4: Slop 40.0 -> 100 - 18 = 82.0 -> mild
				{BlockIndex: 4, BlockType: "paragraph", StartLine: 10, EndLine: 12, TotalWords: 20, FogIndex: 10.0},
				// 5: 4 Vale errors + 1 warning -> 100 - 32 = 68.0 -> fair
				{BlockIndex: 5, BlockType: "paragraph", StartLine: 14, EndLine: 16, TotalWords: 20, FogIndex: 10.0},
				// 6: Slop 100.0 (45) -> 55.0 -> warn
				{BlockIndex: 6, BlockType: "paragraph", StartLine: 18, EndLine: 18, TotalWords: 20, FogIndex: 10.0},
				// 7: Fog 26.0 (22) + Slop 80.0 (36) -> 42.0 -> high
				{BlockIndex: 7, BlockType: "paragraph", StartLine: 20, EndLine: 20, TotalWords: 20, FogIndex: 26.0},
				// 8: Extreme penalties clamp to 0.0 -> bad
				{BlockIndex: 8, BlockType: "paragraph", StartLine: 22, EndLine: 24, TotalWords: 20, FogIndex: 50.0},
			},
		}
		slopRes := &slop.SlopResult{
			Paragraphs: []slop.ParagraphSlop{
				{StartLine: 10, EndLine: 12, SlopScore: 40.0},
				{StartLine: 18, EndLine: 18, SlopScore: 100.0},
				{StartLine: 20, EndLine: 20, SlopScore: 80.0},
				{StartLine: 22, EndLine: 24, SlopScore: 100.0},
			},
		}
		// Map-format Vale JSON with boundary lines 13 (before), 14 (start), 15 (mid), 16 (end), 17 (after)
		valeRes := &vale.ValeResult{
			Output: `{"doc.md":[
				{"Line":13,"Severity":"error"},
				{"Line":14,"Severity":"ERROR"},
				{"Line":15,"Severity":"error"},
				{"Line":15,"Severity":"error"},
				{"Line":16,"Severity":"error"},
				{"Line":16,"Severity":"WARNING"},
				{"Line":17,"Severity":"error"},
				{"Line":22,"Severity":"error"},
				{"Line":23,"Severity":"error"}
			]}`,
		}

		blocks, err := BuildBlockHealthTelemetry(fogRes, slopRes, valeRes)
		if err != nil {
			t.Fatalf("BuildBlockHealthTelemetry: %v", err)
		}
		if len(blocks) != 9 {
			t.Fatalf("expected 9 blocks, got %d", len(blocks))
		}

		want := []struct {
			health   float64
			tint     string
			vErrs    int
			vWarns   int
			slop     float64
		}{
			{100.0, "pristine", 0, 0, 0},
			{100.0, "pristine", 0, 0, 0},
			{100.0, "pristine", 0, 0, 0},
			{97.8, "clean", 0, 0, 0},
			{82.0, "mild", 0, 0, 40.0},
			{68.0, "fair", 4, 1, 0},
			{55.0, "warn", 0, 0, 100.0},
			{42.0, "high", 0, 0, 80.0},
			{0.0, "bad", 2, 0, 100.0},
		}

		for i, w := range want {
			b := blocks[i]
			if math.Abs(b.HealthScore-w.health) > 0.01 {
				t.Errorf("block %d: HealthScore = %.2f, want %.2f", i, b.HealthScore, w.health)
			}
			if b.HeatmapTint != w.tint {
				t.Errorf("block %d: HeatmapTint = %q, want %q (health=%.2f)", i, b.HeatmapTint, w.tint, b.HealthScore)
			}
			if b.ValeErrors != w.vErrs || b.ValeWarnings != w.vWarns {
				t.Errorf("block %d: vale=(%d err, %d warn), want (%d, %d)", i, b.ValeErrors, b.ValeWarnings, w.vErrs, w.vWarns)
			}
			if b.SlopScore != w.slop {
				t.Errorf("block %d: SlopScore = %.1f, want %.1f", i, b.SlopScore, w.slop)
			}
		}
	})

	t.Run("array-format Vale JSON and invalid JSON fail fast", func(t *testing.T) {
		fogRes := &fog.FogResult{
			Paragraphs: []fog.ParagraphFog{
				{BlockIndex: 0, BlockType: "paragraph", StartLine: 1, EndLine: 2, TotalWords: 10, FogIndex: 10.0},
			},
		}
		blocks, err := BuildBlockHealthTelemetry(fogRes, nil, &vale.ValeResult{
			Output: `[{"Line":1,"Severity":"error"},{"Line":2,"Severity":"warning"}]`,
		})
		if err != nil {
			t.Fatalf("array Vale JSON failed: %v", err)
		}
		if blocks[0].ValeErrors != 1 || blocks[0].ValeWarnings != 1 || blocks[0].HealthScore != 92.0 || blocks[0].HeatmapTint != "clean" {
			t.Errorf("unexpected block metrics from array Vale JSON: %+v", blocks[0])
		}

		if _, err := BuildBlockHealthTelemetry(fogRes, nil, &vale.ValeResult{Output: `{invalid`}); err == nil {
			t.Fatal("expected error on invalid Vale JSON")
		}
		if _, err := BuildBlockHealthTelemetry(fogRes, nil, &vale.ValeResult{Output: `[invalid`}); err == nil {
			t.Fatal("expected error on invalid array Vale JSON")
		}
	})
}

func TestExtractPillMetrics(t *testing.T) {
	if _, err := ExtractPillMetrics("hello", nil); err == nil {
		t.Fatal("expected error for nil Result")
	}

	res := &Result{
		Fog:  &fog.FogResult{FogIndex: 12.36},
		Slop: &slop.SlopResult{
			OverallScore: 24.6,
			Findings: []slop.SlopFinding{
				{Category: "lexical", Match: "utilize"},
				{Category: "structural", Match: "serves as"},
				{Category: "lexical", Match: "leverage"},
			},
		},
		Vale: &vale.ValeResult{Output: `{"a.md":[{"Line":1,"Severity":"warning"},{"Line":2,"Severity":"error"}]}`},
		SEO:  &seo.SEOResult{Score: 88, GEOScore: 94},
	}

	m, err := ExtractPillMetrics("One two\r\nthree four five.", res)
	if err != nil {
		t.Fatalf("ExtractPillMetrics: %v", err)
	}
	if m.Fog == nil || *m.Fog != 12.4 {
		t.Errorf("Fog = %v, want 12.4", m.Fog)
	}
	if m.Slop == nil || *m.Slop != 25 {
		t.Errorf("Slop = %v, want 25", m.Slop)
	}
	if m.JargonCount != 2 {
		t.Errorf("JargonCount = %d, want 2", m.JargonCount)
	}
	if m.Vale != 2 {
		t.Errorf("Vale = %d, want 2", m.Vale)
	}
	if m.SEO == nil || *m.SEO != 88 || m.GEO == nil || *m.GEO != 94 {
		t.Errorf("SEO/GEO = (%v, %v), want (88, 94)", m.SEO, m.GEO)
	}
	if m.Words != 5 {
		t.Errorf("Words = %d, want 5", m.Words)
	}
	if m.BlockHealth == nil {
		t.Error("expected non-nil empty BlockHealth slice when res.Blocks is nil")
	}

	badRes := &Result{Vale: &vale.ValeResult{Output: `{broken`}}
	if _, err := ExtractPillMetrics("hello", badRes); err == nil {
		t.Fatal("expected error for invalid Vale JSON in ExtractPillMetrics")
	}
}

func TestRun(t *testing.T) {
	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, ".vale.ini"), []byte("StylesPath = styles\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsDir, "styles"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeVale := createFakeVale(t, `{"stdin.md":[]}`, 0)

	t.Run("empty params fail fast", func(t *testing.T) {
		if _, err := Run(context.Background(), Params{}, Config{WorkspaceDir: wsDir, ValeBinPath: fakeVale}); err == nil {
			t.Fatal("expected error for empty text and path")
		}
	})

	t.Run("missing file fails fast", func(t *testing.T) {
		if _, err := Run(context.Background(), Params{Path: "missing.md"}, Config{WorkspaceDir: wsDir, ValeBinPath: fakeVale}); err == nil {
			t.Fatal("expected error for missing file")
		}
	})

	t.Run("relative path in workspace runs all 4 analyzers", func(t *testing.T) {
		mdPath := filepath.Join(wsDir, "guide.md")
		content := "# Guide\n\nWe utilize simple examples to verify the full parallel audit pipeline.\n"
		if err := os.WriteFile(mdPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := Run(context.Background(), Params{Path: "guide.md", DocType: "doc"}, Config{
			WorkspaceDir: wsDir,
			ValeBinPath:  fakeVale,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Fog == nil || res.Slop == nil || res.Vale == nil || res.SEO == nil {
			t.Fatalf("expected all 4 analyzer results, got %+v", res)
		}
		if res.SEO.DocType != "doc" {
			t.Errorf("SEO.DocType = %q, want doc", res.SEO.DocType)
		}
		if len(res.Blocks) != 2 {
			t.Errorf("expected 2 blocks (heading + paragraph), got %d", len(res.Blocks))
		}
	})

	t.Run("failing vale propagates wrapped error", func(t *testing.T) {
		badVale := createFakeVale(t, `boom`, 2)
		_, err := Run(context.Background(), Params{Text: "# Hello\n\nPlain text.\n"}, Config{
			WorkspaceDir: wsDir,
			ValeBinPath:  badVale,
		})
		if err == nil || !strings.Contains(err.Error(), "vale analysis failed") {
			t.Fatalf("expected wrapped vale failure, got %v", err)
		}
	})

	t.Run("path traversal and symlink escape rejected (CWE-22)", func(t *testing.T) {
		outsideDir := t.TempDir()
		secretFile := filepath.Join(outsideDir, "secret.md")
		if err := os.WriteFile(secretFile, []byte("# Secret\n\nOutside.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(wsDir, "escape.md")
		symlinkSupported := os.Symlink(secretFile, linkPath) == nil

		for _, tc := range []struct {
			name   string
			path   string
			needed bool
		}{
			{"dotdot escape", filepath.Join("..", filepath.Base(outsideDir), "secret.md"), true},
			{"absolute outside path", secretFile, true},
			{"symlink escape", "escape.md", symlinkSupported},
		} {
			if !tc.needed {
				continue
			}
			t.Run(tc.name, func(t *testing.T) {
				if _, err := Run(context.Background(), Params{Path: tc.path}, Config{
					WorkspaceDir: wsDir,
					ValeBinPath:  fakeVale,
				}); err == nil {
					t.Fatalf("audit.Run unexpectedly allowed %s (%q)", tc.name, tc.path)
				}
			})
		}
	})
}
