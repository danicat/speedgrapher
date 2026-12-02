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

const maxRecentFiles = 10

// UIState stores persistent side-pane preferences and last opened paths in PLUGIN_DATA.
type UIState struct {
	LastFile          string   `json:"lastFile"`
	LastWorkspace     string   `json:"lastWorkspace"`
	RecentFiles       []string `json:"recentFiles"`
	StudioMode        string   `json:"studioMode"`
	ActiveLenses      []string `json:"activeLenses"`
	DocType           string   `json:"docType"`
	Keyword           string   `json:"keyword"`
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

// AISettings represents effective Layer 1 (host env/ADC) + Layer 2 (workspace model override) AI config.
// Auth credentials are never persisted from the MCP App iframe.
type AISettings struct {
	AuthMode      string `json:"authMode"`
	APIKey        string `json:"-"`
	Project       string `json:"project"`
	Location      string `json:"location"`
	DefaultModel  string `json:"defaultModel"`
	ModelOverride string `json:"modelOverride,omitempty"`
	Model         string `json:"model"`
	ThinkingLevel string `json:"thinkingLevel"`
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

func (s *Store) uiStatePath() string {
	return filepath.Join(s.stateDir(), "ui-state.json")
}

func (s *Store) workspacesDir() string {
	return filepath.Join(s.stateDir(), "workspaces")
}

func (s *Store) workspaceConfigPath(workspaceDir string) string {
	cleaned := filepath.Clean(strings.TrimSpace(workspaceDir))
	sum := sha256.Sum256([]byte(cleaned))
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
		RecentFiles:       []string{},
		IncludeLineRanges: &t,
	}
}

// LoadUIState reads persisted UI state, returning defaults when no file exists yet.
func (s *Store) LoadUIState() (UIState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadUIStateLocked()
}

func (s *Store) loadUIStateLocked() (UIState, error) {
	def := defaultUIState()
	data, err := os.ReadFile(s.uiStatePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return def, nil
		}
		return def, fmt.Errorf("failed to read UI state (%s): %w", s.uiStatePath(), err)
	}
	var st UIState
	if err := json.Unmarshal(data, &st); err != nil {
		return def, fmt.Errorf("failed to parse UI state (%s): %w", s.uiStatePath(), err)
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
	if st.RecentFiles == nil {
		st.RecentFiles = []string{}
	}
	if st.IncludeLineRanges == nil {
		t := true
		st.IncludeLineRanges = &t
	}
	return st, nil
}

// SaveUIState writes UIState atomically with 0600 permissions.
func (s *Store) SaveUIState(st UIState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveUIStateLocked(st)
}

func (s *Store) saveUIStateLocked(st UIState) error {
	if st.RecentFiles == nil {
		st.RecentFiles = []string{}
	}
	if err := os.MkdirAll(s.stateDir(), 0700); err != nil {
		return err
	}
	return writeJSONFile0600(s.uiStatePath(), st)
}

// RecordOpenedFile updates LastFile, LastWorkspace (when provided), and RecentFiles.
func (s *Store) RecordOpenedFile(canonicalPath, workspaceDir string) (UIState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.loadUIStateLocked()
	if err != nil {
		return st, err
	}
	if canonicalPath != "" {
		st.LastFile = canonicalPath
		recent := make([]string, 0, maxRecentFiles)
		recent = append(recent, canonicalPath)
		for _, prev := range st.RecentFiles {
			if prev != "" && prev != canonicalPath {
				recent = append(recent, prev)
				if len(recent) >= maxRecentFiles {
					break
				}
			}
		}
		st.RecentFiles = recent
	}
	if workspaceDir != "" {
		st.LastWorkspace = workspaceDir
	}
	if err := s.saveUIStateLocked(st); err != nil {
		return st, err
	}
	return st, nil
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

// LoadAISettingsForWorkspace resolves Layer 1 host env/ADC auth + Layer 2 per-workspace model override.
func (s *Store) LoadAISettingsForWorkspace(workspaceDir string) (AISettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	envAPIKey := firstNonEmpty(os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY"))
	envProject := firstNonEmpty(os.Getenv("GOOGLE_CLOUD_PROJECT"), os.Getenv("GCP_PROJECT"))
	envLocation := firstNonEmpty(os.Getenv("GOOGLE_CLOUD_LOCATION"), defaultVertexLocation)
	envModel := firstNonEmpty(os.Getenv("SPEEDGRAPHER_GEMINI_MODEL"), defaultGeminiModel)
	envThinking := normalizeThinkingLevel(firstNonEmpty(os.Getenv("SPEEDGRAPHER_THINKING_LEVEL"), defaultThinkingLevel))
	useEnterprise := strings.EqualFold(strings.TrimSpace(os.Getenv("GOOGLE_GENAI_USE_ENTERPRISE")), "true") ||
		strings.TrimSpace(os.Getenv("GOOGLE_GENAI_USE_ENTERPRISE")) == "1" ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("GOOGLE_GENAI_USE_VERTEXAI")), "true") ||
		strings.TrimSpace(os.Getenv("GOOGLE_GENAI_USE_VERTEXAI")) == "1"

	authMode := "vertex"
	if !useEnterprise && envAPIKey != "" && envProject == "" {
		authMode = "apikey"
	}

	wsCfg, _ := s.loadWorkspaceConfigLocked(workspaceDir)
	modelOverride := strings.TrimSpace(wsCfg.ModelOverride)
	effectiveModel := firstNonEmpty(modelOverride, envModel, defaultGeminiModel)
	effectiveThinking := normalizeThinkingLevel(firstNonEmpty(wsCfg.ThinkingLevel, envThinking, defaultThinkingLevel))

	return AISettings{
		AuthMode:      authMode,
		APIKey:        envAPIKey,
		Project:       envProject,
		Location:      envLocation,
		DefaultModel:  envModel,
		ModelOverride: modelOverride,
		Model:         effectiveModel,
		ThinkingLevel: effectiveThinking,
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
