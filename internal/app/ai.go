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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultGeminiModel    = "gemini-4-hydrogen"
	defaultThinkingLevel  = "LOW"
	defaultVertexLocation = "global"

	oauthTimeout      = 10 * time.Second
	modelCallTimeout  = 25 * time.Second
)

var (
	vertexLocationRe = regexp.MustCompile(`^(global|[a-z]+-[a-z]+[0-9]+)$`)
	gcpProjectIDRe   = regexp.MustCompile(`^[a-z][a-z0-9.:-]{4,61}[a-z0-9]$`)
	geminiModelIDRe  = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	markdownHeadingRe = regexp.MustCompile(`(?m)^#{1,3}\s+.+$`)
	reviewStripRe    = regexp.MustCompile(`(?is)<!--\s*review(?:\((?:[^")]|"(?:\\.|[^"\\])*")*\))?:[\s\S]*?-->`)
)

// AISettingsSummary is the secret-free Layer 1 (read-only host env/ADC) + Layer 2 (workspace model override) payload sent to the UI.
type AISettingsSummary struct {
	Configured    bool   `json:"configured"`
	AuthMode      string `json:"authMode"`
	ProviderLabel string `json:"providerLabel"`
	Project       string `json:"project"`
	Location      string `json:"location"`
	DefaultModel  string `json:"defaultModel"`
	ModelOverride string `json:"modelOverride,omitempty"`
	Model         string `json:"model"`
	ThinkingLevel string `json:"thinkingLevel"`
	HasAPIKey     bool   `json:"hasApiKey"`
	APIKeyMask    string `json:"apiKeyMask"`
	ADCAvailable  bool   `json:"adcAvailable"`
	ADCPath       string `json:"adcPath"`
	Remediation   string `json:"remediation,omitempty"`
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

type adcTokenCache struct {
	mu          sync.Mutex
	accessToken string
	expiresAt   time.Time
}

type adcFile struct {
	ClientID       string `json:"client_id"`
	ClientSecret   string `json:"client_secret"`
	RefreshToken   string `json:"refresh_token"`
	QuotaProjectID string `json:"quota_project_id"`
}

// AIClient runs Gemini API / Vertex AI requests using persisted server-side settings.
type AIClient struct {
	store      *Store
	logger     *Logger
	pluginRoot string
	httpClient *http.Client
	adcCache   adcTokenCache
}

// NewAIClient constructs an AIClient backed by store.
func NewAIClient(store *Store, logger *Logger, pluginRoot string) *AIClient {
	return &AIClient{
		store:      store,
		logger:     logger,
		pluginRoot: pluginRoot,
		httpClient: &http.Client{Timeout: modelCallTimeout},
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

func resolveGcloudConfigDir() string {
	if env := strings.TrimSpace(os.Getenv("CLOUDSDK_CONFIG")); env != "" {
		return env
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "gcloud")
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gcloud")
}

func resolveADCFilePath() string {
	if env := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); env != "" {
		if abs, err := filepath.Abs(env); err == nil {
			return abs
		}
		return env
	}
	return filepath.Join(resolveGcloudConfigDir(), "application_default_credentials.json")
}

// loadADCCredentials is the single shared ADC credential loader used by both
// Settings status reporting (FormatSummary) and runtime Vertex AI calls (getVertexAccessToken).
func loadADCCredentials() (adcFile, string, error) {
	adcPath := resolveADCFilePath()
	raw, err := os.ReadFile(adcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return adcFile{}, adcPath, fmt.Errorf("Google Cloud credentials not found at %q; run \"gcloud auth application-default login\" or set GEMINI_API_KEY in mcp_config.json", adcPath)
		}
		return adcFile{}, adcPath, fmt.Errorf("failed to read Google Cloud credentials at %q: %w", adcPath, err)
	}
	var creds adcFile
	if err := json.Unmarshal(raw, &creds); err != nil {
		return adcFile{}, adcPath, fmt.Errorf("failed to parse Google Cloud credentials at %q: %w", adcPath, err)
	}
	if creds.ClientID == "" || creds.ClientSecret == "" || creds.RefreshToken == "" {
		return creds, adcPath, fmt.Errorf("Google Cloud credentials file at %q is missing required OAuth2 authorized_user fields", adcPath)
	}
	return creds, adcPath, nil
}

// readGcloudConfigProject reads the active gcloud CLI project from ~/.config/gcloud
// when GOOGLE_CLOUD_PROJECT and ADC quota_project_id are unset.
func readGcloudConfigProject() string {
	cfgDir := resolveGcloudConfigDir()
	activeName := "default"
	if rawActive, err := os.ReadFile(filepath.Join(cfgDir, "active_config")); err == nil {
		if trimmed := strings.TrimSpace(string(rawActive)); trimmed != "" {
			activeName = trimmed
		}
	}
	rawCfg, err := os.ReadFile(filepath.Join(cfgDir, "configurations", "config_"+activeName))
	if err != nil {
		return ""
	}
	inCore := false
	for _, line := range strings.Split(string(rawCfg), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inCore = strings.EqualFold(strings.TrimSpace(trimmed[1:len(trimmed)-1]), "core")
			continue
		}
		if !inCore {
			continue
		}
		if k, v, ok := strings.Cut(trimmed, "="); ok && strings.EqualFold(strings.TrimSpace(k), "project") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// FormatSummary returns a secret-free summary of Layer 1 (host env/ADC) and Layer 2 (workspace model override) AI config.
// Both Settings status and runtime Gemini calls (validateConfigured + callGeminiJSON) resolve credentials through this function.
func FormatSummary(s AISettings) AISettingsSummary {
	adcCreds, adcPath, adcErr := loadADCCredentials()
	adcAvailable := adcErr == nil
	hasAPIKey := s.APIKey != ""
	mask := ""
	if hasAPIKey {
		n := min(4, len(s.APIKey))
		mask = "••••" + s.APIKey[len(s.APIKey)-n:]
	}

	resolvedAuthMode := s.AuthMode
	if resolvedAuthMode != "apikey" {
		resolvedAuthMode = "vertex"
	}
	resolvedProject := strings.TrimSpace(s.Project)
	if resolvedAuthMode == "vertex" && resolvedProject == "" {
		resolvedProject = firstNonEmpty(adcCreds.QuotaProjectID, readGcloudConfigProject())
	}
	resolvedLocation := firstNonEmpty(s.Location, defaultVertexLocation)

	configured := false
	providerLabel := "Not connected"
	remediation := ""
	if resolvedAuthMode == "apikey" {
		configured = hasAPIKey
		if configured {
			providerLabel = "Gemini API key"
		} else {
			remediation = "Set GEMINI_API_KEY in mcp_config.json or your terminal and restart Speedgrapher."
		}
	} else {
		if adcAvailable && resolvedProject != "" {
			configured = true
			providerLabel = fmt.Sprintf("Google Cloud Vertex AI (%s · %s)", resolvedProject, resolvedLocation)
		} else if hasAPIKey {
			resolvedAuthMode = "apikey"
			resolvedProject = ""
			configured = true
			providerLabel = "Gemini API key"
		} else if resolvedProject != "" && !adcAvailable {
			providerLabel = "Google Cloud (sign-in needed)"
			remediation = fmt.Sprintf("Google Cloud sign-in not found at %s. Run \"gcloud auth application-default login\" or set GEMINI_API_KEY in mcp_config.json.", adcPath)
		} else if adcAvailable && resolvedProject == "" {
			providerLabel = "Google Cloud (project missing)"
			remediation = "Set GOOGLE_CLOUD_PROJECT in mcp_config.json or run \"gcloud config set project <PROJECT_ID>\"."
		} else {
			remediation = "Set GEMINI_API_KEY in mcp_config.json, or run \"gcloud auth application-default login\" with a Google Cloud project."
		}
	}

	defaultModel := firstNonEmpty(s.DefaultModel, defaultGeminiModel)
	effectiveModel := firstNonEmpty(s.ModelOverride, s.Model, defaultModel)
	return AISettingsSummary{
		Configured:    configured,
		AuthMode:      resolvedAuthMode,
		ProviderLabel: providerLabel,
		Project:       resolvedProject,
		Location:      resolvedLocation,
		DefaultModel:  defaultModel,
		ModelOverride: strings.TrimSpace(s.ModelOverride),
		Model:         effectiveModel,
		ThinkingLevel: normalizeThinkingLevel(s.ThinkingLevel),
		HasAPIKey:     hasAPIKey,
		APIKeyMask:    mask,
		ADCAvailable:  adcAvailable,
		ADCPath:       adcPath,
		Remediation:   remediation,
	}
}

// SaveSettingsParams carries Layer 2 workspace model overrides from app_save_settings.
// Credential fields are kept only to fail fast if an untrusted iframe attempts to submit them.
type SaveSettingsParams struct {
	AuthMode           string `json:"authMode,omitempty"`
	Project            string `json:"project,omitempty"`
	Location           string `json:"location,omitempty"`
	Model              string `json:"model,omitempty"`
	ModelOverride      string `json:"modelOverride,omitempty"`
	ResetModelOverride bool   `json:"resetModelOverride,omitempty"`
	ThinkingLevel      string `json:"thinkingLevel,omitempty"`
	APIKey             string `json:"apiKey,omitempty"`
	ClearAPIKey        bool   `json:"clearApiKey,omitempty"`
}

func (c *AIClient) validateConfigured(s AISettings) (AISettingsSummary, error) {
	summary := FormatSummary(s)
	if !summary.Configured {
		return summary, fmt.Errorf("local AI is not configured: %s", firstNonEmpty(summary.Remediation, "configure GEMINI_API_KEY or GOOGLE_CLOUD_PROJECT + ADC in mcp_config.json env"))
	}
	if !geminiModelIDRe.MatchString(summary.Model) {
		return summary, fmt.Errorf("invalid Gemini model identifier %q", summary.Model)
	}
	if summary.AuthMode == "vertex" {
		if !vertexLocationRe.MatchString(summary.Location) {
			return summary, fmt.Errorf("invalid Vertex AI location %q", summary.Location)
		}
		if !gcpProjectIDRe.MatchString(summary.Project) {
			return summary, fmt.Errorf("invalid GCP Project ID %q", summary.Project)
		}
	}
	return summary, nil
}

func (c *AIClient) getVertexAccessToken(ctx context.Context) (string, error) {
	c.adcCache.mu.Lock()
	if c.adcCache.accessToken != "" && time.Now().Before(c.adcCache.expiresAt.Add(-60*time.Second)) {
		tok := c.adcCache.accessToken
		c.adcCache.mu.Unlock()
		return tok, nil
	}
	c.adcCache.mu.Unlock()

	creds, _, err := loadADCCredentials()
	if err != nil {
		return "", err
	}

	form := url.Values{}
	form.Set("client_id", creds.ClientID)
	form.Set("client_secret", creds.ClientSecret)
	form.Set("refresh_token", creds.RefreshToken)
	form.Set("grant_type", "refresh_token")

	tctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("Google Cloud OAuth2 token refresh failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return "", fmt.Errorf("failed to read OAuth2 token response: %w", err)
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return "", fmt.Errorf("failed to parse OAuth2 token response (HTTP %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || tokResp.AccessToken == "" {
		desc := firstNonEmpty(tokResp.ErrorDesc, tokResp.Error, fmt.Sprintf("HTTP %d", resp.StatusCode))
		return "", fmt.Errorf("failed to exchange ADC refresh token for Vertex AI access token: %s", desc)
	}

	ttl := 3600
	if tokResp.ExpiresIn > 0 {
		ttl = tokResp.ExpiresIn
	}
	c.adcCache.mu.Lock()
	c.adcCache.accessToken = tokResp.AccessToken
	c.adcCache.expiresAt = time.Now().Add(time.Duration(ttl) * time.Second)
	c.adcCache.mu.Unlock()

	return tokResp.AccessToken, nil
}

func (c *AIClient) callGeminiJSON(ctx context.Context, s AISettings, summary AISettingsSummary, systemInstruction, userPrompt string, responseSchema any, temperature float64) (map[string]any, error) {
	payload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]string{{"text": systemInstruction}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]string{{"text": userPrompt}},
			},
		},
		"generationConfig": map[string]any{
			"temperature":      temperature,
			"thinkingConfig":   map[string]string{"thinkingLevel": summary.ThinkingLevel},
			"responseMimeType": "application/json",
			"responseSchema":   responseSchema,
		},
	}

	reqBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	var endpoint string
	var providerLabel string
	reqCtx, cancel := context.WithTimeout(ctx, modelCallTimeout)
	defer cancel()

	if summary.AuthMode == "apikey" {
		endpoint = fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent", url.PathEscape(summary.Model))
		providerLabel = fmt.Sprintf("Gemini API (%s)", summary.Model)
	} else {
		apiHost := "https://aiplatform.googleapis.com"
		if summary.Location != "global" {
			apiHost = fmt.Sprintf("https://%s-aiplatform.googleapis.com", summary.Location)
		}
		endpoint = fmt.Sprintf(
			"%s/v1beta1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			apiHost,
			url.PathEscape(summary.Project),
			url.PathEscape(summary.Location),
			url.PathEscape(summary.Model),
		)
		providerLabel = fmt.Sprintf("Vertex AI (%s @ %s/%s)", summary.Model, summary.Project, summary.Location)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if summary.AuthMode == "apikey" {
		req.Header.Set("x-goog-api-key", s.APIKey)
	} else {
		tok, tokErr := c.getVertexAccessToken(reqCtx)
		if tokErr != nil {
			return nil, tokErr
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("x-goog-user-project", summary.Project)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s request failed: %w", providerLabel, err)
	}
	defer func() { _ = resp.Body.Close() }()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s response: %w", providerLabel, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(rawResp)
		if len(snippet) > 600 {
			snippet = snippet[:600]
		}
		return nil, fmt.Errorf("%s returned HTTP %d: %s", providerLabel, resp.StatusCode, snippet)
	}

	var apiResp struct {
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Thought bool   `json:"thought"`
					Text    string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(rawResp, &apiResp); err != nil {
		return nil, fmt.Errorf("failed to parse Gemini response JSON: %w", err)
	}
	if len(apiResp.Candidates) == 0 {
		return nil, fmt.Errorf("Gemini (%s) returned no candidates", summary.Model)
	}

	var textOut string
	parts := apiResp.Candidates[0].Content.Parts
	for i := len(parts) - 1; i >= 0; i-- {
		if !parts[i].Thought && strings.TrimSpace(parts[i].Text) != "" {
			textOut = parts[i].Text
			break
		}
	}
	if textOut == "" {
		return nil, fmt.Errorf("Gemini (%s) returned no text output part (finish reason: %s)", summary.Model, firstNonEmpty(apiResp.Candidates[0].FinishReason, "unknown"))
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(textOut), &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse structured JSON from %s: %w", summary.Model, err)
	}
	return parsed, nil
}

func (c *AIClient) loadSkillGuide(rawSkill string) (string, string, error) {
	skillName := strings.ToLower(strings.TrimSpace(rawSkill))
	switch skillName {
	case "readability", "draft", "publish":
	default:
		skillName = "readability"
	}

	candidates := []string{}
	if c.pluginRoot != "" {
		candidates = append(candidates, c.pluginRoot)
	}
	if envRoot := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_PLUGIN_ROOT")); envRoot != "" {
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

	for _, root := range candidates {
		p := filepath.Join(root, "skills", skillName, "SKILL.md")
		if data, err := os.ReadFile(p); err == nil {
			return skillName, string(data), nil
		}
	}
	return "", "", fmt.Errorf("speedgrapher skill file skills/%s/SKILL.md not found", skillName)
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
	WorkspaceDir     string             `json:"workspaceDir,omitempty"`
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
	settings, err := c.store.LoadAISettingsForWorkspace(in.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	summary, err := c.validateConfigured(settings)
	if err != nil {
		return nil, err
	}
	skillName, skillMD, err := c.loadSkillGuide(in.Skill)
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

		schema := map[string]any{
			"type":     "OBJECT",
			"required": []string{"proposals"},
			"properties": map[string]any{
				"proposals": map[string]any{
					"type": "ARRAY",
					"items": map[string]any{
						"type":     "OBJECT",
						"required": []string{"id", "newRaw", "summary"},
						"properties": map[string]any{
							"id":      map[string]any{"type": "STRING"},
							"newRaw":  map[string]any{"type": "STRING", "description": "Rewritten Markdown for this exact block (without HTML review comments)."},
							"summary": map[string]any{"type": "STRING", "description": "Concise 6-12 word explanation of what improved."},
						},
					},
				},
			},
		}

		parsed, err := c.callGeminiJSON(ctx, settings, summary, sysInstr, strings.Join(promptSections, "\n\n"), schema, 0.4)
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
			AuthMode:  settings.AuthMode,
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

	schema := map[string]any{
		"type":     "OBJECT",
		"required": []string{"fullMarkdown", "summary"},
		"properties": map[string]any{
			"fullMarkdown": map[string]any{"type": "STRING", "description": "Complete updated Markdown document."},
			"summary":      map[string]any{"type": "STRING", "description": "Concise 6-12 word summary of changes."},
		},
	}

	parsed, err := c.callGeminiJSON(ctx, settings, summary, sysInstr, strings.Join(promptSections, "\n\n"), schema, 0.4)
	if err != nil {
		return nil, err
	}
	fullMD := getStringField(parsed, "fullMarkdown")
	if fullMD == "" {
		return nil, fmt.Errorf("Gemini response did not contain a non-empty \"fullMarkdown\" string")
	}
	return &RewriteResult{
		Model:        summary.Model,
		AuthMode:     settings.AuthMode,
		FullMarkdown: fullMD,
		Summary:      getStringField(parsed, "summary"),
	}, nil
}

// TournamentParams specifies inputs for app_tournament.
type TournamentParams struct {
	WorkspaceDir       string `json:"workspaceDir,omitempty"`
	Passage            string `json:"passage"`
	BlockType          string `json:"blockType,omitempty"`
	Keyword            string `json:"keyword,omitempty"`
	SurroundingContext string `json:"surroundingContext,omitempty"`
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
	settings, err := c.store.LoadAISettingsForWorkspace(in.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	summary, err := c.validateConfigured(settings)
	if err != nil {
		return nil, err
	}

	blockType := firstNonEmpty(in.BlockType, "paragraph")
	sysInstr := strings.Join([]string{
		"You are a principal technical editor in Speedgrapher.",
		"Your task is to generate a 3-Angle Variant Tournament for a target Markdown block.",
		"Rewrite the target passage into 3 genuinely distinct, high-craft editorial proposals so the author can compare them side-by-side or cherry-pick individual sentences:",
		"1. Angle A (\"Angle A: Direct & Deslopified\"): Strip all AI writing tropes, inflated vocabulary (utilize, leverage, paradigm, delve, seamless, robust, landscape), and filler throat-clearing. Use crisp, concrete engineering prose, and keep natural passive voice when the actor is obvious, secondary, or irrelevant.",
		"2. Angle B (\"Angle B: Conclusion-First (Pyramid)\"): Apply the Inverted Pyramid. Front-load the most important conclusion, takeaway, or concrete metric in the opening sentence, followed by supporting mechanics.",
		"3. Angle C (\"Angle C: High-Contrast Cadence\"): Vary sentence lengths deliberately: pair short, punchy declarative statements with detailed technical explanations for natural human rhythm.",
		"Rules:",
		"- Preserve the Markdown structure of the block (if it is a heading, keep the # prefix; if a list, keep bullet items; keep inline `code` and [links](url) intact).",
		"- Never shuffle words mechanically or repeat the original text verbatim; write genuine, thoughtful editorial alternatives.",
		"- Do not invent unverified facts or metrics that are not present in the passage.",
	}, "\n")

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

	schema := map[string]any{
		"type":     "OBJECT",
		"required": []string{"angles"},
		"properties": map[string]any{
			"angles": map[string]any{
				"type":        "ARRAY",
				"description": "Exactly 3 distinct editorial rewrite angles (Angle A, Angle B, Angle C).",
				"items": map[string]any{
					"type":     "OBJECT",
					"required": []string{"id", "label", "rationale", "raw", "sentences"},
					"properties": map[string]any{
						"id":        map[string]any{"type": "STRING", "description": "angle-a, angle-b, or angle-c"},
						"label":     map[string]any{"type": "STRING", "description": "Angle title"},
						"rationale": map[string]any{"type": "STRING", "description": "Short 1-sentence editorial note"},
						"raw":       map[string]any{"type": "STRING", "description": "Complete rewritten Markdown block"},
						"sentences": map[string]any{
							"type":  "ARRAY",
							"items": map[string]any{"type": "STRING"},
						},
					},
				},
			},
		},
	}

	parsed, err := c.callGeminiJSON(ctx, settings, summary, sysInstr, strings.Join(promptSections, "\n\n"), schema, 0.65)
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
		AuthMode:      settings.AuthMode,
		Angles:        angles,
	}
	if settings.AuthMode == "vertex" {
		res.Project = settings.Project
		res.Location = summary.Location
	}
	return res, nil
}
