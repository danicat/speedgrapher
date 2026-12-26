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

// Package audit runs all four Speedgrapher analyzers in parallel and computes
// unified per-block health and summary pill telemetry.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/danicat/speedgrapher/internal/fog"
	"github.com/danicat/speedgrapher/internal/seo"
	"github.com/danicat/speedgrapher/internal/slop"
	"github.com/danicat/speedgrapher/internal/vale"
	"golang.org/x/sync/errgroup"
)

// Config configures analyzer execution.
type Config struct {
	WorkspaceDir string
	ValeBinPath  string
}

// Params specifies the audit target and optional SEO profile parameters.
type Params struct {
	Path    string `json:"path,omitempty"`
	Text    string `json:"text,omitempty"`
	Keyword string `json:"keyword,omitempty"`
	DocType string `json:"doc_type,omitempty"`
}

// BlockHealthTelemetry holds unified per-block readability, slop, and Vale health metrics.
type BlockHealthTelemetry struct {
	BlockIndex   int     `json:"block_index"`
	BlockType    string  `json:"block_type"`
	StartLine    int     `json:"start_line"`
	EndLine      int     `json:"end_line"`
	WordCount    int     `json:"word_count"`
	FogIndex     float64 `json:"fog_index"`
	SlopScore    float64 `json:"slop_score"`
	ValeErrors   int     `json:"vale_errors"`
	ValeWarnings int     `json:"vale_warnings"`
	HealthScore  float64 `json:"health_score"`
	HeatmapTint  string  `json:"heatmap_tint"`
}

// Result bundles all four analyzer outputs and per-block health telemetry.
type Result struct {
	Fog    *fog.FogResult         `json:"fog"`
	Slop   *slop.SlopResult       `json:"slop"`
	Vale   *vale.ValeResult       `json:"vale"`
	SEO    *seo.SEOResult         `json:"seo"`
	Blocks []BlockHealthTelemetry `json:"blocks"`
}

// PillMetrics holds compact summary telemetry for the editor toolbar and footer.
type PillMetrics struct {
	Fog         *float64               `json:"fog"`
	Slop        *int                   `json:"slop"`
	Vale        int                    `json:"vale"`
	SEO         *int                   `json:"seo"`
	GEO         *int                   `json:"geo"`
	Words       int                    `json:"words"`
	JargonCount int                    `json:"jargonCount"`
	BlockHealth []BlockHealthTelemetry `json:"blockHealth"`
}

type valeAlertJSON struct {
	Line     int    `json:"Line"`
	Severity string `json:"Severity"`
}

// confineAuditPath validates and confines rawPath inside workspaceDir (bound) or $HOME
// (unbound), resolving symlinks and rejecting path-traversal escapes (CWE-22).
func confineAuditPath(rawPath, workspaceDir string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", fmt.Errorf("empty path")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("invalid path %q: null byte detected", rawPath)
	}

	g, err := pathguard.New(pathguard.Config{
		DenyPatterns: append(pathguard.DefaultDenyPatterns(), "/dev"),
	})
	if err != nil {
		return "", fmt.Errorf("failed to initialize path guard: %w", err)
	}

	ws := strings.TrimSpace(workspaceDir)
	if ws != "" {
		canonWS, err := g.ResolveRoot(ws)
		if err != nil {
			return "", fmt.Errorf("workspace directory validation failed for %q: %w", ws, err)
		}
		candidate := trimmed
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(canonWS, candidate)
		}
		candidate = filepath.Clean(candidate)
		canonTarget, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			ancPath := candidate
			if canonParent, pErr := filepath.EvalSymlinks(filepath.Dir(candidate)); pErr == nil {
				ancPath = filepath.Join(canonParent, filepath.Base(candidate))
			}
			relLex, lexErr := filepath.Rel(canonWS, ancPath)
			if lexErr != nil || relLex == ".." || strings.HasPrefix(relLex, ".."+string(filepath.Separator)) || filepath.IsAbs(relLex) {
				return "", fmt.Errorf("access denied: path %q is outside workspace %q", rawPath, canonWS)
			}
			return "", fmt.Errorf("failed to read file %s: %w", rawPath, err)
		}
		rel, err := filepath.Rel(canonWS, canonTarget)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", fmt.Errorf("access denied: path %q is outside workspace %q", rawPath, canonWS)
		}
		return g.ResolveModeRead(canonWS, "", rel)
	}

	candidate := trimmed
	if !filepath.IsAbs(candidate) && candidate != "~" && !strings.HasPrefix(candidate, "~/") && !strings.HasPrefix(candidate, `~\`) {
		absPath, err := filepath.Abs(candidate)
		if err != nil {
			return "", fmt.Errorf("failed to resolve path %s: %w", rawPath, err)
		}
		candidate = absPath
	}
	return g.ResolveModeRead("", "", candidate)
}

// Run executes fog, slop, vale, and seo concurrently and builds block telemetry.
func Run(ctx context.Context, params Params, cfg Config) (*Result, error) {
	if params.Text == "" && params.Path == "" {
		return nil, fmt.Errorf("audit requires non-empty 'text' or 'path'")
	}

	text := params.Text
	absPath := ""
	if params.Path != "" {
		resolved, err := confineAuditPath(params.Path, cfg.WorkspaceDir)
		if err != nil {
			return nil, err
		}
		absPath = resolved
		if text == "" {
			data, readErr := os.ReadFile(absPath)
			if readErr != nil {
				return nil, fmt.Errorf("failed to read file %s: %w", absPath, readErr)
			}
			text = string(data)
		}
	}

	var (
		fogRes  *fog.FogResult
		slopRes *slop.SlopResult
		valeRes *vale.ValeResult
		seoRes  *seo.SEOResult
	)

	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		var err error
		fogRes, err = fog.Analyze(fog.FogParams{Text: text, Path: absPath}, fog.Config{WorkspaceDir: cfg.WorkspaceDir})
		if err != nil {
			return fmt.Errorf("fog analysis failed: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		var err error
		slopRes, err = slop.Analyze(slop.SlopParams{Text: text, Path: absPath}, slop.Config{WorkspaceDir: cfg.WorkspaceDir})
		if err != nil {
			return fmt.Errorf("slop analysis failed: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		var err error
		valeRes, err = vale.Analyze(gctx, vale.ValeParams{Text: text, Path: absPath}, vale.Config{
			WorkspaceDir: cfg.WorkspaceDir,
			ValeBinPath:  cfg.ValeBinPath,
		})
		if err != nil {
			return fmt.Errorf("vale analysis failed: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		var err error
		seoRes, err = seo.Analyze(gctx, seo.SEOParams{
			HTML:    text,
			Path:    absPath,
			Keyword: params.Keyword,
			DocType: params.DocType,
		}, seo.Config{WorkspaceDir: cfg.WorkspaceDir})
		if err != nil {
			return fmt.Errorf("seo analysis failed: %w", err)
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	blocks, err := BuildBlockHealthTelemetry(fogRes, slopRes, valeRes)
	if err != nil {
		return nil, err
	}

	return &Result{
		Fog:    fogRes,
		Slop:   slopRes,
		Vale:   valeRes,
		SEO:    seoRes,
		Blocks: blocks,
	}, nil
}

// BuildBlockHealthTelemetry merges fog, slop, and vale diagnostics per Markdown block.
func BuildBlockHealthTelemetry(fogRes *fog.FogResult, slopRes *slop.SlopResult, valeRes *vale.ValeResult) ([]BlockHealthTelemetry, error) {
	if fogRes == nil || len(fogRes.Paragraphs) == 0 {
		return []BlockHealthTelemetry{}, nil
	}

	var slopCap int
	if slopRes != nil {
		slopCap = len(slopRes.Paragraphs)
	}
	slopByRange := make(map[[2]int]slop.ParagraphSlop, slopCap)
	if slopRes != nil {
		for _, sp := range slopRes.Paragraphs {
			slopByRange[[2]int{sp.StartLine, sp.EndLine}] = sp
		}
	}

	valeAlerts, err := parseValeAlerts(valeRes)
	if err != nil {
		return nil, fmt.Errorf("failed to parse Vale JSON output for block telemetry: %w", err)
	}

	blocks := make([]BlockHealthTelemetry, 0, len(fogRes.Paragraphs))
	for _, fp := range fogRes.Paragraphs {
		sp, hasSlop := slopByRange[[2]int{fp.StartLine, fp.EndLine}]
		slopScore := 0.0
		if hasSlop {
			slopScore = sp.SlopScore
		}

		vErrors := 0
		vWarnings := 0
		for _, a := range valeAlerts {
			if a.Line >= fp.StartLine && a.Line <= fp.EndLine {
				switch strings.ToLower(a.Severity) {
				case "error":
					vErrors++
				case "warning":
					vWarnings++
				}
			}
		}

		effectiveFog := fp.FogIndex
		if fp.BlockType == "heading" || fp.TotalWords < 8 {
			effectiveFog = 0
		}

		health := 100.0
		if effectiveFog > 16.0 {
			health -= (effectiveFog - 16.0) * 2.2
		}
		health -= slopScore * 0.45
		health -= float64(vErrors) * 8.0
		if health < 0.0 {
			health = 0.0
		}
		health = math.Round(health*100) / 100

		var tint string
		switch {
		case health >= 96.0 && vErrors == 0 && slopScore == 0 && (effectiveFog == 0 || effectiveFog <= 16.0):
			tint = "pristine"
		case health >= 88.0:
			tint = "clean"
		case health >= 76.0:
			tint = "mild"
		case health >= 64.0:
			tint = "fair"
		case health >= 50.0:
			tint = "warn"
		case health >= 36.0:
			tint = "high"
		default:
			tint = "bad"
		}

		blocks = append(blocks, BlockHealthTelemetry{
			BlockIndex:   fp.BlockIndex,
			BlockType:    fp.BlockType,
			StartLine:    fp.StartLine,
			EndLine:      fp.EndLine,
			WordCount:    fp.TotalWords,
			FogIndex:     fp.FogIndex,
			SlopScore:    slopScore,
			ValeErrors:   vErrors,
			ValeWarnings: vWarnings,
			HealthScore:  health,
			HeatmapTint:  tint,
		})
	}

	return blocks, nil
}

// ExtractPillMetrics derives toolbar and footer summary metrics from an audit Result.
func ExtractPillMetrics(rawText string, res *Result) (*PillMetrics, error) {
	if res == nil {
		return nil, fmt.Errorf("extractPillMetrics requires a non-nil audit result")
	}

	normalized := strings.ReplaceAll(rawText, "\r\n", "\n")
	words := len(strings.Fields(normalized))

	valeAlerts, err := parseValeAlerts(res.Vale)
	if err != nil {
		return nil, fmt.Errorf("failed to parse Vale JSON output: %w", err)
	}

	var fogVal *float64
	if res.Fog != nil {
		v := math.Round(res.Fog.FogIndex*10) / 10
		fogVal = &v
	}

	var slopVal *int
	jargonCount := 0
	if res.Slop != nil {
		v := int(math.Round(res.Slop.OverallScore))
		slopVal = &v
		for _, f := range res.Slop.Findings {
			if f.Category == "lexical" {
				jargonCount++
			}
		}
	}

	var seoVal, geoVal *int
	if res.SEO != nil {
		s := res.SEO.Score
		g := res.SEO.GEOScore
		seoVal = &s
		geoVal = &g
	}

	blocks := res.Blocks
	if blocks == nil {
		blocks = []BlockHealthTelemetry{}
	}

	return &PillMetrics{
		Fog:         fogVal,
		Slop:        slopVal,
		Vale:        len(valeAlerts),
		SEO:         seoVal,
		GEO:         geoVal,
		Words:       words,
		JargonCount: jargonCount,
		BlockHealth: blocks,
	}, nil
}

func parseValeAlerts(valeRes *vale.ValeResult) ([]valeAlertJSON, error) {
	if valeRes == nil || strings.TrimSpace(valeRes.Output) == "" {
		return nil, nil
	}
	trimmed := strings.TrimSpace(valeRes.Output)
	if strings.HasPrefix(trimmed, "[") {
		var list []valeAlertJSON
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var rawMap map[string][]valeAlertJSON
	if err := json.Unmarshal([]byte(trimmed), &rawMap); err != nil {
		return nil, err
	}
	var out []valeAlertJSON
	for _, alerts := range rawMap {
		out = append(out, alerts...)
	}
	return out, nil
}
