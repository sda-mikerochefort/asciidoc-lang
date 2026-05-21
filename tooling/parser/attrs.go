package parser

import (
	"strings"
	"unicode"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
)

// parseAttrlist parses the contents found between the square brackets of a
// boxed attrlist (e.g. `[role,id="foo",align=center,%collapsible]`).
//
// The grammar implemented here follows the rules captured in
// spec/sdrs/sdr-002-block-attrlist-parsing.adoc and
// spec/sdrs/sdr-006-positional-attribute-mapping.adoc: positional and named
// entries may be intermixed, named entries do not consume positional slots,
// and the first positional value may carry shorthand notation
// (style#id.role%option).
func parseAttrlist(src string) ast.Attributes {
	attrs := ast.Attributes{Named: map[string]string{}}
	if strings.TrimSpace(src) == "" {
		return attrs
	}

	entries := splitAttrlist(src)
	first := true
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			first = false
			continue
		}
		if k, v, ok := splitNamed(entry); ok {
			attrs.Named[k] = v
			continue
		}
		// positional value
		val := unquote(entry)
		if first {
			parseFirstPositional(val, &attrs)
			first = false
		}
		attrs.Positional = append(attrs.Positional, val)
	}
	// Promote well-known shorthand named attributes to dedicated fields.
	if id, ok := attrs.Named["id"]; ok && attrs.ID == "" {
		attrs.ID = id
	}
	if role, ok := attrs.Named["role"]; ok {
		for _, r := range strings.Fields(role) {
			attrs.Roles = appendUnique(attrs.Roles, r)
		}
	}
	if opt, ok := attrs.Named["opts"]; ok {
		for _, o := range splitOptions(opt) {
			attrs.Options = appendUnique(attrs.Options, o)
		}
	}
	if opt, ok := attrs.Named["options"]; ok {
		for _, o := range splitOptions(opt) {
			attrs.Options = appendUnique(attrs.Options, o)
		}
	}
	return attrs
}

func splitOptions(s string) []string {
	s = strings.ReplaceAll(s, ";", ",")
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func appendUnique(dst []string, v string) []string {
	for _, x := range dst {
		if x == v {
			return dst
		}
	}
	return append(dst, v)
}

// splitAttrlist splits the attrlist string on commas while honoring quoted
// values so that commas inside `"..."` are not treated as separators.
func splitAttrlist(s string) []string {
	var parts []string
	var b strings.Builder
	inQuote := false
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQuote:
			if c == '\\' && i+1 < len(s) {
				b.WriteByte(c)
				b.WriteByte(s[i+1])
				i++
				continue
			}
			b.WriteByte(c)
			if c == quote {
				inQuote = false
			}
		case c == '"' || c == '\'':
			inQuote = true
			quote = c
			b.WriteByte(c)
		case c == ',':
			parts = append(parts, b.String())
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	parts = append(parts, b.String())
	return parts
}

// splitNamed detects whether the entry takes the form `name=value`. It
// rejects spurious matches where the `=` falls inside the leading shorthand
// segment (e.g. `[%opt,key=val]`).
func splitNamed(entry string) (string, string, bool) {
	idx := -1
	depth := 0
	for i := 0; i < len(entry); i++ {
		switch entry[i] {
		case '"', '\'':
			// skip over quoted region
			q := entry[i]
			for i++; i < len(entry); i++ {
				if entry[i] == '\\' && i+1 < len(entry) {
					i++
					continue
				}
				if entry[i] == q {
					break
				}
			}
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case '=':
			if depth == 0 {
				idx = i
			}
		}
		if idx != -1 {
			break
		}
	}
	if idx <= 0 {
		return "", "", false
	}
	name := strings.TrimSpace(entry[:idx])
	if !validAttrName(name) {
		return "", "", false
	}
	value := unquote(strings.TrimSpace(entry[idx+1:]))
	return name, value, true
}

func validAttrName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case unicode.IsLetter(r) || r == '_':
			// ok
		case i > 0 && (unicode.IsDigit(r) || r == '-'):
			// ok
		default:
			return false
		}
	}
	return true
}

func unquote(s string) string {
	if len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
			inner := s[1 : len(s)-1]
			return strings.ReplaceAll(inner, "\\"+string(first), string(first))
		}
	}
	return s
}

// parseFirstPositional pulls the id (`#id`), roles (`.role`), and options
// (`%opt`) shorthand markers out of the first positional value. The remaining
// text (with shorthand stripped) becomes the block style.
func parseFirstPositional(s string, into *ast.Attributes) {
	if s == "" {
		return
	}
	var style strings.Builder
	i := 0
	for i < len(s) {
		c := s[i]
		switch c {
		case '#':
			j := scanShortIdent(s, i+1)
			if j > i+1 {
				if into.ID == "" {
					into.ID = s[i+1 : j]
				}
				i = j
				continue
			}
		case '.':
			j := scanShortIdent(s, i+1)
			if j > i+1 {
				into.Roles = appendUnique(into.Roles, s[i+1:j])
				i = j
				continue
			}
		case '%':
			j := scanShortIdent(s, i+1)
			if j > i+1 {
				into.Options = appendUnique(into.Options, s[i+1:j])
				i = j
				continue
			}
		}
		style.WriteByte(c)
		i++
	}
	into.Style = strings.TrimSpace(style.String())
}

func scanShortIdent(s string, start int) int {
	i := start
	for i < len(s) {
		c := s[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
		case c == '_' || c == '-':
		default:
			return i
		}
		i++
	}
	return i
}
