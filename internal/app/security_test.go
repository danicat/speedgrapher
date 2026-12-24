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
	"strings"
	"testing"
)

func TestReadLocalImageBytesWithGuardPathTraversal(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "workspace")
	docsDir := filepath.Join(wsDir, "docs")
	assetsDir := filepath.Join(wsDir, "assets")
	outsideDir := filepath.Join(baseDir, "outside")
	fakeHome := filepath.Join(baseDir, "home")

	for _, d := range []string{wsDir, docsDir, assetsDir, outsideDir, fakeHome} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	docPath := filepath.Join(docsDir, "post.md")
	if err := os.WriteFile(docPath, []byte("# Post\n"), 0o644); err != nil {
		t.Fatalf("write doc: %v", err)
	}
	insideImg := filepath.Join(assetsDir, "ok.png")
	if err := os.WriteFile(insideImg, pngHeader, 0o644); err != nil {
		t.Fatalf("write insideImg: %v", err)
	}
	outsideImg := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsideImg, pngHeader, 0o644); err != nil {
		t.Fatalf("write outsideImg: %v", err)
	}
	symlinkImg := filepath.Join(assetsDir, "escape.png")
	symlinkSupported := os.Symlink(outsideImg, symlinkImg) == nil

	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	// Legitimate relative image staying inside the workspace succeeds.
	if _, raw, mime, err := readLocalImageBytesWithGuard("../assets/ok.png", docPath, wsDir, ""); err != nil {
		t.Fatalf("expected legitimate workspace image to succeed, got error: %v", err)
	} else if mime != "image/png" || len(raw) != len(pngHeader) {
		t.Fatalf("unexpected image response: mime=%q len=%d", mime, len(raw))
	}

	// Traversal attempts in bound and unbound modes must all be rejected.
	cases := []struct {
		name   string
		src    string
		doc    string
		ws     string
		needed bool
	}{
		{"bound relative dotdot escape", "../../outside/secret.png", docPath, wsDir, true},
		{"bound absolute outside image", outsideImg, docPath, wsDir, true},
		{"bound file URI outside image", "file://" + filepath.ToSlash(outsideImg), docPath, wsDir, true},
		{"bound symlink escaping workspace", "../assets/escape.png", docPath, wsDir, symlinkSupported},
		{"unbound absolute outside HOME", outsideImg, "", "", true},
		{"unbound traversal outside HOME", "../../outside/secret.png", filepath.Join(fakeHome, "sub", "note.md"), "", true},
	}

	for _, tc := range cases {
		if !tc.needed {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			if canon, _, _, err := readLocalImageBytesWithGuard(tc.src, tc.doc, tc.ws, ""); err == nil {
				t.Fatalf("expected access denied for %s (%q), but read succeeded: %s", tc.name, tc.src, canon)
			}
		})
	}
}

func TestLoadUserSkillBlocksSymlinkTraversal(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "workspace")
	outsideDir := filepath.Join(baseDir, "outside")
	fakeHome := filepath.Join(baseDir, "home")

	skillDir := filepath.Join(wsDir, ".gemini", "skills", "my-voice")
	for _, d := range []string{skillDir, outsideDir, fakeHome} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	secretFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	symlinkSkill := filepath.Join(skillDir, "SKILL.md")
	if err := os.Symlink(secretFile, symlinkSkill); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	if got := loadUserSkill("my-voice", wsDir); got != "" {
		t.Fatalf("loadUserSkill followed symlink outside workspace and returned %q", got)
	}
	if got := loadUserSkill("../outside", wsDir); got != "" {
		t.Fatalf("loadUserSkill allowed traversal skill name and returned %q", got)
	}
}

func TestFileURIToPathBlocksRemoteHostUNC(t *testing.T) {
	for _, raw := range []string{
		"file://attacker.example/share/secret.png",
		"file://169.254.169.254/latest/meta-data",
		`\\attacker.example\share\secret.png`,
		"//attacker.example/share/secret.png",
	} {
		t.Run(raw, func(t *testing.T) {
			if strings.HasPrefix(raw, "file://") {
				if p, err := fileURIToPath(raw); err == nil {
					t.Fatalf("fileURIToPath(%q) unexpectedly succeeded: %q", raw, p)
				}
			}
			if p, err := normalizeTargetPath(raw, "", ""); err == nil {
				t.Fatalf("normalizeTargetPath(%q) unexpectedly succeeded: %q", raw, p)
			}
		})
	}
}
