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
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

var (
	reviewTagRe  = regexp.MustCompile(`(?is)^<!--\s*review(?:\(((?:[^")]|"(?:\\.|[^"\\])*")*)\))?:\s*([\s\S]*?)\s*-->$`)
	reviewAttrRe = regexp.MustCompile(`([a-zA-Z0-9_-]+)\s*=\s*"((?:\\.|[^"\\])*)"`)
)

// ReviewComment represents a single <!-- review: ... --> HTML comment in Markdown.
type ReviewComment struct {
	ID    string `json:"id"`
	Quote string `json:"quote,omitempty"`
	Ts    string `json:"ts,omitempty"`
	Text  string `json:"text"`
	Line  int    `json:"line"`
}

// ParseReviewComments extracts all <!-- review: ... --> tags from Markdown content.
func ParseReviewComments(content string) []ReviewComment {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]ReviewComment, 0)
	seq := 0

	for idx, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ">"))
		c, ok := parseReviewLine(trimmed, idx+1, &seq)
		if ok {
			out = append(out, c)
		}
	}
	return out
}

func parseReviewLine(trimmed string, lineNum int, seq *int) (ReviewComment, bool) {
	m := reviewTagRe.FindStringSubmatch(trimmed)
	if m == nil {
		return ReviewComment{}, false
	}
	text := strings.TrimSpace(m[2])
	if text == "" || text == "..." || text == "…" {
		return ReviewComment{}, false
	}

	attrs := make(map[string]string)
	for _, am := range reviewAttrRe.FindAllStringSubmatch(m[1], -1) {
		val := strings.ReplaceAll(am[2], `\"`, `"`)
		val = strings.ReplaceAll(val, `\\`, `\`)
		attrs[strings.ToLower(am[1])] = val
	}

	*seq++
	id := attrs["id"]
	if id == "" {
		id = fmt.Sprintf("rev-line-%d-%d", lineNum, *seq)
	}

	return ReviewComment{
		ID:    id,
		Quote: attrs["quote"],
		Ts:    attrs["ts"],
		Text:  text,
		Line:  lineNum,
	}, true
}

func formatReviewCommentTag(c ReviewComment) string {
	safeText := strings.TrimSpace(strings.ReplaceAll(c.Text, "-->", "--&gt;"))
	if safeText == "" {
		return ""
	}
	if c.ID == "" && c.Quote == "" && c.Ts == "" {
		return fmt.Sprintf("<!-- review: %s -->", safeText)
	}
	parts := make([]string, 0, 3)
	if c.ID != "" {
		parts = append(parts, fmt.Sprintf(`id="%s"`, escapeAttrValue(c.ID)))
	}
	if c.Quote != "" {
		q := strings.Join(strings.Fields(c.Quote), " ")
		if q != "" {
			parts = append(parts, fmt.Sprintf(`quote="%s"`, escapeAttrValue(q)))
		}
	}
	if c.Ts != "" {
		parts = append(parts, fmt.Sprintf(`ts="%s"`, escapeAttrValue(c.Ts)))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("<!-- review: %s -->", safeText)
	}
	return fmt.Sprintf("<!-- review(%s): %s -->", strings.Join(parts, ", "), safeText)
}

func escapeAttrValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// ReviewCommentActionParams specifies an atomic review comment operation on a Markdown file.
type ReviewCommentActionParams struct {
	Path      string `json:"path"`
	Action    string `json:"action"` // "list" | "add" | "update" | "resolve"
	Line      int    `json:"line,omitempty"`
	CommentID string `json:"commentId,omitempty"`
	Text      string `json:"text,omitempty"`
	Quote     string `json:"quote,omitempty"`
}

// applyReviewCommentMutation re-reads the file fresh from disk, applies add/update/resolve,
// and writes the updated Markdown back to disk.
func applyReviewCommentMutation(canonicalPath string, params ReviewCommentActionParams) (updatedContent string, comments []ReviewComment, err error) {
	rawBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		return "", nil, fmt.Errorf("failed to read %q: %w", canonicalPath, err)
	}
	content := strings.ReplaceAll(string(rawBytes), "\r\n", "\n")
	action := strings.ToLower(strings.TrimSpace(params.Action))
	if action == "" {
		action = "list"
	}

	if action == "list" {
		return content, ParseReviewComments(content), nil
	}

	lines := strings.Split(content, "\n")
	nowTs := time.Now().UTC().Format("2006-01-02 15:04")

	switch action {
	case "add":
		text := strings.TrimSpace(params.Text)
		if text == "" {
			return "", nil, fmt.Errorf("non-empty 'text' is required for review comment 'add'")
		}
		id := strings.TrimSpace(params.CommentID)
		if id == "" {
			id = fmt.Sprintf("rev-%d", time.Now().UnixMilli())
		}
		tag := formatReviewCommentTag(ReviewComment{
			ID:    id,
			Quote: strings.TrimSpace(params.Quote),
			Ts:    nowTs,
			Text:  text,
		})
		insertAfter := params.Line
		if insertAfter <= 0 || insertAfter > len(lines) {
			insertAfter = len(lines)
		}
		// Insert immediately after the target line (1-indexed).
		idx := insertAfter
		newLines := make([]string, 0, len(lines)+1)
		newLines = append(newLines, lines[:idx]...)
		newLines = append(newLines, tag)
		newLines = append(newLines, lines[idx:]...)
		updatedContent = strings.Join(newLines, "\n")

	case "update":
		text := strings.TrimSpace(params.Text)
		if text == "" {
			return "", nil, fmt.Errorf("non-empty 'text' is required for review comment 'update'")
		}
		seq := 0
		found := false
		for idx, line := range lines {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ">"))
			c, ok := parseReviewLine(trimmed, idx+1, &seq)
			if !ok {
				continue
			}
			if matchReviewTarget(c, idx+1, params.CommentID, params.Line) {
				c.Text = text
				c.Ts = nowTs
				if params.Quote != "" {
					c.Quote = strings.TrimSpace(params.Quote)
				}
				lines[idx] = formatReviewCommentTag(c)
				found = true
				break
			}
		}
		if !found {
			return "", nil, fmt.Errorf("review comment not found on disk (id=%q, line=%d)", params.CommentID, params.Line)
		}
		updatedContent = strings.Join(lines, "\n")

	case "resolve":
		seq := 0
		found := false
		newLines := make([]string, 0, len(lines))
		for idx, line := range lines {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ">"))
			c, ok := parseReviewLine(trimmed, idx+1, &seq)
			if ok && !found && matchReviewTarget(c, idx+1, params.CommentID, params.Line) {
				found = true
				continue
			}
			newLines = append(newLines, line)
		}
		if !found {
			return "", nil, fmt.Errorf("review comment not found on disk (id=%q, line=%d)", params.CommentID, params.Line)
		}
		updatedContent = strings.Join(newLines, "\n")

	default:
		return "", nil, fmt.Errorf("unknown review comment action %q (expected list, add, update, or resolve)", params.Action)
	}

	if err := os.WriteFile(canonicalPath, []byte(updatedContent), 0644); err != nil {
		return "", nil, fmt.Errorf("failed to write %q: %w", canonicalPath, err)
	}
	return updatedContent, ParseReviewComments(updatedContent), nil
}

func matchReviewTarget(c ReviewComment, lineNum int, commentID string, targetLine int) bool {
	if commentID != "" && c.ID == commentID {
		return true
	}
	if targetLine > 0 && lineNum == targetLine {
		return true
	}
	return false
}
