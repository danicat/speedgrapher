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
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	// MaxDocBytes caps Markdown document reads/writes over MCP App tools to stay safely under 1 MiB.
	MaxDocBytes = 512 * 1024
	// MaxImageBytes caps local image data URLs so base64 payloads stay safely under 1 MiB.
	MaxImageBytes = 512 * 1024
)

var (
	hugoRefRe      = regexp.MustCompile(`(?i)^\{\{[<%]?\s*(?:ref|relref)\s+["']?([^"'\s>}]+)["']?[\s\S]*?\}\}$`)
	hexEscapeRe    = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	windowsDriveRe = regexp.MustCompile(`^[a-zA-Z]:[\\/]`)
)

var imageMimeByExt = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".svg":  "image/svg+xml",
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".ico":  "image/x-icon",
}

// DirEntry represents a directory or Markdown file in app_list_dir responses.
type DirEntry struct {
	Name    string  `json:"name"`
	Path    string  `json:"path"`
	Type    string  `json:"type"` // "dir" | "file"
	MtimeMs float64 `json:"mtimeMs,omitempty"`
}

func isAllowedMarkdownExt(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".md" || ext == ".markdown"
}

func findHugoRoot(startDir string) string {
	if strings.TrimSpace(startDir) == "" {
		return ""
	}
	curr, err := filepath.Abs(filepath.Clean(startDir))
	if err != nil {
		return ""
	}
	configs := []string{"hugo.toml", "hugo.yaml", "hugo.json", "config.toml", "config.yaml", "config.json"}
	for {
		for _, cfg := range configs {
			cand := filepath.Join(curr, cfg)
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return curr
			}
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			break
		}
		curr = parent
	}
	return ""
}

func resolveHugoCandidateFile(candidatePath string) string {
	if candidatePath == "" {
		return ""
	}
	if info, err := os.Stat(candidatePath); err == nil {
		if !info.IsDir() {
			return candidatePath
		}
		for _, idx := range []string{"index.md", "_index.md", "index.markdown", "_index.markdown"} {
			idxFile := filepath.Join(candidatePath, idx)
			if st, sErr := os.Stat(idxFile); sErr == nil && !st.IsDir() {
				return idxFile
			}
		}
	}
	lower := strings.ToLower(candidatePath)
	for _, ext := range []string{".md", ".markdown"} {
		if !strings.HasSuffix(lower, ext) {
			withExt := candidatePath + ext
			if st, err := os.Stat(withExt); err == nil && !st.IsDir() {
				return withExt
			}
		}
	}
	return ""
}

func stripQueryAndFragment(s string) string {
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, '?'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func fileURIToPath(rawURI string) (string, error) {
	u, err := url.Parse(rawURI)
	if err != nil {
		return "", fmt.Errorf("invalid file URI %q: %w", rawURI, err)
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("expected file:// URI, got %q", rawURI)
	}
	p := u.Path
	if u.Host != "" && u.Host != "localhost" {
		p = "//" + u.Host + p
	}
	if p == "" {
		return "", fmt.Errorf("empty path in file URI %q", rawURI)
	}
	return filepath.Clean(filepath.FromSlash(p)), nil
}

// normalizeTargetPath resolves user or link paths (~, file://, Hugo ref/relref, relative paths).
func normalizeTargetPath(rawPath, baseDocPath, workspaceDir string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("invalid file path: null byte detected")
	}
	if m := hugoRefRe.FindStringSubmatch(trimmed); len(m) > 1 && m[1] != "" {
		trimmed = strings.TrimSpace(m[1])
	}
	if strings.HasPrefix(trimmed, "file://") {
		p, err := fileURIToPath(trimmed)
		if err != nil {
			return "", err
		}
		return filepath.Abs(stripQueryAndFragment(p))
	}

	trimmed = stripQueryAndFragment(trimmed)
	if hexEscapeRe.MatchString(trimmed) {
		if decoded, err := url.PathUnescape(trimmed); err == nil {
			trimmed = stripQueryAndFragment(decoded)
		}
	}
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("invalid file path: null byte detected")
	}

	home, _ := os.UserHomeDir()
	if trimmed == "~" && home != "" {
		return home, nil
	}
	if (strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`)) && home != "" {
		return filepath.Abs(filepath.Join(home, trimmed[2:]))
	}

	var baseDir string
	if strings.TrimSpace(baseDocPath) != "" {
		normBase, err := normalizeTargetPath(baseDocPath, "", "")
		if err == nil && normBase != "" {
			if st, sErr := os.Stat(normBase); sErr == nil && st.IsDir() {
				baseDir = normBase
			} else {
				baseDir = filepath.Dir(normBase)
			}
		}
	}

	var normWs string
	if strings.TrimSpace(workspaceDir) != "" {
		if w, err := normalizeTargetPath(workspaceDir, "", ""); err == nil {
			normWs = w
		}
	}

	if strings.HasPrefix(trimmed, "/") {
		if _, err := os.Stat(trimmed); err != nil && (baseDir != "" || normWs != "") {
			relFromRoot := strings.TrimLeft(trimmed, "/")
			hugoRoot := findHugoRoot(firstNonEmpty(baseDir, normWs))
			searchRoots := []string{}
			if hugoRoot != "" {
				searchRoots = append(searchRoots, filepath.Join(hugoRoot, "content"), hugoRoot)
			}
			if normWs != "" {
				searchRoots = append(searchRoots, normWs)
			}
			if baseDir != "" {
				searchRoots = append(searchRoots, baseDir)
			}
			for _, root := range searchRoots {
				if hit := resolveHugoCandidateFile(filepath.Join(root, relFromRoot)); hit != "" {
					return filepath.Abs(hit)
				}
			}
		}
		return filepath.Abs(filepath.Clean(trimmed))
	}

	isAbs := filepath.IsAbs(trimmed) || windowsDriveRe.MatchString(trimmed)
	if !isAbs {
		if baseDir != "" {
			candDoc := filepath.Join(baseDir, trimmed)
			if hit := resolveHugoCandidateFile(candDoc); hit != "" {
				return filepath.Abs(hit)
			}
			if hugoRoot := findHugoRoot(baseDir); hugoRoot != "" {
				if hit := resolveHugoCandidateFile(filepath.Join(hugoRoot, "content", trimmed)); hit != "" {
					return filepath.Abs(hit)
				}
			}
			if _, err := os.Stat(candDoc); err == nil || normWs == "" {
				return filepath.Abs(candDoc)
			}
		}
		if normWs != "" {
			candWs := filepath.Join(normWs, trimmed)
			if hit := resolveHugoCandidateFile(candWs); hit != "" {
				return filepath.Abs(hit)
			}
			return filepath.Abs(candWs)
		}
	}

	return filepath.Abs(filepath.Clean(trimmed))
}

func resolveMarkdownEntryPath(rawInput, baseDocPath, workspaceDir string) (string, error) {
	targetPath, err := normalizeTargetPath(rawInput, baseDocPath, workspaceDir)
	if err != nil {
		return "", err
	}
	if targetPath == "" {
		return "", fmt.Errorf("missing required Markdown file path")
	}
	st, err := os.Stat(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("file not found on disk: %s", targetPath)
		}
		return "", fmt.Errorf("failed to stat %q: %w", targetPath, err)
	}
	if st.IsDir() {
		var resolvedEntry string
		for _, name := range []string{"SKILL.md", "README.md", "index.md", "_index.md"} {
			cand := filepath.Join(targetPath, name)
			if cst, cErr := os.Stat(cand); cErr == nil && !cst.IsDir() {
				resolvedEntry = cand
				break
			}
		}
		if resolvedEntry == "" {
			return "", fmt.Errorf("directory %q does not contain a default Markdown file (SKILL.md, README.md, or index.md)", targetPath)
		}
		targetPath = resolvedEntry
		st, err = os.Stat(targetPath)
		if err != nil {
			return "", fmt.Errorf("failed to stat %q: %w", targetPath, err)
		}
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("path is not a regular file: %s", targetPath)
	}
	if !isAllowedMarkdownExt(targetPath) {
		return "", fmt.Errorf("unsupported file extension %q for %q (only .md and .markdown are allowed)", filepath.Ext(targetPath), targetPath)
	}
	canonical, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return filepath.Abs(targetPath)
	}
	return canonical, nil
}

func resolveNewMarkdownPath(rawFilename, rawDir, baseDocPath, workspaceDir string) (string, error) {
	input := strings.TrimSpace(rawFilename)
	if input == "" {
		return "", fmt.Errorf("missing required filename or path")
	}
	if strings.ContainsRune(input, '\x00') {
		return "", fmt.Errorf("invalid filename: null byte detected")
	}
	segments := strings.FieldsFunc(input, func(r rune) bool { return r == '/' || r == '\\' })
	if len(segments) == 0 {
		return "", fmt.Errorf("invalid filename %q", input)
	}
	for _, seg := range segments {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid filename %q: relative traversal segments ('.' or '..') are not allowed", input)
		}
	}

	var baseDir string
	if strings.TrimSpace(rawDir) != "" {
		d, err := normalizeTargetPath(rawDir, baseDocPath, workspaceDir)
		if err != nil {
			return "", fmt.Errorf("invalid directory path %q: %w", rawDir, err)
		}
		baseDir = d
	} else if strings.TrimSpace(baseDocPath) != "" {
		b, err := normalizeTargetPath(baseDocPath, "", workspaceDir)
		if err == nil && b != "" {
			if st, sErr := os.Stat(b); sErr == nil && st.IsDir() {
				baseDir = b
			} else {
				baseDir = filepath.Dir(b)
			}
		}
	}
	if baseDir == "" {
		if workspaceDir != "" {
			baseDir = workspaceDir
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			baseDir = home
		} else {
			return "", fmt.Errorf("cannot determine target directory for new file; specify a valid directory")
		}
	}

	var targetPath string
	var err error
	if filepath.IsAbs(input) || strings.HasPrefix(input, "~/") || strings.HasPrefix(input, "file://") {
		targetPath, err = normalizeTargetPath(input, baseDir, workspaceDir)
		if err != nil {
			return "", err
		}
	} else {
		targetPath = filepath.Join(baseDir, input)
	}

	ext := strings.ToLower(filepath.Ext(targetPath))
	if ext == "" {
		targetPath += ".md"
	} else if !isAllowedMarkdownExt(targetPath) {
		return "", fmt.Errorf("unsupported file extension %q for %q (only .md and .markdown are allowed)", ext, targetPath)
	}

	if _, statErr := os.Stat(targetPath); statErr == nil {
		return "", fmt.Errorf("file already exists on disk: %s", targetPath)
	}

	parentDir := filepath.Dir(targetPath)
	if info, statErr := os.Stat(parentDir); statErr != nil || !info.IsDir() {
		return "", fmt.Errorf("parent directory does not exist on disk: %s", parentDir)
	}
	canonicalParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		canonicalParent = parentDir
	}
	return filepath.Join(canonicalParent, filepath.Base(targetPath)), nil
}

func listMarkdownDirectory(rawDir, currentFilePath, workspaceDir string) (map[string]any, error) {
	home, _ := os.UserHomeDir()
	var targetDir string

	if strings.TrimSpace(rawDir) != "" {
		norm, err := normalizeTargetPath(rawDir, currentFilePath, workspaceDir)
		if err != nil {
			return nil, fmt.Errorf("invalid directory path %q: %w", rawDir, err)
		}
		st, err := os.Stat(norm)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("directory does not exist on disk: %s", norm)
			}
			return nil, fmt.Errorf("failed to stat %q: %w", norm, err)
		}
		if !st.IsDir() {
			if isAllowedMarkdownExt(norm) {
				canonical, cErr := filepath.EvalSymlinks(norm)
				if cErr != nil {
					canonical = norm
				}
				return map[string]any{
					"isFile":     true,
					"filePath":   canonical,
					"currentDir": filepath.Dir(canonical),
				}, nil
			}
			targetDir = filepath.Dir(norm)
		} else {
			targetDir = norm
		}
	}

	if targetDir == "" && strings.TrimSpace(currentFilePath) != "" {
		if normCur, err := normalizeTargetPath(currentFilePath, "", workspaceDir); err == nil && normCur != "" {
			cand := normCur
			if st, sErr := os.Stat(normCur); sErr == nil && !st.IsDir() {
				cand = filepath.Dir(normCur)
			} else if sErr != nil {
				cand = filepath.Dir(normCur)
			}
			if st, sErr := os.Stat(cand); sErr == nil && st.IsDir() {
				targetDir = cand
			}
		}
	}

	if targetDir == "" && workspaceDir != "" {
		if st, err := os.Stat(workspaceDir); err == nil && st.IsDir() {
			targetDir = workspaceDir
		}
	}
	if targetDir == "" && home != "" {
		targetDir = home
	}

	canonicalDir, err := filepath.EvalSymlinks(targetDir)
	if err != nil {
		canonicalDir = targetDir
	}
	canonicalDir = filepath.Clean(canonicalDir)

	entries, err := os.ReadDir(canonicalDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory %q: %w", canonicalDir, err)
	}

	dirs := make([]DirEntry, 0)
	files := make([]DirEntry, 0)

	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") || name == "node_modules" {
			continue
		}
		fullPath := filepath.Join(canonicalDir, name)
		info, statErr := os.Stat(fullPath)
		if statErr != nil {
			continue
		}
		if info.IsDir() {
			dirs = append(dirs, DirEntry{
				Name: name,
				Path: fullPath,
				Type: "dir",
			})
		} else if info.Mode().IsRegular() && isAllowedMarkdownExt(name) {
			files = append(files, DirEntry{
				Name:    name,
				Path:    fullPath,
				Type:    "file",
				MtimeMs: float64(info.ModTime().UnixNano()) / 1e6,
			})
		}
	}

	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})

	priority := map[string]bool{
		"readme.md": true,
		"skill.md":  true,
		"index.md":  true,
		"_index.md": true,
	}
	sort.Slice(files, func(i, j int) bool {
		pi := priority[strings.ToLower(files[i].Name)]
		pj := priority[strings.ToLower(files[j].Name)]
		if pi != pj {
			return pi
		}
		return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
	})

	parentDir := ""
	if p := filepath.Dir(canonicalDir); p != canonicalDir {
		parentDir = p
	}

	return map[string]any{
		"isFile":       false,
		"currentDir":   canonicalDir,
		"parentDir":    parentDir,
		"homeDir":      home,
		"workspaceDir": workspaceDir,
		"directories":  dirs,
		"files":        files,
	}, nil
}

func readImageAsDataURL(rawSrc, rawDocPath, rawWsPath string) (dataURL string, mimeType string, size int64, err error) {
	src := stripQueryAndFragment(strings.TrimSpace(rawSrc))
	if hexEscapeRe.MatchString(src) {
		if decoded, decErr := url.PathUnescape(src); decErr == nil {
			src = stripQueryAndFragment(decoded)
		}
	}
	if src == "" || strings.ContainsRune(src, '\x00') {
		return "", "", 0, fmt.Errorf("missing or invalid image path")
	}

	var docPath, wsPath string
	if strings.TrimSpace(rawDocPath) != "" {
		docPath, err = normalizeTargetPath(rawDocPath, "", "")
		if err != nil {
			return "", "", 0, fmt.Errorf("invalid document path: %w", err)
		}
	}
	if strings.TrimSpace(rawWsPath) != "" {
		wsPath, err = normalizeTargetPath(rawWsPath, "", "")
		if err != nil {
			return "", "", 0, fmt.Errorf("invalid workspace path: %w", err)
		}
	}

	var docDir string
	if docPath != "" {
		if st, sErr := os.Stat(docPath); sErr == nil && st.IsDir() {
			docDir = docPath
		} else {
			docDir = filepath.Dir(docPath)
		}
	}
	hugoRoot := findHugoRoot(firstNonEmpty(docDir, wsPath))

	var resolvedPath string
	switch {
	case strings.HasPrefix(src, "file://") || src == "~" || strings.HasPrefix(src, "~/") || strings.HasPrefix(src, `~\`):
		resolvedPath, err = normalizeTargetPath(src, "", "")
		if err != nil {
			return "", "", 0, fmt.Errorf("invalid image path: %w", err)
		}
	case strings.HasPrefix(src, "/") || filepath.IsAbs(src):
		relFromRoot := strings.TrimLeft(src, `/\`)
		hugoStatic := ""
		if hugoRoot != "" && strings.HasPrefix(src, "/") {
			hugoStatic = filepath.Join(hugoRoot, "static", relFromRoot)
		}
		wsCand := ""
		if wsPath != "" && strings.HasPrefix(src, "/") {
			wsCand = filepath.Join(wsPath, relFromRoot)
		}
		if hugoStatic != "" && isRegularFile(hugoStatic) {
			resolvedPath = hugoStatic
		} else if wsCand != "" && isRegularFile(wsCand) {
			resolvedPath = wsCand
		} else {
			resolvedPath = filepath.Clean(src)
		}
	case docDir != "":
		resolvedPath = filepath.Join(docDir, src)
	case wsPath != "":
		resolvedPath = filepath.Join(wsPath, src)
	default:
		return "", "", 0, fmt.Errorf("relative image path %q requires docPath or workspacePath context", rawSrc)
	}

	st, err := os.Stat(resolvedPath)
	if err != nil || !st.Mode().IsRegular() {
		return "", "", 0, fmt.Errorf("image file not found on disk: %s", resolvedPath)
	}

	canonical, err := filepath.EvalSymlinks(resolvedPath)
	if err != nil {
		canonical = resolvedPath
	}

	ext := strings.ToLower(filepath.Ext(canonical))
	mimeType, ok := imageMimeByExt[ext]
	if !ok {
		return "", "", 0, fmt.Errorf("unsupported image extension %q", ext)
	}
	if st.Size() > MaxImageBytes {
		return "", "", 0, fmt.Errorf("image %q is %d bytes, exceeding the %d-byte inline MCP App limit", filepath.Base(canonical), st.Size(), MaxImageBytes)
	}

	rawBytes, err := os.ReadFile(canonical)
	if err != nil {
		return "", "", 0, fmt.Errorf("failed to read image %q: %w", canonical, err)
	}
	encoded := base64.StdEncoding.EncodeToString(rawBytes)
	return fmt.Sprintf("data:%s;base64,%s", mimeType, encoded), mimeType, int64(len(rawBytes)), nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}
