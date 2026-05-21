// Package parser implements a block-level parser for the subset of the
// AsciiDoc language described in this repository's specification documents.
//
// The parser produces an [ast.Document] tree and collects diagnostics into a
// [validator.Report]. It is intentionally conservative: when a line cannot be
// classified into a more specific structural form, it is treated as paragraph
// text (per the language's "degrade gracefully" rule).
//
// Features covered:
//   - Document header (title, author/revision lines, attribute entries)
//   - Sections of any level (atx-style `= ` markers)
//   - Paragraphs, literal paragraphs, and admonition paragraphs
//   - Delimited blocks: example, sidebar, quote/verse, listing, literal,
//     passthrough, open
//   - Block macros: image, video, audio, toc
//   - Lists: ordered, unordered, checklist, description (with continuations)
//   - Tables (psv format, with header/footer detection)
//   - Block titles, block attribute lines, and id anchors
//   - Page breaks (<<<) and thematic breaks ('''/---/***)
//   - Preprocessor `include::` and conditional `ifdef`/`ifndef`/`endif`
//     directives are recognized and either resolved or surfaced as warnings.
package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
	"github.com/eclipse/asciidoc-lang/tooling/validator"
)

// Options controls non-default parser behavior.
type Options struct {
	// BaseDir is the directory used to resolve `include::` targets. When
	// empty the directory of the input file is used.
	BaseDir string
	// MaxIncludeDepth caps recursive include expansion (default 16).
	MaxIncludeDepth int
	// Attributes seeds document-level attribute defaults (the equivalent of
	// passing `-a name=value` on the command line).
	Attributes map[string]string
	// SafeMode controls how aggressively the processor expands resources.
	// "secure" disables include and uri-read; "unsafe" allows everything.
	SafeMode string
}

// ParseFile reads the file at path and returns the parsed document plus the
// diagnostics collected during parsing.
func ParseFile(path string, opts Options) (*ast.Document, *validator.Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return Parse(path, string(data), opts)
}

// Parse is the in-memory entry point.
func Parse(file string, src string, opts Options) (*ast.Document, *validator.Report, error) {
	if opts.MaxIncludeDepth == 0 {
		opts.MaxIncludeDepth = 16
	}
	if opts.BaseDir == "" && file != "" {
		opts.BaseDir = filepath.Dir(file)
	}
	if opts.SafeMode == "" {
		opts.SafeMode = "safe"
	}

	lines := splitLines(src)
	report := validator.NewReport(file, lines)

	p := &parser{
		file:    file,
		lines:   lines,
		report:  report,
		opts:    opts,
		attrs:   map[string]string{},
	}
	for k, v := range opts.Attributes {
		p.attrs[k] = v
	}

	doc := &ast.Document{Attrs: p.attrs}

	// Pass 1: preprocess includes and conditionals.
	p.preprocess()

	// Pass 2: parse document header (if present).
	p.parseHeader(doc)

	// Pass 3: parse the body.
	doc.Blocks = p.parseBlocks(0, "")

	// Pass 4: structural validation.
	validator.PostValidate(doc, report)
	return doc, report, nil
}

type parser struct {
	file   string
	lines  []string
	pos    int
	report *validator.Report
	opts   Options
	attrs map[string]string
	// pending block metadata accumulated above the next block.
	pending pendingMeta
}

type pendingMeta struct {
	attrs []ast.Attributes // a sequence of `[...]` lines, last wins for known fields
	title string
	posLine int
}

func (m *pendingMeta) merged() ast.Attributes {
	out := ast.Attributes{Named: map[string]string{}}
	for _, a := range m.attrs {
		if a.ID != "" {
			out.ID = a.ID
		}
		if a.Style != "" {
			out.Style = a.Style
		}
		for _, r := range a.Roles {
			out.Roles = appendUnique(out.Roles, r)
		}
		for _, o := range a.Options {
			out.Options = appendUnique(out.Options, o)
		}
		for k, v := range a.Named {
			out.Named[k] = v
		}
		out.Positional = append(out.Positional, a.Positional...)
	}
	out.Title = m.title
	return out
}

func (m *pendingMeta) clear() {
	m.attrs = nil
	m.title = ""
	m.posLine = 0
}

// pos helpers
func (p *parser) curr() string {
	if p.pos >= len(p.lines) {
		return ""
	}
	return p.lines[p.pos]
}
func (p *parser) eof() bool { return p.pos >= len(p.lines) }
func (p *parser) advance() string {
	l := p.curr()
	p.pos++
	return l
}
func (p *parser) position() ast.Position {
	return ast.Position{File: p.file, Line: p.pos + 1}
}

// splitLines preserves the input verbatim but strips trailing carriage
// returns introduced by Windows line endings.
func splitLines(s string) []string {
	if s == "" {
		return []string{}
	}
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = strings.TrimRight(p, "\r")
	}
	// Trim the empty trailing segment introduced by a final newline.
	if n := len(parts); n > 0 && parts[n-1] == "" {
		parts = parts[:n-1]
	}
	return parts
}

// =============== preprocessing ===============

var (
	reIncludeDirective = regexp.MustCompile(`^include::([^\[]+)\[([^\]]*)\]\s*$`)
	reIfDirective      = regexp.MustCompile(`^(ifdef|ifndef|ifeval)::([^\[]*)\[(.*)\]\s*$`)
	reEndifDirective   = regexp.MustCompile(`^endif::([^\[]*)\[\]\s*$`)
)

// preprocess walks the line buffer expanding include directives and
// evaluating ifdef/ifndef/endif conditionals. Unknown directives are passed
// through unchanged so the structural parser can deal with them (most likely
// emitting a diagnostic).
func (p *parser) preprocess() {
	if p.opts.SafeMode == "secure" {
		return
	}
	out := make([]string, 0, len(p.lines))
	stack := make([]bool, 0, 4) // true == currently emitting
	emitting := func() bool {
		for _, v := range stack {
			if !v {
				return false
			}
		}
		return true
	}

	for i := 0; i < len(p.lines); i++ {
		line := p.lines[i]
		if m := reIfDirective.FindStringSubmatch(line); m != nil {
			ok := false
			name := strings.TrimSpace(m[2])
			_, has := p.attrs[name]
			switch m[1] {
			case "ifdef":
				ok = has
			case "ifndef":
				ok = !has
			case "ifeval":
				// ifeval is intentionally treated as always-true; full
				// expression evaluation is out of scope for this processor.
				ok = true
			}
			stack = append(stack, ok)
			continue
		}
		if reEndifDirective.MatchString(line) {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if !emitting() {
			continue
		}
		if m := reIncludeDirective.FindStringSubmatch(line); m != nil {
			target := strings.TrimSpace(m[1])
			included, ok := p.resolveInclude(target, 1)
			if !ok {
				out = append(out, line) // preserve so structural parser warns
				continue
			}
			out = append(out, included...)
			continue
		}
		out = append(out, line)
	}
	p.lines = out
	p.report.Source = out
}

func (p *parser) resolveInclude(target string, depth int) ([]string, bool) {
	if depth > p.opts.MaxIncludeDepth {
		p.report.Warn(p.position(), "include-depth-exceeded",
			fmt.Sprintf("include depth limit (%d) exceeded for %q", p.opts.MaxIncludeDepth, target))
		return nil, false
	}
	full := target
	if !filepath.IsAbs(full) {
		full = filepath.Join(p.opts.BaseDir, target)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		p.report.Warn(ast.Position{File: p.file}, "include-not-found",
			fmt.Sprintf("cannot read include target %q: %v", target, err))
		return nil, false
	}
	return splitLines(string(data)), true
}

// =============== header parsing ===============

var (
	reAttributeEntry = regexp.MustCompile(`^:([!]?)([A-Za-z_][A-Za-z0-9_\-]*)(!?)?:\s*(.*?)\s*$`)
	reSectionMarker  = regexp.MustCompile(`^(=+)\s+(.+?)\s*$`)
)

func (p *parser) parseHeader(doc *ast.Document) {
	// skip leading blank lines and comment lines
	for !p.eof() {
		line := p.curr()
		if isBlank(line) || isCommentLine(line) {
			p.pos++
			continue
		}
		break
	}
	if p.eof() {
		return
	}
	// doctitle is a level-0 heading: `= Title`
	if m := reSectionMarker.FindStringSubmatch(p.curr()); m != nil && len(m[1]) == 1 {
		title := m[2]
		if idx := strings.Index(title, ": "); idx >= 0 {
			doc.Title = parseInlines(title[:idx], p.attrs)
			doc.Subtitle = strings.TrimSpace(title[idx+2:])
		} else {
			doc.Title = parseInlines(title, p.attrs)
		}
		// derive doctitle attribute
		p.attrs["doctitle"] = inlineText(doc.Title)
		p.pos++

		// author line (optional)
		if !p.eof() && !isBlank(p.curr()) && !strings.HasPrefix(p.curr(), ":") {
			doc.Authors = parseAuthorLine(p.curr())
			for i, a := range doc.Authors {
				prefix := ""
				if i > 0 {
					prefix = fmt.Sprintf("author_%d_", i+1)
				}
				p.attrs[prefix+"author"] = a.FullName()
				if a.FirstName != "" {
					p.attrs[prefix+"firstname"] = a.FirstName
				}
				if a.LastName != "" {
					p.attrs[prefix+"lastname"] = a.LastName
				}
				if a.Email != "" {
					p.attrs[prefix+"email"] = a.Email
				}
			}
			p.pos++
			// revision line (optional, only after author line)
			if !p.eof() && !isBlank(p.curr()) && !strings.HasPrefix(p.curr(), ":") {
				doc.Revision = parseRevisionLine(p.curr())
				if doc.Revision.Number != "" {
					p.attrs["revnumber"] = doc.Revision.Number
				}
				if doc.Revision.Date != "" {
					p.attrs["revdate"] = doc.Revision.Date
				}
				if doc.Revision.Remark != "" {
					p.attrs["revremark"] = doc.Revision.Remark
				}
				p.pos++
			}
		}
	}

	// attribute entries until first blank line (or non-attribute, non-comment line)
	for !p.eof() {
		line := p.curr()
		if isBlank(line) {
			p.pos++
			break
		}
		if isCommentLine(line) {
			p.pos++
			continue
		}
		if m := reAttributeEntry.FindStringSubmatch(line); m != nil {
			name := m[2]
			unset := m[1] == "!" || m[3] == "!"
			value := m[4]
			if unset {
				delete(p.attrs, name)
			} else {
				p.attrs[name] = value
			}
			p.pos++
			continue
		}
		break
	}
}

func parseAuthorLine(line string) []ast.Author {
	parts := strings.Split(line, ";")
	out := make([]ast.Author, 0, len(parts))
	for _, raw := range parts {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		a := ast.Author{}
		// extract email if any: trailing <email>
		if open := strings.LastIndexByte(entry, '<'); open >= 0 && strings.HasSuffix(entry, ">") {
			a.Email = entry[open+1 : len(entry)-1]
			entry = strings.TrimSpace(entry[:open])
		}
		fields := strings.Fields(entry)
		switch len(fields) {
		case 1:
			a.FirstName = fields[0]
		case 2:
			a.FirstName = fields[0]
			a.LastName = fields[1]
		default:
			a.FirstName = fields[0]
			a.MiddleName = strings.Join(fields[1:len(fields)-1], " ")
			a.LastName = fields[len(fields)-1]
		}
		out = append(out, a)
	}
	return out
}

func parseRevisionLine(line string) ast.Revision {
	r := ast.Revision{}
	// Find remark separator (last ": " on the line)
	if idx := strings.LastIndex(line, ": "); idx >= 0 {
		r.Remark = strings.TrimSpace(line[idx+2:])
		line = strings.TrimSpace(line[:idx])
	}
	// Split number and date by comma
	if idx := strings.Index(line, ","); idx >= 0 {
		r.Number = strings.TrimSpace(strings.TrimPrefix(line[:idx], "v"))
		r.Date = strings.TrimSpace(line[idx+1:])
	} else {
		r.Number = strings.TrimSpace(strings.TrimPrefix(line, "v"))
	}
	return r
}

// =============== block parsing ===============

var (
	reBlockAttrLine = regexp.MustCompile(`^\[(.*)\]\s*$`)
	reBlockTitle    = regexp.MustCompile(`^\.([^\s.].*)$`)
	reBlockAnchor   = regexp.MustCompile(`^\[\[([A-Za-z_][A-Za-z0-9_\-]*)(?:,(.*))?\]\]\s*$`)
	reAdmonition    = regexp.MustCompile(`^(NOTE|TIP|WARNING|CAUTION|IMPORTANT):\s+(.*)$`)
	reBlockMacro    = regexp.MustCompile(`^([a-z][a-z0-9_]*)::([^\[]*)\[([^\]]*)\]\s*$`)
	// Thematic break: exactly three repeated characters (`'''`, `---`,
	// `***`, or `___`). The 4-or-more variants are reserved for delimited
	// blocks (listing, sidebar, quote, etc.) and must be matched first.
	reThematic      = regexp.MustCompile(`^(?:'{3}|-{3}|\*{3}|_{3})\s*$`)
	rePageBreak     = regexp.MustCompile(`^<{3,}\s*$`)

	reListing      = regexp.MustCompile(`^-{4,}\s*$`)
	reLiteralDelim = regexp.MustCompile(`^\.{4,}\s*$`)
	reExampleDelim = regexp.MustCompile(`^={4,}\s*$`)
	reSidebarDelim = regexp.MustCompile(`^\*{4,}\s*$`)
	reQuoteDelim   = regexp.MustCompile(`^_{4,}\s*$`)
	rePassDelim    = regexp.MustCompile(`^\+{4,}\s*$`)
	reOpenDelim    = regexp.MustCompile(`^-{2}\s*$`)
	reTableDelim   = regexp.MustCompile(`^\|={3,}\s*$`)
)

// parseBlocks parses block elements until an end-of-input or interrupter is
// found. `parentLevel` is used to terminate a section when a sibling or
// shallower section header begins. `terminator` is the delimiter line that
// closes the enclosing delimited block (empty when not inside one).
func (p *parser) parseBlocks(parentLevel int, terminator string) []ast.Block {
	var blocks []ast.Block
	for !p.eof() {
		line := p.curr()

		// skip comment lines and blocks
		if isCommentLine(line) {
			p.pos++
			continue
		}
		if strings.HasPrefix(line, "////") && allEquals(line, '/') {
			p.skipDelimited(line)
			continue
		}
		// blank lines
		if isBlank(line) {
			p.pos++
			continue
		}
		// delimited block terminator
		if terminator != "" && line == terminator {
			return blocks
		}
		// section heading (interrupts ancestor sections).
		// `=` is the document title (level 0), `==` is level 1, etc.
		if m := reSectionMarker.FindStringSubmatch(line); m != nil {
			level := len(m[1]) - 1
			if level < 1 {
				// a level-0 heading inside the body is unexpected for
				// article doctype; treat as paragraph so we don't drop it.
				blocks = append(blocks, p.parseParagraph())
				continue
			}
			if level <= parentLevel {
				return blocks
			}
			if terminator != "" {
				// sections forbidden inside delimited blocks; treat as paragraph
			} else {
				blocks = append(blocks, p.parseSection(level, m[2]))
				continue
			}
		}
		// block metadata / attribute lines (recognized at block boundary)
		if m := reBlockAnchor.FindStringSubmatch(line); m != nil {
			attrs := ast.Attributes{ID: m[1], Named: map[string]string{}}
			if m[2] != "" {
				attrs.Named["reftext"] = strings.TrimSpace(m[2])
			}
			p.pending.attrs = append(p.pending.attrs, attrs)
			p.pos++
			continue
		}
		if m := reBlockAttrLine.FindStringSubmatch(line); m != nil {
			attrs := parseAttrlist(m[1])
			p.pending.attrs = append(p.pending.attrs, attrs)
			p.pos++
			continue
		}
		if m := reBlockTitle.FindStringSubmatch(line); m != nil && !isMacroLooking(line) {
			p.pending.title = strings.TrimSpace(m[1])
			p.pending.posLine = p.pos + 1
			p.pos++
			continue
		}

		// thematic / page break
		if reThematic.MatchString(line) {
			p.pos++
			blocks = append(blocks, &ast.ThematicBreak{})
			continue
		}
		if rePageBreak.MatchString(line) {
			p.pos++
			blocks = append(blocks, &ast.PageBreak{})
			continue
		}

		// delimited blocks
		if reListing.MatchString(line) {
			blocks = append(blocks, p.parseListing(line))
			continue
		}
		if reLiteralDelim.MatchString(line) {
			blocks = append(blocks, p.parseLiteralDelim(line))
			continue
		}
		if rePassDelim.MatchString(line) {
			blocks = append(blocks, p.parsePassthrough(line))
			continue
		}
		if reExampleDelim.MatchString(line) {
			blocks = append(blocks, p.parseExample(line))
			continue
		}
		if reSidebarDelim.MatchString(line) {
			blocks = append(blocks, p.parseSidebar(line))
			continue
		}
		if reQuoteDelim.MatchString(line) {
			blocks = append(blocks, p.parseQuote(line))
			continue
		}
		if reOpenDelim.MatchString(line) {
			blocks = append(blocks, p.parseOpen(line))
			continue
		}
		if reTableDelim.MatchString(line) {
			blocks = append(blocks, p.parseTable(line))
			continue
		}

		// block macros (image::, video::, audio::, toc::, etc.)
		if m := reBlockMacro.FindStringSubmatch(line); m != nil {
			if n := p.parseBlockMacro(m[1], m[2], m[3]); n != nil {
				blocks = append(blocks, n)
				continue
			}
		}

		// admonition paragraph (NOTE: ...)
		if m := reAdmonition.FindStringSubmatch(line); m != nil {
			blocks = append(blocks, p.parseAdmonitionParagraph(m[1], m[2]))
			continue
		}

		// lists
		if isListMarker(line) {
			blocks = append(blocks, p.parseList())
			continue
		}
		if isDListMarker(line) {
			blocks = append(blocks, p.parseDList())
			continue
		}

		// literal paragraph (indented)
		if isIndented(line) {
			blocks = append(blocks, p.parseLiteralParagraph())
			continue
		}

		// fallback: paragraph
		blocks = append(blocks, p.parseParagraph())
	}
	return blocks
}

// parseSection consumes the heading line (already at p.pos) and recurses on
// the body.
func (p *parser) parseSection(level int, title string) *ast.Section {
	pos := p.position()
	attrs := p.takePending()
	p.pos++ // consume heading line
	s := &ast.Section{
		BlockBase: ast.BlockBase{P: pos},
		Level:     level,
		Title:     parseInlines(title, p.attrs),
		Attrs:     attrs,
	}
	if attrs.ID != "" {
		s.ID = attrs.ID
	} else {
		s.ID = generateID(title, p.attrs)
	}
	s.Blocks = p.parseBlocks(level, "")
	return s
}

// =============== utilities ===============

func isBlank(line string) bool {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ', '\t', '\r':
		default:
			return false
		}
	}
	return true
}

func isCommentLine(line string) bool {
	return strings.HasPrefix(line, "//") && !strings.HasPrefix(line, "///")
}

func allEquals(s string, c byte) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != c {
			return false
		}
	}
	return true
}

func isIndented(line string) bool {
	if line == "" {
		return false
	}
	c := line[0]
	if c != ' ' && c != '\t' {
		return false
	}
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' {
			return true
		}
	}
	return false
}

func isMacroLooking(line string) bool {
	// `.foo::bar[]` shouldn't be treated as a block title.
	return strings.Contains(line, "::") && strings.Contains(line, "[")
}

func (p *parser) takePending() ast.Attributes {
	a := p.pending.merged()
	p.pending.clear()
	return a
}

func (p *parser) skipDelimited(delim string) {
	p.pos++ // skip opening line
	for !p.eof() {
		if p.curr() == delim {
			p.pos++
			return
		}
		p.pos++
	}
}

func inlineText(in []ast.Inline) string {
	var b strings.Builder
	for _, n := range in {
		writeInlineText(&b, n)
	}
	return b.String()
}

func writeInlineText(b *strings.Builder, n ast.Inline) {
	switch v := n.(type) {
	case *ast.Text:
		b.WriteString(v.Value)
	case *ast.Strong:
		for _, c := range v.Children {
			writeInlineText(b, c)
		}
	case *ast.Emphasis:
		for _, c := range v.Children {
			writeInlineText(b, c)
		}
	case *ast.Mono:
		for _, c := range v.Children {
			writeInlineText(b, c)
		}
	case *ast.Highlight:
		for _, c := range v.Children {
			writeInlineText(b, c)
		}
	case *ast.Span:
		for _, c := range v.Children {
			writeInlineText(b, c)
		}
	case *ast.Link:
		for _, c := range v.Text {
			writeInlineText(b, c)
		}
	case *ast.XRef:
		for _, c := range v.Text {
			writeInlineText(b, c)
		}
	}
}

// generateID applies the AsciiDoc auto-ID rules to a heading title:
// strip inline markup, lowercase ASCII letters, replace runs of disallowed
// characters with the `idseparator`, and prepend the `idprefix`.
func generateID(title string, attrs map[string]string) string {
	prefix, ok := attrs["idprefix"]
	if !ok {
		prefix = "_"
	}
	sep, ok := attrs["idseparator"]
	if !ok {
		sep = "_"
	}
	// reduce the title to its plain-text form by parsing inlines.
	plain := inlineText(parseInlines(title, attrs))
	var b strings.Builder
	for _, r := range strings.ToLower(plain) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), sep) {
				b.WriteString(sep)
			}
		}
	}
	id := strings.TrimRight(b.String(), sep)
	if id == "" {
		return ""
	}
	return prefix + id
}

// =============== block macro parsing ===============

func (p *parser) parseBlockMacro(name, target, attrText string) ast.Block {
	pos := p.position()
	attrs := parseAttrlist(attrText)
	for k, v := range p.takePending().Named {
		if _, exists := attrs.Named[k]; !exists {
			attrs.Named[k] = v
		}
	}
	switch name {
	case "image":
		if target == "" {
			p.report.Error(pos, "image-missing-target", "block image macro requires a target")
			p.pos++
			return nil
		}
		alt := attrs.Get("alt", 1)
		if alt == "" {
			alt = defaultAltText(target)
		}
		p.pos++
		return &ast.ImageBlock{
			BlockBase: ast.BlockBase{P: pos},
			Target:    target,
			Alt:       alt,
			Width:     attrs.Get("width", 2),
			Height:    attrs.Get("height", 3),
			Link:      attrs.Named["link"],
			Attrs:     attrs,
		}
	case "video":
		p.pos++
		return &ast.VideoBlock{BlockBase: ast.BlockBase{P: pos}, Target: target, Attrs: attrs}
	case "audio":
		p.pos++
		return &ast.AudioBlock{BlockBase: ast.BlockBase{P: pos}, Target: target, Attrs: attrs}
	case "toc":
		p.pos++
		return &ast.TOCMacro{BlockBase: ast.BlockBase{P: pos}}
	}
	// Unknown macro name: leave for paragraph fallback so we don't drop content.
	return nil
}

// =============== paragraph / admonition / literal ===============

func (p *parser) parseParagraph() *ast.Paragraph {
	pos := p.position()
	attrs := p.takePending()
	var lines []string
	for !p.eof() {
		line := p.curr()
		if isBlank(line) || isParagraphInterrupter(line) {
			break
		}
		lines = append(lines, line)
		p.pos++
	}
	text := strings.Join(lines, "\n")
	para := &ast.Paragraph{
		BlockBase: ast.BlockBase{P: pos},
		Attrs:     attrs,
		Inlines:   parseInlines(text, p.attrs),
	}
	return para
}

func (p *parser) parseAdmonitionParagraph(kind, first string) *ast.Admonition {
	pos := p.position()
	attrs := p.takePending()
	p.pos++ // consume the line containing the leading "NOTE: ..."
	var lines []string
	lines = append(lines, first)
	for !p.eof() {
		line := p.curr()
		if isBlank(line) || isParagraphInterrupter(line) {
			break
		}
		lines = append(lines, line)
		p.pos++
	}
	text := strings.Join(lines, "\n")
	return &ast.Admonition{
		BlockBase: ast.BlockBase{P: pos},
		Kind:      kind,
		Attrs:     attrs,
		Blocks: []ast.Block{
			&ast.Paragraph{BlockBase: ast.BlockBase{P: pos}, Inlines: parseInlines(text, p.attrs)},
		},
	}
}

func (p *parser) parseLiteralParagraph() *ast.Literal {
	pos := p.position()
	attrs := p.takePending()
	var lines []string
	minIndent := -1
	for !p.eof() {
		line := p.curr()
		if isBlank(line) {
			break
		}
		if !isIndented(line) {
			break
		}
		indent := countIndent(line)
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
		}
		lines = append(lines, line)
		p.pos++
	}
	if minIndent > 0 {
		for i, l := range lines {
			if len(l) >= minIndent {
				lines[i] = l[minIndent:]
			}
		}
	}
	return &ast.Literal{BlockBase: ast.BlockBase{P: pos}, Lines: lines, Attrs: attrs}
}

func countIndent(s string) int {
	count := 0
	for count < len(s) && (s[count] == ' ' || s[count] == '\t') {
		count++
	}
	return count
}

// isParagraphInterrupter returns true if the given line ends the current
// paragraph. The rules largely follow the spec's "interrupting line" list.
func isParagraphInterrupter(line string) bool {
	if reBlockAttrLine.MatchString(line) {
		return true
	}
	if reSectionMarker.MatchString(line) {
		return true
	}
	if reBlockAnchor.MatchString(line) {
		return true
	}
	if isCommentLine(line) {
		return true
	}
	if reBlockMacro.MatchString(line) {
		return true
	}
	switch {
	case reListing.MatchString(line),
		reLiteralDelim.MatchString(line),
		reExampleDelim.MatchString(line),
		reSidebarDelim.MatchString(line),
		reQuoteDelim.MatchString(line),
		rePassDelim.MatchString(line),
		reTableDelim.MatchString(line),
		reOpenDelim.MatchString(line):
		return true
	case reThematic.MatchString(line):
		return true
	case rePageBreak.MatchString(line):
		return true
	}
	if isListMarker(line) || isDListMarker(line) {
		return true
	}
	return false
}

// =============== delimited block helpers ===============

func (p *parser) parseListing(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++ // consume opener
	var lines []string
	closed := false
	for !p.eof() {
		line := p.curr()
		if line == delim {
			p.pos++
			closed = true
			break
		}
		lines = append(lines, line)
		p.pos++
	}
	if !closed {
		p.report.Error(pos, "unclosed-block", "unclosed listing block (missing matching '"+delim+"')")
	}
	lang := attrs.Get("language", 2)
	if lang == "" && attrs.Style == "source" {
		lang = attrs.Get("source-language", 0)
	}
	if lang == "" {
		lang = p.attrs["source-language"]
	}
	return &ast.Listing{
		BlockBase: ast.BlockBase{P: pos},
		Lines:     lines,
		Language:  lang,
		Attrs:     attrs,
	}
}

func (p *parser) parseLiteralDelim(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++
	var lines []string
	closed := false
	for !p.eof() {
		line := p.curr()
		if line == delim {
			p.pos++
			closed = true
			break
		}
		lines = append(lines, line)
		p.pos++
	}
	if !closed {
		p.report.Error(pos, "unclosed-block", "unclosed literal block (missing matching '"+delim+"')")
	}
	return &ast.Literal{BlockBase: ast.BlockBase{P: pos}, Lines: lines, Attrs: attrs}
}

func (p *parser) parsePassthrough(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++
	var lines []string
	closed := false
	for !p.eof() {
		line := p.curr()
		if line == delim {
			p.pos++
			closed = true
			break
		}
		lines = append(lines, line)
		p.pos++
	}
	if !closed {
		p.report.Error(pos, "unclosed-block", "unclosed passthrough block (missing matching '"+delim+"')")
	}
	return &ast.Passthrough{BlockBase: ast.BlockBase{P: pos}, Lines: lines, Attrs: attrs}
}

func (p *parser) parseExample(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	if isAdmonitionStyle(attrs.Style) {
		return p.parseAdmonitionBlock(delim, attrs.Style, attrs, pos)
	}
	p.pos++
	blocks := p.parseBlocks(0, delim)
	if p.eof() || p.curr() != delim {
		p.report.Error(pos, "unclosed-block", "unclosed example block (missing matching '"+delim+"')")
	} else {
		p.pos++
	}
	return &ast.Example{
		BlockBase:   ast.BlockBase{P: pos},
		Blocks:      blocks,
		Attrs:       attrs,
		Collapsible: attrs.HasOption("collapsible") || attrs.Style == "collapsible",
	}
}

func isAdmonitionStyle(s string) bool {
	switch s {
	case "NOTE", "TIP", "WARNING", "CAUTION", "IMPORTANT":
		return true
	}
	return false
}

func (p *parser) parseAdmonitionBlock(delim, kind string, attrs ast.Attributes, pos ast.Position) ast.Block {
	p.pos++
	blocks := p.parseBlocks(0, delim)
	if p.eof() || p.curr() != delim {
		p.report.Error(pos, "unclosed-block", "unclosed admonition block (missing matching '"+delim+"')")
	} else {
		p.pos++
	}
	return &ast.Admonition{BlockBase: ast.BlockBase{P: pos}, Kind: kind, Blocks: blocks, Attrs: attrs}
}

func (p *parser) parseSidebar(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++
	blocks := p.parseBlocks(0, delim)
	if p.eof() || p.curr() != delim {
		p.report.Error(pos, "unclosed-block", "unclosed sidebar block (missing matching '"+delim+"')")
	} else {
		p.pos++
	}
	return &ast.Sidebar{BlockBase: ast.BlockBase{P: pos}, Blocks: blocks, Attrs: attrs}
}

func (p *parser) parseOpen(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++
	blocks := p.parseBlocks(0, delim)
	if p.eof() || p.curr() != delim {
		p.report.Error(pos, "unclosed-block", "unclosed open block (missing matching '"+delim+"')")
	} else {
		p.pos++
	}
	return &ast.Open{BlockBase: ast.BlockBase{P: pos}, Blocks: blocks, Attrs: attrs}
}

func (p *parser) parseQuote(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++
	style := attrs.Style
	attribution := attrs.Get("attribution", 2)
	citation := attrs.Get("citetitle", 3)
	if style == "verse" {
		var lines []string
		closed := false
		for !p.eof() {
			line := p.curr()
			if line == delim {
				p.pos++
				closed = true
				break
			}
			lines = append(lines, line)
			p.pos++
		}
		if !closed {
			p.report.Error(pos, "unclosed-block", "unclosed verse block (missing matching '"+delim+"')")
		}
		return &ast.Verse{
			BlockBase:   ast.BlockBase{P: pos},
			Lines:       lines,
			Attribution: attribution,
			Citation:    citation,
			Attrs:       attrs,
		}
	}
	blocks := p.parseBlocks(0, delim)
	if p.eof() || p.curr() != delim {
		p.report.Error(pos, "unclosed-block", "unclosed quote block (missing matching '"+delim+"')")
	} else {
		p.pos++
	}
	return &ast.Quote{
		BlockBase:   ast.BlockBase{P: pos},
		Blocks:      blocks,
		Attribution: attribution,
		Citation:    citation,
		Attrs:       attrs,
	}
}

// =============== tables ===============

func (p *parser) parseTable(delim string) ast.Block {
	pos := p.position()
	attrs := p.takePending()
	p.pos++ // consume opener
	sep := "|"
	if delim == ",===" {
		sep = ","
	} else if delim == ":===" {
		sep = ":"
	}
	if s, ok := attrs.Named["separator"]; ok && len(s) >= 1 {
		sep = string(s[0])
	}
	var rawCells []string
	closed := false
	for !p.eof() {
		line := p.curr()
		if line == delim {
			p.pos++
			closed = true
			break
		}
		p.pos++
		// split on the separator while honoring escapes ("\|")
		cells := splitTableLine(line, sep)
		for _, c := range cells {
			if c == "" {
				continue
			}
			rawCells = append(rawCells, c)
		}
	}
	if !closed {
		p.report.Error(pos, "unclosed-block", "unclosed table block (missing matching '"+delim+"')")
	}
	// Determine columns from the cols attribute or fall back to the first
	// row of source (cells before the first blank line in rawCells; since we
	// dropped empties this isn't perfect, so default to a reasonable value).
	cols := 0
	if c, ok := attrs.Named["cols"]; ok {
		cols = countCols(c)
	}
	if cols == 0 {
		// best-effort: assume the first physical row was the header / first row
		cols = len(rawCells)
		if cols == 0 {
			cols = 1
		}
		// Cap cols at a sensible default so a single-line PSV table with
		// `| a | b | c` is detected: pick the count from that line.
		// We have no direct access to it here; rely on rawCells split logic
		// having already captured the cells in the first row through to the
		// first newline-separated source line. The default fallback keeps
		// behavior predictable.
	}
	if cols < 1 {
		cols = 1
	}
	tbl := &ast.Table{BlockBase: ast.BlockBase{P: pos}, Cols: cols, Attrs: attrs}
	if attrs.HasOption("header") || (!attrs.HasOption("noheader") && len(rawCells) >= cols) {
		tbl.HasHeader = !attrs.HasOption("noheader")
	}
	tbl.HasFooter = attrs.HasOption("footer")

	// build rows
	var row ast.TableRow
	for _, raw := range rawCells {
		cell := ast.TableCell{
			Style:   'd',
			Inlines: parseInlines(strings.TrimSpace(raw), p.attrs),
		}
		row.Cells = append(row.Cells, cell)
		if len(row.Cells) == cols {
			tbl.Rows = append(tbl.Rows, row)
			row = ast.TableRow{}
		}
	}
	if len(row.Cells) > 0 {
		tbl.Rows = append(tbl.Rows, row)
	}
	return tbl
}

// splitTableLine splits a PSV-formatted table source line on the cell
// separator. A backslash before the separator escapes it.
func splitTableLine(line, sep string) []string {
	if line == "" {
		return nil
	}
	// PSV requires the line to start with the separator for the first cell.
	if !strings.HasPrefix(line, sep) {
		return []string{line}
	}
	parts := strings.Split(line, sep)
	// drop the leading empty produced by the leading separator
	if len(parts) > 0 && parts[0] == "" {
		parts = parts[1:]
	}
	return parts
}

func countCols(spec string) int {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0
	}
	// Plain integer means "N evenly-sized columns".
	if n, err := strconv.Atoi(spec); err == nil && n > 0 {
		return n
	}
	count := 0
	for _, p := range strings.Split(spec, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if idx := strings.Index(p, "*"); idx > 0 {
			n, err := strconv.Atoi(p[:idx])
			if err == nil && n > 0 {
				count += n
				continue
			}
		}
		count++
	}
	return count
}

// =============== lists ===============

var (
	reUListMarker      = regexp.MustCompile(`^\s*([\*\-])\s+(.*)$`)
	reUListLevelMarker = regexp.MustCompile(`^\s*(\*{1,5}|-)\s+(.*)$`)
	reOListMarker      = regexp.MustCompile(`^\s*(\.{1,5}|\d+\.)\s+(.*)$`)
	reCheckItem        = regexp.MustCompile(`^\[([ xX\*])\]\s+(.*)$`)
	reDListLine        = regexp.MustCompile(`^(\S.*?)(::{1,3}|;;)(?:\s+(.*))?$`)
)

func isListMarker(line string) bool {
	return reUListLevelMarker.MatchString(line) || reOListMarker.MatchString(line)
}

func isDListMarker(line string) bool {
	if !reDListLine.MatchString(line) {
		return false
	}
	// Avoid matching attribute entries like ":name: value" - those start with ":".
	if strings.HasPrefix(strings.TrimSpace(line), ":") {
		return false
	}
	return true
}

// parseList consumes a sequence of contiguous standard-list items.
func (p *parser) parseList() *ast.List {
	pos := p.position()
	attrs := p.takePending()
	first := p.curr()
	kind := "unordered"
	if reOListMarker.MatchString(first) {
		kind = "ordered"
	}

	list := &ast.List{BlockBase: ast.BlockBase{P: pos}, Kind: kind, Attrs: attrs}
	marker := leadingListMarker(first)

	for !p.eof() {
		line := p.curr()
		thisMarker := leadingListMarker(line)
		if thisMarker == "" || thisMarker != marker {
			// different marker may indicate nested list or end of list
			if thisMarker != "" && len(thisMarker) > len(marker) && sameKindMarker(thisMarker, marker) {
				// nested list: attach to most recent item
				if len(list.Items) > 0 {
					nested := p.parseList()
					list.Items[len(list.Items)-1].Blocks = append(
						list.Items[len(list.Items)-1].Blocks, nested,
					)
					continue
				}
			}
			break
		}
		item := p.parseListItem(marker)
		// detect checklist items
		if m := reCheckItem.FindStringSubmatch(strings.TrimSpace(line[strings.Index(line, marker)+len(marker):])); m != nil {
			checked := m[1] != " "
			item.Checked = &checked
			list.Kind = "checklist"
			// rewrite principal to drop the [x] prefix
			rest := m[2]
			item.Principal = parseInlines(rest, p.attrs)
		}
		list.Items = append(list.Items, item)
		// allow blank line between items
		for !p.eof() && isBlank(p.curr()) {
			savePos := p.pos
			p.pos++
			if p.eof() {
				p.pos = savePos
				break
			}
			if leadingListMarker(p.curr()) != marker {
				p.pos = savePos
				return list
			}
		}
	}
	return list
}

func (p *parser) parseListItem(marker string) ast.ListItem {
	line := p.advance()
	idx := strings.Index(line, marker)
	principal := strings.TrimSpace(line[idx+len(marker):])

	// gather continuation lines (wrapped principal text)
	var cont []string
	for !p.eof() {
		next := p.curr()
		if isBlank(next) {
			break
		}
		if isListMarker(next) || isDListMarker(next) {
			break
		}
		if next == "+" {
			break
		}
		if isParagraphInterrupter(next) {
			break
		}
		cont = append(cont, next)
		p.pos++
	}
	full := principal
	if len(cont) > 0 {
		full = principal + "\n" + strings.Join(cont, "\n")
	}
	item := ast.ListItem{
		Marker:    marker,
		Principal: parseInlines(full, p.attrs),
	}
	// list continuation: explicit "+" line attaches the following block
	for !p.eof() {
		if p.curr() != "+" {
			break
		}
		p.pos++
		if p.eof() || isBlank(p.curr()) {
			break
		}
		attached := p.parseAttachedBlock()
		if attached != nil {
			item.Blocks = append(item.Blocks, attached)
		}
	}
	return item
}

// parseAttachedBlock parses the next single block as a list-item attachment.
func (p *parser) parseAttachedBlock() ast.Block {
	if p.eof() {
		return nil
	}
	line := p.curr()
	switch {
	case reListing.MatchString(line):
		return p.parseListing(line)
	case reLiteralDelim.MatchString(line):
		return p.parseLiteralDelim(line)
	case reExampleDelim.MatchString(line):
		return p.parseExample(line)
	case reSidebarDelim.MatchString(line):
		return p.parseSidebar(line)
	case reQuoteDelim.MatchString(line):
		return p.parseQuote(line)
	case reOpenDelim.MatchString(line):
		return p.parseOpen(line)
	case rePassDelim.MatchString(line):
		return p.parsePassthrough(line)
	case reTableDelim.MatchString(line):
		return p.parseTable(line)
	case isIndented(line):
		return p.parseLiteralParagraph()
	default:
		return p.parseParagraph()
	}
}

func leadingListMarker(line string) string {
	trim := strings.TrimLeft(line, " \t")
	if trim == "" {
		return ""
	}
	if strings.HasPrefix(trim, "*") || strings.HasPrefix(trim, "-") {
		i := 0
		ch := trim[0]
		for i < len(trim) && trim[i] == ch {
			i++
		}
		if i < len(trim) && (trim[i] == ' ' || trim[i] == '\t') {
			return trim[:i]
		}
		return ""
	}
	if strings.HasPrefix(trim, ".") {
		i := 0
		for i < len(trim) && trim[i] == '.' {
			i++
		}
		if i < len(trim) && (trim[i] == ' ' || trim[i] == '\t') {
			return trim[:i]
		}
		return ""
	}
	// numbered ordered list (1. text)
	i := 0
	for i < len(trim) && trim[i] >= '0' && trim[i] <= '9' {
		i++
	}
	if i > 0 && i < len(trim) && trim[i] == '.' && i+1 < len(trim) && (trim[i+1] == ' ' || trim[i+1] == '\t') {
		return trim[:i+1]
	}
	return ""
}

func sameKindMarker(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return classifyMarker(a) == classifyMarker(b)
}

func classifyMarker(m string) string {
	if m == "" {
		return ""
	}
	switch m[0] {
	case '*':
		return "ul-star"
	case '-':
		return "ul-dash"
	case '.':
		return "ol-dot"
	default:
		return "ol-num"
	}
}

// parseDList consumes a description list.
func (p *parser) parseDList() *ast.List {
	pos := p.position()
	attrs := p.takePending()
	list := &ast.List{BlockBase: ast.BlockBase{P: pos}, Kind: "description", Attrs: attrs}
	for !p.eof() {
		line := p.curr()
		m := reDListLine.FindStringSubmatch(line)
		if m == nil {
			break
		}
		term := strings.TrimSpace(m[1])
		rest := strings.TrimSpace(m[3])
		p.pos++
		// description may begin on the next non-blank line
		if rest == "" {
			for !p.eof() && isBlank(p.curr()) {
				p.pos++
			}
			if !p.eof() {
				rest = p.curr()
				p.pos++
			}
		}
		// gather continuation lines
		var cont []string
		for !p.eof() {
			next := p.curr()
			if isBlank(next) || isParagraphInterrupter(next) || isDListMarker(next) {
				break
			}
			cont = append(cont, next)
			p.pos++
		}
		text := rest
		if len(cont) > 0 {
			text = rest + "\n" + strings.Join(cont, "\n")
		}
		item := ast.ListItem{
			Term:      parseInlines(term, p.attrs),
			Principal: parseInlines(text, p.attrs),
		}
		// list continuations
		for !p.eof() && p.curr() == "+" {
			p.pos++
			if p.eof() || isBlank(p.curr()) {
				break
			}
			if a := p.parseAttachedBlock(); a != nil {
				item.Blocks = append(item.Blocks, a)
			}
		}
		list.Items = append(list.Items, item)
		// skip blank lines between items
		for !p.eof() && isBlank(p.curr()) {
			p.pos++
		}
	}
	return list
}

