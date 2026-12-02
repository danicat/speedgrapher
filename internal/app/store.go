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
	LastFile      string   `json:"lastFile"`
	LastWorkspace string   `json:"lastWorkspace"`
	RecentFiles   []string `json:"recentFiles"`
	StudioMode    string   `json:"studioMode"`
	ActiveLenses  []string `json:"activeLenses"`
	DocType       string   `json:"docType"`
	Keyword       string   `json:"keyword"`
	ThemeMode     string   `json:"themeMode"`
}

// AISettings stores server-side Gemini/Vertex AI credentials and model preferences.
type AISettings struct {
	AuthMode      string `json:"authMode"`
	APIKey        string `json:"apiKey,omitempty"`
	Project       string `json:"project"`
	Location      string `json:"location"`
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

func (s *Store) aiSettingsPath() string {
	return filepath.Join(s.stateDir(), "ai-settings.json")
}

func (s *Store) baselinesDir() string {
	return filepath.Join(s.stateDir(), "baselines")
}

func (s *Store) baselineFilePath(canonicalPath string) string {
	sum := sha256.Sum256([]byte(canonicalPath))
	return filepath.Join(s.baselinesDir(), hex.EncodeToString(sum[:16])+".json")
}

func defaultUIState() UIState {
	return UIState{
		StudioMode:   "reader",
		ActiveLenses: []string{"heatmap", "slop", "vale"},
		DocType:      "auto",
		RecentFiles:  []string{},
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

// LoadAISettings reads ai-settings.json merged with environment defaults.
func (s *Store) LoadAISettings() (AISettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var stored map[string]any
	data, err := os.ReadFile(s.aiSettingsPath())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return AISettings{}, fmt.Errorf("failed to parse AI settings (%s): %w", s.aiSettingsPath(), err)
		}
	} else {
		if err := json.Unmarshal(data, &stored); err != nil {
			return AISettings{}, fmt.Errorf("failed to parse AI settings (%s): %w", s.aiSettingsPath(), err)
		}
	}

	envAPIKey := firstNonEmpty(os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY"))
	envProject := firstNonEmpty(os.Getenv("GOOGLE_CLOUD_PROJECT"), os.Getenv("GCP_PROJECT"))
	envLocation := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_LOCATION"))
	envModel := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_GEMINI_MODEL"))
	envThinking := strings.TrimSpace(os.Getenv("SPEEDGRAPHER_THINKING_LEVEL"))

	apiKey := envAPIKey
	if stored != nil {
		if v, ok := stored["apiKey"].(string); ok {
			apiKey = strings.TrimSpace(v)
		}
	}
	project := envProject
	if stored != nil {
		if v, ok := stored["project"].(string); ok && strings.TrimSpace(v) != "" {
			project = strings.TrimSpace(v)
		}
	}
	location := firstNonEmpty(getStringField(stored, "location"), envLocation, defaultVertexLocation)
	model := firstNonEmpty(getStringField(stored, "model"), envModel, defaultGeminiModel)
	thinkingLevel := normalizeThinkingLevel(firstNonEmpty(getStringField(stored, "thinkingLevel"), envThinking, defaultThinkingLevel))

	authMode := getStringField(stored, "authMode")
	if authMode != "apikey" && authMode != "vertex" {
		if apiKey != "" && project == "" {
			authMode = "apikey"
		} else {
			authMode = "vertex"
		}
	}

	return AISettings{
		AuthMode:      authMode,
		APIKey:        apiKey,
		Project:       project,
		Location:      location,
		Model:         model,
		ThinkingLevel: thinkingLevel,
	}, nil
}

// SaveAISettings writes ai-settings.json with 0600 permissions.
func (s *Store) SaveAISettings(next AISettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.stateDir(), 0700); err != nil {
		return err
	}
	return writeJSONFile0600(s.aiSettingsPath(), next)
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
