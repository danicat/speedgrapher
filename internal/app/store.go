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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// UIState stores persistent Layer 3 personal UI preferences in ${PLUGIN_DATA}/preferences.json.
type UIState struct {
	StudioMode        string   `json:"studioMode"`
	ActiveLenses      []string `json:"activeLenses"`
	DocType           string   `json:"docType,omitempty"`
	Keyword           string   `json:"keyword,omitempty"`
	ThemeMode         string   `json:"themeMode"`
	IncludeLineRanges *bool    `json:"includeLineRanges,omitempty"`
}

// WorkspaceConfig stores Layer 2 per-workspace overrides under PLUGIN_DATA/studio-state/workspaces/.
type WorkspaceConfig struct {
	WorkspaceDir  string `json:"workspaceDir,omitempty"`
	ModelOverride string `json:"modelOverride,omitempty"`
	ThinkingLevel string `json:"thinkingLevel,omitempty"`
	ValeScope     string `json:"valeScope,omitempty"`
	DocType       string `json:"docType,omitempty"`
	Keyword       string `json:"keyword,omitempty"`
}

// AISettings represents effective Layer 1 (host env / ${PLUGIN_DATA}/.env / ADC) + Layer 2 (workspace model override) AI config.
// Auth credentials are never persisted from the MCP App iframe.
type AISettings struct {
	AuthMode         string `json:"authMode"`
	APIKey           string `json:"-"`
	APIKeySource     string `json:"-"`
	Project          string `json:"project"`
	ProjectSource    string `json:"-"`
	Location         string `json:"location"`
	DefaultModel     string `json:"defaultModel"`
	ModelOverride    string `json:"modelOverride,omitempty"`
	Model            string `json:"model"`
	ThinkingLevel    string `json:"thinkingLevel"`
	EnvPath          string `json:"envPath"`
	CredentialSource string `json:"credentialSource"`
	ExplicitBackend  string `json:"-"` // "gemini_enterprise" | "gemini_api" | ""
	DotEnvExists     bool   `json:"-"`
}

type baselineRecord struct {
	Path            string `json:"path"`
	BaselineContent string `json:"baselineContent"`
	UpdatedAt       string `json:"updatedAt"`
}

// Store persists UI state, AI settings, and document baselines under DataDir.
type Store struct {
	mu      sync.Mutex
	dataDir string
}

// NewStore creates a persistent Store rooted at dataDir.
func NewStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("data directory cannot be empty")
	}
	absDir, err := filepath.Abs(filepath.Clean(dataDir))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve data directory %q: %w", dataDir, err)
	}
	stateDir := filepath.Join(absDir, "studio-state")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create state directory %q: %w", stateDir, err)
	}
	return &Store{dataDir: absDir}, nil
}

func (s *Store) stateDir() string {
	return filepath.Join(s.dataDir, "studio-state")
}

// EnvFilePath returns the Layer 1 plugin credential file path (${PLUGIN_DATA}/.env).
func (s *Store) EnvFilePath() string {
	return filepath.Join(s.dataDir, ".env")
}

func (s *Store) preferencesPath() string {
	return filepath.Join(s.dataDir, "preferences.json")
}

func (s *Store) workspacesDir() string {
	return filepath.Join(s.stateDir(), "workspaces")
}

func (s *Store) workspaceConfigPath(workspaceDir string) string {
	_, repoIdentity := detectGitWorktree(workspaceDir)
	if repoIdentity == "" {
		repoIdentity = filepath.Clean(strings.TrimSpace(workspaceDir))
	}
	sum := sha256.Sum256([]byte(repoIdentity))
	return filepath.Join(s.workspacesDir(), hex.EncodeToString(sum[:16])+".json")
}

func defaultWorkspaceConfig(workspaceDir string) WorkspaceConfig {
	return WorkspaceConfig{
		WorkspaceDir: strings.TrimSpace(workspaceDir),
		ValeScope:    "local",
		DocType:      "auto",
	}
}

func (s *Store) baselinesDir() string {
	return filepath.Join(s.stateDir(), "baselines")
}

func (s *Store) baselineFilePath(canonicalPath string) string {
	sum := sha256.Sum256([]byte(canonicalPath))
	return filepath.Join(s.baselinesDir(), hex.EncodeToString(sum[:16])+".json")
}

func defaultUIState() UIState {
	t := true
	return UIState{
		StudioMode:        "reader",
		ActiveLenses:      []string{"heatmap", "slop", "vale"},
		DocType:           "auto",
		IncludeLineRanges: &t,
	}
}

// LoadUIState reads persisted Layer 3 UI preferences from ${PLUGIN_DATA}/preferences.json.
func (s *Store) LoadUIState() (UIState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadUIStateLocked()
}

func (s *Store) loadUIStateLocked() (UIState, error) {
	def := defaultUIState()
	data, err := os.ReadFile(s.preferencesPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return def, nil
		}
		return def, fmt.Errorf("failed to read UI preferences (%s): %w", s.preferencesPath(), err)
	}
	var st UIState
	if err := json.Unmarshal(data, &st); err != nil {
		return def, fmt.Errorf("failed to parse UI preferences (%s): %w", s.preferencesPath(), err)
	}
	if st.StudioMode == "" {
		st.StudioMode = def.StudioMode
	}
	if st.ActiveLenses == nil {
		st.ActiveLenses = def.ActiveLenses
	}
	if st.DocType == "" {
		st.DocType = def.DocType
	}
	if st.IncludeLineRanges == nil {
		t := true
		st.IncludeLineRanges = &t
	}
	return st, nil
}

// SaveUIState writes Layer 3 UI preferences atomically to ${PLUGIN_DATA}/preferences.json with 0600 permissions.
func (s *Store) SaveUIState(st UIState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveUIStateLocked(st)
}

func (s *Store) saveUIStateLocked(st UIState) error {
	if err := os.MkdirAll(s.dataDir, 0700); err != nil {
		return err
	}
	return writeJSONFile0600(s.preferencesPath(), st)
}

const dotEnvTemplate = `# Speedgrapher Layer 1 AI credentials (mode 0600).
# Process environment variables take precedence over values in this file.
#
# Option A: Gemini API key
# GEMINI_API_KEY=
#
# Option B: Google Cloud Vertex AI (with gcloud auth application-default login)
# GOOGLE_GENAI_USE_ENTERPRISE=true
# GOOGLE_CLOUD_PROJECT=
# GOOGLE_CLOUD_LOCATION=global
#
# Optional defaults:
# SPEEDGRAPHER_GEMINI_MODEL=gemini-4-hydrogen
# SPEEDGRAPHER_THINKING_LEVEL=LOW
`

// EnsureDotEnvTemplate ensures ${PLUGIN_DATA}/.env exists with owner-only 0600 permissions.
func (s *Store) EnsureDotEnvTemplate() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dataDir, 0700); err != nil {
		return "", fmt.Errorf("failed to create plugin data directory %q: %w", s.dataDir, err)
	}
	envPath := s.EnvFilePath()
	f, err := os.OpenFile(envPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return envPath, nil
		}
		return "", fmt.Errorf("failed to create %q: %w", envPath, err)
	}
	_, writeErr := f.WriteString(dotEnvTemplate)
	closeErr := f.Close()
	if writeErr != nil {
		return "", fmt.Errorf("failed to write template %q: %w", envPath, writeErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("failed to close %q: %w", envPath, closeErr)
	}
	return envPath, nil
}

func parseDotEnv(raw string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "export ") {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "export "))
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		val := strings.TrimSpace(v)
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		values[key] = val
	}
	return values
}

// managedAuthEnvVars are cleared and re-loaded from ${PLUGIN_DATA}/.env on ReloadDotEnv.
var managedAuthEnvVars = []string{
	"GOOGLE_GENAI_USE_ENTERPRISE",
	"GOOGLE_GENAI_USE_VERTEXAI",
	"GOOGLE_CLOUD_PROJECT",
	"GOOGLE_CLOUD_LOCATION",
	"GOOGLE_CLOUD_REGION",
	"GOOGLE_API_KEY",
	"GEMINI_API_KEY",
}

// ReloadDotEnv clears all managed auth env vars and re-parses ${PLUGIN_DATA}/.env
// so switching backends or removing keys hot-reloads cleanly without restarting the server.
func (s *Store) ReloadDotEnv() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadDotEnvLocked()
}

func (s *Store) reloadDotEnvLocked() error {
	for _, k := range managedAuthEnvVars {
		_ = os.Unsetenv(k)
	}
	data, err := os.ReadFile(s.EnvFilePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("failed to read %s: %w", s.EnvFilePath(), err)
	}
	for k, v := range parseDotEnv(string(data)) {
		_ = os.Setenv(k, v)
	}
	return nil
}

// InitDotEnvTemplate creates ${PLUGIN_DATA}/.env (mode 0600) with a documented template if absent.
func (s *Store) InitDotEnvTemplate() (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	envPath := s.EnvFilePath()
	if _, err := os.Stat(envPath); err == nil {
		return envPath, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return envPath, false, err
	}
	tmpl := strings.Join([]string{
		"# Speedgrapher AI credentials (mode 0600)",
		"#",
		"# Option 1: Gemini Developer API (API key)",
		"# GOOGLE_GENAI_USE_ENTERPRISE=false",
		"# GEMINI_API_KEY=",
		"#",
		"# Option 2: Gemini Enterprise / Vertex AI (gcloud Application Default Credentials)",
		"# GOOGLE_GENAI_USE_ENTERPRISE=true",
		"# GOOGLE_CLOUD_PROJECT=",
		"# GOOGLE_CLOUD_LOCATION=global",
		"",
	}, "\n")
	if err := writeTextFile0600(envPath, tmpl); err != nil {
		return envPath, false, err
	}
	return envPath, true, nil
}

// WriteEnterpriseDotEnv writes Gemini Enterprise / Vertex AI config to ${PLUGIN_DATA}/.env (mode 0600)
// and reloads managed auth env vars in-process.
func (s *Store) WriteEnterpriseDotEnv(project, location string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	proj := strings.TrimSpace(project)
	if proj == "" {
		return fmt.Errorf("Google Cloud project ID is required")
	}
	loc := firstNonEmpty(strings.TrimSpace(location), defaultVertexLocation)
	if !vertexLocationRe.MatchString(loc) {
		return fmt.Errorf("invalid Google Cloud location %q (expected 'global' or a region like 'us-central1')", loc)
	}

	existing := s.loadDotEnvLocked()
	var lines []string
	lines = append(lines,
		"# Speedgrapher AI credentials (mode 0600)",
		"GOOGLE_GENAI_USE_ENTERPRISE=true",
		fmt.Sprintf("GOOGLE_CLOUD_PROJECT=%s", proj),
		fmt.Sprintf("GOOGLE_CLOUD_LOCATION=%s", loc),
	)
	for _, extraKey := range []string{"SPEEDGRAPHER_GEMINI_MODEL", "SPEEDGRAPHER_THINKING_LEVEL"} {
		if v := strings.TrimSpace(existing[extraKey]); v != "" {
			lines = append(lines, fmt.Sprintf("%s=%s", extraKey, v))
		}
	}
	lines = append(lines, "")
	if err := writeTextFile0600(s.EnvFilePath(), strings.Join(lines, "\n")); err != nil {
		return err
	}
	return s.reloadDotEnvLocked()
}

// WriteAPIKeyDotEnv writes Gemini Developer API key config to ${PLUGIN_DATA}/.env (mode 0600)
// and reloads managed auth env vars in-process. Used by the native CLI (`speedgrapher setup auth`).
func (s *Store) WriteAPIKeyDotEnv(keyName, apiKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return fmt.Errorf("API key cannot be empty")
	}
	varName := strings.ToUpper(strings.TrimSpace(keyName))
	if varName != "GEMINI_API_KEY" && varName != "GOOGLE_API_KEY" {
		return fmt.Errorf("unsupported secret key %q (expected GEMINI_API_KEY or GOOGLE_API_KEY)", keyName)
	}
	existing := s.loadDotEnvLocked()
	var lines []string
	lines = append(lines,
		"# Speedgrapher AI credentials (mode 0600)",
		"GOOGLE_GENAI_USE_ENTERPRISE=false",
		fmt.Sprintf("%s=%s", varName, key),
	)
	for _, extraKey := range []string{"SPEEDGRAPHER_GEMINI_MODEL", "SPEEDGRAPHER_THINKING_LEVEL"} {
		if v := strings.TrimSpace(existing[extraKey]); v != "" {
			lines = append(lines, fmt.Sprintf("%s=%s", extraKey, v))
		}
	}
	lines = append(lines, "")
	if err := writeTextFile0600(s.EnvFilePath(), strings.Join(lines, "\n")); err != nil {
		return err
	}
	return s.reloadDotEnvLocked()
}

func writeTextFile0600(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(content), 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

func (s *Store) loadDotEnvLocked() map[string]string {
	data, err := os.ReadFile(s.EnvFilePath())
	if err != nil {
		return nil
	}
	return parseDotEnv(string(data))
}

// LoadWorkspaceConfig reads Layer 2 per-workspace overrides for workspaceDir.
func (s *Store) LoadWorkspaceConfig(workspaceDir string) (WorkspaceConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadWorkspaceConfigLocked(workspaceDir)
}

func (s *Store) loadWorkspaceConfigLocked(workspaceDir string) (WorkspaceConfig, error) {
	def := defaultWorkspaceConfig(workspaceDir)
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		return def, nil
	}
	data, err := os.ReadFile(s.workspaceConfigPath(ws))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return def, nil
		}
		return def, fmt.Errorf("failed to read workspace config (%s): %w", s.workspaceConfigPath(ws), err)
	}
	var cfg WorkspaceConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return def, fmt.Errorf("failed to parse workspace config (%s): %w", s.workspaceConfigPath(ws), err)
	}
	cfg.WorkspaceDir = ws
	if cfg.ValeScope != "local" && cfg.ValeScope != "global" {
		cfg.ValeScope = def.ValeScope
	}
	if cfg.DocType != "auto" && cfg.DocType != "doc" && cfg.DocType != "page" {
		cfg.DocType = def.DocType
	}
	return cfg, nil
}

// SaveWorkspaceConfig writes Layer 2 per-workspace overrides atomically with 0600 permissions.
func (s *Store) SaveWorkspaceConfig(workspaceDir string, cfg WorkspaceConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		return fmt.Errorf("workspace directory cannot be empty")
	}
	cfg.WorkspaceDir = ws
	if err := os.MkdirAll(s.workspacesDir(), 0700); err != nil {
		return err
	}
	return writeJSONFile0600(s.workspaceConfigPath(ws), cfg)
}

// LoadAISettings reads Layer 1 host environment/ADC config without a workspace override.
func (s *Store) LoadAISettings() (AISettings, error) {
	return s.LoadAISettingsForWorkspace("")
}

// LoadAISettingsForWorkspace resolves Layer 1 (process env > ${PLUGIN_DATA}/.env > ADC) + Layer 2 per-repo model override.
func (s *Store) LoadAISettingsForWorkspace(workspaceDir string) (AISettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dotEnv := s.loadDotEnvLocked()
	dotEnvExists := dotEnv != nil
	envPath := s.EnvFilePath()
	lookup := func(keys ...string) (string, string) {
		for _, k := range keys {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				return v, "process env"
			}
		}
		for _, k := range keys {
			if v := strings.TrimSpace(dotEnv[k]); v != "" {
				return v, envPath
			}
		}
		return "", ""
	}

	envAPIKey, apiKeySource := lookup("GEMINI_API_KEY", "GOOGLE_API_KEY")
	envProject, projectSource := lookup("GOOGLE_CLOUD_PROJECT", "GCP_PROJECT")
	envLocation, _ := lookup("GOOGLE_CLOUD_LOCATION", "GOOGLE_CLOUD_REGION")
	envLocation = firstNonEmpty(envLocation, defaultVertexLocation)
	envModel, _ := lookup("SPEEDGRAPHER_GEMINI_MODEL")
	envModel = firstNonEmpty(envModel, defaultGeminiModel)
	envThinkingRaw, _ := lookup("SPEEDGRAPHER_THINKING_LEVEL")
	envThinking := normalizeThinkingLevel(firstNonEmpty(envThinkingRaw, defaultThinkingLevel))
	enterpriseRaw, _ := lookup("GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_USE_VERTEXAI")
	explicitBackend := ""
	authMode := "vertex"
	switch strings.ToLower(strings.TrimSpace(enterpriseRaw)) {
	case "true", "1":
		explicitBackend = "gemini_enterprise"
		authMode = "vertex"
	case "false", "0":
		explicitBackend = "gemini_api"
		authMode = "apikey"
	default:
		if envAPIKey != "" && envProject == "" {
			authMode = "apikey"
		}
	}

	wsCfg, _ := s.loadWorkspaceConfigLocked(workspaceDir)
	modelOverride := strings.TrimSpace(wsCfg.ModelOverride)
	effectiveModel := firstNonEmpty(modelOverride, envModel, defaultGeminiModel)
	effectiveThinking := normalizeThinkingLevel(firstNonEmpty(wsCfg.ThinkingLevel, envThinking, defaultThinkingLevel))

	return AISettings{
		AuthMode:        authMode,
		APIKey:          envAPIKey,
		APIKeySource:    apiKeySource,
		Project:         envProject,
		ProjectSource:   projectSource,
		Location:        envLocation,
		DefaultModel:    envModel,
		ModelOverride:   modelOverride,
		Model:           effectiveModel,
		ThinkingLevel:   effectiveThinking,
		EnvPath:         envPath,
		ExplicitBackend: explicitBackend,
		DotEnvExists:    dotEnvExists,
	}, nil
}

// ReadBaseline returns the last known baseline content for canonicalPath, if any.
func (s *Store) ReadBaseline(canonicalPath string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.baselineFilePath(canonicalPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("failed to read baseline for %q: %w", canonicalPath, err)
	}
	var rec baselineRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return "", false, fmt.Errorf("failed to parse baseline for %q: %w", canonicalPath, err)
	}
	return rec.BaselineContent, true, nil
}

// WriteBaseline persists baseline content for canonicalPath.
func (s *Store) WriteBaseline(canonicalPath, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.baselinesDir(), 0700); err != nil {
		return err
	}
	rec := baselineRecord{
		Path:            canonicalPath,
		BaselineContent: content,
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	return writeJSONFile0600(s.baselineFilePath(canonicalPath), rec)
}

func writeJSONFile0600(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, append(data, '\n'), 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func getStringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
