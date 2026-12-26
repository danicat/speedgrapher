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
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/danicat/mcp-app-kit/worktree"
)

const (
	// MaxDocBytes caps Markdown document reads/writes over MCP App tools to stay safely under 1 MiB.
	MaxDocBytes = 512 * 1024
	// MaxImageBytes caps local image data URLs for app-only previews (4 MiB supports typical 1-3 MiB hero PNGs).
	MaxImageBytes = 4 * 1024 * 1024
)

var (
	hugoRefRe          = regexp.MustCompile(`(?i)^\{\{[<%]\s*(?:ref|relref)\s+([\s\S]*?)\s*[>%]\}\}$`)
	hugoNamedPathRe    = regexp.MustCompile(`(?i)\bpath\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s"'>%]+))`)
	hugoNamedLangRe    = regexp.MustCompile(`(?i)\blang\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s"'>%]+))`)
	hugoPositionalArgRe = regexp.MustCompile(`^(?:"([^"]+)"|'([^']+)'|([^\s"'>%]+))`)
	hexEscapeRe        = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	windowsDriveRe     = regexp.MustCompile(`^[a-zA-Z]:[\\/]`)
	svgScriptTagRe     = regexp.MustCompile(`(?is)<\s*(?:script|foreignobject|iframe|object|embed)\b[^>]*>[\s\S]*?<\s*/\s*(?:script|foreignobject|iframe|object|embed)\s*>|<\s*(?:script|foreignobject|iframe|object|embed)\b[^>]*/?\s*>`)
	svgEventAttrRe     = regexp.MustCompile(`(?is)\s+on[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)`)
	svgDangerousHrefRe = regexp.MustCompile(`(?is)\s+(?:xlink:)?href\s*=\s*(?:"\s*(?:javascript|vbscript|data\s*:\s*text/html):[^"]*"|'\s*(?:javascript|vbscript|data\s*:\s*text/html):[^']*'|[^\s>]*?(?:javascript|vbscript):[^\s>]*)`)
)

// sanitizeSVGBytes strips active scripting elements, event handler attributes, and dangerous
// href schemes from SVG payloads before serving them as same-origin image/svg+xml blobs.
func sanitizeSVGBytes(raw []byte) []byte {
	s := string(raw)
	s = svgScriptTagRe.ReplaceAllString(s, "")
	s = svgEventAttrRe.ReplaceAllString(s, "")
	s = svgDangerousHrefRe.ReplaceAllString(s, "")
	return []byte(s)
}

// assertPreStatBoundary verifies workspace/$HOME, denylist, and allowed-roots containment
// BEFORE calling os.Stat, preventing file/directory existence oracles (CWE-200).
func assertPreStatBoundary(g *pathguard.Guard, workspaceDir, candidatePath string) error {
	if isBlockedSystemPath(candidatePath) {
		return fmt.Errorf("access to protected system path is blocked: %s", candidatePath)
	}
	canonCand, err := resolveSymlinksWithAncestor(candidatePath)
	if err != nil {
		return err
	}
	if isBlockedSystemPath(canonCand) {
		return fmt.Errorf("access to protected system path is blocked: %s", canonCand)
	}
	ws := strings.TrimSpace(workspaceDir)
	if ws != "" {
		if isBareHomePath(canonCand) {
			return fmt.Errorf("access to protected system or home path is blocked: %s", canonCand)
		}
		canonWS, err := g.ResolveRoot(ws)
		if err != nil {
			return fmt.Errorf("workspace directory validation failed for %s: %w", ws, err)
		}
		rel, err := filepath.Rel(canonWS, canonCand)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("access denied: path %q is outside bound workspace %q", canonCand, canonWS)
		}
	} else {
		home, hErr := os.UserHomeDir()
		if hErr != nil || home == "" {
			return fmt.Errorf("cannot determine user home directory for unbound access")
		}
		canonHome, err := resolveSymlinksWithAncestor(home)
		if err != nil {
			canonHome = filepath.Clean(home)
		}
		rel, err := filepath.Rel(canonHome, canonCand)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("access denied: path %q is outside home directory %q", canonCand, canonHome)
		}
	}
	return checkAllowedRoots(canonCand)
}

func extractHugoRefTarget(raw string) (targetPath string, lang string, ok bool) {
	m := hugoRefRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 2 {
		return "", "", false
	}
	body := strings.TrimSpace(m[1])
	if lm := hugoNamedLangRe.FindStringSubmatch(body); len(lm) >= 4 {
		lang = firstNonEmpty(lm[1], lm[2], lm[3])
	}
	if pm := hugoNamedPathRe.FindStringSubmatch(body); len(pm) >= 4 {
		targetPath = firstNonEmpty(pm[1], pm[2], pm[3])
	} else if pos := hugoPositionalArgRe.FindStringSubmatch(body); len(pos) >= 4 {
		targetPath = firstNonEmpty(pos[1], pos[2], pos[3])
	}
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return "", "", false
	}
	return targetPath, strings.TrimSpace(lang), true
}

func unwrapAngleBrackets(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>' {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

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

func denyPatterns() []string {
	return append(pathguard.DefaultDenyPatterns(), "/dev")
}

func newPathGuard(extraAllowedRoots []string) (*pathguard.Guard, error) {
	return newPathGuardWithPluginRoot(extraAllowedRoots, "")
}

func newPathGuardWithPluginRoot(extraAllowedRoots []string, pluginRoot string) (*pathguard.Guard, error) {
	return pathguard.New(pathguard.Config{
		ExtraAllowedRoots: extraAllowedRoots,
		DenyPatterns:      denyPatterns(),
		PluginRoot:        strings.TrimSpace(pluginRoot),
	})
}

func optionalWorkspaceDir(rawWorkspace string) (string, error) {
	if strings.TrimSpace(rawWorkspace) == "" {
		return "", nil
	}
	return validateWorkspaceDir(rawWorkspace)
}

func resolveWithModeGuard(g *pathguard.Guard, workspaceDir, candidatePath string, forWrite bool) (string, error) {
	ws := strings.TrimSpace(workspaceDir)
	if ws != "" {
		canonWS, err := g.ResolveRoot(ws)
		if err != nil {
			return "", fmt.Errorf("workspace directory validation failed for %s: %w", ws, err)
		}
		canonCand, err := resolveSymlinksWithAncestor(candidatePath)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(canonWS, canonCand)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", fmt.Errorf("access denied: path %q is outside bound workspace %q", canonCand, canonWS)
		}
		if rel == "." {
			if forWrite {
				if err := g.AssertNotPluginRoot(canonWS); err != nil {
					return "", err
				}
			}
			return canonWS, nil
		}
		if forWrite {
			return g.ResolveModeWrite(canonWS, "", rel)
		}
		return g.ResolveModeRead(canonWS, "", rel)
	}
	if forWrite {
		return g.ResolveModeWrite("", "", candidatePath)
	}
	return g.ResolveModeRead("", "", candidatePath)
}

// WorktreeInfo describes Git worktree status for a bound workspace.
type WorktreeInfo struct {
	IsLinked bool   `json:"isLinked"`
	Branch   string `json:"branch"`
	Repo     string `json:"repo"`
}

// resolveSymlinksWithAncestor resolves symlinks for targetPath, falling back to resolving
// symlinks on the deepest existing ancestor directory for not-yet-created paths.
func resolveSymlinksWithAncestor(targetPath string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(targetPath))
	if cleaned == "" {
		return "", fmt.Errorf("empty path")
	}
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return "", err
	}
	if canon, err := filepath.EvalSymlinks(absPath); err == nil {
		return filepath.Clean(canon), nil
	}

	var missing []string
	curr := absPath
	for {
		parent := filepath.Dir(curr)
		if parent == curr {
			return absPath, nil
		}
		missing = append(missing, filepath.Base(curr))
		curr = parent
		if canonParent, err := filepath.EvalSymlinks(curr); err == nil {
			parts := make([]string, 0, len(missing)+1)
			parts = append(parts, filepath.Clean(canonParent))
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			return filepath.Join(parts...), nil
		}
	}
}

func detectGitWorktree(dir string) *WorktreeInfo {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil
	}
	info, err := worktree.Detect(context.Background(), trimmed)
	if err != nil || info.Kind == worktree.KindNone {
		return nil
	}
	return &WorktreeInfo{
		IsLinked: info.Kind == worktree.KindLinked,
		Branch:   info.Branch,
		Repo:     info.RepoName,
	}
}

func detectGitTopLevel(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	info, err := worktree.Detect(context.Background(), trimmed)
	if err != nil || info.Kind == worktree.KindNone || info.Root == "" {
		return ""
	}
	return info.Root
}

func validateWorkspaceDir(rawWorkspace string) (string, error) {
	trimmed := strings.TrimSpace(rawWorkspace)
	if trimmed == "" {
		return "", fmt.Errorf("missing required workspace directory")
	}
	norm, err := normalizeTargetPath(trimmed, "", "")
	if err != nil {
		return "", fmt.Errorf("invalid workspace directory %q: %w", rawWorkspace, err)
	}
	if norm == "" {
		return "", fmt.Errorf("missing required workspace directory")
	}
	if isBlockedSystemPath(norm) || isBareHomePath(norm) {
		return "", fmt.Errorf("access to protected system or home path is blocked: %s", norm)
	}
	g, err := newPathGuard(configuredAllowedRoots())
	if err != nil {
		return "", fmt.Errorf("invalid allowed roots configuration: %w", err)
	}
	canon, err := g.ResolveRoot(norm)
	if err != nil {
		return "", fmt.Errorf("workspace directory validation failed for %s: %w", norm, err)
	}
	if resolved, err := filepath.EvalSymlinks(canon); err == nil {
		canon = filepath.Clean(resolved)
	}
	if isBlockedSystemPath(canon) || isBareHomePath(canon) {
		return "", fmt.Errorf("access to protected system or home path is blocked: %s", canon)
	}
	return canon, nil
}

type compiledDenyRule struct {
	isAbs      bool
	isDrive    bool
	prefix     string
	exceptions []string
	segments   []string
}

var blockedSystemRules = compileBlockedSystemRules()

func compileBlockedSystemRules() []compiledDenyRule {
	var rules []compiledDenyRule
	for _, raw := range denyPatterns() {
		norm := strings.ReplaceAll(raw, "\\", "/")
		if len(norm) >= 2 && norm[1] == ':' {
			drive := strings.ToLower(norm[:2])
			rest := path.Clean(norm[2:])
			rules = append(rules, compiledDenyRule{
				isDrive: true,
				prefix:  drive + strings.ToLower(rest),
			})
			continue
		}
		if strings.HasPrefix(norm, "/") {
			cleaned := path.Clean(norm)
			lowerPrefix := strings.ToLower(cleaned)
			var exceptions []string
			if lowerPrefix == "/var" {
				exceptions = []string{"/var/folders", "/private/var/folders"}
			}
			rules = append(rules, compiledDenyRule{
				isAbs:      true,
				prefix:     lowerPrefix,
				exceptions: exceptions,
			})
			if resolved, err := filepath.EvalSymlinks(filepath.FromSlash(cleaned)); err == nil {
				resNorm := path.Clean(strings.ReplaceAll(resolved, "\\", "/"))
				resLower := strings.ToLower(resNorm)
				if resNorm != "/" && strings.HasPrefix(resNorm, "/") && resLower != lowerPrefix {
					rules = append(rules, compiledDenyRule{
						isAbs:      true,
						prefix:     resLower,
						exceptions: exceptions,
					})
				}
			}
			continue
		}
		cleaned := path.Clean(norm)
		rules = append(rules, compiledDenyRule{
			segments: strings.Split(strings.ToLower(cleaned), "/"),
		})
	}
	return rules
}

func matchesPathPrefixBoundary(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

func matchesBlockedSystemRules(candidate string) bool {
	norm := strings.ReplaceAll(candidate, "\\", "/")
	lower := strings.ToLower(norm)

	var (
		isDrive   bool
		isPOSIX   bool
		cleanFull string
		segments  []string
	)
	switch {
	case len(lower) >= 2 && lower[1] == ':' && ((lower[0] >= 'a' && lower[0] <= 'z')):
		isDrive = true
		rest := lower[2:]
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		cleanedRest := path.Clean(rest)
		cleanFull = lower[:2] + cleanedRest
		if trimmed := strings.TrimPrefix(cleanedRest, "/"); trimmed != "" {
			segments = strings.Split(trimmed, "/")
		}
	case strings.HasPrefix(lower, "/"):
		isPOSIX = true
		cleanFull = path.Clean(lower)
		if trimmed := strings.TrimPrefix(cleanFull, "/"); trimmed != "" {
			segments = strings.Split(trimmed, "/")
		}
	default:
		cleanFull = path.Clean(lower)
		if cleanFull != "." && cleanFull != "" {
			segments = strings.Split(cleanFull, "/")
		}
	}

	for _, rule := range blockedSystemRules {
		switch {
		case rule.isDrive:
			if isDrive && matchesPathPrefixBoundary(cleanFull, rule.prefix) {
				return true
			}
		case rule.isAbs:
			if isPOSIX && matchesPathPrefixBoundary(cleanFull, rule.prefix) {
				exempt := false
				for _, exc := range rule.exceptions {
					if matchesPathPrefixBoundary(cleanFull, exc) {
						exempt = true
						break
					}
				}
				if !exempt {
					return true
				}
			}
		default:
			if len(rule.segments) > 0 && len(segments) >= len(rule.segments) {
				limit := len(segments) - len(rule.segments)
				for i := 0; i <= limit; i++ {
					matched := true
					for j := range rule.segments {
						if segments[i+j] != rule.segments[j] {
							matched = false
							break
						}
					}
					if matched {
						return true
					}
				}
			}
		}
	}
	return false
}

func isBlockedSystemPath(candidatePath string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(candidatePath))
	if cleaned == "" || cleaned == "." {
		return false
	}
	if matchesBlockedSystemRules(cleaned) {
		return true
	}
	if canon, err := resolveSymlinksWithAncestor(cleaned); err == nil && canon != cleaned {
		if matchesBlockedSystemRules(canon) {
			return true
		}
	}
	return false
}

func isBareHomePath(candidatePath string) bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	canonHome := filepath.Clean(home)
	if ch, cErr := filepath.EvalSymlinks(canonHome); cErr == nil {
		canonHome = filepath.Clean(ch)
	}
	cleaned := filepath.Clean(candidatePath)
	if cc, cErr := filepath.EvalSymlinks(cleaned); cErr == nil {
		cleaned = filepath.Clean(cc)
	}
	return cleaned == canonHome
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

func resolveHugoCandidateFile(candidatePath string, lang ...string) string {
	if candidatePath == "" {
		return ""
	}
	preferredLang := ""
	if len(lang) > 0 {
		preferredLang = strings.TrimSpace(lang[0])
	}
	if info, err := os.Stat(candidatePath); err == nil {
		if !info.IsDir() {
			return candidatePath
		}
		var idxNames []string
		if preferredLang != "" {
			idxNames = append(idxNames,
				"index."+preferredLang+".md",
				"_index."+preferredLang+".md",
				"index."+preferredLang+".markdown",
				"_index."+preferredLang+".markdown",
			)
		}
		idxNames = append(idxNames, "index.md", "_index.md", "index.markdown", "_index.markdown")
		for _, idx := range idxNames {
			idxFile := filepath.Join(candidatePath, idx)
			if st, sErr := os.Stat(idxFile); sErr == nil && !st.IsDir() {
				return idxFile
			}
		}
	}
	lower := strings.ToLower(candidatePath)
	if preferredLang != "" && !strings.HasSuffix(lower, ".md") && !strings.HasSuffix(lower, ".markdown") {
		for _, ext := range []string{".md", ".markdown"} {
			withLang := candidatePath + "." + preferredLang + ext
			if st, err := os.Stat(withLang); err == nil && !st.IsDir() {
				return withLang
			}
		}
	}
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
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", fmt.Errorf("remote file:// host %q is not allowed (local files only)", u.Host)
	}
	p := u.Path
	if p == "" {
		return "", fmt.Errorf("empty path in file URI %q", rawURI)
	}
	if strings.HasPrefix(p, "//") || strings.HasPrefix(p, `\\`) {
		return "", fmt.Errorf("UNC network path in file URI %q is not allowed", rawURI)
	}
	return filepath.Clean(filepath.FromSlash(p)), nil
}

// normalizeTargetPath resolves user or link paths (~, file://, Hugo ref/relref, relative paths).
func normalizeTargetPath(rawPath, baseDocPath, workspaceDir string) (string, error) {
	trimmed := unwrapAngleBrackets(rawPath)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("invalid file path: null byte detected")
	}
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return "", fmt.Errorf("UNC network paths are not allowed: %q", trimmed)
	}
	hugoLang := ""
	if refTarget, refLang, ok := extractHugoRefTarget(trimmed); ok {
		trimmed = refTarget
		hugoLang = refLang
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
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return "", fmt.Errorf("UNC network paths are not allowed: %q", trimmed)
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
				if hit := resolveHugoCandidateFile(filepath.Join(root, relFromRoot), hugoLang); hit != "" {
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
			if hit := resolveHugoCandidateFile(candDoc, hugoLang); hit != "" {
				return filepath.Abs(hit)
			}
			if hugoRoot := findHugoRoot(baseDir); hugoRoot != "" {
				if hit := resolveHugoCandidateFile(filepath.Join(hugoRoot, "content", trimmed), hugoLang); hit != "" {
					return filepath.Abs(hit)
				}
			}
			if _, err := os.Stat(candDoc); err == nil || normWs == "" {
				return filepath.Abs(candDoc)
			}
		}
		if normWs != "" {
			candWs := filepath.Join(normWs, trimmed)
			if hit := resolveHugoCandidateFile(candWs, hugoLang); hit != "" {
				return filepath.Abs(hit)
			}
			return filepath.Abs(candWs)
		}
	}

	return filepath.Abs(filepath.Clean(trimmed))
}

// EnvAllowedRoots is an optional path-list environment variable (colon-separated on Unix,
// semicolon-separated on Windows) that restricts Speedgrapher file access to the listed directories.
const EnvAllowedRoots = "SPEEDGRAPHER_ALLOWED_ROOTS"

func configuredAllowedRoots() []string {
	raw := strings.TrimSpace(os.Getenv(EnvAllowedRoots))
	if raw == "" {
		return nil
	}
	var dirs []string
	seen := make(map[string]struct{})
	add := func(p string) {
		clean := filepath.Clean(p)
		if isBlockedSystemPath(clean) || isBareHomePath(clean) {
			return
		}
		if _, ok := seen[clean]; !ok {
			seen[clean] = struct{}{}
			dirs = append(dirs, clean)
		}
		if canon, err := filepath.EvalSymlinks(clean); err == nil {
			canonClean := filepath.Clean(canon)
			if !isBlockedSystemPath(canonClean) && !isBareHomePath(canonClean) {
				if _, ok := seen[canonClean]; !ok {
					seen[canonClean] = struct{}{}
					dirs = append(dirs, canonClean)
				}
			}
		}
	}
	for _, entry := range filepath.SplitList(raw) {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "file://") {
			if p, err := fileURIToPath(trimmed); err == nil {
				trimmed = p
			}
		}
		if strings.HasPrefix(trimmed, "~/") {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				trimmed = filepath.Join(home, trimmed[2:])
			}
		}
		if abs, err := filepath.Abs(trimmed); err == nil {
			add(abs)
		}
	}
	// Always allow Antigravity linked worktrees alongside configured allowed roots.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".gemini", "antigravity", "worktrees"))
	}
	return dirs
}

func checkAllowedRoots(candidatePath string) error {
	roots := configuredAllowedRoots()
	if len(roots) == 0 {
		return nil
	}
	if err := pathguard.EnsureConfined(roots, candidatePath); err != nil {
		return fmt.Errorf("access denied: path %q is outside %s", candidatePath, EnvAllowedRoots)
	}
	return nil
}

func resolveMarkdownEntryPath(rawInput, baseDocPath, workspaceDir string) (string, error) {
	return resolveMarkdownPathWithGuard(rawInput, baseDocPath, workspaceDir, "", false)
}

func resolveMarkdownPathWithGuard(rawInput, baseDocPath, workspaceDir, pluginRoot string, forWrite bool) (string, error) {
	targetPath, err := normalizeTargetPath(rawInput, baseDocPath, workspaceDir)
	if err != nil {
		return "", err
	}
	if targetPath == "" {
		return "", fmt.Errorf("missing required Markdown file path")
	}
	if isBlockedSystemPath(targetPath) || isBareHomePath(targetPath) {
		return "", fmt.Errorf("access to protected system or home path is blocked: %s", targetPath)
	}
	g, err := newPathGuardWithPluginRoot(nil, pluginRoot)
	if err != nil {
		return "", fmt.Errorf("failed to initialize path guard: %w", err)
	}
	if err := assertPreStatBoundary(g, workspaceDir, targetPath); err != nil {
		return "", err
	}
	st, err := os.Stat(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("file not found on disk: %s: %w", targetPath, os.ErrNotExist)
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
	canonical, err := resolveWithModeGuard(g, workspaceDir, targetPath, forWrite)
	if err != nil {
		return "", err
	}
	// Re-check extension after symlink resolution to prevent symlink extension allowlist bypass (CWE-59).
	if !isAllowedMarkdownExt(canonical) {
		return "", fmt.Errorf("unsupported target file extension %q for %q (only .md and .markdown are allowed)", filepath.Ext(canonical), canonical)
	}
	if isBlockedSystemPath(canonical) {
		return "", fmt.Errorf("access to protected system path is blocked: %s", canonical)
	}
	if err := checkAllowedRoots(canonical); err != nil {
		return "", err
	}
	return canonical, nil
}

func resolveNewMarkdownPath(rawFilename, rawDir, baseDocPath, workspaceDir string) (string, error) {
	return resolveNewMarkdownPathWithGuard(rawFilename, rawDir, baseDocPath, workspaceDir, "")
}

func resolveNewMarkdownPathWithGuard(rawFilename, rawDir, baseDocPath, workspaceDir, pluginRoot string) (string, error) {
	input := strings.TrimSpace(rawFilename)
	if input == "" {
		return "", fmt.Errorf("missing required filename or path")
	}
	if strings.ContainsRune(input, '\x00') {
		return "", fmt.Errorf("invalid filename: null byte detected")
	}
	checkInput := input
	if hexEscapeRe.MatchString(checkInput) {
		if decoded, decErr := url.PathUnescape(checkInput); decErr == nil {
			checkInput = decoded
		}
	}
	if strings.ContainsRune(checkInput, '\x00') {
		return "", fmt.Errorf("invalid filename: null byte detected")
	}
	segments := strings.FieldsFunc(checkInput, func(r rune) bool { return r == '/' || r == '\\' })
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

	g, err := newPathGuardWithPluginRoot(nil, pluginRoot)
	if err != nil {
		return "", fmt.Errorf("failed to initialize path guard: %w", err)
	}
	if err := assertPreStatBoundary(g, workspaceDir, targetPath); err != nil {
		return "", err
	}

	if _, statErr := os.Stat(targetPath); statErr == nil {
		return "", fmt.Errorf("file already exists on disk: %s", targetPath)
	}

	parentDir := filepath.Dir(targetPath)
	if isBlockedSystemPath(parentDir) || isBlockedSystemPath(targetPath) {
		return "", fmt.Errorf("creating files in protected system path is blocked: %s", targetPath)
	}
	if info, statErr := os.Stat(parentDir); statErr != nil || !info.IsDir() {
		return "", fmt.Errorf("parent directory does not exist on disk: %s", parentDir)
	}
	canonicalParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		canonicalParent = parentDir
	}
	if isBlockedSystemPath(canonicalParent) {
		return "", fmt.Errorf("creating files in protected system path is blocked: %s", canonicalParent)
	}
	candPath := filepath.Join(canonicalParent, filepath.Base(targetPath))
	finalPath, err := resolveWithModeGuard(g, workspaceDir, candPath, true)
	if err != nil {
		return "", err
	}
	if err := checkAllowedRoots(finalPath); err != nil {
		return "", err
	}
	return finalPath, nil
}

func listMarkdownDirectory(rawDir, currentFilePath, workspaceDir string) (map[string]any, error) {
	return listMarkdownDirectoryWithGuard(rawDir, currentFilePath, workspaceDir, "")
}

func listMarkdownDirectoryWithGuard(rawDir, currentFilePath, workspaceDir, pluginRoot string) (map[string]any, error) {
	g, err := newPathGuardWithPluginRoot(nil, pluginRoot)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize path guard: %w", err)
	}
	home, _ := os.UserHomeDir()
	canonHome := ""
	if home != "" {
		if h, hErr := g.ResolveRoot(home); hErr == nil {
			canonHome = h
		} else {
			canonHome = filepath.Clean(home)
		}
	}

	var targetDir string

	if strings.TrimSpace(rawDir) != "" {
		norm, err := normalizeTargetPath(rawDir, currentFilePath, workspaceDir)
		if err != nil {
			return nil, fmt.Errorf("invalid directory path %q: %w", rawDir, err)
		}
		if isBlockedSystemPath(norm) {
			return nil, fmt.Errorf("browsing protected system path is blocked: %s", norm)
		}
		if err := assertPreStatBoundary(g, workspaceDir, norm); err != nil {
			return nil, err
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
				canonical, err := resolveWithModeGuard(g, workspaceDir, norm, false)
				if err != nil {
					return nil, err
				}
				if !isAllowedMarkdownExt(canonical) {
					return nil, fmt.Errorf("unsupported target file extension %q for %q (only .md and .markdown are allowed)", filepath.Ext(canonical), canonical)
				}
				if isBlockedSystemPath(canonical) {
					return nil, fmt.Errorf("browsing protected system path is blocked: %s", canonical)
				}
				if err := checkAllowedRoots(canonical); err != nil {
					return nil, err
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
	if targetDir == "" && workspaceDir == "" && canonHome != "" {
		if st, err := os.Stat(canonHome); err == nil && st.IsDir() {
			targetDir = canonHome
		}
	}
	if targetDir == "" {
		return nil, fmt.Errorf("missing required workspace or directory path")
	}

	canonicalDir, err := resolveSymlinksWithAncestor(targetDir)
	if err != nil {
		canonicalDir = targetDir
	}
	canonicalDir = filepath.Clean(canonicalDir)

	if strings.TrimSpace(workspaceDir) != "" {
		if isBlockedSystemPath(canonicalDir) || isBareHomePath(canonicalDir) {
			return nil, fmt.Errorf("browsing protected system or home path is blocked: %s", canonicalDir)
		}
		canonicalDir, err = resolveWithModeGuard(g, workspaceDir, canonicalDir, false)
		if err != nil {
			return nil, err
		}
	} else {
		if isBlockedSystemPath(canonicalDir) {
			return nil, fmt.Errorf("browsing protected system path is blocked: %s", canonicalDir)
		}
		if canonHome == "" {
			return nil, fmt.Errorf("cannot determine user home directory for unbound browsing")
		}
		if canonicalDir != canonHome {
			canonicalDir, err = g.ResolveModeRead("", canonHome, canonicalDir)
			if err != nil {
				return nil, fmt.Errorf("access denied: directory %q is outside home directory %q: %w", targetDir, canonHome, err)
			}
		}
	}

	if err := checkAllowedRoots(canonicalDir); err != nil {
		return nil, err
	}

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
			canonEntry, cErr := filepath.EvalSymlinks(fullPath)
			if cErr != nil || isBlockedSystemPath(canonEntry) {
				continue
			}
			rootBound := canonHome
			if strings.TrimSpace(workspaceDir) != "" {
				rootBound = workspaceDir
			}
			if rootBound != "" && !isPathInsideRoot(canonEntry, rootBound) {
				continue
			}
			dirs = append(dirs, DirEntry{
				Name: name,
				Path: fullPath,
				Type: "dir",
			})
		} else if info.Mode().IsRegular() && isAllowedMarkdownExt(name) {
			canonEntry, cErr := filepath.EvalSymlinks(fullPath)
			if cErr != nil || !isAllowedMarkdownExt(canonEntry) || isBlockedSystemPath(canonEntry) {
				continue
			}
			rootBound := canonHome
			if strings.TrimSpace(workspaceDir) != "" {
				rootBound = workspaceDir
			}
			if rootBound != "" && !isPathInsideRoot(canonEntry, rootBound) {
				continue
			}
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
		if strings.TrimSpace(workspaceDir) != "" {
			if isPathInsideRoot(p, workspaceDir) {
				parentDir = p
			}
		} else if canonHome != "" && isPathInsideRoot(p, canonHome) {
			parentDir = p
		}
	}

	return map[string]any{
		"isFile":       false,
		"currentDir":   canonicalDir,
		"parentDir":    parentDir,
		"homeDir":      firstNonEmpty(canonHome, home),
		"workspaceDir": workspaceDir,
		"directories":  dirs,
		"files":        files,
	}, nil
}

func readLocalImageBytes(rawSrc, rawDocPath, rawWsPath string) (canonicalPath string, rawBytes []byte, mimeType string, err error) {
	return readLocalImageBytesWithGuard(rawSrc, rawDocPath, rawWsPath, "")
}

func readLocalImageBytesWithGuard(rawSrc, rawDocPath, rawWsPath, pluginRoot string) (canonicalPath string, rawBytes []byte, mimeType string, err error) {
	src := stripQueryAndFragment(unwrapAngleBrackets(rawSrc))
	if hexEscapeRe.MatchString(src) {
		if decoded, decErr := url.PathUnescape(src); decErr == nil {
			src = stripQueryAndFragment(decoded)
		}
	}
	if src == "" || strings.ContainsRune(src, '\x00') {
		return "", nil, "", fmt.Errorf("missing or invalid image path")
	}
	lowerSrc := strings.ToLower(src)
	if strings.HasPrefix(lowerSrc, "http://") || strings.HasPrefix(lowerSrc, "https://") {
		return "", nil, "", fmt.Errorf("remote image URLs are not fetched by Speedgrapher (local images only)")
	}

	var docPath, wsPath string
	if strings.TrimSpace(rawDocPath) != "" {
		docPath, err = normalizeTargetPath(rawDocPath, "", "")
		if err != nil {
			return "", nil, "", fmt.Errorf("invalid document path: %w", err)
		}
	}
	if strings.TrimSpace(rawWsPath) != "" {
		wsPath, err = validateWorkspaceDir(rawWsPath)
		if err != nil {
			return "", nil, "", fmt.Errorf("invalid workspace path: %w", err)
		}
	}

	g, err := newPathGuardWithPluginRoot(nil, pluginRoot)
	if err != nil {
		return "", nil, "", fmt.Errorf("failed to initialize path guard: %w", err)
	}

	// confineCandidate resolves symlinks and enforces strict workspace/$HOME and allowed-roots
	// containment BEFORE any file stat or read occurs, preventing traversal and symlink escapes.
	confineCandidate := func(cand string) (string, error) {
		if isBlockedSystemPath(cand) {
			return "", fmt.Errorf("access to protected system path is blocked: %s", cand)
		}
		resolved, resErr := resolveSymlinksWithAncestor(cand)
		if resErr != nil {
			return "", resErr
		}
		if isBlockedSystemPath(resolved) {
			return "", fmt.Errorf("access to protected system path is blocked: %s", resolved)
		}
		canon, guardErr := resolveWithModeGuard(g, wsPath, resolved, false)
		if guardErr != nil {
			return "", guardErr
		}
		if isBlockedSystemPath(canon) {
			return "", fmt.Errorf("access to protected system path is blocked: %s", canon)
		}
		if err := checkAllowedRoots(canon); err != nil {
			return "", err
		}
		return canon, nil
	}

	var docDir string
	if docPath != "" {
		if isBlockedSystemPath(docPath) || isBareHomePath(docPath) {
			return "", nil, "", fmt.Errorf("access to protected system or home path is blocked: %s", docPath)
		}
		if st, sErr := os.Stat(docPath); sErr == nil {
			if st.IsDir() {
				docDir = docPath
			} else if !isAllowedMarkdownExt(docPath) {
				return "", nil, "", fmt.Errorf("invalid document path %q: only .md and .markdown files are allowed", docPath)
			} else {
				docDir = filepath.Dir(docPath)
			}
		} else {
			docDir = filepath.Dir(docPath)
		}
		if isBlockedSystemPath(docDir) || isBareHomePath(docDir) {
			return "", nil, "", fmt.Errorf("access to protected system or home path is blocked: %s", docDir)
		}
	}
	hugoRoot := findHugoRoot(firstNonEmpty(docDir, wsPath))

	var unboundImageRoots []string
	if wsPath == "" && docDir != "" {
		if canonDocDir, cErr := resolveSymlinksWithAncestor(docDir); cErr == nil {
			unboundImageRoots = append(unboundImageRoots, canonDocDir)
		}
		if hugoRoot != "" {
			for _, subdir := range []string{"assets", "static"} {
				sub := filepath.Join(hugoRoot, subdir)
				if st, sErr := os.Stat(sub); sErr == nil && st.IsDir() && !isBlockedSystemPath(sub) && !isBareHomePath(sub) {
					if canonSub, cErr := resolveSymlinksWithAncestor(sub); cErr == nil {
						unboundImageRoots = append(unboundImageRoots, canonSub)
					}
				}
			}
		}
	}

	var resolvedPath string
	switch {
	case strings.HasPrefix(src, "file://") || src == "~" || strings.HasPrefix(src, "~/") || strings.HasPrefix(src, `~\`):
		resolvedPath, err = normalizeTargetPath(src, "", "")
		if err != nil {
			return "", nil, "", fmt.Errorf("invalid image path: %w", err)
		}
	case strings.HasPrefix(src, "/") || filepath.IsAbs(src):
		relFromRoot := strings.TrimLeft(src, `/\`)
		var candidates []string
		if hugoRoot != "" && strings.HasPrefix(src, "/") {
			candidates = append(candidates,
				filepath.Join(hugoRoot, "static", relFromRoot),
				filepath.Join(hugoRoot, "assets", relFromRoot),
			)
		}
		if wsPath != "" && strings.HasPrefix(src, "/") {
			candidates = append(candidates, filepath.Join(wsPath, relFromRoot))
		}
		for _, cand := range candidates {
			if canon, cErr := confineCandidate(cand); cErr == nil && isRegularFile(canon) {
				resolvedPath = canon
				break
			}
		}
		if resolvedPath == "" {
			resolvedPath = filepath.Clean(src)
		}
	default:
		var candidates []string
		if docDir != "" {
			candidates = append(candidates, filepath.Join(docDir, src))
		}
		if hugoRoot != "" {
			candidates = append(candidates,
				filepath.Join(hugoRoot, "assets", src),
				filepath.Join(hugoRoot, "static", src),
			)
		}
		if wsPath != "" {
			candidates = append(candidates, filepath.Join(wsPath, src))
		}
		if len(candidates) == 0 {
			return "", nil, "", fmt.Errorf("relative image path %q requires docPath or workspacePath context", rawSrc)
		}
		for _, cand := range candidates {
			if canon, cErr := confineCandidate(cand); cErr == nil && isRegularFile(canon) {
				resolvedPath = canon
				break
			}
		}
		if resolvedPath == "" {
			resolvedPath = candidates[0]
		}
	}

	canonical, err := confineCandidate(resolvedPath)
	if err != nil {
		return "", nil, "", err
	}

	// Re-verify symlink target on the existing file right before opening to eliminate TOCTOU.
	finalPath, err := filepath.EvalSymlinks(canonical)
	if err != nil {
		return "", nil, "", fmt.Errorf("image file not found on disk: %s", canonical)
	}
	canonical, err = confineCandidate(finalPath)
	if err != nil {
		return "", nil, "", err
	}
	if len(unboundImageRoots) > 0 {
		inside := false
		for _, r := range unboundImageRoots {
			if isPathInsideRoot(canonical, r) {
				inside = true
				break
			}
		}
		if !inside {
			return "", nil, "", fmt.Errorf("access denied: unbound image %q is outside document directory", canonical)
		}
	}

	st, err := os.Stat(canonical)
	if err != nil || !st.Mode().IsRegular() {
		return "", nil, "", fmt.Errorf("image file not found on disk: %s", canonical)
	}

	ext := strings.ToLower(filepath.Ext(canonical))
	mimeType, ok := imageMimeByExt[ext]
	if !ok {
		return "", nil, "", fmt.Errorf("unsupported image extension %q", ext)
	}
	if st.Size() > MaxImageBytes {
		return "", nil, "", fmt.Errorf("image %q is %d bytes, exceeding the %d-byte inline MCP App limit", filepath.Base(canonical), st.Size(), MaxImageBytes)
	}

	rawBytes, err = os.ReadFile(canonical)
	if err != nil {
		return "", nil, "", fmt.Errorf("failed to read image %q: %w", canonical, err)
	}
	if mimeType == "image/svg+xml" {
		rawBytes = sanitizeSVGBytes(rawBytes)
	}
	return canonical, rawBytes, mimeType, nil
}

func readImageAsDataURL(rawSrc, rawDocPath, rawWsPath string) (dataURL string, mimeType string, size int64, err error) {
	_, rawBytes, mimeType, err := readLocalImageBytes(rawSrc, rawDocPath, rawWsPath)
	if err != nil {
		return "", "", 0, err
	}
	encoded := base64.StdEncoding.EncodeToString(rawBytes)
	return fmt.Sprintf("data:%s;base64,%s", mimeType, encoded), mimeType, int64(len(rawBytes)), nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}
