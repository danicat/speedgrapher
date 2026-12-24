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
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	FogCategoryUnreadable   = "Unreadable: Likely incomprehensible to most readers."
	FogCategoryHardToRead   = "Hard to Read: Requires significant effort, even for experts."
	FogCategoryProfessional = "Professional Audiences: Best for readers with specialized knowledge."
	FogCategoryGeneral      = "General Audiences: Clear and accessible for most readers."
	FogCategorySimplistic   = "Simplistic: May be perceived as childish or overly simple."
)

var (
	wordTokenRe      = regexp.MustCompile(`[A-Za-z]+`)
	mdHugoLinkDestRe = regexp.MustCompile(`(?s)\]\(\s*\{\{.*?\}\}\s*\)`)
	mdLinkDestRe     = regexp.MustCompile(`\]\([^)]*\)`)
)

// Register registers the fog tool with the server.
func Register(server *mcp.Server, cfg ...Config) {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "fog",
		Description: "Calculates the Gunning Fog Index to estimate the readability of an English text. Lower scores indicate easier reading.",
		Meta: mcp.Meta{
			"ui": map[string]any{
				"visibility": []string{"model"},
			},
		},
	}, makeFogHandler(c))
}

// Config holds configuration options for the fog tool.
type Config struct {
	WorkspaceDir string
}

// FogParams defines the input parameters for the fog tool.
type FogParams struct {
	Text string `json:"text,omitempty" jsonschema:"The text to analyze for readability. Must contain at least one sentence."`
	Path string `json:"path,omitempty" jsonschema:"Optional absolute path to a file to analyze. If provided and text is empty, the file content will be read."`
}

// FogFinding represents a single Gunning Fog readability finding (long sentence or polysyllabic word).
type FogFinding struct {
	Line       int    `json:"line"`
	Span       [2]int `json:"span"`
	Category   string `json:"category"` // "long_sentence" | "complex_word"
	Match      string `json:"match"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
	Before     string `json:"before,omitempty"`
	After      string `json:"after,omitempty"`
}

// ParagraphFog holds per-block Gunning Fog readability telemetry.
type ParagraphFog struct {
	BlockIndex             int     `json:"block_index"`
	BlockType              string  `json:"block_type"`
	StartLine              int     `json:"start_line"`
	EndLine                int     `json:"end_line"`
	FogIndex               float64 `json:"fog_index"`
	Classification         string  `json:"classification"`
	TotalWords             int     `json:"total_words"`
	TotalSentences         int     `json:"total_sentences"`
	AverageSentenceLength  float64 `json:"average_sentence_length"`
	ComplexWords           int     `json:"complex_words"`
	PercentageComplexWords float64 `json:"percentage_complex_words"`
	HeatmapTint            string  `json:"heatmap_tint"` // "green" | "amber" | "red"
}

// FogResult defines the structured output for the fog tool.
type FogResult struct {
	FogIndex               float64        `json:"fog_index"`
	Classification         string         `json:"classification"`
	TotalWords             int            `json:"total_words"`
	TotalSentences         int            `json:"total_sentences"`
	AverageSentenceLength  float64        `json:"average_sentence_length"`
	PercentageComplexWords float64        `json:"percentage_complex_words"`
	ComplexWords           int            `json:"complex_words"`
	Findings               []FogFinding   `json:"findings,omitempty"`
	Paragraphs             []ParagraphFog `json:"paragraphs,omitempty"`
}

// Analyze runs the Gunning Fog readability analysis directly.
func Analyze(input FogParams, cfg ...Config) (*FogResult, error) {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	_, res, err := handleFog(c, input)
	return res, err
}

// Handler executes the fog tool logic.
func Handler(ctx context.Context, req *mcp.CallToolRequest, input FogParams, cfg ...Config) (*mcp.CallToolResult, *FogResult, error) {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	return handleFog(c, input)
}

func makeFogHandler(cfg Config) func(context.Context, *mcp.CallToolRequest, FogParams) (*mcp.CallToolResult, *FogResult, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input FogParams) (*mcp.CallToolResult, *FogResult, error) {
		return Handler(ctx, req, input, cfg)
	}
}

func handleFog(cfg Config, input FogParams) (*mcp.CallToolResult, *FogResult, error) {
	rawText, err := resolveContent(cfg, input.Text, input.Path)
	if err != nil {
		return nil, nil, err
	}

	prepared := prepareProseForMetrics(rawText)
	totalWords, complexWords := countPreparedWords(prepared)
	if totalWords == 0 {
		return nil, &FogResult{
			FogIndex:               0,
			Classification:         FogCategorySimplistic,
			TotalWords:             0,
			TotalSentences:         0,
			AverageSentenceLength:  0,
			PercentageComplexWords: 0,
			ComplexWords:           0,
			Findings:               []FogFinding{},
			Paragraphs:             []ParagraphFog{},
		}, nil
	}

	totalSentences := countSentenceTerminators(prepared)
	effectiveSentences := totalSentences
	if effectiveSentences == 0 {
		effectiveSentences = 1
	}

	averageSentenceLength := float64(totalWords) / float64(effectiveSentences)
	percentageComplexWords := 100 * (float64(complexWords) / float64(totalWords))
	index := math.Round(0.4*(averageSentenceLength+percentageComplexWords)*100) / 100

	classification := ClassifyFogIndex(index)
	pctRounded := math.Round(percentageComplexWords*100) / 100

	findings, paragraphs := analyzeParagraphsAndFindings(rawText)

	result := &FogResult{
		FogIndex:               index,
		Classification:         classification,
		TotalWords:             totalWords,
		TotalSentences:         totalSentences,
		AverageSentenceLength:  math.Round(averageSentenceLength*100) / 100,
		PercentageComplexWords: pctRounded,
		ComplexWords:           complexWords,
		Findings:               findings,
		Paragraphs:             paragraphs,
	}

	return nil, result, nil
}

func resolveContent(cfg Config, text, path string) (string, error) {
	if text != "" {
		return text, nil
	}
	trimmedPath := strings.TrimSpace(path)
	if trimmedPath == "" {
		return "", newError("either text or path must be provided")
	}
	if strings.ContainsRune(trimmedPath, '\x00') {
		return "", fmt.Errorf("invalid path %q: null byte detected", path)
	}

	g, err := pathguard.New(pathguard.Config{
		DenyPatterns: append(pathguard.DefaultDenyPatterns(), "/dev"),
	})
	if err != nil {
		return "", fmt.Errorf("failed to initialize path guard: %w", err)
	}

	var safePath string
	ws := strings.TrimSpace(cfg.WorkspaceDir)
	if ws != "" {
		canonWS, err := g.ResolveRoot(ws)
		if err != nil {
			return "", fmt.Errorf("workspace directory validation failed for %q: %w", ws, err)
		}
		candidate := trimmedPath
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(canonWS, candidate)
		}
		candidate = filepath.Clean(candidate)
		canonTarget, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", fmt.Errorf("failed to resolve file %s: %w", path, err)
		}
		rel, err := filepath.Rel(canonWS, canonTarget)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", fmt.Errorf("access denied: path %q is outside workspace %q", path, canonWS)
		}
		safePath, err = g.ResolveModeRead(canonWS, "", rel)
		if err != nil {
			return "", fmt.Errorf("access denied for %q: %w", path, err)
		}
	} else {
		candidate := trimmedPath
		if !filepath.IsAbs(candidate) && candidate != "~" && !strings.HasPrefix(candidate, "~/") && !strings.HasPrefix(candidate, `~\`) {
			absPath, err := filepath.Abs(candidate)
			if err != nil {
				return "", fmt.Errorf("failed to resolve path %s: %w", path, err)
			}
			candidate = absPath
		}
		safePath, err = g.ResolveModeRead("", "", candidate)
		if err != nil {
			return "", fmt.Errorf("access denied for %q: %w", path, err)
		}
	}

	data, err := os.ReadFile(safePath)
	if err != nil {
		return "", fmt.Errorf("failed to read file %s: %w", path, err)
	}

	return string(data), nil
}

func newError(format string, a ...any) error {
	return fmt.Errorf(format, a...)
}

func isASCIILetterOrDigit(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isPureAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') {
			return false
		}
	}
	return true
}

func trimTokenEdges(tok string) string {
	start := 0
	for start < len(tok) && !isASCIILetterOrDigit(tok[start]) {
		start++
	}
	end := len(tok)
	for end > start && !isASCIILetterOrDigit(tok[end-1]) {
		end--
	}
	return tok[start:end]
}

var dashWordReplacer = strings.NewReplacer("—", " ", "–", " ", "--", " ")

func countPreparedWords(prepared string) (int, int) {
	if prepared == "" {
		return 0, 0
	}
	normalized := dashWordReplacer.Replace(prepared)
	fields := strings.Fields(normalized)

	totalWords := 0
	complexWords := 0
	for _, field := range fields {
		tok := trimTokenEdges(field)
		if tok == "" {
			continue
		}
		totalWords++

		clean := tok
		switch {
		case strings.HasSuffix(clean, "'s") || strings.HasSuffix(clean, "'S"):
			clean = clean[:len(clean)-2]
		case strings.HasSuffix(clean, "’s") || strings.HasSuffix(clean, "’S"):
			clean = clean[:len(clean)-len("’s")]
		}
		if isPureAlpha(clean) && IsComplexWord(clean) {
			complexWords++
		}
	}
	return totalWords, complexWords
}

// CountWords counts the number of words and complex words in a given text.
// It strips non-prose blocks (frontmatter, code fences, HTML comments, tables), masks inline code, and counts words.
func CountWords(text string) (int, int) {
	return countPreparedWords(prepareProseForMetrics(text))
}

// CountSentences counts the number of sentences in a given text.
// It strips non-prose blocks and ignores dots inside inline code, decimals, dotted identifiers, and abbreviations.
func CountSentences(text string) int {
	return countSentenceTerminators(prepareProseForMetrics(text))
}

// IsComplexWord determines if a word is "complex" by checking if it has three or more syllables.
// This implementation does not exclude proper nouns, familiar jargon, or compound words.
func IsComplexWord(word string) bool {
	return countSyllables(word) >= 3
}

// ClassifyFogIndex classifies the Gunning Fog Index into a readability category.
func ClassifyFogIndex(index float64) string {
	switch {
	case index >= 22:
		return FogCategoryUnreadable
	case index >= 18:
		return FogCategoryHardToRead
	case index >= 13:
		return FogCategoryProfessional
	case index >= 9:
		return FogCategoryGeneral
	default:
		return FogCategorySimplistic
	}
}

func maskInlineCodeAndLinks(line string) string {
	masked := inlineCodeRe.ReplaceAllStringFunc(line, maskSpaces)
	masked = mdHugoLinkDestRe.ReplaceAllStringFunc(masked, func(m string) string {
		return "](" + strings.Repeat(" ", len(m)-3) + ")"
	})
	masked = mdLinkDestRe.ReplaceAllStringFunc(masked, func(m string) string {
		return "](" + strings.Repeat(" ", len(m)-3) + ")"
	})
	masked = shortcodeRe.ReplaceAllStringFunc(masked, maskSpaces)
	masked = htmlTagRe.ReplaceAllStringFunc(masked, maskSpaces)
	return masked
}

// analyzeParagraphsAndFindings computes line-indexed Gunning Fog findings
// (long sentences > 30 words and polysyllabic words >= 4 syllables) and per-block ParagraphFog slices.
func analyzeParagraphsAndFindings(rawText string) ([]FogFinding, []ParagraphFog) {
	findings := []FogFinding{}
	paragraphs := []ParagraphFog{}

	origLines := strings.Split(maskHTMLComments(rawText), "\n")
	maskedLines := MaskNonProseLines(rawText)

	for idx, mLine := range maskedLines {
		lineNum := idx + 1
		trimmedLine := strings.TrimSpace(mLine)
		if trimmedLine == "" {
			continue
		}
		rawLine := origLines[idx]
		searchLine := maskInlineCodeAndLinks(mLine)

		// 1. Complex word detection (3+ syllables)
		wLocs := wordTokenRe.FindAllStringIndex(searchLine, -1)
		for _, wLoc := range wLocs {
			word := rawLine[wLoc[0]:wLoc[1]]
			syllables := countSyllables(word)
			if syllables < 3 {
				continue
			}
			findings = append(findings, FogFinding{
				Line:     lineNum,
				Span:     [2]int{wLoc[0] + 1, wLoc[1] + 1},
				Category: "complex_word",
				Match:    word,
				Message:  fmt.Sprintf("Polysyllabic word %q (%d syllables) raises Gunning Fog; prefer a shorter synonym if possible.", word, syllables),
				Before:   strings.TrimSpace(rawLine),
			})
		}

		// 2. Long sentence detection (> 30 words on a single line)
		if !headingRe.MatchString(trimmedLine) {
			lineWords, _ := CountWords(mLine)
			lineSentences := CountSentences(mLine)
			if lineSentences <= 1 && lineWords > 30 {
				trimmedRaw := strings.TrimSpace(rawLine)
				startCol := max(strings.Index(rawLine, trimmedRaw), 0)
				findings = append(findings, FogFinding{
					Line:     lineNum,
					Span:     [2]int{startCol + 1, startCol + len(trimmedRaw) + 1},
					Category: "long_sentence",
					Match:    trimmedRaw,
					Message:  fmt.Sprintf("Sentence has %d words (target <= 25); split compound clauses to lower Gunning Fog.", lineWords),
					Before:   trimmedRaw,
				})
			}
		}
	}

	blocks := SegmentBlocks(rawText)
	for _, blk := range blocks {
		blkWords, blkComplex := CountWords(blk.RawText)
		if blkWords == 0 {
			continue
		}
		blkSentences := CountSentences(blk.RawText)
		effSentences := blkSentences
		if effSentences == 0 {
			effSentences = 1
		}
		asl := float64(blkWords) / float64(effSentences)
		pctComp := 100.0 * (float64(blkComplex) / float64(blkWords))
		blkFog := math.Round((0.4*(asl+pctComp))*100) / 100

		if blk.BlockType == "heading" || blkWords < 8 {
			blkFog = 0
		}

		tint := "green"
		switch {
		case blkFog >= 18.0:
			tint = "red"
		case blkFog >= 15.0:
			tint = "amber"
		}

		paragraphs = append(paragraphs, ParagraphFog{
			BlockIndex:             blk.BlockIndex,
			BlockType:              blk.BlockType,
			StartLine:              blk.StartLine,
			EndLine:                blk.EndLine,
			FogIndex:               blkFog,
			Classification:         ClassifyFogIndex(blkFog),
			TotalWords:             blkWords,
			TotalSentences:         effSentences,
			AverageSentenceLength:  math.Round(asl*100) / 100,
			ComplexWords:           blkComplex,
			PercentageComplexWords: math.Round(pctComp*100) / 100,
			HeatmapTint:            tint,
		})
	}

	return findings, paragraphs
}
