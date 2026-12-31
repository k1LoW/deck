package md

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/k1LoW/deck/config"
	"github.com/k1LoW/errors"
)

// ApplyFrontmatterToMD updates or creates a markdown file with frontmatter.
func ApplyFrontmatterToMD(mdFile, title, presentationID string) (err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	// Read existing content or create empty content
	var content []byte
	if c, err := os.ReadFile(mdFile); err == nil {
		content = c
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to read file: %w", err)
	}

	// Detect the frontmatter on an LF-normalized copy, the same way Parse does.
	// The body is still taken from the original content, because its line endings
	// are not ours to rewrite.
	const sep = "---\n"
	nl := detectNewline(content)
	normalized := normalizeNewlines(content)

	frontmatter := make(map[string]any)
	body, normalizedBody := content, normalized

	if stuffs := bytes.SplitN(normalized, []byte(sep), 3); len(stuffs) == 3 && len(stuffs[0]) == 0 {
		var fm map[string]any
		if err := yaml.Unmarshal(stuffs[1], &fm); err == nil {
			// fm is nil when the frontmatter is empty or has only comments.
			if fm != nil {
				frontmatter = fm
			}
			normalizedBody = stuffs[2]
			// +2 for the opening and closing delimiter lines.
			body = skipLines(content, bytes.Count(stuffs[1], []byte("\n"))+2)
		}
	}

	// Update frontmatter fields
	if title != "" {
		frontmatter["title"] = title
	}
	frontmatter["presentationID"] = presentationID

	// Marshal frontmatter back to YAML
	frontmatterYAML, err := yaml.Marshal(frontmatter)
	if err != nil {
		return fmt.Errorf("failed to encode frontmatter: %w", err)
	}
	// yaml.Marshal can emit CRLF by itself for a value that contains "\r\n",
	// so normalize before converting to the file's line ending.
	frontmatterYAML = bytes.TrimSpace(normalizeNewlines(frontmatterYAML))

	// A delimiter at the top of the body becomes the closing delimiter.
	// Write it again instead of reusing it, because its line ending may differ.
	if bytes.HasPrefix(normalizedBody, []byte(sep)) {
		body = skipLines(body, 1)
	}

	// Combine frontmatter and body
	header := sep + string(frontmatterYAML) + "\n" + sep
	var newContent bytes.Buffer
	newContent.WriteString(strings.ReplaceAll(header, "\n", nl))
	newContent.Write(body)

	dir := filepath.Dir(mdFile)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create directory: %w", err)
		}
	}
	// Write the file
	if err := os.WriteFile(mdFile, newContent.Bytes(), 0600); err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}
	return nil
}

// normalizeNewlines converts CRLF and CR to LF.
func normalizeNewlines(b []byte) []byte {
	if !bytes.Contains(b, []byte("\r")) {
		return b
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(b, []byte("\r"), []byte("\n"))
}

// detectNewline returns the line ending of the first LF-terminated line in b.
// It returns LF when b has no such line.
func detectNewline(b []byte) string {
	if i := bytes.IndexByte(b, '\n'); i > 0 && b[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// skipLines returns b without its first n lines.
// It counts CRLF, CR and LF as one line ending each, like normalizeNewlines.
func skipLines(b []byte, n int) []byte {
	for range n {
		i := bytes.IndexAny(b, "\r\n")
		if i < 0 {
			return nil
		}
		if bytes.HasPrefix(b[i:], []byte("\r\n")) {
			i++
		}
		b = b[i+1:]
	}
	return b
}

func (fm *Frontmatter) applyConfig(cfg *config.Config) *Frontmatter {
	if cfg == nil || reflect.DeepEqual(*cfg, config.Config{}) {
		return fm
	}
	if fm == nil {
		fm = &Frontmatter{}
	}
	if fm.Breaks == nil {
		fm.Breaks = cfg.Breaks
	}
	if fm.CodeBlockToImageCommand == "" {
		fm.CodeBlockToImageCommand = cfg.CodeBlockToImageCommand
	}
	// append default conditions from config
	for _, cond := range cfg.Defaults {
		fm.Defaults = append(fm.Defaults, DefaultCondition{
			If:     cond.If,
			Layout: cond.Layout,
			Freeze: cond.Freeze,
			Ignore: cond.Ignore,
			Skip:   cond.Skip,
		})
	}
	return fm
}
