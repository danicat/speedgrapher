package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpeedgrapherAllowedRootsEnv(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()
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
