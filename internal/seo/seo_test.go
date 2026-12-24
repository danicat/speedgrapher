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

package seo

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const perfectBody = `
	<p>This is some content. It needs to be long enough to pass the word count check.
	Lorem ipsum dolor sit amet, consectetur adipiscing elit. Sed do eiusmod tempor incididunt ut labore et dolore magna aliqua.
	Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.
	Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore eu fugiat nulla pariatur.
	Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia deserunt mollit anim id est laborum.
	Lorem ipsum dolor sit amet, consectetur adipiscing elit. Sed do eiusmod tempor incididunt ut labore et dolore magna aliqua.
	Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.
	Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore eu fugiat nulla pariatur.
	Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia deserunt mollit anim id est laborum.
	Lorem ipsum dolor sit amet, consectetur adipiscing elit. Sed do eiusmod tempor incididunt ut labore et dolore magna aliqua.
	Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.
	Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore eu fugiat nulla pariatur.
	Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia deserunt mollit anim id est laborum.
	Lorem ipsum dolor sit amet, consectetur adipiscing elit. Sed do eiusmod tempor incididunt ut labore et dolore magna aliqua.
	Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.
	Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore eu fugiat nulla pariatur.
	Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia deserunt mollit anim id est laborum.
	Extra words to make sure we pass the count. Extra words to make sure we pass the count.
	</p>
`

func TestAnalyzeSEO_IndividualChecks(t *testing.T) {
	tests := []struct {
		name         string
		html         string
		keyword      string
		expectedPass map[string]bool // check name -> true if pass, false if fail/warning
	}{
		{
			name: "Missing Title",
			html: `<html><head><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Title Tag": false,
			},
		},
		{
			name: "Short Title",
			html: `<html><head><title>Too Short</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Title Tag": false,
			},
		},
		{
			name: "Long Title",
			html: `<html><head><title>This title is intentionally made way too long to exceed the sixty characters maximum limit for SEO titles</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Title Tag": false,
			},
		},
		{
			name:    "Missing Keyword in Title",
			html:    `<html><head><title>A Valid Length Title Without Given Term</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check and contains target keyword."><link rel="canonical" href="https://example.com"></head><body><h1>Target Keyword Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			keyword: "target",
			expectedPass: map[string]bool{
				"Title Tag": false,
			},
		},
		{
			name: "Missing Meta Description",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Meta Description": false,
			},
		},
		{
			name: "Short Meta Description",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="Too short description."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Meta Description": false,
			},
		},
		{
			name: "Long Meta Description",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This meta description is way too long because it has way more than one hundred and sixty characters in total and should therefore trigger a warning check from the SEO analysis tool."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Meta Description": false,
			},
		},
		{
			name:    "Missing Keyword in Description",
			html:    `<html><head><title>A Valid Title Containing Target Term</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering any length warnings."><link rel="canonical" href="https://example.com"></head><body><h1>Target Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			keyword: "target",
			expectedPass: map[string]bool{
				"Meta Description": false,
			},
		},
		{
			name: "Missing H1",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h2>Subheading Only</h2><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"H1 Tag": false,
			},
		},
		{
			name: "Multiple H1 Tags",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>First Heading</h1><h1>Second Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"H1 Tag": false,
			},
		},
		{
			name:    "Missing Keyword in H1",
			html:    `<html><head><title>A Valid Title Containing Target Term</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check and contains target keyword."><link rel="canonical" href="https://example.com"></head><body><h1>Unrelated Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			keyword: "target",
			expectedPass: map[string]bool{
				"H1 Tag": false,
			},
		},
		{
			name: "Missing Image Alt",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Image Alt Text": false,
			},
		},
		{
			name: "No Links Found",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Links": false,
			},
		},
		{
			name: "Thin Content",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."><link rel="canonical" href="https://example.com"></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt"><p>Short content.</p></body></html>`,
			expectedPass: map[string]bool{
				"Content Length": false,
			},
		},
		{
			name: "Missing Canonical",
			html: `<html><head><title>A Valid Length Title For Testing Here</title><meta name="description" content="This is a valid meta description that has between 120 and 160 characters to pass the check cleanly without triggering length warning."></head><body><h1>Valid Heading</h1><a href="/">Home</a><img src="a.jpg" alt="Alt">` + perfectBody + `</body></html>`,
			expectedPass: map[string]bool{
				"Canonical Tag": false,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tt.html))
			if err != nil {
				t.Fatalf("Failed to parse HTML: %v", err)
			}
			result := analyzeSEO(doc, tt.keyword)
			for checkName, expected := range tt.expectedPass {
				found := false
				for _, check := range result.Checks {
					if check.Name == checkName {
						found = true
						if expected && check.Status != "pass" {
							t.Errorf("Expected check %q to pass, got status %q (%s)", checkName, check.Status, check.Description)
						}
						if !expected {
							if check.Status == "pass" {
								t.Errorf("Expected check %q to fail/warn, got status 'pass'", checkName)
							}
							if check.ScoreImpact >= 0 {
								t.Errorf("Expected negative ScoreImpact on non-passing check %q, got %d", checkName, check.ScoreImpact)
							}
						}
					}
				}
				if !found {
					t.Errorf("Check %q not found in results", checkName)
				}
			}
		})
	}
}

func TestAnalyzeSEO_ScoreFloor(t *testing.T) {
	// Worst-case document failing/warning all 7 checks (-15 title, -15 desc, -10 H1, -5 img alt, -5 links, -10 content, -5 canonical = 35)
	html := `<html><body><img src="missing-alt.png"></body></html>`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("Failed to parse HTML: %v", err)
	}

	result := analyzeSEO(doc, "keyword")
	if result.Score != 35 {
		t.Errorf("Expected exact worst-case score 35 when all 7 checks fail/warn, got %d", result.Score)
	}
}

func TestSEOHandler_EmptyInput(t *testing.T) {
	_, _, err := seoHandler(context.Background(), nil, SEOParams{})
	if err == nil {
		t.Fatal("Expected error for empty input, got nil")
	}
	if !strings.Contains(err.Error(), "either url, html, or path must be provided") {
		t.Errorf("Unexpected error message: %v", err)
	}
}

func TestSEOHandler_HTMLInput(t *testing.T) {
	html := `<html><head><title>A Test Page Title for Direct HTML</title><meta name="description" content="This is a test meta description that has between 120 and 160 characters in total for SEO auditing purposes."><link rel="canonical" href="https://example.com"></head><body><h1>Direct HTML Heading</h1><a href="/home">Link</a>` + perfectBody + `</body></html>`
	_, result, err := seoHandler(context.Background(), nil, SEOParams{HTML: html})
	if err != nil {
		t.Fatalf("seoHandler failed with HTML input: %v", err)
	}
	if result == nil {
		t.Fatal("Expected non-nil result")
	}
	if result.Title != "A Test Page Title for Direct HTML" {
		t.Errorf("Expected title 'A Test Page Title for Direct HTML', got %q", result.Title)
	}
	if result.H1 != "Direct HTML Heading" {
		t.Errorf("Expected H1 'Direct HTML Heading', got %q", result.H1)
	}
}

func TestSEOHandler_PathInput_RelativeHTML(t *testing.T) {
	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "public")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatalf("Failed to create sub dir: %v", err)
	}

	htmlPath := filepath.Join(subDir, "about.html")
	html := `<html><head><title>Relative Path Test Title Example</title><meta name="description" content="This is a test meta description that has between 120 and 160 characters in total for SEO auditing purposes."><link rel="canonical" href="https://example.com"></head><body><h1>Page from Relative Path</h1><a href="/test">Link</a>` + perfectBody + `</body></html>`
	if err := os.WriteFile(htmlPath, []byte(html), 0644); err != nil {
		t.Fatalf("Failed to write html file: %v", err)
	}

	cfg := Config{WorkspaceDir: tempDir}
	_, result, err := seoHandler(context.Background(), nil, SEOParams{Path: filepath.Join("public", "about.html")}, cfg)
	if err != nil {
		t.Fatalf("seoHandler failed with relative Path input: %v", err)
	}
	if result == nil {
		t.Fatal("Expected non-nil result")
	}
	if result.Title != "Relative Path Test Title Example" {
		t.Errorf("Expected title 'Relative Path Test Title Example', got %q", result.Title)
	}
	if result.H1 != "Page from Relative Path" {
		t.Errorf("Expected H1 'Page from Relative Path', got %q", result.H1)
	}
}

func TestSEOHandler_PathInput_NonExistentFile(t *testing.T) {
	tempDir := t.TempDir()
	nonExistentPath := filepath.Join(tempDir, "does_not_exist.html")
	_, _, err := seoHandler(context.Background(), nil, SEOParams{Path: nonExistentPath}, Config{WorkspaceDir: tempDir})
	if err == nil {
		t.Fatal("Expected error for non-existent file path, got nil")
	}
	if !strings.Contains(err.Error(), "failed to read file") {
		t.Errorf("Unexpected error message: %v", err)
	}
}

func TestSEOHandler_URLInput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/redirect-to-metadata" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		if r.URL.Path == "/redirect-to-private" {
			http.Redirect(w, r, "http://10.0.0.1/admin", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><head><title>Mock Server Title For Test Purposes</title><meta name="description" content="This is a test meta description that has between 120 and 160 characters in total for SEO auditing purposes."><link rel="canonical" href="https://example.com"></head><body><h1>Server H1 Title</h1><a href="/link">Link</a>` + perfectBody + `</body></html>`))
	}))
	defer server.Close()

	// 1. Success case with AllowLoopback: true
	_, result, err := seoHandler(context.Background(), nil, SEOParams{URL: server.URL}, Config{AllowLoopback: true})
	if err != nil {
		t.Fatalf("seoHandler failed for valid URL with loopback allowed: %v", err)
	}
	if result.Title != "Mock Server Title For Test Purposes" {
		t.Errorf("Expected title 'Mock Server Title For Test Purposes', got %q", result.Title)
	}

	// 2. Default config blocks loopback
	_, _, err = seoHandler(context.Background(), nil, SEOParams{URL: server.URL})
	if err == nil {
		t.Fatal("Expected error for loopback URL when AllowLoopback is false, got nil")
	}
	if !strings.Contains(err.Error(), "loopback IP address") {
		t.Errorf("Expected loopback block error, got: %v", err)
	}

	// 3. Status code error
	_, _, err = seoHandler(context.Background(), nil, SEOParams{URL: server.URL + "/404"}, Config{AllowLoopback: true})
	if err == nil {
		t.Fatal("Expected error for 404 URL, got nil")
	}
	if !strings.Contains(err.Error(), "status code: 404") {
		t.Errorf("Unexpected error: %v", err)
	}

	// 4. Reject non-http scheme, cloud metadata host, and private IPs
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: "file:///etc/passwd"}); err == nil {
		t.Error("Expected error for file:// scheme URL, got nil")
	}
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: "http://169.254.169.254/latest/meta-data/"}); err == nil {
		t.Error("Expected error for cloud metadata host URL, got nil")
	}
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: "http://10.0.0.1/admin"}); err == nil {
		t.Error("Expected error for private 10.0.0.0/8 IP, got nil")
	}
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: "http://192.168.1.1/admin"}); err == nil {
		t.Error("Expected error for private 192.168.0.0/16 IP, got nil")
	}
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: "http://172.16.0.1/admin"}); err == nil {
		t.Error("Expected error for private 172.16.0.0/12 IP, got nil")
	}

	// 5. Redirect to blocked IP is stopped
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: server.URL + "/redirect-to-metadata"}, Config{AllowLoopback: true}); err == nil {
		t.Error("Expected error when redirecting to cloud metadata, got nil")
	}
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: server.URL + "/redirect-to-private"}, Config{AllowLoopback: true}); err == nil {
		t.Error("Expected error when redirecting to private network, got nil")
	}
}

func TestConvertMarkdownToHTML_Direct(t *testing.T) {
	tempDir := t.TempDir()

	markdown := `---
title: "My Decoupled Post Title"
description: "This is a description for the post that is long enough for SEO analysis."
canonical: "https://example.com/post"
draft: true
---

# Heading 1

This is the body content.
[Link](https://example.com)
`

	html, err := convertMarkdownToHTML(markdown)
	if err != nil {
		t.Fatalf("Failed to convert markdown: %v", err)
	}

	if !strings.Contains(html, "<title>My Decoupled Post Title</title>") {
		t.Error("HTML missing title from front matter")
	}
	if !strings.Contains(html, `content="This is a description for the post that is long enough for SEO analysis."`) {
		t.Error("HTML missing description from front matter")
	}

	// Test seoHandler with Markdown directly
	_, res, err := seoHandler(context.Background(), nil, SEOParams{HTML: markdown}, Config{WorkspaceDir: tempDir})
	if err != nil {
		t.Fatalf("seoHandler failed with markdown HTML: %v", err)
	}
	if res != nil && res.Title != "My Decoupled Post Title" {
		t.Errorf("Expected title 'My Decoupled Post Title', got %q", res.Title)
	}

	// Test seoHandler with Path pointing to Markdown file
	mdPath := filepath.Join(tempDir, "post.md")
	if err := os.WriteFile(mdPath, []byte(markdown), 0644); err != nil {
		t.Fatalf("Failed to write md file: %v", err)
	}
	_, res, err = seoHandler(context.Background(), nil, SEOParams{Path: mdPath}, Config{WorkspaceDir: tempDir})
	if err != nil {
		t.Fatalf("seoHandler failed with markdown Path: %v", err)
	}
	if res != nil && res.Title != "My Decoupled Post Title" {
		t.Errorf("Expected title 'My Decoupled Post Title', got %q", res.Title)
	}
}

func TestSEOHandler_StandaloneMarkdown(t *testing.T) {
	tempDir := t.TempDir()

	t.Run("Markdown with YAML frontmatter outside Hugo repo", func(t *testing.T) {
		mdPath := filepath.Join(tempDir, "article.md")
		md := `---
title: "Standalone Markdown Article Title With Keyword"
description: "This is a standalone markdown meta description with between 120 and 160 characters containing the target keyword for testing."
canonical: "https://example.com/article"
---

# Main Article Keyword Heading

![Diagram Alt](diagram.png)

Check out [Example Docs](https://example.com/docs) for details.

` + "```bash\n# This bash comment inside a code fence is NOT an H1 tag\necho hello\n```\n" + strings.Repeat("word ", 320)

		if err := os.WriteFile(mdPath, []byte(md), 0644); err != nil {
			t.Fatalf("failed to write article.md: %v", err)
		}

		res, err := Analyze(context.Background(), SEOParams{
			Path:    mdPath,
			Keyword: "keyword",
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze failed for standalone Markdown: %v", err)
		}
		if res.Score != 100 {
			t.Errorf("Expected score 100 for complete standalone Markdown, got %d (checks: %+v)", res.Score, res.Checks)
		}
		if res.DocType != "page" {
			t.Errorf("Expected doc_type 'page' for Markdown with title/canonical frontmatter, got %q", res.DocType)
		}
		if res.Title != "Standalone Markdown Article Title With Keyword" {
			t.Errorf("Unexpected title: %q", res.Title)
		}
		if res.H1 != "Main Article Keyword Heading" {
			t.Errorf("Unexpected H1: %q", res.H1)
		}
		if len(res.Headings) != 1 || res.Headings[0].Text != "Main Article Keyword Heading" || res.Headings[0].Level != 1 {
			t.Errorf("Unexpected headings: %+v", res.Headings)
		}
	})

	t.Run("Blog post with TOML frontmatter and H1 in title starting body at H2 passes SEO and GEO", func(t *testing.T) {
		md := `+++
title = "Optimizing Go Garbage Collection Latency in Production"
summary = "How we cut p99 GC pause times by 64% in our high-throughput Go ingestion service."
description = "Learn how tuning GOGC, GOMEMLIMIT, and buffer pooling reduced p99 garbage collection latency from 42ms to 15ms across 120 production Go nodes."
canonical = "https://example.com/go-gc-latency"
draft = false
+++

Cutting p99 garbage collection latency from 42ms to 15ms reduced tail timeouts by 64% across 120 production nodes.

## Memory allocation profile

- Pool request buffers with sync.Pool.
- Set GOMEMLIMIT to 85% of container memory.

![Flamegraph showing 64 percent reduction in heap allocations](flamegraph.png)

Read the [Go GC guide](https://tip.golang.org/doc/gc-guide) for runtime internals.

` + "```go\nvar bufPool = sync.Pool{}\n```\n" + strings.Repeat("latency benchmark metric ", 120)

		res, err := Analyze(context.Background(), SEOParams{
			HTML:    md,
			Keyword: "latency",
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze failed for TOML blog post: %v", err)
		}
		if res.Score != 100 {
			t.Errorf("Expected SEO Score 100 for TOML blog post with frontmatter title and H2 body, got %d (checks: %+v)", res.Score, res.Checks)
		}
		if res.GEOScore != 100 {
			t.Errorf("Expected GEO Score 100 for TOML blog post starting body at H2, got %d (geo_checks: %+v)", res.GEOScore, res.GEOChecks)
		}
		if res.H1 != "Optimizing Go Garbage Collection Latency in Production" {
			t.Errorf("Expected synthesized H1 from frontmatter title, got %q", res.H1)
		}
		if len(res.Headings) != 2 || res.Headings[0].Level != 1 || res.Headings[1].Level != 2 {
			t.Errorf("Expected [H1, H2] headings, got %+v", res.Headings)
		}
	})

	t.Run("Markdown with invalid YAML frontmatter fails fast", func(t *testing.T) {
		md := "---\ntitle: [unclosed yaml\n---\n# Heading\n"
		_, err := Analyze(context.Background(), SEOParams{
			HTML: md,
		}, Config{WorkspaceDir: tempDir})
		if err == nil {
			t.Fatal("Expected error for invalid YAML frontmatter, got nil")
		}
		if !strings.Contains(err.Error(), "invalid YAML frontmatter") {
			t.Errorf("Unexpected error: %v", err)
		}
	})

	t.Run("Markdown with invalid TOML frontmatter fails fast", func(t *testing.T) {
		md := "+++\ntitle = \"unclosed quote\n+++\n# Heading\n"
		_, err := Analyze(context.Background(), SEOParams{
			HTML: md,
		}, Config{WorkspaceDir: tempDir})
		if err == nil {
			t.Fatal("Expected error for invalid TOML frontmatter, got nil")
		}
		if !strings.Contains(err.Error(), "invalid TOML frontmatter") {
			t.Errorf("Unexpected error: %v", err)
		}
	})
}

func TestSEOHandler_DocStructureMode(t *testing.T) {
	tempDir := t.TempDir()

	t.Run("README without frontmatter auto-detects doc mode and scores 100", func(t *testing.T) {
		readmePath := filepath.Join(tempDir, "README.md")
		md := `# Speedgrapher Editorial Studio

Speedgrapher is an MCP server and Antigravity plugin for technical writers.

## Installation

Install the binary using Go and read the [installation guide](https://example.com/install).

### Prerequisites

Make sure Go 1.27 and Vale are installed on your machine.
`
		if err := os.WriteFile(readmePath, []byte(md), 0644); err != nil {
			t.Fatalf("failed to write README.md: %v", err)
		}

		res, err := Analyze(context.Background(), SEOParams{
			Path: readmePath,
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze failed for README.md: %v", err)
		}
		if res.DocType != "doc" {
			t.Errorf("Expected doc_type 'doc', got %q", res.DocType)
		}
		if res.Score != 100 {
			t.Errorf("Expected score 100 for well-structured README.md, got %d (checks: %+v)", res.Score, res.Checks)
		}
		if res.Title != "Speedgrapher Editorial Studio" {
			t.Errorf("Expected Title to fallback to H1 in doc mode, got %q", res.Title)
		}
		if len(res.Headings) != 3 {
			t.Fatalf("Expected 3 extracted headings, got %d: %+v", len(res.Headings), res.Headings)
		}
		if res.Headings[0].Line != 1 || res.Headings[1].Line != 5 || res.Headings[2].Line != 9 {
			t.Errorf("Expected heading line numbers 1, 5, 9, got %+v", res.Headings)
		}
	})

	t.Run("SKILL.md with name/description frontmatter auto-detects doc mode", func(t *testing.T) {
		md := `---
name: tech-reviewer
description: Reviews technical articles.
---

# Tech Reviewer Skill

## Workflow

Follow the [editorial guidelines](https://example.com/guidelines).
`
		res, err := Analyze(context.Background(), SEOParams{
			HTML: md,
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze failed for SKILL.md: %v", err)
		}
		if res.DocType != "doc" {
			t.Errorf("Expected doc_type 'doc' for SKILL.md frontmatter without title/canonical, got %q", res.DocType)
		}
		if res.Score != 100 {
			t.Errorf("Expected score 100 for valid SKILL.md, got %d (checks: %+v)", res.Score, res.Checks)
		}
	})

	t.Run("Doc mode detects skipped heading hierarchy and generic link text", func(t *testing.T) {
		md := `# Top Level Heading

### Skipped H2 Heading

Read more [click here](https://example.com) and ![](missing-alt.png).
`
		res, err := Analyze(context.Background(), SEOParams{
			HTML:    md,
			DocType: "doc",
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze failed: %v", err)
		}
		if res.DocType != "doc" {
			t.Errorf("Expected doc_type 'doc', got %q", res.DocType)
		}
		if res.Score >= 100 {
			t.Errorf("Expected score penalty for skipped heading level, missing alt, and generic link, got %d", res.Score)
		}

		statusByName := map[string]string{}
		for _, c := range res.Checks {
			statusByName[c.Name] = c.Status
		}
		if statusByName["Heading Hierarchy"] != "warning" {
			t.Errorf("Expected Heading Hierarchy warning, got %q", statusByName["Heading Hierarchy"])
		}
		if statusByName["Image Alt Text"] != "warning" {
			t.Errorf("Expected Image Alt Text warning, got %q", statusByName["Image Alt Text"])
		}
		if statusByName["Link Hygiene"] != "warning" {
			t.Errorf("Expected Link Hygiene warning, got %q", statusByName["Link Hygiene"])
		}
	})
}

func TestRegister(t *testing.T) {
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server"}, nil)
	Register(server, Config{WorkspaceDir: t.TempDir()})

	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, t1, nil); err != nil {
		t.Fatalf("server.Connect failed: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, nil)
	session, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client.Connect failed: %v", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "seo",
		Arguments: map[string]any{
			"html": "<html><head><title>Registered SEO Tool Test Title</title></head><body><h1>Heading</h1></body></html>",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("CallTool(seo) failed: err=%v, res=%+v", err, res)
	}
}

func TestSEO_DualPurposeMetadataAndGEO(t *testing.T) {
	tempDir := t.TempDir()

	t.Run("distinct summary and description with clean GEO passes all 6 GEO checks", func(t *testing.T) {
		md := `---
title: "Optimizing Go Garbage Collection Latency in Production"
summary: "How we cut p99 GC pause times by 64% in our high-throughput Go ingestion service."
description: "Learn how tuning GOGC, GOMEMLIMIT, and buffer pooling reduced p99 garbage collection latency from 42ms to 15ms across 120 production Go nodes."
canonical: "https://example.com/go-gc-latency"
---

# Optimizing Go garbage collection latency

Cutting p99 garbage collection latency from 42ms to 15ms reduced tail timeouts by 64% across 120 production nodes.

## Memory allocation profile

- Pool request buffers with sync.Pool.
- Set GOMEMLIMIT to 85% of container memory.

![Flamegraph showing 64 percent reduction in heap allocations](flamegraph.png)

Read the [Go GC guide](https://tip.golang.org/doc/gc-guide) for runtime internals.

` + "```go\nvar bufPool = sync.Pool{}\n```\n" + strings.Repeat("latency benchmark metric ", 120)

		res, err := Analyze(context.Background(), SEOParams{
			HTML:    md,
			Keyword: "latency",
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze() unexpected error: %v", err)
		}
		if res.Summary == "" || res.Metadata.SummaryEqualsDescription {
			t.Errorf("expected distinct non-empty summary, got Metadata=%+v", res.Metadata)
		}
		if res.GEOScore != 100 {
			t.Errorf("expected GEOScore 100, got %d (geo_checks: %+v)", res.GEOScore, res.GEOChecks)
		}
		if len(res.GEOChecks) != 6 {
			t.Fatalf("expected 6 geo_checks, got %d", len(res.GEOChecks))
		}
		if len(res.ImageIssues) != 0 {
			t.Errorf("expected 0 image issues, got %+v", res.ImageIssues)
		}
		if len(res.LinkIssues) != 0 {
			t.Errorf("expected 0 link issues, got %+v", res.LinkIssues)
		}
	})

	t.Run("identical summary and description, unlabeled code block, Title Case heading, and bad image/link flagged", func(t *testing.T) {
		md := `---
title: "Identical Metadata Split Example For Testing"
summary: "This description is duplicated verbatim in both summary and description fields to trigger the dual-purpose split warning."
description: "This description is duplicated verbatim in both summary and description fields to trigger the dual-purpose split warning."
canonical: "https://example.com/identical"
---

# Main Heading

In today's fast-paced world, let's dive in.

## Why Modern Distributed Systems Fail Under Heavy Load

![](missing.png)
![chart](brief.png)

Click [here](https://example.com) or [https://example.com/raw](https://example.com/raw).

` + "```\nunlabeled code block\n```\n"

		res, err := Analyze(context.Background(), SEOParams{
			HTML: md,
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze() unexpected error: %v", err)
		}
		if !res.Metadata.SummaryEqualsDescription {
			t.Errorf("expected SummaryEqualsDescription=true, got false")
		}
		if res.GEO.UnlabeledCodeBlocks != 1 {
			t.Errorf("expected 1 unlabeled code block, got %d", res.GEO.UnlabeledCodeBlocks)
		}
		if res.GEO.TitleCaseHeadings < 1 {
			t.Errorf("expected TitleCaseHeadings >= 1, got %d", res.GEO.TitleCaseHeadings)
		}
		if len(res.ImageIssues) != 2 {
			t.Errorf("expected 2 image issues (missing and brief alt), got %+v", res.ImageIssues)
		}
		if len(res.LinkIssues) != 2 {
			t.Errorf("expected 2 link issues (generic 'here' and raw URL), got %+v", res.LinkIssues)
		}
		if res.GEOScore >= 100 {
			t.Errorf("expected GEOScore < 100, got %d", res.GEOScore)
		}
	})

	t.Run("UTF-8 rune counts, prose essays, and Hugo markdown canonical", func(t *testing.T) {
		// 34 Japanese runes (>90 bytes in UTF-8); must pass 30-60 rune title check!
		jpTitle := "日本語のマルチバイト文字列を正しくカウントするテストタイトルです"
		// 125 Portuguese runes with accents (>130 bytes)
		ptDesc := "Este resumo em português usa acentuação e caracteres multibyte para garantir que a contagem de caracteres use runas Unicode corretamente."
		md := fmt.Sprintf(`---
title: %q
summary: "Um resumo curto e distinto para o cartão do blog."
description: %q
---

# %s

`, jpTitle, ptDesc, jpTitle) + strings.Repeat("Escrevemos um ensaio claro sem listas ou tabelas artificiais para validar a análise editorial. ", 30)

		res, err := Analyze(context.Background(), SEOParams{
			HTML:    md,
			DocType: "page",
		}, Config{WorkspaceDir: tempDir})
		if err != nil {
			t.Fatalf("Analyze() unexpected error: %v", err)
		}
		if res.Metadata.TitleLength != len([]rune(jpTitle)) {
			t.Errorf("expected TitleLength=%d runes, got %d", len([]rune(jpTitle)), res.Metadata.TitleLength)
		}
		if res.Metadata.DescriptionLength != len([]rune(ptDesc)) {
			t.Errorf("expected DescriptionLength=%d runes, got %d", len([]rune(ptDesc)), res.Metadata.DescriptionLength)
		}
		for _, chk := range res.Checks {
			if chk.Name == "Title Tag" && chk.Status != "pass" {
				t.Errorf("expected Japanese title to pass rune length check, got %+v", chk)
			}
			if chk.Name == "Meta Description" && chk.Status != "pass" {
				t.Errorf("expected Portuguese description to pass rune length check, got %+v", chk)
			}
			if chk.Name == "Canonical Tag" && chk.Status != "pass" {
				t.Errorf("expected Markdown source without canonical frontmatter to pass, got %+v", chk)
			}
		}
		for _, chk := range res.GEOChecks {
			if chk.Name == "Quotability & Code Hygiene" && chk.Status != "pass" {
				t.Errorf("expected prose essay without lists/numbers to pass quotability check, got %+v", chk)
			}
		}
	})
}

func TestSafeDialControlBlocksPrivateAndMetadataIPs(t *testing.T) {
	ctrl := safeDialControl(false)

	blocked := []string{
		"127.0.0.1:80",
		"[::1]:80",
		"169.254.169.254:80",
		"10.0.0.1:443",
		"172.16.0.1:443",
		"192.168.1.1:443",
		"100.64.0.1:443",
		"0.0.0.0:80",
		"[::ffff:127.0.0.1]:80",
		"[::ffff:169.254.169.254]:80",
		"[fe80::1]:80",
		"[fc00::1]:80",
		"224.0.0.1:80",
	}
	for _, addr := range blocked {
		if err := ctrl("tcp4", addr, nil); err == nil {
			t.Errorf("safeDialControl(false) unexpectedly allowed %s", addr)
		}
	}

	if err := ctrl("tcp4", "93.184.216.34:443", nil); err != nil {
		t.Errorf("safeDialControl(false) rejected public IP: %v", err)
	}

	allowLoopbackCtrl := safeDialControl(true)
	if err := allowLoopbackCtrl("tcp4", "127.0.0.1:8080", nil); err != nil {
		t.Errorf("safeDialControl(true) rejected loopback IP: %v", err)
	}
	if err := allowLoopbackCtrl("tcp4", "169.254.169.254:80", nil); err == nil {
		t.Errorf("safeDialControl(true) unexpectedly allowed metadata IP")
	}
}

func TestSafeTransportBlocksDialTimeDNSRebindingAndRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-meta" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("<html><head><title>Internal</title></head><body><h1>Secret</h1></body></html>"))
	}))
	defer srv.Close()

	// 1. Direct loopback fetch is blocked when AllowLoopback is false.
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: srv.URL}, Config{AllowLoopback: false}); err == nil {
		t.Fatalf("seoHandler unexpectedly fetched loopback server %s with AllowLoopback=false", srv.URL)
	}

	// 2. DialContext + Control blocks loopback at dial time (simulating DNS rebinding after pre-check).
	tr := newSafeHTTPTransport(false, nil)
	addr := strings.TrimPrefix(srv.URL, "http://")
	if conn, err := tr.DialContext(context.Background(), "tcp", addr); err == nil {
		_ = conn.Close()
		t.Fatalf("newSafeHTTPTransport(false).DialContext unexpectedly connected to loopback %s", addr)
	}

	// 3. Redirect from allowed loopback test server to cloud metadata IP is blocked.
	if _, _, err := seoHandler(context.Background(), nil, SEOParams{URL: srv.URL + "/redirect-meta"}, Config{AllowLoopback: true}); err == nil {
		t.Fatalf("seoHandler unexpectedly followed redirect to cloud metadata IP")
	}
}

func TestSEOHandlerPathTraversalRejected(t *testing.T) {
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "workspace")
	outsideDir := filepath.Join(baseDir, "outside")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir wsDir: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}
	secretFile := filepath.Join(outsideDir, "secret.md")
	if err := os.WriteFile(secretFile, []byte("# Secret\n\nOutside workspace."), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	linkPath := filepath.Join(wsDir, "escape.md")
	symlinkSupported := os.Symlink(secretFile, linkPath) == nil

	cfg := Config{WorkspaceDir: wsDir}
	for _, tc := range []struct {
		name   string
		path   string
		needed bool
	}{
		{"relative dotdot traversal", filepath.Join("..", "outside", "secret.md"), true},
		{"absolute path outside workspace", secretFile, true},
		{"symlink escaping workspace", "escape.md", symlinkSupported},
	} {
		if !tc.needed {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := seoHandler(context.Background(), nil, SEOParams{Path: tc.path}, cfg); err == nil {
				t.Fatalf("seoHandler unexpectedly read %s (%q)", tc.name, tc.path)
			}
		})
	}
}
