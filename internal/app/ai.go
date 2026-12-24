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
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/danicat/mcp-app-kit/auth"
	"github.com/danicat/mcp-app-kit/auth/gemini"
	"google.golang.org/genai"
)

const (
	defaultGeminiModel    = "gemini-4-hydrogen"
	defaultThinkingLevel  = "LOW"
	defaultVertexLocation = "global"

	envGeminiModel   = "SPEEDGRAPHER_GEMINI_MODEL"
	envThinkingLevel = "SPEEDGRAPHER_THINKING_LEVEL"

	modelCallTimeout = 25 * time.Second
)

var (
	geminiModelIDRe   = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	markdownHeadingRe = regexp.MustCompile(`(?m)^#{1,3}\s+.+$`)
	reviewStripRe     = regexp.MustCompile(`(?is)<!--\s*review(?:\((?:[^")]|"(?:\\.|[^"\\])*")*\))?:[\s\S]*?-->`)
)

// AISettingsSummary is the secret-free Layer 1 (${PLUGIN_DATA}/.env) + Layer 2 (repo model override) payload sent to the UI.
type AISettingsSummary struct {
	Configured       bool   `json:"configured"`
	Backend          string `json:"backend"` // "gemini_enterprise" | "gemini_api" | "none"
	AuthMode         string `json:"authMode"`
	ProviderLabel    string `json:"providerLabel"`
	CredentialSource string `json:"credentialSource"`
	EnvPath          string `json:"envPath"`
	Project          string `json:"project"`
	Location         string `json:"location"`
	DefaultModel     string `json:"defaultModel"`
	ModelOverride    string `json:"modelOverride,omitempty"`
	Model            string `json:"model"`
	ThinkingLevel    string `json:"thinkingLevel"`
	HasAPIKey        bool   `json:"hasApiKey"`
	Remediation      string `json:"remediation,omitempty"`
}

// TargetBlockInput represents a single Markdown block submitted for AI rewrite.
type TargetBlockInput struct {
	ID        string `json:"id"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Type      string `json:"type"`
	Raw       string `json:"raw"`
	Reviews   []any  `json:"reviews,omitempty"`
}

// RewriteProposal is one block-level AI rewrite returned by app_ai_rewrite.
type RewriteProposal struct {
	ID      string `json:"id"`
	NewRaw  string `json:"newRaw"`
	Summary string `json:"summary"`
}

// TournamentAngle is one editorial angle returned by app_tournament.
type TournamentAngle struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Rationale string   `json:"rationale"`
	Raw       string   `json:"raw"`
	Sentences []string `json:"sentences"`
}

// AIClient runs Gemini API / Vertex AI requests using credentials from auth.Store and gemini.Provider.
type AIClient struct {
	authStore  *auth.Store
	provider   *gemini.Provider
	store      *Store
	logger     *Logger
	pluginRoot string
}

// NewAIClient constructs an AIClient backed by authStore, provider, and store.
func NewAIClient(authStore *auth.Store, provider *gemini.Provider, store *Store, logger *Logger, pluginRoot string) *AIClient {
	return &AIClient{
		authStore:  authStore,
		provider:   provider,
		store:      store,
		logger:     logger,
		pluginRoot: pluginRoot,
	}
}

func normalizeThinkingLevel(raw string) string {
	val := strings.ToUpper(strings.TrimSpace(raw))
	switch val {
	case "LOW", "MEDIUM", "HIGH":
		return val
	default:
		return defaultThinkingLevel
	}
}

// FormatSummary returns a secret-free summary combining Layer 1 auth.SettingsPayload
// and Layer 2 per-workspace overrides without inspecting raw secret values.
func FormatSummary(payload auth.SettingsPayload, snap auth.Snapshot, wsCfg WorkspaceConfig) AISettingsSummary {
	status := payload.Auth
	authMode := "vertex"
	if status.Backend == auth.BackendAPIKey {
		authMode = "apikey"
	}

	location := firstNonEmpty(status.Location, defaultVertexLocation)
	providerLabel := "Not connected"
	credentialSource := "Not configured"
	remediation := ""
	if status.Configured {
		credentialSource = firstNonEmpty(status.Source, payload.EnvPath)
		switch status.Backend {
		case auth.BackendAPIKey:
			providerLabel = "Gemini API Key"
		case auth.BackendEnterprise:
			providerLabel = fmt.Sprintf("Gemini Enterprise (%s · %s)", status.Project, location)
		default:
			providerLabel = firstNonEmpty(status.Detail, "Connected")
		}
	} else {
		remediation = status.Detail
	}

	defaultModel := firstNonEmpty(snap.Get(envGeminiModel), defaultGeminiModel)
	modelOverride := strings.TrimSpace(wsCfg.ModelOverride)
	effectiveModel := firstNonEmpty(modelOverride, defaultModel)
	effectiveThinking := normalizeThinkingLevel(firstNonEmpty(wsCfg.ThinkingLevel, snap.Get(envThinkingLevel), defaultThinkingLevel))

	return AISettingsSummary{
		Configured:       status.Configured,
		Backend:          string(status.Backend),
		AuthMode:         authMode,
		ProviderLabel:    providerLabel,
		CredentialSource: credentialSource,
		EnvPath:          payload.EnvPath,
		Project:          status.Project,
		Location:         location,
		DefaultModel:     defaultModel,
		ModelOverride:    modelOverride,
		Model:            effectiveModel,
		ThinkingLevel:    effectiveThinking,
		HasAPIKey:        status.Backend == auth.BackendAPIKey && status.Configured,
		Remediation:      remediation,
	}
}

func (c *AIClient) resolveConfig(workspaceDir string) (auth.Snapshot, AISettingsSummary, error) {
	if c == nil || c.authStore == nil || c.provider == nil {
		return auth.Snapshot{}, AISettingsSummary{}, fmt.Errorf("local AI authentication store is not configured")
	}
	payload := c.authStore.Settings()
	snap := c.authStore.Snapshot()
	wsCfg, _ := c.store.LoadWorkspaceConfig(workspaceDir)
	summary := FormatSummary(payload, snap, wsCfg)
	if !summary.Configured {
		return snap, summary, fmt.Errorf("local AI is not configured: %s", firstNonEmpty(summary.Remediation, "configure AI credentials in Settings"))
	}
	if !geminiModelIDRe.MatchString(summary.Model) {
		return snap, summary, fmt.Errorf("invalid Gemini model identifier %q", summary.Model)
	}
	return snap, summary, nil
}

func (c *AIClient) callGeminiJSON(ctx context.Context, snap auth.Snapshot, summary AISettingsSummary, systemInstruction, userPrompt string, responseSchema *genai.Schema, temperature float32) (map[string]any, error) {
	reqCtx, cancel := context.WithTimeout(ctx, modelCallTimeout)
	defer cancel()

	client, err := c.provider.NewClient(reqCtx, snap)
	if err != nil {
		return nil, err
	}

	cfg := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(systemInstruction, genai.RoleUser),
		Temperature:       genai.Ptr(temperature),
		ResponseMIMEType:  "application/json",
		ResponseSchema:    responseSchema,
		ThinkingConfig: &genai.ThinkingConfig{
			ThinkingLevel: genai.ThinkingLevel(summary.ThinkingLevel),
		},
	}

	resp, err := client.Models.GenerateContent(reqCtx, summary.Model, genai.Text(userPrompt), cfg)
	if err != nil {
		return nil, gemini.ClassifyError("Gemini request", snap.Status().Backend, err)
	}
	if resp == nil || len(resp.Candidates) == 0 {
		return nil, fmt.Errorf("Gemini (%s) returned no candidates", summary.Model)
	}

	textOut := strings.TrimSpace(resp.Text())
	if textOut == "" {
		return nil, fmt.Errorf("Gemini (%s) returned no text output part", summary.Model)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(textOut), &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse structured JSON from %s: %w", summary.Model, err)
	}
	return parsed, nil
}

func (c *AIClient) loadSkillGuide(rawSkill string, workspaceDir string) (string, string, error) {
	skillName := strings.ToLower(strings.TrimSpace(rawSkill))
	switch skillName {
	case "editor", "readability":
	default:
		skillName = "editor"
	}

	candidates := []string{}
	if c.pluginRoot != "" {
		candidates = append(candidates, c.pluginRoot)
	}
	if envRoot := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_PLUGIN_ROOT")); envRoot != "" {
		candidates = append(candidates, envRoot)
	}
	if envRoot := strings.TrimSpace(os.Getenv("PLUGIN_ROOT")); envRoot != "" {
		candidates = append(candidates, envRoot)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates, exeDir, filepath.Dir(exeDir))
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		curr := cwd
		for i := 0; i < 4; i++ {
			candidates = append(candidates, curr)
			parent := filepath.Dir(curr)
			if parent == curr {
				break
			}
			curr = parent
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".gemini", "config", "plugins", "speedgrapher"))
	}

	var primaryGuide string
	for _, root := range candidates {
		p := filepath.Join(root, "skills", skillName, "SKILL.md")
		if data, err := os.ReadFile(p); err == nil {
			primaryGuide = string(data)
			break
		}
	}
	if primaryGuide == "" {
		return "", "", fmt.Errorf("speedgrapher skill file skills/%s/SKILL.md not found", skillName)
	}

	// Supplement with active user clarity and voice skills (plain-english, my-voice) when present.
	var sections []string
	sections = append(sections, primaryGuide)
	for _, auxSkill := range []string{"plain-english", "my-voice"} {
		if auxContent := loadUserSkill(auxSkill, workspaceDir); auxContent != "" {
			sections = append(sections, fmt.Sprintf("### Active %q Skill Reference:\n%s", auxSkill, auxContent))
		}
	}
	return skillName, strings.Join(sections, "\n\n"), nil
}

func loadUserSkill(skillName, workspaceDir string) string {
	skillName = strings.TrimSpace(skillName)
	if skillName == "" || strings.ContainsAny(skillName, `/\`) || strings.Contains(skillName, "..") || strings.ContainsRune(skillName, '\x00') {
		return ""
	}
	type skillCandidate struct {
		root string
		path string
	}
	var candidates []skillCandidate
	if ws := strings.TrimSpace(workspaceDir); ws != "" {
		if canonWS, err := validateWorkspaceDir(ws); err == nil {
			candidates = append(candidates,
				skillCandidate{root: canonWS, path: filepath.Join(canonWS, ".gemini", "skills", skillName, "SKILL.md")},
				skillCandidate{root: canonWS, path: filepath.Join(canonWS, ".agents", "skills", skillName, "SKILL.md")},
			)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		canonHome := filepath.Clean(home)
		if ch, cErr := filepath.EvalSymlinks(canonHome); cErr == nil {
			canonHome = filepath.Clean(ch)
		}
		candidates = append(candidates,
			skillCandidate{root: canonHome, path: filepath.Join(canonHome, ".gemini", "config", "skills", skillName, "SKILL.md")},
			skillCandidate{root: canonHome, path: filepath.Join(canonHome, ".gemini", "antigravity", "skills", skillName, "SKILL.md")},
		)
	}
	for _, cand := range candidates {
		canonFile, err := filepath.EvalSymlinks(cand.path)
		if err != nil {
			continue
		}
		canonFile = filepath.Clean(canonFile)
		if isBlockedSystemPath(canonFile) {
			continue
		}
		rel, relErr := filepath.Rel(cand.root, canonFile)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		st, statErr := os.Stat(canonFile)
		if statErr != nil || !st.Mode().IsRegular() || st.Size() > MaxDocBytes {
			continue
		}
		if data, readErr := os.ReadFile(canonFile); readErr == nil {
			if trimmed := strings.TrimSpace(string(data)); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func buildCompactContextWindow(fullDoc string, targetBlocks []TargetBlockInput) string {
	trimmed := strings.TrimSpace(fullDoc)
	if trimmed == "" || len(trimmed) <= 5000 {
		return trimmed
	}
	lines := strings.Split(trimmed, "\n")
	startLine := 1
	endLine := len(lines)
	if len(targetBlocks) > 0 {
		if targetBlocks[0].StartLine > 25 {
			startLine = targetBlocks[0].StartLine - 25
		}
		last := targetBlocks[len(targetBlocks)-1]
		if last.EndLine > 0 && last.EndLine+25 < endLine {
			endLine = last.EndLine + 25
		}
	}
	headings := markdownHeadingRe.FindAllString(trimmed, 20)
	var sections []string
	if len(headings) > 0 {
		sections = append(sections, "Document Outline:\n"+strings.Join(headings, "\n"))
	}
	if startLine <= endLine && startLine >= 1 && endLine <= len(lines) {
		window := strings.Join(lines[startLine-1:endLine], "\n")
		sections = append(sections, fmt.Sprintf("Surrounding Context (Lines %d–%d):\n%s", startLine, endLine, window))
	}
	return strings.Join(sections, "\n\n")
}

// RewriteParams specifies inputs for app_ai_rewrite.
type RewriteParams struct {
	Workspace        string             `json:"workspace,omitempty"`
	FullDocument     string             `json:"fullDocument,omitempty"`
	Skill            string             `json:"skill,omitempty"`
	Instruction      string             `json:"instruction,omitempty"`
	TelemetryContext string             `json:"telemetryContext,omitempty"`
	TargetBlocks     []TargetBlockInput `json:"targetBlocks,omitempty"`
}

// RewriteResult is returned by app_ai_rewrite.
type RewriteResult struct {
	Model        string            `json:"model"`
	AuthMode     string            `json:"authMode"`
	Proposals    []RewriteProposal `json:"proposals,omitempty"`
	FullMarkdown string            `json:"fullMarkdown,omitempty"`
	Summary      string            `json:"summary,omitempty"`
}

// Rewrite executes a block-scoped or full-document AI rewrite.
func (c *AIClient) Rewrite(ctx context.Context, in RewriteParams) (*RewriteResult, error) {
	if strings.TrimSpace(in.Instruction) == "" && len(in.TargetBlocks) == 0 && strings.TrimSpace(in.FullDocument) == "" {
		return nil, fmt.Errorf("missing rewrite instruction or document content")
	}
	snap, summary, err := c.resolveConfig(in.Workspace)
	if err != nil {
		return nil, err
	}
	skillName, skillMD, err := c.loadSkillGuide(in.Skill, in.Workspace)
	if err != nil {
		return nil, err
	}

	if len(in.TargetBlocks) > 0 {
		sysInstr := strings.Join([]string{
			"You are a principal technical editor in Speedgrapher.",
			fmt.Sprintf("Apply the %q Speedgrapher editorial skill guidelines below to rewrite the requested target Markdown blocks.", skillName),
			"Rules:",
			"- Return a proposal entry for each requested target block ID.",
			"- Preserve the Markdown structure of each block (headings keep their # prefix, lists keep bullet/numbered items, inline `code` and [links](url) remain intact).",
			"- Resolve all inline review notes and diagnostic findings attached to the block.",
			"- Never include `<!-- review: ... -->` HTML comments in `newRaw`.",
			"- Do not invent unverified facts or metrics that are not present in the source document or review instructions.",
			"",
			fmt.Sprintf("### Speedgrapher %q Skill Reference:", skillName),
			skillMD,
		}, "\n")

		instr := firstNonEmpty(in.Instruction, "Rewrite the target blocks to resolve all attached review comments and diagnostic findings.")
		promptSections := []string{fmt.Sprintf("### Editorial Instruction:\n%s", instr)}
		if tctx := strings.TrimSpace(in.TelemetryContext); tctx != "" {
			promptSections = append(promptSections, fmt.Sprintf("### Diagnostic Telemetry & Findings Context:\n%s", tctx))
		}
		blocksJSON, _ := json.MarshalIndent(in.TargetBlocks, "", "  ")
		promptSections = append(promptSections, fmt.Sprintf("### Target Blocks to Rewrite:\n```json\n%s\n```", string(blocksJSON)))
		if ctxWin := buildCompactContextWindow(in.FullDocument, in.TargetBlocks); ctxWin != "" {
			promptSections = append(promptSections, fmt.Sprintf("### Document Context (for continuity and voice consistency only — only return proposals for the targetBlocks above):\n```markdown\n%s\n```", ctxWin))
		}

		schema := &genai.Schema{
			Type:     genai.TypeObject,
			Required: []string{"proposals"},
			Properties: map[string]*genai.Schema{
				"proposals": {
					Type: genai.TypeArray,
					Items: &genai.Schema{
						Type:     genai.TypeObject,
						Required: []string{"id", "newRaw", "summary"},
						Properties: map[string]*genai.Schema{
							"id":      {Type: genai.TypeString},
							"newRaw":  {Type: genai.TypeString, Description: "Rewritten Markdown for this exact block (without HTML review comments)."},
							"summary": {Type: genai.TypeString, Description: "Concise 6-12 word explanation of what improved."},
						},
					},
				},
			},
		}

		parsed, err := c.callGeminiJSON(ctx, snap, summary, sysInstr, strings.Join(promptSections, "\n\n"), schema, 0.4)
		if err != nil {
			return nil, err
		}
		rawProps, ok := parsed["proposals"].([]any)
		if !ok || len(rawProps) == 0 {
			return nil, fmt.Errorf("Gemini response did not contain a valid \"proposals\" array")
		}
		proposals := make([]RewriteProposal, 0, len(rawProps))
		for _, item := range rawProps {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			newRaw := reviewStripRe.ReplaceAllString(getStringField(m, "newRaw"), "")
			proposals = append(proposals, RewriteProposal{
				ID:      getStringField(m, "id"),
				NewRaw:  strings.TrimSpace(newRaw),
				Summary: getStringField(m, "summary"),
			})
		}
		return &RewriteResult{
			Model:     summary.Model,
			AuthMode:  summary.AuthMode,
			Proposals: proposals,
		}, nil
	}

	sysInstr := strings.Join([]string{
		"You are a principal technical editor in Speedgrapher.",
		fmt.Sprintf("Apply the %q Speedgrapher editorial skill guidelines below to update the full Markdown document.", skillName),
		"Rules:",
		"- Preserve valid YAML frontmatter (when present or requested), code blocks, inline `code`, and `[links](url)`.",
		"- Remove any resolved `<!-- review: ... -->` HTML comment tags from the returned Markdown.",
		"- Do not invent unverified facts or metrics that are not present in the source document or instruction.",
		"",
		fmt.Sprintf("### Speedgrapher %q Skill Reference:", skillName),
		skillMD,
	}, "\n")

	instr := firstNonEmpty(in.Instruction, "Improve the document according to the skill guidelines and diagnostic findings.")
	promptSections := []string{fmt.Sprintf("### Editorial Instruction:\n%s", instr)}
	if tctx := strings.TrimSpace(in.TelemetryContext); tctx != "" {
		promptSections = append(promptSections, fmt.Sprintf("### Diagnostic Telemetry & Findings Context:\n%s", tctx))
	}
	promptSections = append(promptSections, fmt.Sprintf("### Full Markdown Document:\n```markdown\n%s\n```", in.FullDocument))

	schema := &genai.Schema{
		Type:     genai.TypeObject,
		Required: []string{"fullMarkdown", "summary"},
		Properties: map[string]*genai.Schema{
			"fullMarkdown": {Type: genai.TypeString, Description: "Complete updated Markdown document."},
			"summary":      {Type: genai.TypeString, Description: "Concise 6-12 word summary of changes."},
		},
	}

	parsed, err := c.callGeminiJSON(ctx, snap, summary, sysInstr, strings.Join(promptSections, "\n\n"), schema, 0.4)
	if err != nil {
		return nil, err
	}
	fullMD := getStringField(parsed, "fullMarkdown")
	if fullMD == "" {
		return nil, fmt.Errorf("Gemini response did not contain a non-empty \"fullMarkdown\" string")
	}
	return &RewriteResult{
		Model:        summary.Model,
		AuthMode:     summary.AuthMode,
		FullMarkdown: fullMD,
		Summary:      getStringField(parsed, "summary"),
	}, nil
}

// TournamentParams specifies inputs for app_tournament.
type TournamentParams struct {
	Workspace          string `json:"workspace,omitempty"`
	Passage            string `json:"passage"`
	BlockType          string `json:"blockType,omitempty"`
	Preset             string `json:"preset,omitempty"`
	Keyword            string `json:"keyword,omitempty"`
	SurroundingContext string `json:"surroundingContext,omitempty"`
}

func tournamentAnglePromptLines(preset string) []string {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "openings":
		return []string{
			"1. Angle A (\"Angle A: Live Incident\"): Open inside a concrete moment, failure, or scene so the reader feels the problem immediately before any explanation.",
			"2. Angle B (\"Angle B: Sharp Thesis\"): Open with the single boldest claim or verdict in plain English, then back it up cleanly.",
			"3. Angle C (\"Angle C: Quiet Observation\"): Open with an understated, candid human observation that earns curiosity without hype or rhetorical tricks.",
		}
	case "copyedit":
		return []string{
			"1. Angle A (\"Angle A: Plain & Direct\"): Cut synthetic filler and inflated verbs while preserving the author's natural cadence and technical terms.",
			"2. Angle B (\"Angle B: Verdict-First\"): Front-load the key takeaway in the opening sentence, followed by supporting mechanics.",
			"3. Angle C (\"Angle C: Natural Cadence\"): Vary sentence rhythm organically, pairing crisp short lines with clear technical detail.",
		}
	default: // "editorial" (creative developmental default)
		return []string{
			"1. Angle A (\"Angle A: Cut to the Bone\"): Trim throat-clearing, repetition, and soft qualifiers so every remaining word earns its place without losing the author's voice.",
			"2. Angle B (\"Angle B: Sharpen the Hook\"): Surface the most interesting insight, tension, or concrete detail in the passage and build the paragraph around it.",
			"3. Angle C (\"Angle C: Reframe the Angle\"): Approach the exact same point from a fresh perspective or framing (for example, flipping from implementation detail to reader payoff or lived story).",
		}
	}
}

// TournamentResult is returned by app_tournament.
type TournamentResult struct {
	Model         string            `json:"model"`
	ThinkingLevel string            `json:"thinkingLevel"`
	AuthMode      string            `json:"authMode"`
	Project       string            `json:"project,omitempty"`
	Location      string            `json:"location,omitempty"`
	Angles        []TournamentAngle `json:"angles"`
}

// Tournament generates 3 distinct editorial angles for a target passage.
func (c *AIClient) Tournament(ctx context.Context, in TournamentParams) (*TournamentResult, error) {
	passage := strings.TrimSpace(in.Passage)
	if passage == "" {
		return nil, fmt.Errorf("missing or empty \"passage\" parameter for Variant Tournament")
	}
	snap, summary, err := c.resolveConfig(in.Workspace)
	if err != nil {
		return nil, err
	}

	blockType := firstNonEmpty(in.BlockType, "paragraph")
	angleLines := tournamentAnglePromptLines(in.Preset)
	sysParts := []string{
		"You are a senior developmental editor in Speedgrapher.",
		"Your task is to generate 3 genuinely contrasting editorial angles for a target Markdown block so the writer can compare them side-by-side or cherry-pick lines.",
		"Preserve the author's authentic voice and dialect; never flatten casual prose into corporate boilerplate.",
	}
	sysParts = append(sysParts, angleLines...)
	sysParts = append(sysParts,
		"Rules:",
		"- Preserve the Markdown structure of the block (if it is a heading, keep the # prefix; if a list, keep bullet items; keep inline `code` and [links](url) intact).",
		"- Never shuffle words mechanically or repeat the original text verbatim; write genuine, thoughtful editorial alternatives.",
		"- Do not invent unverified facts or metrics that are not present in the passage.",
	)
	for _, auxSkill := range []string{"plain-english", "my-voice"} {
		if auxContent := loadUserSkill(auxSkill, in.Workspace); auxContent != "" {
			sysParts = append(sysParts, "", fmt.Sprintf("### Active %q Skill Reference:\n%s", auxSkill, auxContent))
		}
	}
	sysInstr := strings.Join(sysParts, "\n")

	header := fmt.Sprintf("Block Type: %s", blockType)
	if kw := strings.TrimSpace(in.Keyword); kw != "" {
		header += fmt.Sprintf(" | Target Keyword: %s", kw)
	}
	promptSections := []string{
		header,
		fmt.Sprintf("### Target Passage to Rewrite:\n```markdown\n%s\n```", passage),
	}
	if sc := strings.TrimSpace(in.SurroundingContext); sc != "" {
		promptSections = append(promptSections, fmt.Sprintf("### Surrounding Document Context (for continuity only; do not rewrite this):\n```markdown\n%s\n```", sc))
	}

	schema := &genai.Schema{
		Type:     genai.TypeObject,
		Required: []string{"angles"},
		Properties: map[string]*genai.Schema{
			"angles": {
				Type:        genai.TypeArray,
				Description: "Exactly 3 distinct editorial rewrite angles (Angle A, Angle B, Angle C).",
				Items: &genai.Schema{
					Type:     genai.TypeObject,
					Required: []string{"id", "label", "rationale", "raw", "sentences"},
					Properties: map[string]*genai.Schema{
						"id":        {Type: genai.TypeString, Description: "angle-a, angle-b, or angle-c"},
						"label":     {Type: genai.TypeString, Description: "Angle title"},
						"rationale": {Type: genai.TypeString, Description: "Short 1-sentence editorial note"},
						"raw":       {Type: genai.TypeString, Description: "Complete rewritten Markdown block"},
						"sentences": {
							Type:  genai.TypeArray,
							Items: &genai.Schema{Type: genai.TypeString},
						},
					},
				},
			},
		},
	}

	parsed, err := c.callGeminiJSON(ctx, snap, summary, sysInstr, strings.Join(promptSections, "\n\n"), schema, 0.65)
	if err != nil {
		return nil, err
	}
	rawAngles, ok := parsed["angles"].([]any)
	if !ok || len(rawAngles) == 0 {
		return nil, fmt.Errorf("Gemini response did not contain a valid \"angles\" array")
	}

	angles := make([]TournamentAngle, 0, 3)
	for i, item := range rawAngles {
		if i >= 3 {
			break
		}
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		raw := getStringField(m, "raw")
		var sents []string
		if rawSents, ok := m["sentences"].([]any); ok {
			for _, rs := range rawSents {
				if s, ok := rs.(string); ok && strings.TrimSpace(s) != "" {
					sents = append(sents, strings.TrimSpace(s))
				}
			}
		}
		if len(sents) == 0 && raw != "" {
			sents = []string{raw}
		}
		id := firstNonEmpty(getStringField(m, "id"), fmt.Sprintf("angle-%d", i))
		label := firstNonEmpty(getStringField(m, "label"), fmt.Sprintf("Angle %c", 'A'+i))
		angles = append(angles, TournamentAngle{
			ID:        id,
			Label:     label,
			Rationale: getStringField(m, "rationale"),
			Raw:       raw,
			Sentences: sents,
		})
	}

	res := &TournamentResult{
		Model:         summary.Model,
		ThinkingLevel: summary.ThinkingLevel,
		AuthMode:      summary.AuthMode,
		Angles:        angles,
	}
	if summary.AuthMode == "vertex" {
		res.Project = summary.Project
		res.Location = summary.Location
	}
	return res, nil
}
