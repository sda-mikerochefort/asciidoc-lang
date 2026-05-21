// Package validator collects diagnostics produced while parsing or post-
// processing an AsciiDoc document. The diagnostic format is designed to be
// readable in a terminal and parseable by tooling that expects gcc-style
// `file:line:col: severity: message` output.
package validator

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
)

// Severity classifies a diagnostic.
type Severity int

const (
	SeverityWarning Severity = iota
	SeverityError
)

func (s Severity) String() string {
	switch s {
	case SeverityError:
		return "error"
	default:
		return "warning"
	}
}

// Diagnostic is a single issue surfaced by the parser or a validation pass.
type Diagnostic struct {
	Position ast.Position
	Severity Severity
	Code     string // short stable code, e.g. "unclosed-block"
	Message  string
	Hint     string // optional remediation hint
	Snippet  string // optional source excerpt
}

// Report is the accumulated set of diagnostics for one input file.
type Report struct {
	File    string
	Source  []string // source lines, used to render snippets
	entries []Diagnostic
}

// NewReport returns an empty report bound to the given file/source.
func NewReport(file string, source []string) *Report {
	return &Report{File: file, Source: source}
}

// Add appends a diagnostic to the report.
func (r *Report) Add(d Diagnostic) {
	if d.Position.File == "" {
		d.Position.File = r.File
	}
	if d.Snippet == "" && d.Position.Line > 0 && d.Position.Line <= len(r.Source) {
		d.Snippet = r.Source[d.Position.Line-1]
	}
	r.entries = append(r.entries, d)
}

// Error is a shortcut for adding an error-level diagnostic.
func (r *Report) Error(pos ast.Position, code, msg string) {
	r.Add(Diagnostic{Position: pos, Severity: SeverityError, Code: code, Message: msg})
}

// Warn is a shortcut for adding a warning-level diagnostic.
func (r *Report) Warn(pos ast.Position, code, msg string) {
	r.Add(Diagnostic{Position: pos, Severity: SeverityWarning, Code: code, Message: msg})
}

// Hint attaches a remediation hint to the most recent diagnostic.
func (r *Report) Hint(text string) {
	if n := len(r.entries); n > 0 {
		r.entries[n-1].Hint = text
	}
}

// Entries returns the diagnostics in source order.
func (r *Report) Entries() []Diagnostic {
	out := make([]Diagnostic, len(r.entries))
	copy(out, r.entries)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Position.Line == out[j].Position.Line {
			return out[i].Position.Col < out[j].Position.Col
		}
		return out[i].Position.Line < out[j].Position.Line
	})
	return out
}

// HasErrors reports whether the report contains any error-level entries.
func (r *Report) HasErrors() bool {
	for _, d := range r.entries {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Counts returns the number of (errors, warnings) collected.
func (r *Report) Counts() (errors int, warnings int) {
	for _, d := range r.entries {
		if d.Severity == SeverityError {
			errors++
		} else {
			warnings++
		}
	}
	return
}

// Render writes the diagnostics to w in a human-readable form.
func (r *Report) Render(w io.Writer) {
	for _, d := range r.Entries() {
		loc := r.File
		if loc == "" {
			loc = "<stdin>"
		}
		if d.Position.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, d.Position.Line)
			if d.Position.Col > 0 {
				loc = fmt.Sprintf("%s:%d", loc, d.Position.Col)
			}
		}
		fmt.Fprintf(w, "%s: %s [%s]: %s\n", loc, d.Severity, d.Code, d.Message)
		if d.Snippet != "" {
			fmt.Fprintf(w, "    | %s\n", strings.TrimRight(d.Snippet, "\r"))
			if d.Position.Col > 0 {
				fmt.Fprintf(w, "    | %s^\n", strings.Repeat(" ", d.Position.Col-1))
			}
		}
		if d.Hint != "" {
			fmt.Fprintf(w, "    = hint: %s\n", d.Hint)
		}
	}
}

// PostValidate runs structural checks against the parsed document and adds
// any findings to the report.
func PostValidate(doc *ast.Document, r *Report) {
	if doc == nil {
		return
	}
	ids := map[string]ast.Position{}
	xrefs := map[string]ast.Position{}

	var visit func(blocks []ast.Block, parentLevel int)
	visit = func(blocks []ast.Block, parentLevel int) {
		for _, b := range blocks {
			switch n := b.(type) {
			case *ast.Section:
				if n.Level > parentLevel+1 {
					r.Warn(n.Pos(), "section-level-skipped",
						fmt.Sprintf("section level jumps from %d to %d; intermediate level(s) skipped",
							parentLevel, n.Level))
					r.Hint("AsciiDoc requires section levels to increase by exactly 1.")
				}
				if n.ID != "" {
					recordID(ids, n.ID, n.Pos(), r)
				}
				collectXRefs(n.Title, n.Pos(), xrefs)
				visit(n.Blocks, n.Level)
			case *ast.Paragraph:
				if n.Attrs.ID != "" {
					recordID(ids, n.Attrs.ID, n.Pos(), r)
				}
				collectXRefs(n.Inlines, n.Pos(), xrefs)
			case *ast.Example:
				if n.Attrs.ID != "" {
					recordID(ids, n.Attrs.ID, n.Pos(), r)
				}
				visit(n.Blocks, parentLevel)
			case *ast.Sidebar:
				if n.Attrs.ID != "" {
					recordID(ids, n.Attrs.ID, n.Pos(), r)
				}
				visit(n.Blocks, parentLevel)
			case *ast.Quote:
				if n.Attrs.ID != "" {
					recordID(ids, n.Attrs.ID, n.Pos(), r)
				}
				visit(n.Blocks, parentLevel)
			case *ast.Admonition:
				visit(n.Blocks, parentLevel)
			case *ast.Open:
				visit(n.Blocks, parentLevel)
			case *ast.List:
				for _, it := range n.Items {
					collectXRefs(it.Principal, n.Pos(), xrefs)
					visit(it.Blocks, parentLevel)
				}
			case *ast.ImageBlock:
				if n.Target == "" {
					r.Error(n.Pos(), "image-missing-target", "image macro requires a non-empty target")
				}
			}
		}
	}
	visit(doc.Blocks, 0)

	for target, pos := range xrefs {
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			if _, ok := ids[target]; !ok {
				r.Warn(pos, "unresolved-xref", fmt.Sprintf("cross-reference to unknown id %q", target))
				r.Hint("Define an id with [#id] or [[id]] on a target block.")
			}
		}
	}
}

func recordID(ids map[string]ast.Position, id string, pos ast.Position, r *Report) {
	if prev, ok := ids[id]; ok {
		r.Warn(pos, "duplicate-id",
			fmt.Sprintf("id %q already declared at line %d", id, prev.Line))
		return
	}
	ids[id] = pos
}

func collectXRefs(inlines []ast.Inline, pos ast.Position, into map[string]ast.Position) {
	for _, i := range inlines {
		switch v := i.(type) {
		case *ast.XRef:
			into[v.Target] = pos
		case *ast.Span:
			collectXRefs(v.Children, pos, into)
		case *ast.Strong:
			collectXRefs(v.Children, pos, into)
		case *ast.Emphasis:
			collectXRefs(v.Children, pos, into)
		case *ast.Mono:
			collectXRefs(v.Children, pos, into)
		case *ast.Highlight:
			collectXRefs(v.Children, pos, into)
		case *ast.Superscript:
			collectXRefs(v.Children, pos, into)
		case *ast.Subscript:
			collectXRefs(v.Children, pos, into)
		case *ast.Link:
			collectXRefs(v.Text, pos, into)
		}
	}
}
