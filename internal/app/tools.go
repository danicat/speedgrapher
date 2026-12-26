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
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/danicat/mcp-app-kit/mcpui"
	"github.com/danicat/speedgrapher/internal/vale"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var validStudioLenses = map[string]bool{
	"heatmap": true,
	"slop":    true,
	"vale":    true,
	"fog":     true,
}

func normalizeLenses(raw []string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		lens := strings.ToLower(strings.TrimSpace(item))
		if lens == "" {
			continue
		}
		if !validStudioLenses[lens] {
			return nil, fmt.Errorf("unknown lens %q: expected one of heatmap, slop, vale, fog", item)
		}
		if !seen[lens] {
			seen[lens] = true
			out = append(out, lens)
		}
	}
	return out, nil
}

// SpeedgrapherAuditParams specifies inputs for the model-visible speedgrapher_audit tool.
type SpeedgrapherAuditParams struct {
	Path      string `json:"path,omitempty" jsonschema:"Optional path to a Markdown file to audit."`
	Text      string `json:"text,omitempty" jsonschema:"Optional inline Markdown text to audit."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional workspace or linked Git worktree root directory."`
	DocType   string `json:"doc_type,omitempty" jsonschema:"Optional SEO profile override: 'auto', 'doc', or 'page'."`
	Keyword   string `json:"keyword,omitempty" jsonschema:"Optional target SEO keyword."`
}

func (rt *runtimeApp) handleSpeedgrapherAudit(ctx context.Context, req *mcp.CallToolRequest, in SpeedgrapherAuditParams) (*mcp.CallToolResult, AuditTextResult, error) {
	_, out, err := rt.handleAppAuditText(ctx, req, AuditTextParams{
		Text:      in.Text,
		Path:      in.Path,
		Workspace: in.Workspace,
		DocType:   in.DocType,
		Keyword:   in.Keyword,
	})
	if err != nil {
		return nil, AuditTextResult{}, err
	}
	summary := "Audit complete."
	if out.Metrics != nil {
		fogStr := "n/a"
		if out.Metrics.Fog != nil {
			fogStr = fmt.Sprintf("%.1f", *out.Metrics.Fog)
		}
		slopStr := "n/a"
		if out.Metrics.Slop != nil {
			slopStr = fmt.Sprintf("%d", *out.Metrics.Slop)
		}
		seoStr := "n/a"
		if out.Metrics.SEO != nil {
			seoStr = fmt.Sprintf("%d", *out.Metrics.SEO)
		}
		summary = fmt.Sprintf(
			"Audit complete: %d words, %d blocks, Fog %s, Slop %s, Vale %d, SEO %s.",
			out.Metrics.Words, len(out.Metrics.BlockHealth), fogStr, slopStr, out.Metrics.Vale, seoStr,
		)
	}
	return mcpui.TextResult(summary), out, nil
}

// SpeedgrapherValeRulesParams specifies inputs for the model-visible speedgrapher_vale_rules tool.
type SpeedgrapherValeRulesParams struct {
	vale.ValeRuleActionParams
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional workspace root directory (required when modifying local workspace Vale config)."`
}

func (rt *runtimeApp) handleSpeedgrapherValeRules(_ context.Context, _ *mcp.CallToolRequest, in SpeedgrapherValeRulesParams) (*mcp.CallToolResult, *vale.ValeConfigState, error) {
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, nil, err
	}
	if ws == "" && strings.EqualFold(strings.TrimSpace(in.Scope), "local") {
		return nil, nil, fmt.Errorf("missing required workspace directory for local Vale scope")
	}

	res, err := vale.ManageRules(in.ValeRuleActionParams, vale.Config{
		WorkspaceDir: ws,
		ValeBinPath:  rt.cfg.ValeBinPath,
	})
	if err != nil {
		rt.logger.Errorf("speedgrapher_vale_rules failed: %v", err)
		return nil, nil, err
	}
	summary := fmt.Sprintf("Vale rules (%s): %d rules, %d vocabulary terms.", strings.ToLower(strings.TrimSpace(in.Action)), len(res.Rules), len(res.MergedVocabTerms))
	return mcpui.TextResult(summary), res, nil
}

// ReviewNote represents a single inline <!-- review(...) --> comment in a Markdown file.
type ReviewNote struct {
	ID        string `json:"id"`
	Line      int    `json:"line"`
	Quote     string `json:"quote,omitempty"`
	Timestamp string `json:"ts,omitempty"`
	Body      string `json:"body"`
}

// SpeedgrapherReviewParams specifies inputs for the model-visible speedgrapher_review tool.
type SpeedgrapherReviewParams struct {
	Action    string `json:"action" jsonschema:"Required action: 'list', 'add', 'resolve', or 'delete'."`
	Path      string `json:"path" jsonschema:"Path to the Markdown file."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional workspace or linked Git worktree root directory."`
	Line      int    `json:"line,omitempty" jsonschema:"1-indexed line number (for 'add': insert review note after this line, or append if omitted; for 'resolve'/'delete': match note at this line)."`
	Quote     string `json:"quote,omitempty" jsonschema:"Optional quoted excerpt for 'add'."`
	Body      string `json:"body,omitempty" jsonschema:"Review comment text (required for 'add')."`
	ID        string `json:"id,omitempty" jsonschema:"Review note ID (for 'resolve' or 'delete')."`
}

// SpeedgrapherReviewResult is returned by speedgrapher_review.
type SpeedgrapherReviewResult struct {
	Path   string       `json:"path"`
	Action string       `json:"action"`
	Notes  []ReviewNote `json:"notes"`
	Count  int          `json:"count"`
}

var (
	reviewLineRe = regexp.MustCompile(`(?i)^<!--\s*review(?:\(((?:[^")]|"(?:\\.|[^"\\])*")*)\))?:\s*([\s\S]*?)\s*-->$`)
	reviewAttrRe = regexp.MustCompile(`([a-zA-Z0-9_-]+)\s*=\s*"((?:\\.|[^"\\])*)"`)
)

func parseReviewLine(rawLine string, lineNum int) (ReviewNote, bool) {
	trimmed := strings.TrimSpace(rawLine)
	m := reviewLineRe.FindStringSubmatch(trimmed)
	if len(m) < 3 {
		return ReviewNote{}, false
	}
	body := strings.TrimSpace(m[2])
	if body == "" || body == "..." || body == "…" {
		return ReviewNote{}, false
	}
	attrs := map[string]string{}
	for _, am := range reviewAttrRe.FindAllStringSubmatch(m[1], -1) {
		val := strings.ReplaceAll(am[2], `\"`, `"`)
		val = strings.ReplaceAll(val, `\\`, `\`)
		attrs[strings.ToLower(am[1])] = val
	}
	id := attrs["id"]
	if id == "" {
		id = fmt.Sprintf("line-%d", lineNum)
	}
	return ReviewNote{
		ID:        id,
		Line:      lineNum,
		Quote:     attrs["quote"],
		Timestamp: attrs["ts"],
		Body:      body,
	}, true
}

func parseAllReviewNotes(content string) []ReviewNote {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	notes := make([]ReviewNote, 0)
	for i, line := range lines {
		if note, ok := parseReviewLine(line, i+1); ok {
			notes = append(notes, note)
		}
	}
	return notes
}

func escapeReviewAttr(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func formatReviewLine(id, quote, ts, body string) string {
	cleanBody := strings.TrimSpace(strings.ReplaceAll(body, "-->", "--&gt;"))
	var parts []string
	if id != "" {
		parts = append(parts, fmt.Sprintf(`id="%s"`, escapeReviewAttr(id)))
	}
	if q := escapeReviewAttr(quote); q != "" {
		parts = append(parts, fmt.Sprintf(`quote="%s"`, q))
	}
	if ts != "" {
		parts = append(parts, fmt.Sprintf(`ts="%s"`, escapeReviewAttr(ts)))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("<!-- review: %s -->", cleanBody)
	}
	return fmt.Sprintf("<!-- review(%s): %s -->", strings.Join(parts, ", "), cleanBody)
}

func generateReviewID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("rev-%d", time.Now().UnixNano())
	}
	return "rev-" + hex.EncodeToString(b[:])
}

func (rt *runtimeApp) handleSpeedgrapherReview(_ context.Context, _ *mcp.CallToolRequest, in SpeedgrapherReviewParams) (*mcp.CallToolResult, SpeedgrapherReviewResult, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "list", "add", "resolve", "delete":
	default:
		return nil, SpeedgrapherReviewResult{}, fmt.Errorf("invalid review action %q: expected list, add, resolve, or delete", in.Action)
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, SpeedgrapherReviewResult{}, fmt.Errorf("missing required \"path\" parameter")
	}
	ws, err := rt.validateOptionalWorkspace(in.Workspace)
	if err != nil {
		return nil, SpeedgrapherReviewResult{}, err
	}

	forWrite := action != "list"
	canonicalPath, err := resolveMarkdownPathWithGuard(in.Path, "", ws, rt.cfg.PluginRoot, forWrite)
	if err != nil {
		return nil, SpeedgrapherReviewResult{}, err
	}

	st, err := os.Stat(canonicalPath)
	if err != nil {
		return nil, SpeedgrapherReviewResult{}, fmt.Errorf("failed to stat %q: %w", canonicalPath, err)
	}
	if st.Size() > MaxDocBytes {
		return nil, SpeedgrapherReviewResult{}, fmt.Errorf("document %q is %d bytes, exceeding the %d-byte limit", canonicalPath, st.Size(), MaxDocBytes)
	}

	rawBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		return nil, SpeedgrapherReviewResult{}, fmt.Errorf("failed to read %q: %w", canonicalPath, err)
	}
	content := string(rawBytes)
	lineEnding := "\n"
	if strings.Contains(content, "\r\n") {
		lineEnding = "\r\n"
	}

	if action == "list" {
		notes := parseAllReviewNotes(content)
		return mcpui.TextResult(fmt.Sprintf("Found %d review note(s) in %s.", len(notes), canonicalPath)), SpeedgrapherReviewResult{
			Path:   canonicalPath,
			Action: action,
			Notes:  notes,
			Count:  len(notes),
		}, nil
	}

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	hadTrailingNL := strings.HasSuffix(normalized, "\n")
	lines := strings.Split(strings.TrimSuffix(normalized, "\n"), "\n")
	if normalized == "" {
		lines = nil
	}

	switch action {
	case "add":
		body := strings.TrimSpace(in.Body)
		if body == "" {
			return nil, SpeedgrapherReviewResult{}, fmt.Errorf("review action \"add\" requires non-empty \"body\"")
		}
		id := strings.TrimSpace(in.ID)
		if id == "" {
			id = generateReviewID()
		}
		tag := formatReviewLine(id, in.Quote, time.Now().UTC().Format(time.RFC3339), body)
		insertIdx := len(lines)
		if in.Line > 0 {
			if in.Line > len(lines) {
				return nil, SpeedgrapherReviewResult{}, fmt.Errorf("line %d is out of range (document has %d lines)", in.Line, len(lines))
			}
			insertIdx = in.Line
		}
		updated := make([]string, 0, len(lines)+1)
		updated = append(updated, lines[:insertIdx]...)
		updated = append(updated, tag)
		updated = append(updated, lines[insertIdx:]...)
		lines = updated

	case "resolve", "delete":
		targetID := strings.TrimSpace(in.ID)
		if targetID == "" && in.Line <= 0 {
			return nil, SpeedgrapherReviewResult{}, fmt.Errorf("review action %q requires either \"id\" or \"line\"", action)
		}
		removedIdx := -1
		for i, line := range lines {
			note, ok := parseReviewLine(line, i+1)
			if !ok {
				continue
			}
			if (targetID != "" && note.ID == targetID) || (targetID == "" && in.Line == i+1) {
				removedIdx = i
				break
			}
		}
		if removedIdx < 0 {
			return nil, SpeedgrapherReviewResult{}, fmt.Errorf("review note not found (id=%q, line=%d)", targetID, in.Line)
		}
		lines = append(lines[:removedIdx], lines[removedIdx+1:]...)
	}

	rebuilt := strings.Join(lines, lineEnding)
	if hadTrailingNL || len(lines) > 0 {
		rebuilt += lineEnding
	}
	if err := writeFileAtomic(canonicalPath, []byte(rebuilt)); err != nil {
		return nil, SpeedgrapherReviewResult{}, fmt.Errorf("failed to write %q: %w", canonicalPath, err)
	}

	notes := parseAllReviewNotes(rebuilt)
	return mcpui.TextResult(fmt.Sprintf("Review %s succeeded (%d remaining note(s) in %s).", action, len(notes), canonicalPath)), SpeedgrapherReviewResult{
		Path:   canonicalPath,
		Action: action,
		Notes:  notes,
		Count:  len(notes),
	}, nil
}
