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
	"os"
	"path/filepath"
	"testing"
)

func setTestHomeDir(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

func TestSpeedgrapherAllowedRootsEnv(t *testing.T) {
	tmpHome := t.TempDir()
	setTestHomeDir(t, tmpHome)

	allowed := filepath.Join(tmpHome, "allowed")
	outside := filepath.Join(tmpHome, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	allowedDoc := filepath.Join(allowed, "post.md")
	outsideDoc := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(allowedDoc, []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideDoc, []byte("# Outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv(EnvAllowedRoots, allowed)

	if _, err := resolveMarkdownEntryPath(allowedDoc, "", ""); err != nil {
		t.Fatalf("expected doc inside %s to pass: %v", EnvAllowedRoots, err)
	}
	if _, err := resolveMarkdownEntryPath(outsideDoc, "", ""); err == nil {
		t.Fatalf("expected doc outside %s to be rejected", EnvAllowedRoots)
	}
	if _, err := resolveNewMarkdownPath("new.md", outside, "", ""); err == nil {
		t.Fatalf("expected new file outside %s to be rejected", EnvAllowedRoots)
	}
	if _, err := listMarkdownDirectory(outside, "", ""); err == nil {
		t.Fatalf("expected directory outside %s to be rejected", EnvAllowedRoots)
	}
}

func TestAntigravityWorktreePathsAllowedByDefault(t *testing.T) {
	tmpHome := t.TempDir()
	setTestHomeDir(t, tmpHome)
	t.Setenv(EnvAllowedRoots, "")

	worktree := filepath.Join(tmpHome, ".gemini", "antigravity", "worktrees", "chibiten", "add_sega_cd_support")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(worktree, "README.md")
	if err := os.WriteFile(doc, []byte("# Worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := resolveMarkdownEntryPath(doc, "", ""); err != nil {
		t.Fatalf("expected worktree doc to be allowed: %v", err)
	}
	if _, err := resolveNewMarkdownPath("notes.md", worktree, "", ""); err != nil {
		t.Fatalf("expected new file in worktree to be allowed: %v", err)
	}
	if _, err := listMarkdownDirectory(worktree, "", ""); err != nil {
		t.Fatalf("expected listing worktree directory to be allowed: %v", err)
	}
}

func TestSecurityPathBoundaries(t *testing.T) {
	tmpHome := t.TempDir()
	setTestHomeDir(t, tmpHome)
	t.Setenv(EnvAllowedRoots, "")

	t.Run("matchesPathPrefixBoundary enforces segment boundary", func(t *testing.T) {
		if !matchesPathPrefixBoundary("/etc", "/etc") {
			t.Error("expected exact prefix match /etc to match")
		}
		if !matchesPathPrefixBoundary("/etc/passwd", "/etc") {
			t.Error("expected child path /etc/passwd to match")
		}
		if matchesPathPrefixBoundary("/etcetera/notes.md", "/etc") {
			t.Error("expected sibling prefix /etcetera/notes.md NOT to match /etc")
		}
	})

	t.Run("isBlockedSystemPath blocks sensitive paths and allows macOS var/folders temp", func(t *testing.T) {
		blocked := []string{
			"/etc/passwd",
			"/dev/null",
			"/var/log/system.log",
			filepath.Join(tmpHome, ".ssh", "id_rsa"),
			filepath.Join(tmpHome, ".aws", "credentials"),
			`C:\Windows\System32\cmd.exe`,
		}
		for _, p := range blocked {
			if !isBlockedSystemPath(p) {
				t.Errorf("expected %q to be blocked", p)
			}
		}
		if isBlockedSystemPath("/var/folders/ab/cd/T/draft.md") {
			t.Error("expected /var/folders temp path to be exempt from /var block")
		}
		if isBlockedSystemPath("") || isBlockedSystemPath(".") {
			t.Error("expected empty/dot path to return false")
		}
	})

	t.Run("isBareHomePath and validateWorkspaceDir reject bare HOME and system paths", func(t *testing.T) {
		if !isBareHomePath(tmpHome) {
			t.Errorf("expected bare HOME %q to be detected", tmpHome)
		}
		if isBareHomePath(filepath.Join(tmpHome, "repo")) {
			t.Error("expected child repo under HOME not to be bare HOME")
		}
		if _, err := validateWorkspaceDir(""); err == nil {
			t.Error("expected empty workspace dir to fail")
		}
		if _, err := validateWorkspaceDir(tmpHome); err == nil {
			t.Error("expected bare HOME workspace dir to be rejected")
		}
		if _, err := validateWorkspaceDir("/etc"); err == nil {
			t.Error("expected /etc workspace dir to be rejected")
		}
	})

	t.Run("resolveWithModeGuard blocks workspace escape and writes to PluginRoot", func(t *testing.T) {
		wsDir := filepath.Join(tmpHome, "workspace")
		outsideDir := filepath.Join(tmpHome, "outside")
		pluginDir := filepath.Join(tmpHome, "plugin-root")
		for _, d := range []string{wsDir, outsideDir, pluginDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		g, err := newPathGuardWithPluginRoot([]string{wsDir, outsideDir}, pluginDir)
		if err != nil {
			t.Fatalf("newPathGuardWithPluginRoot: %v", err)
		}
		if _, err := resolveWithModeGuard(g, wsDir, filepath.Join(outsideDir, "secret.md"), false); err == nil {
			t.Error("expected path outside bound workspace to be rejected")
		}
		if _, err := resolveWithModeGuard(g, pluginDir, pluginDir, true); err == nil {
			t.Error("expected write targeting PluginRoot to be rejected")
		}
	})
}
