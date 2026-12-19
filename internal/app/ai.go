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
	reviewStripRe     = regexp.MustCompile(`(?is)<!--\s*review(?:\((?:[^")]|"(?:\\.|[^"\\])*")*\))?:[\s\S]*?-->`)
	aizaSecretRe      = regexp.MustCompile(`AIza[0-9A-Za-z_-]+`)
)

// AuthStatus is the canonical secret-free authentication status payload for MCP App UIs.
type AuthStatus struct {
	Configured bool   `json:"configured"`
	Backend    string `json:"backend"`
	Source     string `json:"source"`
	Project    string `json:"project,omitempty"`
	Location   string `json:"location,omitempty"`
	Detail     string `json:"detail"`
}

// SettingsOutput is returned by app_get_settings and app_configure_enterprise_auth.
type SettingsOutput struct {
	EnvPath    string            `json:"env_path"`
	EnvExists  bool              `json:"env_exists"`
	Auth       AuthStatus        `json:"auth"`
	AISettings AISettingsSummary `json:"aiSettings"`
	Saved      bool              `json:"saved,omitempty"`
	Message    string            `json:"message,omitempty"`
}

func buildAuthStatus(summary AISettingsSummary) AuthStatus {
	detail := summary.ProviderLabel
	if !summary.Configured {
		detail = firstNonEmpty(summary.Remediation, summary.ProviderLabel)
	}
	loc := ""
	if summary.Backend == "gemini_enterprise" || summary.Project != "" {
		loc = summary.Location
	}
	return AuthStatus{
		Configured: summary.Configured,
		Backend:    summary.Backend,
		Source:     summary.CredentialSource,
		Project:    summary.Project,
		Location:   loc,
		Detail:     detail,
	}
}

func buildSettingsOutput(settings AISettings, saved bool, message string) SettingsOutput {
	summary := FormatSummary(settings)
	return SettingsOutput{
		EnvPath:    settings.EnvPath,
		EnvExists:  settings.DotEnvExists,
		Auth:       buildAuthStatus(summary),
		AISettings: summary,
		Saved:      saved,
		Message:    message,
	}
}

func redactProbeSecrets(msg, apiKey string) string {
	out := msg
	if k := strings.TrimSpace(apiKey); k != "" {
		out = strings.ReplaceAll(out, k, "[REDACTED]")
	}
	out = aizaSecretRe.ReplaceAllString(out, "[REDACTED]")
	return redactSecrets(out)
}

// AISettingsSummary is the secret-free Layer 1 (host env / ${PLUGIN_DATA}/.env / ADC) + Layer 2 (repo model override) payload sent to the UI.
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
	APIKeyMask       string `json:"apiKeyMask"`
	ADCAvailable     bool   `json:"adcAvailable"`
	ADCPath          string `json:"adcPath"`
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
	authProbe  func(ctx context.Context, summary AISettingsSummary, settings AISettings) error
	adcCache   adcTokenCache
}

// NewAIClient constructs an AIClient backed by store.
func NewAIClient(store *Store, logger *Logger, pluginRoot string, authProbe func(ctx context.Context, summary AISettingsSummary, settings AISettings) error) *AIClient {
	return &AIClient{
		store:      store,
		logger:     logger,
		pluginRoot: pluginRoot,
		httpClient: &http.Client{Timeout: modelCallTimeout},
		authProbe:  authProbe,
	}
}

// ResetAuthCache clears cached ADC OAuth2 tokens.
func (c *AIClient) ResetAuthCache() {
	if c == nil {
		return
	}
	c.adcCache.mu.Lock()
	c.adcCache.accessToken = ""
	c.adcCache.expiresAt = time.Time{}
	c.adcCache.mu.Unlock()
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
			return adcFile{}, adcPath, fmt.Errorf("Google Cloud credentials not found at %q; run \"gcloud auth application-default login\" or configure %s", adcPath, "${PLUGIN_DATA}/.env")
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

// FormatSummary returns a secret-free summary of Layer 1 (process env / ${PLUGIN_DATA}/.env / ADC)
// and Layer 2 (repo model override) AI config.
// Both Settings status and runtime Gemini calls (validateConfigured + callGeminiJSON) resolve credentials through this function.
func FormatSummary(s AISettings) AISettingsSummary {
	_, adcPath, adcErr := loadADCCredentials()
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
	projectSource := s.ProjectSource
	resolvedLocation := firstNonEmpty(s.Location, defaultVertexLocation)
	envLabel := firstNonEmpty(s.EnvPath, "${PLUGIN_DATA}/.env")

	configured := false
	backend := "none"
	providerLabel := "Not connected"
	credentialSource := "Not configured"
	remediation := ""
	if resolvedAuthMode == "apikey" {
		configured = hasAPIKey
		if configured {
			backend = "gemini_api"
			providerLabel = "Gemini API Key"
			credentialSource = firstNonEmpty(s.APIKeySource, "process env")
		} else {
			remediation = fmt.Sprintf("Set GEMINI_API_KEY in %s or run \"speedgrapher setup auth --set-secret GEMINI_API_KEY\".", envLabel)
		}
	} else {
		if adcAvailable && resolvedProject != "" {
			configured = true
			backend = "gemini_enterprise"
			providerLabel = fmt.Sprintf("Gemini Enterprise (%s · %s)", resolvedProject, resolvedLocation)
			if projectSource == "process env" || projectSource == s.EnvPath {
				credentialSource = fmt.Sprintf("Google Cloud ADC (%s)", projectSource)
			} else {
				credentialSource = "Google Cloud ADC"
			}
		} else if s.ExplicitBackend != "gemini_enterprise" && hasAPIKey {
			resolvedAuthMode = "apikey"
			resolvedProject = ""
			configured = true
			backend = "gemini_api"
			providerLabel = "Gemini API Key"
			credentialSource = firstNonEmpty(s.APIKeySource, "process env")
		} else if resolvedProject != "" && !adcAvailable {
			providerLabel = "Gemini Enterprise (sign-in needed)"
			remediation = fmt.Sprintf("Google Cloud sign-in not found at %s. Run \"gcloud auth application-default login\".", adcPath)
		} else if adcAvailable && resolvedProject == "" {
			providerLabel = "Gemini Enterprise (project missing)"
			remediation = fmt.Sprintf("Set GOOGLE_CLOUD_PROJECT in %s or configure Gemini Enterprise in Settings.", envLabel)
		} else {
			remediation = fmt.Sprintf("Configure Gemini Enterprise or set GEMINI_API_KEY in %s.", envLabel)
		}
	}

	defaultModel := firstNonEmpty(s.DefaultModel, defaultGeminiModel)
	effectiveModel := firstNonEmpty(s.ModelOverride, s.Model, defaultModel)
	return AISettingsSummary{
		Configured:       configured,
		Backend:          backend,
		AuthMode:         resolvedAuthMode,
		ProviderLabel:    providerLabel,
		CredentialSource: credentialSource,
		EnvPath:          s.EnvPath,
		Project:          resolvedProject,
		Location:         resolvedLocation,
		DefaultModel:     defaultModel,
		ModelOverride:    strings.TrimSpace(s.ModelOverride),
		Model:            effectiveModel,
		ThinkingLevel:    normalizeThinkingLevel(s.ThinkingLevel),
		HasAPIKey:        hasAPIKey,
		APIKeyMask:       mask,
		ADCAvailable:     adcAvailable,
		ADCPath:          adcPath,
		Remediation:      remediation,
	}
}

func (c *AIClient) validateConfigured(s AISettings) (AISettingsSummary, error) {
	summary := FormatSummary(s)
	if !summary.Configured {
		return summary, fmt.Errorf("local AI is not configured: %s", firstNonEmpty(summary.Remediation, "configure GEMINI_API_KEY or GOOGLE_CLOUD_PROJECT + ADC in ${PLUGIN_DATA}/.env"))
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
	var paths []string
	if ws := strings.TrimSpace(workspaceDir); ws != "" {
		paths = append(paths,
			filepath.Join(ws, ".gemini", "skills", skillName, "SKILL.md"),
			filepath.Join(ws, ".agents", "skills", skillName, "SKILL.md"),
		)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths,
			filepath.Join(home, ".gemini", "config", "skills", skillName, "SKILL.md"),
			filepath.Join(home, ".gemini", "antigravity", "skills", skillName, "SKILL.md"),
		)
	}
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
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
	settings, err := c.store.LoadAISettingsForWorkspace(in.Workspace)
	if err != nil {
		return nil, err
	}
	summary, err := c.validateConfigured(settings)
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
	settings, err := c.store.LoadAISettingsForWorkspace(in.Workspace)
	if err != nil {
		return nil, err
	}
	summary, err := c.validateConfigured(settings)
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
		AuthMode:      summary.AuthMode,
		Angles:        angles,
	}
	if summary.AuthMode == "vertex" {
		res.Project = summary.Project
		res.Location = summary.Location
	}
	return res, nil
}

// AuthProbeResult is returned by app_refresh_auth after reloading .env and probing the Gemini Models API.
type AuthProbeResult struct {
	OK         bool              `json:"ok"`
	Backend    string            `json:"backend"`
	Message    string            `json:"message"`
	EnvPath    string            `json:"env_path"`
	EnvExists  bool              `json:"env_exists"`
	Auth       AuthStatus        `json:"auth"`
	AISettings AISettingsSummary `json:"aiSettings"`
}

// ProbeAuth reads ${PLUGIN_DATA}/.env, validates the expected backend, and runs a 15-second
// live Gemini Models API probe (ListModels) to verify end-to-end credentials.
func (c *AIClient) ProbeAuth(ctx context.Context, workspaceDir, expectedBackend string) (*AuthProbeResult, error) {
	c.ResetAuthCache()

	settings, err := c.store.LoadAISettingsForWorkspace(workspaceDir)
	if err != nil {
		return nil, err
	}
	summary := FormatSummary(settings)
	auth := buildAuthStatus(summary)
	makeResult := func(ok bool, backend, msg string) *AuthProbeResult {
		return &AuthProbeResult{
			OK:         ok,
			Backend:    backend,
			Message:    redactProbeSecrets(msg, settings.APIKey),
			EnvPath:    settings.EnvPath,
			EnvExists:  settings.DotEnvExists,
			Auth:       auth,
			AISettings: summary,
		}
	}

	if !settings.DotEnvExists {
		return makeResult(false, summary.Backend, fmt.Sprintf("No credentials file found at %s. Configure credentials in %s first, then click Refresh.", settings.EnvPath, settings.EnvPath)), nil
	}

	want := strings.ToLower(strings.TrimSpace(expectedBackend))
	if want == "gemini_api" {
		if settings.ExplicitBackend == "gemini_enterprise" {
			return makeResult(false, "gemini_enterprise", fmt.Sprintf("%s is configured for Gemini Enterprise (GOOGLE_GENAI_USE_ENTERPRISE=true), not API Key. Set GOOGLE_GENAI_USE_ENTERPRISE=false and GEMINI_API_KEY.", settings.EnvPath)), nil
		}
		if settings.APIKey == "" {
			return makeResult(false, "none", fmt.Sprintf("GEMINI_API_KEY is missing in %s.", settings.EnvPath)), nil
		}
	} else if want == "gemini_enterprise" {
		if settings.ExplicitBackend == "gemini_api" {
			return makeResult(false, "gemini_api", fmt.Sprintf("%s is configured for API Key (GOOGLE_GENAI_USE_ENTERPRISE=false). Save your Project ID and Location first.", settings.EnvPath)), nil
		}
		if summary.Project == "" {
			return makeResult(false, "none", "Google Cloud project ID is missing. Enter your Project ID and click Save first."), nil
		}
		if !summary.ADCAvailable {
			return makeResult(false, "none", fmt.Sprintf("Google Cloud ADC not found at %s. Run \"gcloud auth application-default login\" in your terminal.", summary.ADCPath)), nil
		}
	}
	if want != "" && want != summary.Backend {
		return makeResult(false, summary.Backend, fmt.Sprintf("Expected backend %q, but %s is configured for %q.", want, settings.EnvPath, summary.Backend)), nil
	}

	if !summary.Configured {
		return makeResult(false, summary.Backend, firstNonEmpty(summary.Remediation, "AI credentials are not configured.")), nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if c.authProbe != nil {
		if err := c.authProbe(probeCtx, summary, settings); err != nil {
			return makeResult(false, summary.Backend, fmt.Sprintf("Gemini API probe failed: %v", err)), nil
		}
		return makeResult(true, summary.Backend, fmt.Sprintf("Connected to %s.", summary.ProviderLabel)), nil
	}

	var probeURL string
	headers := http.Header{}
	if summary.Backend == "gemini_api" {
		probeURL = "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1"
		headers.Set("x-goog-api-key", settings.APIKey)
	} else {
		token, tokenErr := c.getVertexAccessToken(probeCtx)
		if tokenErr != nil {
			return makeResult(false, summary.Backend, fmt.Sprintf("Google Cloud ADC token refresh failed: %v", tokenErr)), nil
		}
		loc := firstNonEmpty(summary.Location, defaultVertexLocation)
		host := "aiplatform.googleapis.com"
		if loc != "global" {
			host = fmt.Sprintf("%s-aiplatform.googleapis.com", loc)
		}
		probeURL = fmt.Sprintf("https://%s/v1beta1/projects/%s/locations/%s/publishers/google/models?pageSize=1",
			host, url.PathEscape(summary.Project), url.PathEscape(loc))
		headers.Set("Authorization", "Bearer "+token)
		headers.Set("x-goog-user-project", summary.Project)
	}

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		return makeResult(false, summary.Backend, fmt.Sprintf("Failed to create probe request: %v", err)), nil
	}
	req.Header = headers

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return makeResult(false, summary.Backend, fmt.Sprintf("Gemini API probe failed: %v", err)), nil
	}
	defer func() { _ = resp.Body.Close() }()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(rawBody))
		if len(detail) > 220 {
			detail = detail[:220] + "…"
		}
		return makeResult(false, summary.Backend, fmt.Sprintf("Gemini API returned HTTP %d: %s", resp.StatusCode, detail)), nil
	}

	return makeResult(true, summary.Backend, fmt.Sprintf("Connected to %s.", summary.ProviderLabel)), nil
}
