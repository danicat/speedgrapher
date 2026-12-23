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

package fog

import (
	"regexp"
	"strings"
)

var (
	htmlCommentRe     = regexp.MustCompile(`(?s)<!--.*?-->`)
	gfmSepCellRe      = regexp.MustCompile(`^:?-{1,}:?$`)
	hrRe              = regexp.MustCompile(`^(?:\*\s*){3,}$|^(?:-\s*){3,}$|^(?:_\s*){3,}$`)
	headingRe         = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	listItemRe        = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?`)
	blockquoteAlertRe = regexp.MustCompile(`(?i)^\s*\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*`)
	mdHugoLinkRe      = regexp.MustCompile(`(?s)\[([^\]]+)\]\(\s*\{\{.*?\}\}\s*\)`)
	mdHugoImageRe     = regexp.MustCompile(`(?s)!\[([^\]]*)\]\(\s*\{\{.*?\}\}\s*\)`)
	mdLinkRe          = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdImageRe         = regexp.MustCompile(`!\[([^\]]*)\]\([^)]+\)`)
	inlineCodeSpanRe  = regexp.MustCompile("``.*?``|`[^`]*`")
	inlineCodeRe      = regexp.MustCompile("`([^`]*)`")
	shortcodeRe       = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	htmlTagRe         = regexp.MustCompile(`(?s)<[^>]*>`)
	sentenceEndRe     = regexp.MustCompile(`[.!?]+["'”’)\]*_]*(?:\s+|$)`)

	nonTerminalAbbreviations = map[string]bool{
		"vs": true, "e.g": true, "i.e": true, "mr": true, "mrs": true,
		"ms": true, "dr": true, "prof": true, "fig": true, "eq": true, "cf": true,
	}
)

// ProseBlock represents a segmented 1-indexed Markdown prose block.
type ProseBlock struct {
	BlockIndex int
	BlockType  string // "paragraph" | "blockquote" | "list" | "heading"
	StartLine  int
	EndLine    int
	RawText    string
	CleanText  string
	CleanLines []string
}

// maskSpaces preserves newlines while replacing all other characters with spaces.
func maskSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// maskHTMLComments replaces <!-- ... --> comments with spaces while preserving line numbers.
func maskHTMLComments(raw string) string {
	return htmlCommentRe.ReplaceAllStringFunc(raw, maskSpaces)
}

// isGFMTableSeparator reports whether line is a GitHub-Flavored Markdown table delimiter row.
func isGFMTableSeparator(line string) bool {
	s := strings.TrimSpace(line)
	if !strings.Contains(s, "|") || !strings.Contains(s, "-") {
		return false
	}
	s = strings.TrimPrefix(s, "|")
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}
	cells := strings.Split(s, "|")
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		if !gfmSepCellRe.MatchString(strings.TrimSpace(cell)) {
			return false
		}
	}
	return true
}

// MaskNonProseLines replaces YAML/TOML frontmatter, fenced code blocks, HTML comments,
// horizontal rules, and GFM pipe tables with empty lines while preserving exact 1-indexed line numbers.
func MaskNonProseLines(raw string) []string {
	masked := maskHTMLComments(raw)
	lines := strings.Split(masked, "\n")

	inFrontmatter := false
	frontmatterDelim := ""
	inFence := false
	fenceMarker := ""
	seenContent := false

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		trimmed := strings.TrimSpace(line)
		if !seenContent && trimmed == "" {
			continue
		}

		if !seenContent && idx == 0 && (trimmed == "---" || trimmed == "+++") {
			inFrontmatter = true
			frontmatterDelim = trimmed
			seenContent = true
			lines[idx] = ""
			continue
		}
		seenContent = true

		if inFrontmatter {
			lines[idx] = ""
			if trimmed == frontmatterDelim || (frontmatterDelim == "---" && trimmed == "...") {
				inFrontmatter = false
			}
			continue
		}

		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				inFence = true
				fenceMarker = "```"
				lines[idx] = ""
				continue
			}
			if strings.HasPrefix(trimmed, "~~~") {
				inFence = true
				fenceMarker = "~~~"
				lines[idx] = ""
				continue
			}
		} else {
			lines[idx] = ""
			if strings.HasPrefix(trimmed, fenceMarker) {
				inFence = false
				fenceMarker = ""
			}
			continue
		}

		if strings.Contains(line, "|") && !headingRe.MatchString(trimmed) && idx+1 < len(lines) && isGFMTableSeparator(lines[idx+1]) {
			lines[idx] = ""
			lines[idx+1] = ""
			j := idx + 2
			for j < len(lines) {
				jt := strings.TrimSpace(lines[j])
				if jt == "" || !strings.Contains(lines[j], "|") || strings.HasPrefix(jt, "```") || strings.HasPrefix(jt, "~~~") || headingRe.MatchString(jt) || hrRe.MatchString(jt) {
					break
				}
				lines[j] = ""
				j++
			}
			idx = j - 1
			continue
		}

		if isGFMTableSeparator(trimmed) || hrRe.MatchString(trimmed) {
			lines[idx] = ""
		}
	}

	return lines
}

// cleanProseLine strips Markdown formatting tokens from a single prose line for word/sentence counting.
func cleanProseLine(line string) string {
	s := mdHugoImageRe.ReplaceAllString(line, "$1")
	s = mdHugoLinkRe.ReplaceAllString(s, "$1")
	s = mdImageRe.ReplaceAllString(s, "$1")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = inlineCodeRe.ReplaceAllString(s, "$1")
	s = shortcodeRe.ReplaceAllString(s, " ")
	s = htmlTagRe.ReplaceAllString(s, " ")
	if m := headingRe.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		s = m[2]
	}
	s = strings.TrimLeft(s, "> \t")
	s = blockquoteAlertRe.ReplaceAllString(s, "")
	s = listItemRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func replaceInlineCodeWithPlaceholders(line string) string {
	return inlineCodeSpanRe.ReplaceAllStringFunc(line, func(m string) string {
		inner := strings.Trim(m, "`")
		n := len(strings.Fields(inner))
		if n == 0 {
			return " "
		}
		return strings.Repeat("code ", n-1) + "code"
	})
}

func cleanProseLineForMetrics(line string) string {
	return cleanProseLine(replaceInlineCodeWithPlaceholders(line))
}

// prepareProseForMetrics removes non-prose blocks (frontmatter, code blocks, HTML comments,
// horizontal rules, GFM pipe tables), replaces inline code spans with neutral word placeholders,
// and filters headings unless the document contains only headings.
func prepareProseForMetrics(raw string) string {
	lines := MaskNonProseLines(raw)
	nonHeading := make([]string, 0, len(lines))
	headings := make([]string, 0, 4)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		c := cleanProseLineForMetrics(line)
		if c == "" {
			continue
		}
		if headingRe.MatchString(trimmed) {
			headings = append(headings, c)
		} else {
			nonHeading = append(nonHeading, c)
		}
	}

	if len(nonHeading) > 0 {
		return strings.Join(nonHeading, "\n")
	}
	return strings.Join(headings, "\n")
}

const (
	sentinelDot   = '\x00'
	sentinelBang  = '\x01'
	sentinelQuery = '\x02'
)

func protectInlineCodePunct(s string) string {
	return inlineCodeSpanRe.ReplaceAllStringFunc(s, func(m string) string {
		var b strings.Builder
		b.Grow(len(m))
		for i := 0; i < len(m); i++ {
			switch m[i] {
			case '.':
				b.WriteByte(sentinelDot)
			case '!':
				b.WriteByte(sentinelBang)
			case '?':
				b.WriteByte(sentinelQuery)
			default:
				b.WriteByte(m[i])
			}
		}
		return b.String()
	})
}

func restoreInlineCodePunct(s string) string {
	return strings.NewReplacer(
		string(sentinelDot), ".",
		string(sentinelBang), "!",
		string(sentinelQuery), "?",
	).Replace(s)
}

func isSingleDotRun(s string) bool {
	if len(s) == 0 || s[0] != '.' {
		return false
	}
	if len(s) == 1 {
		return true
	}
	return s[1] != '.' && s[1] != '!' && s[1] != '?'
}

func findSentenceBoundaryIndices(text string) [][2]int {
	rawMatches := sentenceEndRe.FindAllStringIndex(text, -1)
	if len(rawMatches) == 0 {
		return nil
	}

	boundaries := make([][2]int, 0, len(rawMatches))
	for _, loc := range rawMatches {
		start, end := loc[0], loc[1]
		if end < len(text) && isSingleDotRun(text[start:end]) {
			tokStart := start
			for tokStart > 0 {
				b := text[tokStart-1]
				if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '.' {
					tokStart--
				} else {
					break
				}
			}
			tok := strings.ToLower(strings.TrimLeft(text[tokStart:start], "."))
			if nonTerminalAbbreviations[tok] {
				continue
			}
		}
		boundaries = append(boundaries, [2]int{start, end})
	}
	return boundaries
}

func countSentenceTerminators(prepared string) int {
	return len(findSentenceBoundaryIndices(prepared))
}

// SplitSentences splits prose into sentences while ignoring punctuation inside inline code,
// decimals, dotted identifiers, and common non-terminal abbreviations.
func SplitSentences(text string) []string {
	protected := protectInlineCodePunct(text)
	boundaries := findSentenceBoundaryIndices(protected)
	if len(boundaries) == 0 {
		trimmed := strings.TrimSpace(restoreInlineCodePunct(protected))
		if trimmed == "" {
			return nil
		}
		return []string{trimmed}
	}

	sentences := make([]string, 0, len(boundaries)+1)
	prev := 0
	for _, b := range boundaries {
		endNoWS := b[1]
		for endNoWS > b[0] && (protected[endNoWS-1] == ' ' || protected[endNoWS-1] == '\t' || protected[endNoWS-1] == '\n' || protected[endNoWS-1] == '\r') {
			endNoWS--
		}
		piece := strings.TrimSpace(restoreInlineCodePunct(protected[prev:endNoWS]))
		if piece != "" {
			sentences = append(sentences, piece)
		}
		prev = b[1]
	}
	if prev < len(protected) {
		tail := strings.TrimSpace(restoreInlineCodePunct(protected[prev:]))
		if tail != "" {
			sentences = append(sentences, tail)
		}
	}
	return sentences
}

// SplitBlockSentences splits a ProseBlock into sentences while protecting inline code punctuation.
func SplitBlockSentences(blk ProseBlock) []string {
	rawLines := strings.Split(blk.RawText, "\n")
	cleaned := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		p := protectInlineCodePunct(line)
		c := cleanProseLine(p)
		if c != "" {
			cleaned = append(cleaned, c)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	return SplitSentences(strings.Join(cleaned, " "))
}

// SegmentBlocks segments Markdown text into 1-indexed prose blocks
// (paragraph, blockquote, list, heading), skipping frontmatter, code blocks, HTML comments,
// horizontal rules, and GFM pipe tables.
func SegmentBlocks(raw string) []ProseBlock {
	origLines := strings.Split(maskHTMLComments(raw), "\n")
	maskedLines := MaskNonProseLines(raw)

	var blocks []ProseBlock
	var currType string
	currStart := 0
	currEnd := 0
	var currRaw []string
	var currClean []string

	flush := func() {
		if currType == "" || len(currClean) == 0 {
			currType = ""
			currRaw = nil
			currClean = nil
			return
		}
		cleanJoined := strings.TrimSpace(strings.Join(currClean, " "))
		if cleanJoined != "" {
			cleanCopy := make([]string, len(currClean))
			copy(cleanCopy, currClean)
			blocks = append(blocks, ProseBlock{
				BlockIndex: len(blocks),
				BlockType:  currType,
				StartLine:  currStart,
				EndLine:    currEnd,
				RawText:    strings.Join(currRaw, "\n"),
				CleanText:  cleanJoined,
				CleanLines: cleanCopy,
			})
		}
		currType = ""
		currRaw = nil
		currClean = nil
	}

	for idx, line := range maskedLines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			flush()
			continue
		}

		cleaned := cleanProseLine(line)
		if cleaned == "" {
			flush()
			continue
		}

		// Heading is always a single-line block
		if headingRe.MatchString(trimmed) {
			flush()
			blocks = append(blocks, ProseBlock{
				BlockIndex: len(blocks),
				BlockType:  "heading",
				StartLine:  lineNum,
				EndLine:    lineNum,
				RawText:    origLines[idx],
				CleanText:  cleaned,
				CleanLines: []string{cleaned},
			})
			continue
		}

		var lineType string
		switch {
		case strings.HasPrefix(trimmed, ">"):
			lineType = "blockquote"
		case listItemRe.MatchString(line):
			lineType = "list"
		case currType == "list" && (strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")):
			lineType = "list"
		default:
			lineType = "paragraph"
		}

		if currType != "" && currType != lineType {
			flush()
		}
		if currType == "" {
			currType = lineType
			currStart = lineNum
		}
		currEnd = lineNum
		currRaw = append(currRaw, origLines[idx])
		currClean = append(currClean, cleaned)
	}
	flush()

	return blocks
}
