// Package md provides functionality for parsing markdown into slides.
package md

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/goccy/go-yaml"
	"github.com/k1LoW/deck"
	"github.com/k1LoW/deck/config"
	"github.com/k1LoW/errors"
	"github.com/k1LoW/exec"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	gutil "github.com/yuin/goldmark/util"
	"golang.org/x/sync/errgroup"
)

const sentinelLevel = 7 // H6 is the deepest level in HTML spec, so we use 7 as a sentinel value

var allowedInlineHTMLElements = []string{
	// Elements with text-level semantics and palpable content (without `bdi` and `bdo`).
	// Ref.
	// - https://html.spec.whatwg.org/multipage/text-level-semantics.html
	// - https://html.spec.whatwg.org/dev/dom.html#palpable-content
	"a", "abbr", "b", "cite", "code", "data", "dfn", "em", "i", "kbd", "mark", "q", "rp",
	"rt", "ruby", "s", "samp", "small", "span", "strong", "sub", "sup", "time", "u", "var",
	// Elements represent "Edits" to the document. Ref. https://html.spec.whatwg.org/multipage/edits.html
	"ins", "del",
}

var allowdInlineElmReg *regexp.Regexp

func init() {
	// Compile the regular expression to match allowed inline HTML elements
	allowedElements := strings.Join(allowedInlineHTMLElements, "|")
	allowdInlineElmReg = regexp.MustCompile(`^<(` + allowedElements + `)[\s>]`)
}

// MD represents a markdown presentation.
type MD struct {
	Frontmatter *Frontmatter
	Contents    Contents
}

// Frontmatter represents YAML frontmatter data.
type Frontmatter struct {
	PresentationID string `yaml:"presentationID,omitempty" json:"presentationID,omitempty"` // ID of the Google Slides presentation
	Title          string `yaml:"title,omitempty" json:"title,omitempty"`                   // title of the presentation
	// Whether to display line breaks in the document as line breaks
	Breaks *bool `yaml:"breaks,omitempty" json:"breaks,omitempty"`
	// Conditions for default
	Defaults []DefaultCondition `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	// command to convert code blocks to images
	CodeBlockToImageCommand string `yaml:"codeBlockToImageCommand,omitempty" json:"codeBlockToImageCommand,omitempty"`
}

type DefaultCondition struct {
	If     string `json:"if"`               // condition to check
	Layout string `json:"layout,omitempty"` // layout name to apply if condition is true
	Freeze *bool  `json:"freeze,omitempty"` // freeze the page
	Ignore *bool  `json:"ignore,omitempty"` // whether to ignore the page if condition is true
	Skip   *bool  `json:"skip,omitempty"`   // whether to skip the page if condition is true
}

// Contents represents a collection of slide contents.
type Contents []*Content

// Config represents the configuration for a slide.
type Config struct {
	Layout string `json:"layout,omitempty"` // layout name
	Freeze *bool  `json:"freeze,omitempty"` // freeze the page
	Ignore *bool  `json:"ignore,omitempty"` // ignore the page (skip slide generation)
	Skip   *bool  `json:"skip,omitempty"`   // skip the page (do not show in the presentation)
	Key    string `json:"key,omitempty"`    // opaque, stable identifier for the page; unique within the deck
}

type CodeBlock struct {
	Language string `json:"language,omitempty"`
	Content  string `json:"content"`
	// imagePos is the number of Markdown images that precede this code block in the page.
	// It is kept out of JSON so that adding it does not change the parsed contents format.
	imagePos int
}

// Content represents a single slide content.
type Content struct {
	Layout         string             `json:"layout"`
	Freeze         *bool              `json:"freeze,omitempty"`
	Ignore         *bool              `json:"ignore,omitempty"`
	Skip           *bool              `json:"skip,omitempty"`
	Key            string             `json:"key,omitempty"`
	Titles         []string           `json:"titles,omitempty"`
	TitleBodies    []*deck.Body       `json:"-"`
	Subtitles      []string           `json:"subtitles,omitempty"`
	SubtitleBodies []*deck.Body       `json:"-"`
	Bodies         []*deck.Body       `json:"bodies,omitempty"`
	Images         []*deck.Image      `json:"images,omitempty"`
	CodeBlocks     []*CodeBlock       `json:"code_blocks,omitempty"`
	BlockQuotes    []*deck.BlockQuote `json:"block_quotes,omitempty"`
	Tables         []*deck.Table      `json:"tables,omitempty"`
	Comments       []string           `json:"comments,omitempty"`
	Headings       map[int][]string   `json:"headings,omitempty"`
}

// ParseFile parses a markdown file into contents.
func ParseFile(f string, cfg *config.Config) (_ *MD, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	abs, err := filepath.Abs(f)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, err
	}
	baseDir := filepath.Dir(abs)
	return Parse(baseDir, b, cfg)
}

// Parse parses markdown bytes into contents.
// It splits the input by "---" delimiters and parses each section as a separate content.
func Parse(baseDir string, b []byte, cfg *config.Config) (_ *MD, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	// Normalize line endings: CRLF -> LF, CR -> LF
	if bytes.Contains(b, []byte("\r")) {
		b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		b = bytes.ReplaceAll(b, []byte("\r"), []byte("\n"))
	}

	sep := []byte("---\n")

	// Extract YAML frontmatter if present
	var frontmatter *Frontmatter
	mayHaveFrontmatter := bytes.HasPrefix(b, sep)
	if mayHaveFrontmatter {
		stuff := bytes.SplitN(bytes.TrimPrefix(b, sep), sep, 2)
		if len(stuff) == 2 {
			frontmatter = &Frontmatter{}
			if err := yaml.Unmarshal(stuff[0], frontmatter); err == nil {
				b = stuff[1]
			} else {
				frontmatter = nil
			}
		}
	}
	frontmatter = frontmatter.applyConfig(cfg)

	bpages := splitPages(bytes.TrimPrefix(b, sep))
	var breaks bool
	if frontmatter != nil && frontmatter.Breaks != nil {
		breaks = *frontmatter.Breaks
	}

	var contents Contents
	for _, bpage := range bpages {
		c, err := ParseContent(baseDir, bpage, breaks)
		if err != nil {
			return nil, err
		}
		contents = append(contents, c)
	}

	md := &MD{
		Frontmatter: frontmatter,
		Contents:    contents,
	}
	if err := md.reflectDefaults(); err != nil {
		return nil, fmt.Errorf("failed to reflect defaults while parsing: %w", err)
	}
	if err := md.validateKeys(); err != nil {
		return nil, err
	}
	return md, nil
}

// ParseContent parses a single markdown content into a Content structure.
// It processes headings, lists, paragraphs, and HTML blocks to create a structured representation.
func ParseContent(baseDir string, b []byte, breaks bool) (_ *Content, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	// Parse once and reuse the AST
	md := newParser()
	reader := text.NewReader(b)
	doc := md.Parser().Parse(reader)

	// First walk: determine title level
	titleLevel := sentinelLevel
	if err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		// Only check on entering, skip on leaving
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := n.(*ast.Heading)
		if !ok {
			return ast.WalkContinue, nil
		}
		if h.Level < titleLevel {
			titleLevel = h.Level
			if titleLevel == 1 {
				return ast.WalkStop, nil
			}
		}
		// Skip children of headings since we only care about heading levels
		return ast.WalkSkipChildren, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to determine title level: %w", err)
	}

	// Second walk: parse content with determined title level
	content := &Content{
		Headings: make(map[int][]string),
	}
	if err := walkContents(doc, baseDir, b, content, titleLevel, breaks); err != nil {
		return nil, fmt.Errorf("failed to walk body: %w", err)
	}

	// remove empty bodies
	notEmpty := false
	for _, body := range content.Bodies {
		if len(body.Paragraphs) > 0 && len(body.Paragraphs[0].Fragments) > 0 {
			notEmpty = true
			break
		}
	}
	if !notEmpty {
		content.Bodies = nil
	}

	return content, nil
}

func (md *MD) ToSlides(ctx context.Context, codeBlockToImageCmd string) (_ deck.Slides, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()
	if codeBlockToImageCmd == "" && md.Frontmatter != nil {
		codeBlockToImageCmd = md.Frontmatter.CodeBlockToImageCommand
	}
	return md.Contents.toSlides(ctx, codeBlockToImageCmd)
}

// validateKeys ensures that page keys are unique within the deck.
// Empty keys are treated as unset and skipped.
func (md *MD) validateKeys() error {
	seen := make(map[string]int, len(md.Contents))
	for i, content := range md.Contents {
		if content.Key == "" {
			continue
		}
		if prev, ok := seen[content.Key]; ok {
			return fmt.Errorf("duplicate page key %q at pages %d and %d", content.Key, prev+1, i+1)
		}
		seen[content.Key] = i
	}
	return nil
}

func newParser() goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(
			extension.Table,
			extension.Strikethrough,
		),
	)
}

// toSlides converts the contents to a slice of deck.Slide structures.
func (contents Contents) toSlides(ctx context.Context, codeBlockToImageCmd string) (_ deck.Slides, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	var slides []*deck.Slide
	for _, content := range contents {
		if content.Ignore != nil && *content.Ignore {
			// Skip ignored contents
			continue
		}
		images := content.Images
		if codeBlockToImageCmd != "" && len(content.CodeBlocks) > 0 {
			mu := sync.Mutex{}
			eg := errgroup.Group{}
			blockMap := make(map[int]*deck.Image)
			for i, codeBlock := range content.CodeBlocks {
				eg.Go(func() error {
					image, err := genCodeImage(ctx, codeBlockToImageCmd, codeBlock)
					if err != nil {
						return err
					}
					mu.Lock()
					blockMap[i] = image
					mu.Unlock()
					return nil
				})
			}
			if err := eg.Wait(); err != nil {
				return nil, fmt.Errorf("failed to convert code blocks to images: %w", err)
			}
			images = mergeImagesInDocumentOrder(content.Images, content.CodeBlocks, blockMap)
		}
		slide := &deck.Slide{
			Layout:         content.Layout,
			Titles:         content.Titles,
			TitleBodies:    content.TitleBodies,
			Subtitles:      content.Subtitles,
			SubtitleBodies: content.SubtitleBodies,
			Bodies:         content.Bodies,
			Images:         images,
			BlockQuotes:    content.BlockQuotes,
			Tables:         content.Tables,
			SpeakerNote:    strings.Join(content.Comments, "\n\n"),
		}
		if content.Freeze != nil {
			slide.Freeze = *content.Freeze
		}
		if content.Skip != nil {
			slide.Skip = *content.Skip
		}
		slides = append(slides, slide)
	}
	return slides, nil
}

// mergeImagesInDocumentOrder interleaves code block images with Markdown images in the order they appear
// in the page, because image placeholders are filled by index.
func mergeImagesInDocumentOrder(mdImages []*deck.Image, codeBlocks []*CodeBlock, codeBlockImages map[int]*deck.Image) []*deck.Image {
	images := make([]*deck.Image, 0, len(mdImages)+len(codeBlocks))
	ci := 0
	for i := 0; i <= len(mdImages); i++ {
		for ci < len(codeBlocks) && codeBlocks[ci].imagePos <= i {
			images = append(images, codeBlockImages[ci])
			ci++
		}
		if i < len(mdImages) {
			images = append(images, mdImages[i])
		}
	}
	return images
}

func walkContents(doc ast.Node, baseDir string, b []byte, content *Content, titleLevel int, breaks bool) error {
	if len(content.Bodies) == 0 {
		content.Bodies = append(content.Bodies, &deck.Body{})
	}
	currentBody := content.Bodies[len(content.Bodies)-1]
	currentListMarker := deck.BulletNone
	if err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			switch v := n.(type) {
			case *ast.Heading:
				var text strings.Builder
				seedFragment := deck.Fragment{}
				if v.Level > titleLevel+1 {
					// Heading elements that are not at the level of titles or subtitles are embedded in the body,
					// so they are bold by default.
					seedFragment.Bold = true
				}
				// don't support images in headings for now
				frags, _, err := toFragments(baseDir, b, v, seedFragment)
				if err != nil {
					return ast.WalkStop, err
				}
				deckFrags := toDeckFragments(frags, breaks)
				for _, frag := range deckFrags {
					if frag.Value != "" {
						text.WriteString(frag.Value)
					}
				}
				content.Headings[v.Level] = append(content.Headings[v.Level], text.String())

				switch v.Level {
				case titleLevel:
					content.Titles = append(content.Titles, text.String())
					content.TitleBodies = append(content.TitleBodies, &deck.Body{
						Paragraphs: []*deck.Paragraph{{
							Fragments: deckFrags,
						}},
					})
					if len(currentBody.Paragraphs) > 0 {
						currentBody = &deck.Body{}
						content.Bodies = append(content.Bodies, currentBody)
					}
				case titleLevel + 1:
					content.Subtitles = append(content.Subtitles, text.String())
					content.SubtitleBodies = append(content.SubtitleBodies, &deck.Body{
						Paragraphs: []*deck.Paragraph{{
							Fragments: deckFrags,
						}},
					})
					if len(currentBody.Paragraphs) > 0 {
						currentBody = &deck.Body{}
						content.Bodies = append(content.Bodies, currentBody)
					}
				default:
					currentBody.Paragraphs = append(currentBody.Paragraphs, &deck.Paragraph{
						Fragments: deckFrags,
						Bullet:    deck.BulletNone,
						Nesting:   0,
					})
				}
			case *ast.ThematicBreak:
				if len(currentBody.Paragraphs) > 0 {
					currentBody = &deck.Body{}
					content.Bodies = append(content.Bodies, currentBody)
				}
			case *ast.List:
				currentListMarker = toBullet(v.Marker)
			case *ast.ListItem:
				tb := v.FirstChild()
				frags, images, err := toFragments(baseDir, b, tb, deck.Fragment{})
				if err != nil {
					return ast.WalkStop, err
				}
				// Calculate nesting level based on indentation
				// Assuming 2 spaces per indentation level and subtracting 1 for the base level
				nesting := 0
				vv := v
				for {
					pv := vv.Parent()
					if pv == nil || pv.Kind() != ast.KindList {
						break
					}
					ppv := pv.Parent()
					if ppv != nil && ppv.Kind() == ast.KindListItem {
						nesting++
						listItem, ok := ppv.(*ast.ListItem)
						if !ok {
							break
						}
						vv = listItem
					} else {
						break
					}
				}
				content.Images = append(content.Images, images...)
				if len(frags) == 0 {
					return ast.WalkContinue, nil
				}
				currentBody.Paragraphs = append(currentBody.Paragraphs, &deck.Paragraph{
					Fragments: toDeckFragments(frags, breaks),
					Bullet:    currentListMarker,
					Nesting:   nesting,
				})
			case *ast.Paragraph:
				// Skip paragraphs that are direct children of list items to avoid duplication
				if v.Parent() != nil && v.Parent().Kind() == ast.KindListItem {
					return ast.WalkSkipChildren, nil
				}
				frags, images, err := toFragments(baseDir, b, v, deck.Fragment{})
				if err != nil {
					return ast.WalkStop, err
				}
				content.Images = append(content.Images, images...)
				if len(frags) == 0 {
					return ast.WalkContinue, nil
				}
				currentBody.Paragraphs = append(currentBody.Paragraphs, &deck.Paragraph{
					Fragments: toDeckFragments(frags, breaks),
					Bullet:    deck.BulletNone,
					Nesting:   0,
				})
			case *ast.HTMLBlock:
				if v.HTMLBlockType == ast.HTMLBlockType2 {
					block := strings.TrimSpace(strings.TrimSuffix(
						strings.TrimPrefix(strings.TrimSpace(string(v.Lines().Value(b))), "<!--"), "-->"))
					config := &Config{}
					if err := json.Unmarshal([]byte(block), config); err == nil {
						content.Layout = config.Layout
						content.Freeze = config.Freeze
						content.Ignore = config.Ignore
						content.Skip = config.Skip
						content.Key = config.Key
						return ast.WalkContinue, nil
					}
					content.Comments = append(content.Comments, block)
				} else {
					trimmed := string(bytes.TrimSpace(v.Lines().Value(b)))
					// Normalize single <br> tag to newline character.
					// In cases of multiple <br> tags, goldmark can handle them.
					// NOTE: This handling for this single <br> is likely a workaround. If the Markdown parser's behavior is changed, it should be removed.
					if trimmed == "<br>" || trimmed == "<br/>" || trimmed == "<br />" {
						trimmed = "\n"
					}
					currentBody.Paragraphs = append(currentBody.Paragraphs, &deck.Paragraph{
						Fragments: []*deck.Fragment{{
							Value: trimmed,
							Bold:  false,
						}},
						Bullet:  deck.BulletNone,
						Nesting: 0,
					})
				}
			case *ast.CodeBlock:
				c := v.Lines().Value(b)
				content.CodeBlocks = append(content.CodeBlocks, &CodeBlock{
					Content:  string(c),
					imagePos: len(content.Images),
				})
			case *ast.FencedCodeBlock:
				lang := v.Language(b)
				c := v.Lines().Value(b)
				content.CodeBlocks = append(content.CodeBlocks, &CodeBlock{
					Language: string(lang),
					Content:  string(c),
					imagePos: len(content.Images),
				})
			case *east.Table:
				table, err := parseTable(v, baseDir, b, breaks)
				if err != nil {
					return ast.WalkStop, err
				}
				content.Tables = append(content.Tables, table)
				return ast.WalkSkipChildren, nil
			case *ast.Blockquote:
				blockQuoteContent := &Content{
					Headings: make(map[int][]string),
				}
				for v := n.FirstChild(); v != nil; v = v.NextSibling() {
					if err := walkContents(v, baseDir, b, blockQuoteContent, 1, breaks); err != nil {
						return ast.WalkStop, err
					}
				}
				for _, cb := range blockQuoteContent.CodeBlocks {
					cb.imagePos += len(content.Images)
				}
				content.CodeBlocks = append(content.CodeBlocks, blockQuoteContent.CodeBlocks...)
				content.Images = append(content.Images, blockQuoteContent.Images...)
				for _, body := range blockQuoteContent.Bodies {
					if len(body.Paragraphs) > 0 {
						content.BlockQuotes = append(content.BlockQuotes, &deck.BlockQuote{
							Paragraphs: body.Paragraphs,
							Nesting:    0,
						})
					}
				}
				// Flatten nested block quotes
				for _, blockQuote := range blockQuoteContent.BlockQuotes {
					blockQuote.Nesting++
					content.BlockQuotes = append(content.BlockQuotes, blockQuote)
				}
				return ast.WalkSkipChildren, nil
			}
		}
		return ast.WalkContinue, nil
	}); err != nil {
		return err
	}
	return nil
}

var standaloneCommandReg = regexp.MustCompile(`^[-_.+a-zA-Z0-9]+$`)

func buildCommand(c string) (string, []string, error) {
	// If the string looks like a standalone command, we don't need to execute it via the shell.
	if standaloneCommandReg.MatchString(c) {
		return c, nil, nil
	}
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/c", c}, nil
	}
	sh, err := detectShell()
	if err != nil {
		return "", nil, err
	}
	return sh, []string{"-c", c}, nil
}

func detectShell() (string, error) {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell, nil
	}
	for _, sh := range []string{"bash", "sh"} {
		if path, err := exec.LookPath(sh); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("failed to detect shell")
}

func genCodeImage(ctx context.Context, codeBlockToImageCmd string, codeBlock *CodeBlock) (
	*deck.Image, error) {

	dir, err := os.MkdirTemp("", "deck")
	if err != nil {
		return nil, fmt.Errorf("failed to create temporary directory: %w", err)
	}
	defer os.RemoveAll(dir)

	output := filepath.Join(dir, "out.png")
	env := environToMap()
	env["CODEBLOCK_LANG"] = codeBlock.Language
	env["CODEBLOCK_CONTENT"] = codeBlock.Content
	env["CODEBLOCK_VALUE"] = codeBlock.Content // Deprecated, use CODEBLOCK_CONTENT.
	// I am unsure whether to set this as an environment variable, but I will set it for consistency.
	env["CODEBLOCK_OUTPUT"] = output
	store := map[string]any{
		"lang":    codeBlock.Language,
		"content": codeBlock.Content,
		"value":   codeBlock.Content, // Deprecated, use `content`.
		"output":  output,
		"env":     env,
	}
	replacedCmd, err := expandTemplate(codeBlockToImageCmd, store)
	if err != nil {
		return nil, err
	}
	c, args, err := buildCommand(replacedCmd)
	if err != nil {
		return nil, fmt.Errorf("failed to build command: %w", err)
	}
	cmd := exec.CommandContext(ctx, c, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(codeBlock.Content)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}
	var (
		stdout bytes.Buffer
		stderr bytes.Buffer
	)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to run code block to image command: %w\nstdout: %s\nstderr: %s",
			err, stdout.String(), stderr.String())
	}
	// There is no need to check whether the output file path has been replaced in the template string.
	// It's sufficient to check whether the file exists after executing the command.
	// Furthermore, simply opening the file, rather than checking its existence,
	// also functions as a file existence check.
	b, err := os.ReadFile(output)
	if err != nil {
		b = stdout.Bytes() // use stdout if output file is not found
	}
	return deck.NewImageFromCodeBlock(bytes.NewBuffer(b))
}

type fragment struct {
	*deck.Fragment
	SoftLineBreak bool
}

func toDeckFragments(frags []*fragment, breaks bool) []*deck.Fragment {
	deckFrags := make([]*deck.Fragment, 0, len(frags))
	for i, frag := range frags {
		f := frag.Fragment
		if frag.SoftLineBreak && i < len(frags)-1 {
			// In the original Markdown and CommonMark specifications, SoftLineBreak between inline text
			// elements should be converted to a space character.
			// If breaks is true, it should be converted to a newline character.
			breakChar := " "
			if breaks {
				breakChar = "\n"
			}
			f.Value += breakChar
		}
		if len(deckFrags) > 0 {
			prev := deckFrags[len(deckFrags)-1]
			if prev.StylesEqual(f) {
				prev.Value += f.Value
				continue
			}
		}
		deckFrags = append(deckFrags, f)
	}
	return deckFrags
}

// toFragments converts an AST node to a slice of Fragment structures.
// It handles emphasis, links, text, and other node types to create formatted text fragments.
func toFragments(baseDir string, b []byte, n ast.Node, seedFragment deck.Fragment) (_ []*fragment, _ []*deck.Image, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	var frags []*fragment
	var images []*deck.Image
	if n == nil {
		return frags, images, nil
	}
	var styleName string
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch childNode := c.(type) {
		case *ast.Emphasis:
			children, childImages, err := toFragments(baseDir, b, childNode, seedFragment)
			if err != nil {
				return nil, nil, err
			}
			for _, child := range children {
				frags = append(frags, &fragment{
					SoftLineBreak: child.SoftLineBreak,
					Fragment: &deck.Fragment{
						Value:     child.Value,
						Link:      child.Link,
						Bold:      (childNode.Level == 2) || child.Bold,
						Italic:    (childNode.Level == 1) || child.Italic,
						Code:      child.Code,
						StyleName: styleName,
					}})
			}
			images = append(images, childImages...)
		case *ast.Link:
			children, childImages, err := toFragments(baseDir, b, childNode, seedFragment)
			if err != nil {
				return nil, nil, err
			}
			if len(children) == 0 {
				for _, img := range childImages {
					img.SetLink(string(childNode.Destination))
					images = append(images, img)
				}
				continue
			}
			for _, child := range children {
				frags = append(frags, &fragment{
					SoftLineBreak: child.SoftLineBreak,
					Fragment: &deck.Fragment{
						Value:     child.Value,
						Link:      string(childNode.Destination),
						Bold:      child.Bold,
						Italic:    child.Italic,
						Code:      child.Code,
						StyleName: styleName,
					}})
			}
			images = append(images, childImages...)
		case *ast.AutoLink:
			url := string(childNode.URL(b))
			label := string(childNode.Label(b))
			frags = append(frags, &fragment{
				Fragment: &deck.Fragment{
					Value:     label,
					Link:      url,
					StyleName: styleName,
				}})
		case *ast.Text:
			b := childNode.Segment.Value(b)
			if !childNode.IsRaw() {
				b = gutil.UnescapePunctuations(b)
			}
			v := string(b)
			if v == "" {
				if len(frags) > 0 {
					frags[len(frags)-1].SoftLineBreak = childNode.SoftLineBreak()
				}
				continue // Skip empty text fragments
			}
			if childNode.HardLineBreak() {
				v += "\n"
			}
			frag := seedFragment
			frag.Value = v
			frag.StyleName = styleName
			frags = append(frags, &fragment{
				SoftLineBreak: childNode.SoftLineBreak(),
				Fragment:      &frag,
			})
		case *ast.Image:
			imageLink := string(childNode.Destination)
			if !strings.Contains(imageLink, "://") && !filepath.IsAbs(imageLink) {
				imageLink = filepath.Join(baseDir, imageLink)
			}
			image, err := deck.NewImageFromMarkdown(imageLink)
			if err != nil {
				return nil, nil, err
			}
			images = append(images, image)
		case *ast.RawHTML:
			// Get the raw HTML content
			htmlContent := string(childNode.Segments.Value(b))

			if !strings.HasPrefix(htmlContent, "<") {
				styleName = "" // Reset class attribute for closing tags
				continue       // Skip if it doesn't look like HTML
			}

			// Check if it's a closing tag
			if strings.HasPrefix(htmlContent, "</") && strings.HasSuffix(htmlContent, ">") {
				styleName = "" // Reset class attribute for closing tags
				continue
			}

			// <br> tag - add a newline fragment
			if strings.HasPrefix(htmlContent, "<br") {
				frags = append(frags, &fragment{
					Fragment: &deck.Fragment{
						Value:     "\n",
						Bold:      false,
						StyleName: styleName,
					}})
				styleName = "" // Reset class attribute
				continue
			}

			// Check if the HTML content is an allowed inline element
			stuffs := allowdInlineElmReg.FindStringSubmatch(htmlContent)
			isAllowed := len(stuffs) == 2
			if !isAllowed {
				styleName = "" // Reset class attribute for disallowed elements
				continue       // Skip disallowed inline HTML elements
			}

			// Extract class attribute if present
			matches := classRe.FindStringSubmatch(htmlContent)
			if len(matches) > 1 {
				if matches[1] != "" {
					styleName = matches[1] // For double quotes
				} else if len(matches) > 2 && matches[2] != "" {
					styleName = matches[2] // For single quotes
				}
			} else {
				styleName = stuffs[1] // Use the matched element name as style name
			}
		case *ast.CodeSpan:
			children, childImages, err := toFragments(baseDir, b, childNode, seedFragment)
			if err != nil {
				return nil, nil, err
			}
			// A code span has one child per line. As CommonMark says, line endings in it become spaces.
			var value strings.Builder
			for _, child := range children {
				value.WriteString(child.Value)
			}
			frags = append(frags, &fragment{
				SoftLineBreak: children[0].SoftLineBreak,
				Fragment: &deck.Fragment{
					Value:     strings.ReplaceAll(value.String(), "\n", " "),
					Link:      children[0].Link,
					Bold:      children[0].Bold,
					Italic:    children[0].Italic,
					Code:      true,
					StyleName: styleName,
				}})
			images = append(images, childImages...)
		case *east.Strikethrough:
			children, childImages, err := toFragments(baseDir, b, childNode, seedFragment)
			if err != nil {
				return nil, nil, err
			}
			for _, child := range children {
				frags = append(frags, &fragment{
					SoftLineBreak: child.SoftLineBreak,
					// Previously, Bold, Italic, and Code were used as flags to control styles. However, to ensure
					// consistency with raw HTML tags, we will now simply assign StyleName instead of adding new flag fields.
					Fragment: &deck.Fragment{
						Value:  child.Value,
						Link:   child.Link,
						Bold:   child.Bold,
						Italic: child.Italic,
						Code:   child.Code,
						// The GFM specification states that Strikethrough corresponds to the `del` tag, not the `s` tag,
						// and goldmark's implementation follows this. Therefore, the style name should also be `del`.
						StyleName: deck.StyleDel,
					}})
			}
			images = append(images, childImages...)
		default:
			// For all other node types, return a newline to match original behavior
			frags = append(frags, &fragment{Fragment: &deck.Fragment{
				Value: "\n",
				Bold:  false,
			}})
		}
	}
	return frags, images, nil
}

// classRe is a regular expression to extract class attribute from HTML tags.
var classRe = regexp.MustCompile(`class="\s*([^"]*)\s*"|class='\s*([^']*)\s*'`)

// DiffContents compares two Contents and returns the page numbers that have changed.
// Page numbers are 1-indexed.
func DiffContents(oldContents, newContents Contents) []int {
	var changedPages []int

	// Get the length of both Contents
	oldLen := len(oldContents)
	newLen := len(newContents)

	// Get the maximum length
	maxLen := max(oldLen, newLen)

	// Compare each page
	for i := range maxLen {
		// If a new page has been added
		if i >= oldLen {
			changedPages = append(changedPages, i+1) // 1-indexed
			continue
		}

		// If a page has been deleted
		if i >= newLen {
			// No action needed for deleted pages as they don't need to be applied
			continue
		}

		// Compare the content of the pages
		if (newContents[i].Freeze == nil || !*newContents[i].Freeze) && !contentEqual(oldContents[i], newContents[i]) {
			changedPages = append(changedPages, i+1) // 1-indexed
		}
	}

	return changedPages
}

func jsonEqual[T any](a, b T) bool {
	aBytes, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bBytes, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(aBytes, bBytes)
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// contentEqual compares two Content structs and returns true if they are equal.
func contentEqual(old, new *Content) bool {
	if old == nil || new == nil {
		return old == new
	}

	// Compare layout and flags
	if old.Layout != new.Layout || !boolPtrEqual(old.Freeze, new.Freeze) || !boolPtrEqual(old.Skip, new.Skip) || !boolPtrEqual(old.Ignore, new.Ignore) {
		return false
	}

	// Compare titles
	if !slices.Equal(old.Titles, new.Titles) {
		return false
	}

	// Compare subtitles
	if !slices.Equal(old.Subtitles, new.Subtitles) {
		return false
	}

	// Compare comments
	if !slices.Equal(old.Comments, new.Comments) {
		return false
	}

	// Compare code blocks
	if !jsonEqual(old.CodeBlocks, new.CodeBlocks) {
		return false
	}
	// imagePos is kept out of JSON, and moving a code block across a Markdown image changes only it.
	if !slices.EqualFunc(old.CodeBlocks, new.CodeBlocks, func(a, b *CodeBlock) bool {
		return a.imagePos == b.imagePos
	}) {
		return false
	}

	// Compare bodies
	if !jsonEqual(old.Bodies, new.Bodies) {
		return false
	}

	// Compare images
	{
		if len(old.Images) != len(new.Images) {
			return false
		}
		type imageKey struct {
			checksum uint32
			link     string
		}
		var images1 []imageKey
		var images2 []imageKey
		for _, img := range old.Images {
			if img == nil {
				continue // Skip nil images
			}
			images1 = append(images1, imageKey{img.Checksum(), img.Link()})
		}
		for _, img := range new.Images {
			if img == nil {
				continue // Skip nil images
			}
			images2 = append(images2, imageKey{img.Checksum(), img.Link()})
		}
		if !slices.Equal(images1, images2) {
			return false
		}
	}

	// Compare block quotes
	if !jsonEqual(old.BlockQuotes, new.BlockQuotes) {
		return false
	}

	// Compare tables
	if !jsonEqual(old.Tables, new.Tables) {
		return false
	}

	return true
}

// toBullet converts a marker byte to a Bullet type.
func toBullet(m byte) deck.Bullet {
	switch m {
	case '-', '+', '*':
		return deck.BulletDash
	case '.', ')':
		return deck.BulletNumbered
	default:
		return deck.BulletNone
	}
}

func isPageDelimiter(line []byte) bool {
	if len(line) < 3 {
		return false
	}
	trimmed := bytes.TrimRight(line, " \t")
	return len(trimmed) >= 3 && !slices.ContainsFunc(trimmed, func(b byte) bool {
		return b != '-'
	})
}

// splitPages splits markdown content by delimiters
// while respecting fenced code blocks and setext headings to avoid splitting inside them.
func splitPages(b []byte) [][]byte {
	md := newParser()
	reader := text.NewReader(b)
	doc := md.Parser().Parse(reader)

	// Count original thematic breaks
	originalBreakCount := 0
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			if _, ok := n.(*ast.ThematicBreak); ok {
				originalBreakCount++
			}
		}
		return ast.WalkContinue, nil
	})

	lines := bytes.Split(b, []byte("\n"))
	var separatorLines = []int{-1} // Start with -1 to handle the first page correctly
	// For each potential delimiter line, check if removing it would reduce the thematic break count
	for lineNum, line := range lines {
		if isPageDelimiter(line) {
			// Create content with this line replaced by a space
			modifiedLines := make([][]byte, len(lines))
			copy(modifiedLines, lines)
			modifiedLines[lineNum] = []byte(" ") // Replace with space to maintain structure
			modifiedContent := bytes.Join(modifiedLines, []byte("\n"))

			// Parse the modified content
			modifiedDoc := md.Parser().Parse(text.NewReader(modifiedContent))

			// Count thematic breaks in modified content
			modifiedBreakCount := 0
			_ = ast.Walk(modifiedDoc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
				if entering {
					if _, ok := n.(*ast.ThematicBreak); ok {
						modifiedBreakCount++
					}
				}
				return ast.WalkContinue, nil
			})

			// If removing this line reduces the thematic break count, it's a real separator
			if modifiedBreakCount == originalBreakCount-1 {
				separatorLines = append(separatorLines, lineNum)
			}
		}
	}

	// Split content based on separator line positions
	var bpages [][]byte
	for i, sepLine := range separatorLines {
		from := sepLine + 1
		to := len(lines)
		if i < len(separatorLines)-1 {
			to = separatorLines[i+1]
		}
		pageLines := lines[from:to]
		pageContent := bytes.TrimSpace(bytes.Join(pageLines, []byte("\n")))
		if len(pageContent) > 0 {
			bpages = append(bpages, pageContent)
		}
	}
	return bpages
}

func environToMap() map[string]string {
	envMap := make(map[string]string)
	for _, e := range os.Environ() {
		parts := strings.SplitN(e, "=", 2)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}
	return envMap
}
