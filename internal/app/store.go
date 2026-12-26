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

	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/danicat/mcp-app-kit/worktree"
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

type baselineRecord struct {
	Path            string `json:"path"`
	BaselineContent string `json:"baselineContent"`
	UpdatedAt       string `json:"updatedAt"`
}

// Store persists Layer 2 workspace overrides, Layer 3 UI preferences, and document baselines under DataDir.
// Layer 1 AI authentication credentials are owned by mcp-app-kit/auth.Store.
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
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create state directory %q: %w", stateDir, err)
	}
	return &Store{dataDir: absDir}, nil
}

func (s *Store) stateDir() string {
	return filepath.Join(s.dataDir, "studio-state")
}

func (s *Store) preferencesPath() string {
	return filepath.Join(s.dataDir, "preferences.json")
}

func (s *Store) workspacesDir() string {
	return filepath.Join(s.stateDir(), "workspaces")
}

func (s *Store) workspaceConfigPath(workspaceDir string) string {
	info, err := worktree.Detect(context.Background(), strings.TrimSpace(workspaceDir))
	repoKey := ""
	if err == nil {
		repoKey = worktree.RepoKey(info)
	}
	if repoKey == "" {
		if canon, cErr := filepath.EvalSymlinks(workspaceDir); cErr == nil {
			repoKey = filepath.Clean(canon)
		} else {
			repoKey = filepath.Clean(strings.TrimSpace(workspaceDir))
		}
	}
	sum := sha256.Sum256([]byte(repoKey))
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

func defaultSettingsMap() map[string]any {
	return map[string]any{
		"themeMode":          "",
		"studioMode":         "editor",
		"toolbarLayout":      "wrap",
		"docType":            "auto",
		"keyword":            "",
		"activeLenses":       []any{"heatmap", "slop", "vale"},
		"includeLineRanges":  true,
		"modelOverride":      "",
		"thinkingLevel":      "",
		"valeScope":          "local",
		"markdownFileViewer": false,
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
	return pathguard.WriteFileAtomic(s.preferencesPath(), append(data, '\n'), 0o600)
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
	return pathguard.WriteFileAtomic(s.workspaceConfigPath(ws), append(data, '\n'), 0o600)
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
	return pathguard.WriteFileAtomic(s.baselineFilePath(canonicalPath), append(data, '\n'), 0o600)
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
