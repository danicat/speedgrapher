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
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600Atomic(s.preferencesPath(), append(data, '\n'))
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
	if err := writeFile0600Atomic(envPath, []byte(tmpl)); err != nil {
		return envPath, false, err
	}
	return envPath, true, nil
}

func (s *Store) writeDotEnvLocked(kvPairs [][2]string) error {
	existing := s.loadDotEnvLocked()
	lines := make([]string, 0, len(kvPairs)+4)
	lines = append(lines, "# Speedgrapher AI credentials (mode 0600)")
	for _, kv := range kvPairs {
		lines = append(lines, fmt.Sprintf("%s=%s", kv[0], kv[1]))
	}
	for _, extraKey := range []string{"SPEEDGRAPHER_GEMINI_MODEL", "SPEEDGRAPHER_THINKING_LEVEL"} {
		if v := strings.TrimSpace(existing[extraKey]); v != "" {
			lines = append(lines, fmt.Sprintf("%s=%s", extraKey, v))
		}
	}
	lines = append(lines, "")
	return writeFile0600Atomic(s.EnvFilePath(), []byte(strings.Join(lines, "\n")))
}

// WriteEnterpriseDotEnv writes Gemini Enterprise / Vertex AI config to ${PLUGIN_DATA}/.env (mode 0600).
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
	return s.writeDotEnvLocked([][2]string{
		{"GOOGLE_GENAI_USE_ENTERPRISE", "true"},
		{"GOOGLE_CLOUD_PROJECT", proj},
		{"GOOGLE_CLOUD_LOCATION", loc},
	})
}

// WriteAPIKeyDotEnv writes Gemini Developer API key config to ${PLUGIN_DATA}/.env (mode 0600).
// Used by the native CLI (`speedgrapher setup auth`).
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
	return s.writeDotEnvLocked([][2]string{
		{"GOOGLE_GENAI_USE_ENTERPRISE", "false"},
		{varName, key},
	})
}

func writeFile0600Atomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sg-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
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
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600Atomic(s.workspaceConfigPath(ws), append(data, '\n'))
}

// LoadAISettings reads Layer 1 host environment/ADC config without a workspace override.
func (s *Store) LoadAISettings() (AISettings, error) {
	return s.LoadAISettingsForWorkspace("")
}

// LoadAISettingsForWorkspace resolves Layer 1 (${PLUGIN_DATA}/.env as single source of truth when present,
// otherwise process env) + Layer 2 per-repo model override.
func (s *Store) LoadAISettingsForWorkspace(workspaceDir string) (AISettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dotEnv := s.loadDotEnvLocked()
	dotEnvExists := dotEnv != nil
	envPath := s.EnvFilePath()
	lookup := func(keys ...string) (string, string) {
		if dotEnvExists {
			for _, k := range keys {
				if v := strings.TrimSpace(dotEnv[k]); v != "" {
					return v, envPath
				}
			}
			return "", ""
		}
		for _, k := range keys {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				return v, "process env"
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

	rec := baselineRecord{
		Path:            canonicalPath,
		BaselineContent: content,
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600Atomic(s.baselineFilePath(canonicalPath), append(data, '\n'))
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
