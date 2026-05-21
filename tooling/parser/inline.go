package parser

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
)

// parseInlines is the entry point for inline parsing. The input is the text
// of one or more lines that already belong to a single block (joined with
// newlines preserved). The returned slice of inline nodes captures all
// recognized constrained/unconstrained markup, macros, and substitutions.
//
// The implementation favors readability over speed. It is a recursive-descent
// scanner that, on every iteration, attempts to match the markup rules in
// priority order; if none match, the leading character is consumed as plain
// text and merged with the surrounding Text node.
func parseInlines(src string, attrs map[string]string) []ast.Inline {
	p := &inlineParser{src: src, attrs: attrs}
	return p.parseUntil(-1)
}

type inlineParser struct {
	src   string
	pos   int
	attrs map[string]string
}

// parseUntil scans until the end of the source or until it encounters the
// given closing byte at depth 0 (used by recursive descent for [.role]#...#
// spans and similar constructs).
func (p *inlineParser) parseUntil(stop int) []ast.Inline {
	var out []ast.Inline
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			out = append(out, &ast.Text{Value: applyTextSubs(buf.String())})
			buf.Reset()
		}
	}

	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if stop >= 0 && int(c) == stop {
			return out
		}

		// Backslash escape: skip the next byte verbatim (one byte, even if
		// the next code point is multi-byte we still preserve it correctly
		// by appending the trailing runes after the buffer was flushed).
		if c == '\\' && p.pos+1 < len(p.src) {
			next := p.src[p.pos+1]
			if isReservedMark(next) {
				buf.WriteByte(next)
				p.pos += 2
				continue
			}
		}

		if c == '\n' {
			// Hard line break: trailing " +" immediately before the newline.
			if hbBuf := buf.String(); strings.HasSuffix(hbBuf, " +") {
				trimmed := strings.TrimSuffix(hbBuf, " +")
				buf.Reset()
				buf.WriteString(trimmed)
				flush()
				out = append(out, &ast.LineBreak{})
				p.pos++
				continue
			}
			buf.WriteByte('\n')
			p.pos++
			continue
		}

		if node, ok := p.tryMatch(); ok {
			flush()
			out = append(out, node...)
			continue
		}

		// default: append byte by byte (UTF-8 safe since we copy raw bytes)
		buf.WriteByte(c)
		p.pos++
	}
	flush()
	return out
}

// tryMatch tries each markup rule in priority order. It returns the matched
// inline nodes (often one) and advances the cursor on success.
func (p *inlineParser) tryMatch() ([]ast.Inline, bool) {
	c := p.src[p.pos]
	switch c {
	case '{':
		if n, ok := p.matchAttrRef(); ok {
			return []ast.Inline{n}, true
		}
	case '`':
		if n, ok := p.matchConstrained('`', func(children []ast.Inline) ast.Inline {
			return &ast.Mono{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
	case '*':
		if n, ok := p.matchDoubled('*', func(children []ast.Inline) ast.Inline {
			return &ast.Strong{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
		if n, ok := p.matchConstrained('*', func(children []ast.Inline) ast.Inline {
			return &ast.Strong{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
	case '_':
		if n, ok := p.matchDoubled('_', func(children []ast.Inline) ast.Inline {
			return &ast.Emphasis{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
		if n, ok := p.matchConstrained('_', func(children []ast.Inline) ast.Inline {
			return &ast.Emphasis{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
	case '#':
		if n, ok := p.matchConstrained('#', func(children []ast.Inline) ast.Inline {
			return &ast.Highlight{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
	case '^':
		if n, ok := p.matchUnconstrained('^', func(children []ast.Inline) ast.Inline {
			return &ast.Superscript{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
	case '~':
		if n, ok := p.matchUnconstrained('~', func(children []ast.Inline) ast.Inline {
			return &ast.Subscript{Children: children}
		}); ok {
			return []ast.Inline{n}, true
		}
	case '<':
		if n, ok := p.matchXRef(); ok {
			return []ast.Inline{n}, true
		}
	case '[':
		if n, ok := p.matchInlineAnchor(); ok {
			return []ast.Inline{n}, true
		}
		if n, ok := p.matchAttributedSpan(); ok {
			return []ast.Inline{n}, true
		}
	case '+':
		if n, ok := p.matchInlinePassthrough(); ok {
			return []ast.Inline{n}, true
		}
	case '&':
		if n, ok := p.matchEntity(); ok {
			return []ast.Inline{n}, true
		}
	case 'h', 'H', 'f', 'F', 'm', 'i', 'l', 'x', 'k', 'b':
		if n, ok := p.matchMacroOrAutolink(); ok {
			return []ast.Inline{n}, true
		}
	}
	return nil, false
}

// matchConstrained matches text bounded by a single occurrence of `mark` on
// each side with the constrained-markup boundary rules: the opening mark must
// not be preceded by an alphanumeric and the closing mark must not be
// followed by an alphanumeric.
func (p *inlineParser) matchConstrained(mark byte, build func([]ast.Inline) ast.Inline) (ast.Inline, bool) {
	if p.pos+1 >= len(p.src) {
		return nil, false
	}
	if !leftBoundary(p.src, p.pos) {
		return nil, false
	}
	// Disallow opening mark followed by space or another mark
	if p.src[p.pos+1] == mark || p.src[p.pos+1] == ' ' || p.src[p.pos+1] == '\t' {
		return nil, false
	}
	end := findClosing(p.src, p.pos+1, mark, false)
	if end < 0 {
		return nil, false
	}
	if end+1 < len(p.src) && isWordRune(rune(p.src[end+1])) {
		return nil, false
	}
	if p.src[end-1] == ' ' || p.src[end-1] == '\t' {
		return nil, false
	}
	inner := p.src[p.pos+1 : end]
	p.pos = end + 1
	child := parseInlines(inner, p.attrs)
	return build(child), true
}

// matchDoubled matches `**...**` style unconstrained markup.
func (p *inlineParser) matchDoubled(mark byte, build func([]ast.Inline) ast.Inline) (ast.Inline, bool) {
	if p.pos+1 >= len(p.src) || p.src[p.pos+1] != mark {
		return nil, false
	}
	end := strings.Index(p.src[p.pos+2:], string([]byte{mark, mark}))
	if end < 0 {
		return nil, false
	}
	end += p.pos + 2
	inner := p.src[p.pos+2 : end]
	if inner == "" {
		return nil, false
	}
	p.pos = end + 2
	return build(parseInlines(inner, p.attrs)), true
}

// matchUnconstrained matches a constrained-looking pair (`^...^`, `~...~`)
// that lacks the surrounding word-boundary checks.
func (p *inlineParser) matchUnconstrained(mark byte, build func([]ast.Inline) ast.Inline) (ast.Inline, bool) {
	end := strings.IndexByte(p.src[p.pos+1:], mark)
	if end < 0 {
		return nil, false
	}
	end += p.pos + 1
	inner := p.src[p.pos+1 : end]
	if inner == "" || strings.ContainsAny(inner, " \t\n") {
		return nil, false
	}
	p.pos = end + 1
	return build(parseInlines(inner, p.attrs)), true
}

// matchAttrRef matches `{name}` and substitutes a known attribute value;
// otherwise emits an AttributeRef node so the converter preserves it.
func (p *inlineParser) matchAttrRef() (ast.Inline, bool) {
	end := strings.IndexByte(p.src[p.pos+1:], '}')
	if end < 0 {
		return nil, false
	}
	end += p.pos + 1
	name := p.src[p.pos+1 : end]
	if !validAttrName(name) {
		return nil, false
	}
	p.pos = end + 1
	if v, ok := p.attrs[name]; ok {
		// Re-run inline parsing on the substituted value to honor nested
		// markup, but guard against infinite recursion by replacing the
		// attribute table with a copy that omits the just-resolved name.
		guard := make(map[string]string, len(p.attrs))
		for k, val := range p.attrs {
			if k != name {
				guard[k] = val
			}
		}
		nested := parseInlines(v, guard)
		if len(nested) == 1 {
			return nested[0], true
		}
		return &ast.Span{Children: nested}, true
	}
	return &ast.AttributeRef{Name: name}, true
}

// matchXRef matches `<<target,text>>` cross references.
func (p *inlineParser) matchXRef() (ast.Inline, bool) {
	if p.pos+1 >= len(p.src) || p.src[p.pos+1] != '<' {
		return nil, false
	}
	end := strings.Index(p.src[p.pos+2:], ">>")
	if end < 0 {
		return nil, false
	}
	end += p.pos + 2
	body := p.src[p.pos+2 : end]
	if body == "" {
		return nil, false
	}
	target := body
	var label string
	if comma := strings.Index(body, ","); comma >= 0 {
		target = strings.TrimSpace(body[:comma])
		label = strings.TrimSpace(body[comma+1:])
	}
	p.pos = end + 2
	var text []ast.Inline
	if label != "" {
		text = parseInlines(label, p.attrs)
	}
	return &ast.XRef{Target: target, Text: text}, true
}

// matchInlineAnchor matches `[[id]]` and `[[id,reftext]]`.
func (p *inlineParser) matchInlineAnchor() (ast.Inline, bool) {
	if p.pos+1 >= len(p.src) || p.src[p.pos+1] != '[' {
		return nil, false
	}
	end := strings.Index(p.src[p.pos+2:], "]]")
	if end < 0 {
		return nil, false
	}
	end += p.pos + 2
	body := p.src[p.pos+2 : end]
	parts := strings.SplitN(body, ",", 2)
	id := strings.TrimSpace(parts[0])
	if id == "" || !validAttrName(id) {
		return nil, false
	}
	reftext := ""
	if len(parts) == 2 {
		reftext = strings.TrimSpace(parts[1])
	}
	p.pos = end + 2
	return &ast.Anchor{ID: id, Reftext: reftext}, true
}

// matchAttributedSpan matches `[.role#id]#text#`.
func (p *inlineParser) matchAttributedSpan() (ast.Inline, bool) {
	end := strings.IndexByte(p.src[p.pos+1:], ']')
	if end < 0 {
		return nil, false
	}
	end += p.pos + 1
	if end+1 >= len(p.src) || p.src[end+1] != '#' {
		return nil, false
	}
	attrText := p.src[p.pos+1 : end]
	attrs := parseAttrlist(attrText)
	// Span markup should be the only thing inside the brackets - require
	// that the attrlist did not produce a meaningful style or positional
	// value (those forms belong to other constructs).
	closeStart := end + 2
	closeIdx := strings.IndexByte(p.src[closeStart:], '#')
	if closeIdx < 0 {
		return nil, false
	}
	closeIdx += closeStart
	inner := p.src[closeStart:closeIdx]
	p.pos = closeIdx + 1
	return &ast.Span{ID: attrs.ID, Roles: attrs.Roles, Children: parseInlines(inner, p.attrs)}, true
}

// matchInlinePassthrough matches `+pass+` and `+++pass+++` style spans.
func (p *inlineParser) matchInlinePassthrough() (ast.Inline, bool) {
	if strings.HasPrefix(p.src[p.pos:], "+++") {
		end := strings.Index(p.src[p.pos+3:], "+++")
		if end < 0 {
			return nil, false
		}
		end += p.pos + 3
		content := p.src[p.pos+3 : end]
		p.pos = end + 3
		return &ast.RawInline{Content: content}, true
	}
	// Single `+` constrained
	if p.pos+1 < len(p.src) && p.src[p.pos+1] == '+' {
		// `++text++`
		end := strings.Index(p.src[p.pos+2:], "++")
		if end < 0 {
			return nil, false
		}
		end += p.pos + 2
		content := p.src[p.pos+2 : end]
		p.pos = end + 2
		return &ast.RawInline{Content: content}, true
	}
	if !leftBoundary(p.src, p.pos) {
		return nil, false
	}
	if p.pos+1 >= len(p.src) {
		return nil, false
	}
	end := strings.IndexByte(p.src[p.pos+1:], '+')
	if end < 0 {
		return nil, false
	}
	end += p.pos + 1
	if end+1 < len(p.src) && isWordRune(rune(p.src[end+1])) {
		return nil, false
	}
	content := p.src[p.pos+1 : end]
	if content == "" || strings.ContainsAny(content, "\n") {
		return nil, false
	}
	p.pos = end + 1
	return &ast.RawInline{Content: escapeHTML(content)}, true
}

// matchEntity matches a named or numeric HTML entity reference. AsciiDoc
// treats these as ordinary character references and passes them through.
func (p *inlineParser) matchEntity() (ast.Inline, bool) {
	rest := p.src[p.pos+1:]
	if len(rest) < 2 {
		return nil, false
	}
	end := -1
	if rest[0] == '#' {
		// numeric: &#NN; or &#xNN;
		for i := 1; i < len(rest); i++ {
			c := rest[i]
			if c == ';' {
				end = i
				break
			}
			if !(c == 'x' || c == 'X' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return nil, false
			}
		}
	} else {
		for i := 0; i < len(rest); i++ {
			c := rest[i]
			if c == ';' {
				end = i
				break
			}
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
				return nil, false
			}
		}
	}
	if end < 1 {
		return nil, false
	}
	raw := p.src[p.pos : p.pos+end+2] // include & and ;
	p.pos += end + 2
	return &ast.Entity{Raw: raw}, true
}

// matchMacroOrAutolink covers the inline macro forms supported by this
// processor: `link:`, `mailto:`, `image:`, `xref:`, `footnote:`, `kbd:`,
// `btn:`, and bare URL autolinks (http(s)://...).
func (p *inlineParser) matchMacroOrAutolink() (ast.Inline, bool) {
	rest := p.src[p.pos:]
	// autolinks first - they are unambiguous on their own.
	if strings.HasPrefix(rest, "http://") || strings.HasPrefix(rest, "https://") {
		return p.matchAutolink(rest)
	}
	if strings.HasPrefix(rest, "mailto:") || strings.HasPrefix(rest, "link:") ||
		strings.HasPrefix(rest, "image:") || strings.HasPrefix(rest, "xref:") ||
		strings.HasPrefix(rest, "footnote:") || strings.HasPrefix(rest, "kbd:") ||
		strings.HasPrefix(rest, "btn:") {
		return p.matchInlineMacro(rest)
	}
	return nil, false
}

func (p *inlineParser) matchAutolink(rest string) (ast.Inline, bool) {
	// Find URL end: stop at whitespace or closing punctuation.
	end := 0
	for end < len(rest) {
		c := rest[end]
		if c == ' ' || c == '\t' || c == '\n' || c == '"' || c == '<' || c == '>' || c == '[' {
			break
		}
		end++
	}
	// Trim trailing punctuation that is unlikely to belong to the URL.
	for end > 0 && strings.ContainsRune(",.;:!?)\"", rune(rest[end-1])) {
		end--
	}
	if end == 0 {
		return nil, false
	}
	// If followed by `[label]`, treat it as a link macro shorthand.
	if end < len(rest) && rest[end] == '[' {
		close := strings.IndexByte(rest[end+1:], ']')
		if close >= 0 {
			label := rest[end+1 : end+1+close]
			url := rest[:end]
			p.pos += end + 2 + close
			text, win := splitLinkAttrs(label)
			return &ast.Link{URL: url, Text: text, Window: win}, true
		}
	}
	url := rest[:end]
	p.pos += end
	return &ast.Link{URL: url, Text: []ast.Inline{&ast.Text{Value: url}}}, true
}

func (p *inlineParser) matchInlineMacro(rest string) (ast.Inline, bool) {
	colon := strings.IndexByte(rest, ':')
	if colon < 0 {
		return nil, false
	}
	name := rest[:colon]
	body := rest[colon+1:]
	// Find target (up to '[')
	open := strings.IndexByte(body, '[')
	if open < 0 {
		return nil, false
	}
	target := body[:open]
	close := findMatchingBracket(body, open)
	if close < 0 {
		return nil, false
	}
	attrText := body[open+1 : close]
	p.pos += colon + 1 + close + 1

	switch name {
	case "link", "mailto":
		text, win := splitLinkAttrs(attrText)
		url := target
		if name == "mailto" {
			url = "mailto:" + target
		}
		return &ast.Link{URL: url, Text: text, Window: win}, true
	case "image":
		attrs := parseAttrlist(attrText)
		alt := attrs.Get("alt", 1)
		if alt == "" {
			alt = defaultAltText(target)
		}
		return &ast.InlineImage{Target: target, Alt: alt, Attrs: attrs}, true
	case "xref":
		text := parseInlines(attrText, p.attrs)
		return &ast.XRef{Target: target, Text: text}, true
	case "footnote":
		return &ast.Footnote{ID: target, Text: parseInlines(attrText, p.attrs)}, true
	case "kbd":
		return &ast.Span{Roles: []string{"keyseq"},
			Children: []ast.Inline{&ast.Text{Value: attrText}}}, true
	case "btn":
		return &ast.Span{Roles: []string{"button"},
			Children: []ast.Inline{&ast.Text{Value: attrText}}}, true
	}
	return nil, false
}

// splitLinkAttrs interprets the attrlist of a link macro. The first
// positional value is the link text; the `window` named attribute (or
// shorthand role) controls the target window.
func splitLinkAttrs(s string) ([]ast.Inline, string) {
	attrs := parseAttrlist(s)
	text := attrs.Get("", 1)
	if text == "" && len(attrs.Positional) == 0 && len(attrs.Named) == 0 {
		text = s
	}
	if text == "" {
		text = ""
	}
	window := attrs.Named["window"]
	if window == "" && attrs.HasOption("newwindow") {
		window = "_blank"
	}
	var inlines []ast.Inline
	if text != "" {
		inlines = parseInlines(text, nil)
	}
	return inlines, window
}

func defaultAltText(target string) string {
	// strip directory
	if i := strings.LastIndexAny(target, "/\\"); i >= 0 {
		target = target[i+1:]
	}
	if i := strings.LastIndexByte(target, '.'); i > 0 {
		target = target[:i]
	}
	return target
}

// findMatchingBracket scans from `open` (which holds a '[') and returns the
// index of the matching ']', allowing nested square brackets.
func findMatchingBracket(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// findClosing locates the closing mark for a constrained-markup span,
// honoring nested brackets and skipping over escaped characters. The
// `allowSpacePrefix` parameter is currently unused but kept for future
// extension when we add inline passthroughs that may start with a space.
func findClosing(s string, start int, mark byte, allowSpacePrefix bool) int {
	for i := start; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if c == '\n' {
			// constrained markup must not span empty lines; but a single
			// newline is allowed since paragraphs preserve them.
			if i+1 < len(s) && s[i+1] == '\n' {
				return -1
			}
		}
		if c == mark {
			return i
		}
	}
	return -1
}

// leftBoundary reports whether the character to the left of pos satisfies the
// left-side boundary rule for constrained markup: start of input, whitespace,
// or a non-word character.
func leftBoundary(src string, pos int) bool {
	if pos == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(src[:pos])
	return !isWordRune(r)
}

func isWordRune(r rune) bool {
	if r == '_' {
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isReservedMark(b byte) bool {
	switch b {
	case '\\', '`', '_', '*', '#', '~', '^', ':', '[', '<', '(', '{', '+':
		return true
	}
	return false
}

// applyTextSubs performs the text-level substitutions that are normally
// applied after inline parsing: smart punctuation, dashes/arrows, and
// hard-line-break detection. The implementation favors safety over
// completeness - only unambiguous transformations are applied.
func applyTextSubs(s string) string {
	if s == "" {
		return s
	}
	// Replace " -- " with em-dash (typographic substitution).
	s = strings.ReplaceAll(s, " -- ", " — ")
	// Replace standalone "--" with em-dash when not at line boundaries; only
	// applied when surrounded by word characters to avoid breaking horizontal
	// rules elsewhere.
	// (Skipped for safety; AsciiDoc requires the spaced variant for em-dash.)
	// Replace "...". This is the only ellipsis substitution that is widely
	// accepted; the dotted form is unambiguous when not part of a URL.
	s = strings.ReplaceAll(s, "...", "…")
	// Arrow replacements.
	s = strings.ReplaceAll(s, "->", "→")
	s = strings.ReplaceAll(s, "=>", "⇒")
	s = strings.ReplaceAll(s, "<-", "←")
	s = strings.ReplaceAll(s, "<=", "⇐")
	// (c), (r), (tm)
	s = strings.ReplaceAll(s, "(C)", "©")
	s = strings.ReplaceAll(s, "(R)", "®")
	s = strings.ReplaceAll(s, "(TM)", "™")
	return s
}

// escapeHTML is shared with the HTML converter but defined here too so the
// inline parser can normalize raw passthrough text without taking a cyclic
// dependency on the html package.
func escapeHTML(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
