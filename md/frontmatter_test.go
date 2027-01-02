package md

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/google/go-cmp/cmp"
	"github.com/k1LoW/deck/config"
)

func TestFrontmatter(t *testing.T) {
	tests := []struct {
		name     string
		markdown string
		want     *Frontmatter
	}{
		{
			name: "with frontmatter",
			markdown: `---
title: Test Title
author: Test Author
tags:
  - tag1
  - tag2
---

# Slide Title

Content`,
			want: &Frontmatter{},
		},
		{
			name: "without frontmatter",
			markdown: `# Slide Title

Content`,
			want: nil,
		},
		{
			name:     "empty frontmatter",
			markdown: "---\n---\n\n# Slide Title",
			want:     &Frontmatter{},
		},
		{
			name: "frontmatter with trailing delimiter",
			markdown: `---
title: Test
---
# Slide Title`,
			want: &Frontmatter{},
		},
		{
			name: "frontmatter with any fields (all ignored)",
			markdown: `---
title: Test Title
author: Test Author
unknown_field: ignored
custom_data: 
  nested: value
metadata:
  key1: value1
  key2: value2
tags:
  - tag1
  - tag2
---
# Slide Title`,
			want: &Frontmatter{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			md, err := Parse(".", []byte(tt.markdown), nil)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}

			if md == nil {
				t.Fatal("Parse() returned nil md")
				return
			}

			got := md.Frontmatter

			// Check if frontmatter matches expected value
			if tt.want == nil {
				if got != nil {
					t.Errorf("Parse() frontmatter = %+v, want nil", got)
				}
				return
			}

			if got == nil {
				t.Errorf("Parse() frontmatter = nil, want non-nil empty struct")
				return
			}

			// Since Frontmatter is an empty struct, just verify it's not nil when expected
			// All YAML fields are ignored, so no field comparison needed
		})
	}
}

func TestParse_FrontmatterDetection(t *testing.T) {
	// Fixtures are written with LF and also run with every "\n" replaced by CRLF.
	tests := []struct {
		name            string
		in              string
		wantFrontmatter *Frontmatter
		wantTitles      [][]string // titles of each slide
	}{
		{
			name:            "comment-only section is the first slide",
			in:              "---\n# Title slide\n---\n# Content\n",
			wantFrontmatter: nil,
			wantTitles:      [][]string{{"Title slide"}, {"Content"}},
		},
		{
			name:            "comment-only section with several headings",
			in:              "---\n\n# Title slide\n\n## Subtitle\n\n---\n\n# Content\n",
			wantFrontmatter: nil,
			wantTitles:      [][]string{{"Title slide"}, {"Content"}},
		},
		{
			name:            "section with no keys",
			in:              "---\n{}\n\n---\n# Content\n",
			wantFrontmatter: nil,
			wantTitles:      [][]string{nil, {"Content"}},
		},
		{
			name:            "alias to a list as a key",
			in:              "---\nk: &k [a]\n*k : b\n---\n# Content\n",
			wantFrontmatter: &Frontmatter{},
			wantTitles:      [][]string{{"Content"}},
		},
		{
			name:            "empty frontmatter",
			in:              "---\n---\n# Content\n",
			wantFrontmatter: &Frontmatter{},
			wantTitles:      [][]string{{"Content"}},
		},
		{
			name:            "blank frontmatter",
			in:              "---\n  \n\n---\n# Content\n",
			wantFrontmatter: &Frontmatter{},
			wantTitles:      [][]string{{"Content"}},
		},
		{
			name:            "comment and known key",
			in:              "---\n# comment\ntitle: Test\n---\n# Content\n",
			wantFrontmatter: &Frontmatter{Title: "Test"},
			wantTitles:      [][]string{{"Content"}},
		},
		{
			name:            "only an unknown key",
			in:              "---\nauthor: John\n---\n# Content\n",
			wantFrontmatter: &Frontmatter{},
			wantTitles:      [][]string{{"Content"}},
		},
	}
	for _, tt := range tests {
		for _, le := range []struct{ name, nl string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
			t.Run(tt.name+"/"+le.name, func(t *testing.T) {
				got, err := Parse(".", []byte(strings.ReplaceAll(tt.in, "\n", le.nl)), nil)
				if err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(tt.wantFrontmatter, got.Frontmatter); diff != "" {
					t.Errorf("Frontmatter mismatch (-want +got):\n%s", diff)
				}
				var titles [][]string
				for _, c := range got.Contents {
					titles = append(titles, c.Titles)
				}
				if diff := cmp.Diff(tt.wantTitles, titles); diff != "" {
					t.Errorf("Titles mismatch (-want +got):\n%s", diff)
				}
			})
		}
	}
}

func TestApplyFrontmatterToMD(t *testing.T) {
	tests := []struct {
		name            string
		initialContent  string
		title           string
		presentationID  string
		expectedContent string
	}{
		{
			name:           "new file without frontmatter",
			initialContent: "",
			title:          "Test Title",
			presentationID: "test-id-123",
			expectedContent: `---
presentationID: test-id-123
title: Test Title
---
`,
		},
		{
			name: "existing file without frontmatter",
			initialContent: `# My Presentation

This is the content.`,
			title:          "Test Title",
			presentationID: "test-id-123",
			expectedContent: `---
presentationID: test-id-123
title: Test Title
---
# My Presentation

This is the content.`,
		},
		{
			name: "existing file with frontmatter",
			initialContent: `---
author: John Doe
date: 2023-01-01
---
# My Presentation`,
			title:          "Updated Title",
			presentationID: "new-id-456",
			expectedContent: `---
author: John Doe
date: "2023-01-01"
presentationID: new-id-456
title: Updated Title
---
# My Presentation`,
		},
		{
			name: "existing file with frontmatter - update presentationID only",
			initialContent: `---
title: Existing Title
presentationID: old-id
---
# Content`,
			title:          "",
			presentationID: "new-id-789",
			expectedContent: `---
presentationID: new-id-789
title: Existing Title
---
# Content`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temp file
			tmpDir := t.TempDir()
			tmpFile := filepath.Join(tmpDir, "test.md")

			// Write initial content if any
			if tt.initialContent != "" {
				if err := os.WriteFile(tmpFile, []byte(tt.initialContent), 0600); err != nil {
					t.Fatalf("Failed to write initial content: %v", err)
				}
			}

			// Run the function
			err := ApplyFrontmatterToMD(tmpFile, tt.title, tt.presentationID)
			if err != nil {
				t.Fatalf("ApplyFrontmatterToMD failed: %v", err)
			}

			// Read the result
			content, err := os.ReadFile(tmpFile)
			if err != nil {
				t.Fatalf("Failed to read result: %v", err)
			}

			// Compare normalized content (trim spaces and normalize line endings)
			got := strings.TrimSpace(string(content))
			want := strings.TrimSpace(tt.expectedContent)

			if got != want {
				t.Errorf("Content mismatch:\nGot:\n%s\n\nWant:\n%s", got, want)
			}
		})
	}
}

func TestApplyFrontmatterToMD_CreateDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	nestedFile := filepath.Join(tmpDir, "nested", "dir", "test.md")

	err := ApplyFrontmatterToMD(nestedFile, "Test", "test-id")
	if err != nil {
		t.Fatalf("Failed to create nested directory: %v", err)
	}

	// Check if file exists
	if _, err := os.Stat(nestedFile); os.IsNotExist(err) {
		t.Errorf("File was not created: %s", nestedFile)
	}
}

func TestApplyConfig(t *testing.T) {
	tests := []struct {
		name               string
		initialFrontmatter *Frontmatter
		config             *config.Config
		want               *Frontmatter
	}{
		{
			name: "Apply config breaks when frontmatter breaks is not set",
			initialFrontmatter: &Frontmatter{
				Breaks: nil, // not set
			},
			config: &config.Config{
				Breaks: new(true),
			},
			want: &Frontmatter{
				Breaks:   new(true),
				Defaults: nil,
			},
		},
		{
			name: "Keep existing breaks value when already set",
			initialFrontmatter: &Frontmatter{
				Breaks: new(false), // already set
			},
			config: &config.Config{
				Breaks: new(true),
			},
			want: &Frontmatter{
				Breaks:   new(false), // keep existing value
				Defaults: nil,
			},
		},
		{
			name:               "Apply breaks when frontmatter is nil",
			initialFrontmatter: nil,
			config: &config.Config{
				Breaks: new(true),
			},
			want: &Frontmatter{
				Breaks:   new(true),
				Defaults: nil,
			},
		},
		{
			name: "Add config defaults when no existing defaults conditions",
			initialFrontmatter: &Frontmatter{
				Defaults: []DefaultCondition{}, // empty slice
			},
			config: &config.Config{
				Defaults: []config.DefaultCondition{
					{
						If:     "page == 1",
						Layout: "title",
						Freeze: new(true),
					},
				},
			},
			want: &Frontmatter{
				Breaks: nil,
				Defaults: []DefaultCondition{
					{
						If:     "page == 1",
						Layout: "title",
						Freeze: new(true),
					},
				},
			},
		},
		{
			name: "Append config defaults when existing defaults conditions present",
			initialFrontmatter: &Frontmatter{
				Defaults: []DefaultCondition{
					{
						If:     "page == 2",
						Layout: "content",
						Skip:   new(true),
					},
				},
			},
			config: &config.Config{
				Defaults: []config.DefaultCondition{
					{
						If:     "page == 1",
						Layout: "title",
						Freeze: new(true),
					},
					{
						If:     "page == 3",
						Layout: "end",
						Ignore: new(true),
					},
				},
			},
			want: &Frontmatter{
				Breaks: nil,
				Defaults: []DefaultCondition{
					{
						If:     "page == 2",
						Layout: "content",
						Skip:   new(true),
					},
					{
						If:     "page == 1",
						Layout: "title",
						Freeze: new(true),
					},
					{
						If:     "page == 3",
						Layout: "end",
						Ignore: new(true),
					},
				},
			},
		},
		{
			name: "Apply config codeBlockToImageCommand when frontmatter codeBlockToImageCommand is not set",
			initialFrontmatter: &Frontmatter{
				CodeBlockToImageCommand: "", // not set
			},
			config: &config.Config{
				CodeBlockToImageCommand: "go run testdata/txt2img/main.go",
			},
			want: &Frontmatter{
				CodeBlockToImageCommand: "go run testdata/txt2img/main.go",
				Defaults:                nil,
			},
		},
		{
			name: "Keep existing codeBlockToImageCommand value when already set",
			initialFrontmatter: &Frontmatter{
				CodeBlockToImageCommand: "go run testdata/txt2img/main.go", // already set
			},
			config: &config.Config{
				CodeBlockToImageCommand: "go run other/command",
			},
			want: &Frontmatter{
				CodeBlockToImageCommand: "go run testdata/txt2img/main.go", // keep existing value
				Defaults:                nil,
			},
		},
		{
			name:               "Apply codeBlockToImageCommand when frontmatter is nil",
			initialFrontmatter: nil,
			config: &config.Config{
				CodeBlockToImageCommand: "go run testdata/txt2img/main.go",
			},
			want: &Frontmatter{
				CodeBlockToImageCommand: "go run testdata/txt2img/main.go",
				Defaults:                nil,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.initialFrontmatter.applyConfig(tt.config)

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Frontmatter mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestApplyFrontmatterToMD_CRLF(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "test.md")
	initial := "---\r\ntitle: Existing Title\r\nauthor: John\r\n---\r\n# Content\r\n"
	if err := os.WriteFile(tmpFile, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyFrontmatterToMD(tmpFile, "", "new-id"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "---\r\nauthor: John\r\npresentationID: new-id\r\ntitle: Existing Title\r\n---\r\n# Content\r\n"
	if string(got) != want {
		t.Errorf("Content mismatch:\nGot:\n%q\n\nWant:\n%q", got, want)
	}
}

func TestApplyFrontmatterToMD_LineEndings(t *testing.T) {
	// Fixtures are written with LF and also run with every "\n" replaced by CRLF and by CR.
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty frontmatter",
			in:   "---\n---\n# Content\n",
			want: "---\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "blank frontmatter",
			in:   "---\n  \n\n---\n# Content\n",
			want: "---\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "comment-only section is the first slide",
			in:   "---\n# Title slide\n---\n# Content\n",
			want: "---\npresentationID: new-id\n---\n# Title slide\n---\n# Content\n",
		},
		{
			name: "comment-only section with several headings",
			in:   "---\n\n# Title slide\n\n## Subtitle\n\n---\n\n# Content\n",
			want: "---\npresentationID: new-id\n---\n\n# Title slide\n\n## Subtitle\n\n---\n\n# Content\n",
		},
		{
			name: "section with no keys",
			in:   "---\n{}\n\n---\n# Content\n",
			want: "---\npresentationID: new-id\n---\n{}\n\n---\n# Content\n",
		},
		{
			name: "comment and key",
			in:   "---\n# comment\nauthor: John\n---\n# Content\n",
			want: "---\nauthor: John\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "multi-line quoted value",
			in:   "---\ndescription: \"a\n  b\n\n  c\"\n---\n# Content\n",
			want: "---\ndescription: |-\n  a b\n  c\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "without frontmatter",
			in:   "# Content\n\ntext\n",
			want: "---\npresentationID: new-id\n---\n# Content\n\ntext\n",
		},
		{
			name: "body starts with a delimiter",
			in:   "---\nauthor: John\n---\n---\n# Content\n",
			want: "---\nauthor: John\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "unparsable frontmatter",
			in:   "---\nauthor: [\n---\n# Content\n",
			want: "---\npresentationID: new-id\n---\nauthor: [\n---\n# Content\n",
		},
		{
			name: "value with an escaped CRLF",
			in:   "---\ndescription: \"a\\r\\nb\"\n---\n# Content\n",
			want: "---\ndescription: \"a\\r\\nb\"\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "value with an escaped CR",
			in:   "---\ndescription: \"a\\rb\"\n---\n# Content\n",
			want: "---\ndescription: \"a\\rb\"\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "value with a trailing escaped CR",
			in:   "---\ndescription: \"a\\r\"\n---\n# Content\n",
			want: "---\ndescription: \"a\\r\"\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "value with an escaped LF and CR",
			in:   "---\ndescription: \"a\\n\\rb\"\nauthor: John\n---\n# Content\n",
			want: "---\nauthor: John\ndescription: \"a\\n\\rb\"\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "nested values with an escaped CR",
			in:   "---\nmeta:\n  list:\n  - \"a\\rb\"\n  - key: \"c\\r\\nd\"\n---\n# Content\n",
			want: "---\nmeta:\n  list:\n  - \"a\\rb\"\n  - key: \"c\\r\\nd\"\npresentationID: new-id\n---\n# Content\n",
		},
	}
	for _, tt := range tests {
		for _, le := range []struct{ name, nl string }{{"LF", "\n"}, {"CRLF", "\r\n"}, {"CR", "\r"}} {
			t.Run(tt.name+"/"+le.name, func(t *testing.T) {
				in := strings.ReplaceAll(tt.in, "\n", le.nl)
				want := strings.ReplaceAll(tt.want, "\n", le.nl)
				assertApplyFrontmatter(t, in, want)
			})
		}
	}
}

func TestApplyFrontmatterToMD_MixedLineEndings(t *testing.T) {
	// The first line decides the line ending of the frontmatter, and the body stays as is.
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "LF first, CRLF closing delimiter",
			in:   "---\nauthor: John\r\n---\r\n# Content\ntext\r\n",
			want: "---\nauthor: John\npresentationID: new-id\n---\n# Content\ntext\r\n",
		},
		{
			name: "CRLF first, LF closing delimiter",
			in:   "---\r\nauthor: John\n---\n# Content\r\ntext\n",
			want: "---\r\nauthor: John\r\npresentationID: new-id\r\n---\r\n# Content\r\ntext\n",
		},
		{
			name: "LF first, body starts with a CRLF delimiter",
			in:   "---\nauthor: John\n---\n---\r\n# Content\n",
			want: "---\nauthor: John\npresentationID: new-id\n---\n# Content\n",
		},
		{
			name: "CR first, body starts with an empty LF line",
			in:   "---\rauthor: John\r---\n\n# Content\n",
			want: "---\rauthor: John\rpresentationID: new-id\r---\n\n# Content\n",
		},
		{
			name: "CR first, empty LF line after a second delimiter",
			in:   "---\rauthor: John\r---\r---\n\n# Content\n",
			want: "---\rauthor: John\rpresentationID: new-id\r---\n\n# Content\n",
		},
		{
			name: "CRLF first, without frontmatter",
			in:   "# Content\r\ntext\n",
			want: "---\r\npresentationID: new-id\r\n---\r\n# Content\r\ntext\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertApplyFrontmatter(t, tt.in, tt.want)
		})
	}
}

func TestApplyFrontmatterToMD_KeepsMultiLineQuotedValue(t *testing.T) {
	const in = "---\ndescription: \"a\n  b\n\n  c\"\n---\n# Content\n"
	for _, le := range []struct{ name, nl string }{{"LF", "\n"}, {"CRLF", "\r\n"}, {"CR", "\r"}} {
		t.Run(le.name, func(t *testing.T) {
			got := applyFrontmatter(t, strings.ReplaceAll(in, "\n", le.nl))
			fm := strings.SplitN(string(normalizeNewlines([]byte(got))), "---\n", 3)[1]
			var m map[string]any
			if err := yaml.Unmarshal([]byte(fm), &m); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff("a b\nc", m["description"]); diff != "" {
				t.Errorf("description mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// assertApplyFrontmatter compares exact bytes, because trimming would hide line ending mistakes.
func assertApplyFrontmatter(t *testing.T, in, want string) {
	t.Helper()
	got := applyFrontmatter(t, in)
	if got != want {
		t.Errorf("Content mismatch:\nGot:\n%q\n\nWant:\n%q", got, want)
	}
	if again := applyFrontmatter(t, got); again != got {
		t.Errorf("Second apply changed the content:\nGot:\n%q\n\nWant:\n%q", again, got)
	}
}

func applyFrontmatter(t *testing.T, in string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "test.md")
	if err := os.WriteFile(f, []byte(in), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyFrontmatterToMD(f, "", "new-id"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
