package md

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
		if err := yaml.Unmarshal(stuffs[1], &fm); err == nil && !isKeyless(stuffs[1]) {
			// fm is nil when the frontmatter is blank.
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
	frontmatterYAML, err := yaml.Marshal(quoteCR(frontmatter))
	if err != nil {
		return fmt.Errorf("failed to encode frontmatter: %w", err)
	}
	frontmatterYAML = bytes.TrimSpace(frontmatterYAML)

	// A delimiter at the top of the body becomes the closing delimiter.
	// Write it again instead of reusing it, because its line ending may differ.
	if bytes.HasPrefix(normalizedBody, []byte(sep)) {
		body = skipLines(body, 1)
	}

	// Combine frontmatter and body
	header := sep + string(frontmatterYAML) + "\n" + sep
	var newContent bytes.Buffer
	newContent.WriteString(strings.ReplaceAll(header, "\n", nl))
	// A CR followed by the body's LF would read as one CRLF and swallow that empty line.
	// End the closing delimiter with LF then, as it did in the original content.
	if nl == "\r" && bytes.HasPrefix(body, []byte("\n")) {
		newContent.Truncate(newContent.Len() - len(nl))
		newContent.WriteString("\n")
	}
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

// isKeyless reports whether the section between the first two delimiters has
// text but yields no key. Such a section belongs to the body, because a comment
// like "# Title slide" is also a Markdown heading and dropping it would lose a slide.
// A decode error does not make it keyless, because a map rejects some valid
// mappings that Frontmatter accepts, such as one with an alias to a list as a key.
func isKeyless(section []byte) bool {
	if len(bytes.TrimSpace(section)) == 0 {
		return false
	}
	var fields map[string]any
	return yaml.Unmarshal(section, &fields) == nil && len(fields) == 0
}

// normalizeNewlines converts CRLF and CR to LF.
func normalizeNewlines(b []byte) []byte {
	if !bytes.Contains(b, []byte("\r")) {
		return b
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(b, []byte("\r"), []byte("\n"))
}

// detectNewline returns the line ending of the first line of b.
// It returns LF when b has no line ending.
func detectNewline(b []byte) string {
	i := bytes.IndexAny(b, "\r\n")
	switch {
	case i < 0 || b[i] == '\n':
		return "\n"
	case bytes.HasPrefix(b[i:], []byte("\r\n")):
		return "\r\n"
	default:
		return "\r"
	}
}

// quotedString is a string that is always written as an escaped double-quoted scalar.
type quotedString string

func (s quotedString) MarshalYAML() ([]byte, error) {
	return []byte(strconv.Quote(string(s))), nil
}

// quoteCR returns v with every string value that contains CR turned into a quotedString.
// yaml.Marshal would write such a string as a block scalar holding the raw CR,
// which does not read back as the same value and can even be invalid YAML.
func quoteCR(v any) any {
	switch v := v.(type) {
	case string:
		if strings.Contains(v, "\r") {
			return quotedString(v)
		}
	case map[string]any:
		for k, e := range v {
			v[k] = quoteCR(e)
		}
	case []any:
		for i, e := range v {
			v[i] = quoteCR(e)
		}
	}
	return v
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
