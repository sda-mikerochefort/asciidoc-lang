// Package html converts a parsed [ast.Document] into a self-contained,
// modern HTML5 document. The output follows the conventions used by
// Asciidoctor's html5 backend (CSS class names such as `sect1`, `paragraph`,
// `listingblock`, etc.) so existing stylesheets continue to apply.
package html

import (
	"fmt"
	"html"
	"io"
	"sort"
	"strings"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
)

// Options controls HTML rendering behavior.
type Options struct {
	// Standalone wraps the document body in <!DOCTYPE html><html>...</html>.
	Standalone bool
	// EmbeddedCSS, when non-empty in standalone mode, is inlined into a
	// <style> tag in the <head>. When empty a small default stylesheet is
	// used so the output is presentable without external assets.
	EmbeddedCSS string
	// Lang sets the lang attribute on <html> (defaults to "en").
	Lang string
}

// Render writes an HTML5 document to w.
func Render(w io.Writer, doc *ast.Document, opts Options) error {
	if opts.Lang == "" {
		opts.Lang = "en"
	}
	r := &renderer{w: w, doc: doc, opts: opts}
	if opts.Standalone {
		r.writeHeader()
	}
	r.writeBody(doc)
	if opts.Standalone {
		r.writeFooter()
	}
	return r.err
}

type renderer struct {
	w       io.Writer
	doc     *ast.Document
	opts    Options
	err     error
	indent  int
	tocIDs  []tocEntry
	footnotes []footnote
}

type tocEntry struct {
	Level int
	ID    string
	Text  string
}

type footnote struct {
	ID   string
	Text string
}

func (r *renderer) writef(format string, args ...any) {
	if r.err != nil {
		return
	}
	_, r.err = fmt.Fprintf(r.w, format, args...)
}

func (r *renderer) write(s string) {
	if r.err != nil {
		return
	}
	_, r.err = io.WriteString(r.w, s)
}

func (r *renderer) writeHeader() {
	title := inlineToText(r.doc.Title)
	if title == "" {
		title = "Untitled"
	}
	r.writef("<!DOCTYPE html>\n<html lang=%q>\n<head>\n", r.opts.Lang)
	r.write("<meta charset=\"utf-8\">\n")
	r.write("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1.0\">\n")
	if v, ok := r.doc.Attrs["description"]; ok {
		r.writef("<meta name=\"description\" content=%q>\n", v)
	}
	if v, ok := r.doc.Attrs["keywords"]; ok {
		r.writef("<meta name=\"keywords\" content=%q>\n", v)
	}
	for _, a := range r.doc.Authors {
		r.writef("<meta name=\"author\" content=%q>\n", a.FullName())
	}
	if v, ok := r.doc.Attrs["generator"]; ok {
		r.writef("<meta name=\"generator\" content=%q>\n", v)
	} else {
		r.write("<meta name=\"generator\" content=\"asciidoc-lang/tooling\">\n")
	}
	r.writef("<title>%s</title>\n", escape(title))
	r.write("<style>\n")
	if r.opts.EmbeddedCSS != "" {
		r.write(r.opts.EmbeddedCSS)
	} else {
		r.write(defaultCSS)
	}
	r.write("\n</style>\n</head>\n<body class=\"article\">\n")
}

func (r *renderer) writeFooter() {
	r.write("</body>\n</html>\n")
}

func (r *renderer) writeBody(doc *ast.Document) {
	// Header block: title + author/revision.
	if len(doc.Title) > 0 || len(doc.Authors) > 0 {
		r.write("<div id=\"header\">\n")
		if len(doc.Title) > 0 {
			r.write("<h1>")
			r.writeInlines(doc.Title)
			r.write("</h1>\n")
			if doc.Subtitle != "" {
				r.writef("<p class=\"subtitle\">%s</p>\n", escape(doc.Subtitle))
			}
		}
		if len(doc.Authors) > 0 {
			r.write("<div class=\"details\">\n")
			for _, a := range doc.Authors {
				r.write("<span class=\"author\">")
				r.write(escape(a.FullName()))
				if a.Email != "" {
					r.writef(" &lt;<a href=\"mailto:%s\">%s</a>&gt;",
						escapeAttr(a.Email), escape(a.Email))
				}
				r.write("</span>\n")
			}
			if doc.Revision.Number != "" || doc.Revision.Date != "" {
				r.write("<span class=\"revision\">")
				if doc.Revision.Number != "" {
					r.writef("v%s", escape(doc.Revision.Number))
				}
				if doc.Revision.Date != "" {
					if doc.Revision.Number != "" {
						r.write(", ")
					}
					r.write(escape(doc.Revision.Date))
				}
				r.write("</span>\n")
			}
			r.write("</div>\n")
		}
		r.write("</div>\n")
	}
	r.write("<div id=\"content\">\n")
	r.collectTOC(doc.Blocks, 1)
	if _, ok := doc.Attrs["toc"]; ok {
		r.writeTOC()
	}
	for _, b := range doc.Blocks {
		r.writeBlock(b, 1)
	}
	r.writeFootnotes()
	r.write("</div>\n")
}

func (r *renderer) collectTOC(blocks []ast.Block, parentLevel int) {
	for _, b := range blocks {
		if s, ok := b.(*ast.Section); ok {
			r.tocIDs = append(r.tocIDs, tocEntry{Level: s.Level, ID: s.ID, Text: inlineToText(s.Title)})
			r.collectTOC(s.Blocks, s.Level)
		}
	}
}

func (r *renderer) writeTOC() {
	maxLevels := 2
	if v, ok := r.doc.Attrs["toclevels"]; ok {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			maxLevels = n
		}
	}
	title := r.doc.Attrs["toc-title"]
	if title == "" {
		title = "Table of Contents"
	}
	r.write("<div id=\"toc\" class=\"toc\">\n")
	r.writef("<div id=\"toctitle\">%s</div>\n", escape(title))
	r.writeTOCGroup(r.tocIDs, 1, maxLevels)
	r.write("</div>\n")
}

// writeTOCGroup recursively emits one nested <ul> for the given startLevel
// using the bracketed grouping approach: a section header at startLevel owns
// every subsequent header whose level is strictly greater, until another
// header at startLevel is encountered.
func (r *renderer) writeTOCGroup(entries []tocEntry, startLevel, maxLevels int) {
	if startLevel > maxLevels {
		return
	}
	// Group entries: each top-level entry at startLevel and its descendants.
	var groups [][]tocEntry
	for i := 0; i < len(entries); {
		if entries[i].Level != startLevel {
			i++
			continue
		}
		j := i + 1
		for j < len(entries) && entries[j].Level > startLevel {
			j++
		}
		groups = append(groups, entries[i:j])
		i = j
	}
	if len(groups) == 0 {
		return
	}
	r.writef("<ul class=\"sectlevel%d\">\n", startLevel)
	for _, g := range groups {
		r.writef("<li><a href=\"#%s\">%s</a>", escapeAttr(g[0].ID), escape(g[0].Text))
		if len(g) > 1 && startLevel < maxLevels {
			r.write("\n")
			r.writeTOCGroup(g[1:], startLevel+1, maxLevels)
		}
		r.write("</li>\n")
	}
	r.write("</ul>\n")
}

func (r *renderer) writeBlock(b ast.Block, sectLevel int) {
	switch n := b.(type) {
	case *ast.Section:
		r.writeSection(n)
	case *ast.Paragraph:
		r.writeParagraph(n)
	case *ast.Listing:
		r.writeListing(n)
	case *ast.Literal:
		r.writeLiteral(n)
	case *ast.Quote:
		r.writeQuote(n)
	case *ast.Verse:
		r.writeVerse(n)
	case *ast.Example:
		r.writeExample(n)
	case *ast.Sidebar:
		r.writeSidebar(n)
	case *ast.Open:
		r.writeOpen(n)
	case *ast.Passthrough:
		r.writePassthrough(n)
	case *ast.Admonition:
		r.writeAdmonition(n)
	case *ast.List:
		r.writeList(n)
	case *ast.Table:
		r.writeTable(n)
	case *ast.ImageBlock:
		r.writeImageBlock(n)
	case *ast.VideoBlock:
		r.writeVideoBlock(n)
	case *ast.AudioBlock:
		r.writeAudioBlock(n)
	case *ast.TOCMacro:
		r.writeTOC()
	case *ast.ThematicBreak:
		r.write("<hr>\n")
	case *ast.PageBreak:
		r.write("<div style=\"page-break-after: always;\"></div>\n")
	}
}

func (r *renderer) writeSection(s *ast.Section) {
	id := s.ID
	classes := []string{fmt.Sprintf("sect%d", s.Level)}
	if len(s.Attrs.Roles) > 0 {
		classes = append(classes, s.Attrs.Roles...)
	}
	r.writef("<div class=%q>\n", strings.Join(classes, " "))
	level := s.Level + 1
	if level > 6 {
		level = 6
	}
	if id != "" {
		r.writef("<h%d id=%q>", level, escapeAttr(id))
	} else {
		r.writef("<h%d>", level)
	}
	r.writeInlines(s.Title)
	r.writef("</h%d>\n", level)
	r.write("<div class=\"sectionbody\">\n")
	for _, b := range s.Blocks {
		r.writeBlock(b, s.Level+1)
	}
	r.write("</div>\n")
	r.write("</div>\n")
}

func (r *renderer) writeParagraph(p *ast.Paragraph) {
	classes := []string{"paragraph"}
	classes = append(classes, p.Attrs.Roles...)
	if p.Attrs.ID != "" {
		r.writef("<div class=%q id=%q>\n", strings.Join(classes, " "), escapeAttr(p.Attrs.ID))
	} else {
		r.writef("<div class=%q>\n", strings.Join(classes, " "))
	}
	if t := p.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	r.write("<p>")
	r.writeInlines(p.Inlines)
	r.write("</p>\n</div>\n")
}

func (r *renderer) writeListing(l *ast.Listing) {
	classes := []string{"listingblock"}
	classes = append(classes, l.Attrs.Roles...)
	r.writef("<div class=%q>\n", strings.Join(classes, " "))
	if t := l.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	r.write("<div class=\"content\">\n")
	if l.Language != "" {
		r.writef("<pre class=\"highlight\"><code class=\"language-%s\" data-lang=%q>",
			escapeAttr(l.Language), escapeAttr(l.Language))
	} else {
		r.write("<pre>")
	}
	r.write(escape(strings.Join(l.Lines, "\n")))
	if l.Language != "" {
		r.write("</code></pre>\n")
	} else {
		r.write("</pre>\n")
	}
	r.write("</div>\n</div>\n")
}

func (r *renderer) writeLiteral(l *ast.Literal) {
	classes := []string{"literalblock"}
	classes = append(classes, l.Attrs.Roles...)
	r.writef("<div class=%q>\n", strings.Join(classes, " "))
	if t := l.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	r.write("<div class=\"content\">\n<pre>")
	r.write(escape(strings.Join(l.Lines, "\n")))
	r.write("</pre>\n</div>\n</div>\n")
}

func (r *renderer) writeQuote(q *ast.Quote) {
	r.write("<div class=\"quoteblock\">\n")
	if t := q.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	r.write("<blockquote>\n")
	for _, b := range q.Blocks {
		r.writeBlock(b, 0)
	}
	r.write("</blockquote>\n")
	r.writeAttribution(q.Attribution, q.Citation)
	r.write("</div>\n")
}

func (r *renderer) writeVerse(v *ast.Verse) {
	r.write("<div class=\"verseblock\">\n")
	if t := v.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	r.write("<pre class=\"content\">")
	r.write(escape(strings.Join(v.Lines, "\n")))
	r.write("</pre>\n")
	r.writeAttribution(v.Attribution, v.Citation)
	r.write("</div>\n")
}

func (r *renderer) writeAttribution(by, cite string) {
	if by == "" && cite == "" {
		return
	}
	r.write("<div class=\"attribution\">\n&#8212; ")
	r.write(escape(by))
	if cite != "" {
		r.writef("<br>\n<cite>%s</cite>", escape(cite))
	}
	r.write("\n</div>\n")
}

func (r *renderer) writeExample(e *ast.Example) {
	if e.Collapsible {
		r.write("<details")
		if e.Attrs.HasOption("open") {
			r.write(" open")
		}
		r.write(">\n")
		if t := e.Attrs.Title; t != "" {
			r.writef("<summary class=\"title\">%s</summary>\n", escape(t))
		}
		r.write("<div class=\"content\">\n")
		for _, b := range e.Blocks {
			r.writeBlock(b, 0)
		}
		r.write("</div>\n</details>\n")
		return
	}
	r.write("<div class=\"exampleblock\">\n")
	if t := e.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">Example. %s</div>\n", escape(t))
	}
	r.write("<div class=\"content\">\n")
	for _, b := range e.Blocks {
		r.writeBlock(b, 0)
	}
	r.write("</div>\n</div>\n")
}

func (r *renderer) writeSidebar(s *ast.Sidebar) {
	r.write("<div class=\"sidebarblock\">\n<div class=\"content\">\n")
	if t := s.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	for _, b := range s.Blocks {
		r.writeBlock(b, 0)
	}
	r.write("</div>\n</div>\n")
}

func (r *renderer) writeOpen(o *ast.Open) {
	classes := []string{"openblock"}
	classes = append(classes, o.Attrs.Roles...)
	r.writef("<div class=%q>\n<div class=\"content\">\n", strings.Join(classes, " "))
	if t := o.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	for _, b := range o.Blocks {
		r.writeBlock(b, 0)
	}
	r.write("</div>\n</div>\n")
}

func (r *renderer) writePassthrough(p *ast.Passthrough) {
	r.write(strings.Join(p.Lines, "\n"))
	r.write("\n")
}

func (r *renderer) writeAdmonition(a *ast.Admonition) {
	kind := strings.ToLower(a.Kind)
	r.writef("<div class=\"admonitionblock %s\">\n", kind)
	r.write("<table>\n<tr>\n<td class=\"icon\">\n")
	r.writef("<div class=\"title\">%s</div>\n", escape(a.Kind))
	r.write("</td>\n<td class=\"content\">\n")
	if t := a.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	for _, b := range a.Blocks {
		// For inline admonitions wrapping a paragraph, omit the outer
		// <div class="paragraph"> wrapper so the table cell holds the
		// paragraph directly (matches Asciidoctor's output).
		if p, ok := b.(*ast.Paragraph); ok {
			r.write("<p>")
			r.writeInlines(p.Inlines)
			r.write("</p>\n")
			continue
		}
		r.writeBlock(b, 0)
	}
	r.write("</td>\n</tr>\n</table>\n</div>\n")
}

func (r *renderer) writeList(l *ast.List) {
	switch l.Kind {
	case "description":
		r.writeDList(l)
	case "checklist":
		r.writeUList(l, true)
	case "ordered":
		r.writeOList(l)
	default:
		r.writeUList(l, false)
	}
}

func (r *renderer) writeUList(l *ast.List, checklist bool) {
	classes := []string{"ulist"}
	if checklist {
		classes = append(classes, "checklist")
	}
	classes = append(classes, l.Attrs.Roles...)
	r.writef("<div class=%q>\n", strings.Join(classes, " "))
	if t := l.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	if checklist {
		r.write("<ul class=\"checklist\">\n")
	} else {
		r.write("<ul>\n")
	}
	for _, it := range l.Items {
		r.write("<li>\n<p>")
		if it.Checked != nil {
			if *it.Checked {
				r.write("&#10003; ")
			} else {
				r.write("&#10063; ")
			}
		}
		r.writeInlines(it.Principal)
		r.write("</p>\n")
		for _, b := range it.Blocks {
			r.writeBlock(b, 0)
		}
		r.write("</li>\n")
	}
	r.write("</ul>\n</div>\n")
}

func (r *renderer) writeOList(l *ast.List) {
	classes := []string{"olist"}
	classes = append(classes, l.Attrs.Roles...)
	r.writef("<div class=%q>\n", strings.Join(classes, " "))
	if t := l.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	style := l.Attrs.Style
	switch style {
	case "lowerroman":
		r.write("<ol type=\"i\">\n")
	case "upperroman":
		r.write("<ol type=\"I\">\n")
	case "loweralpha":
		r.write("<ol type=\"a\">\n")
	case "upperalpha":
		r.write("<ol type=\"A\">\n")
	default:
		r.write("<ol>\n")
	}
	for _, it := range l.Items {
		r.write("<li>\n<p>")
		r.writeInlines(it.Principal)
		r.write("</p>\n")
		for _, b := range it.Blocks {
			r.writeBlock(b, 0)
		}
		r.write("</li>\n")
	}
	r.write("</ol>\n</div>\n")
}

func (r *renderer) writeDList(l *ast.List) {
	r.write("<div class=\"dlist\">\n")
	if t := l.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">%s</div>\n", escape(t))
	}
	r.write("<dl>\n")
	for _, it := range l.Items {
		r.write("<dt class=\"hdlist1\">")
		r.writeInlines(it.Term)
		r.write("</dt>\n<dd>\n<p>")
		r.writeInlines(it.Principal)
		r.write("</p>\n")
		for _, b := range it.Blocks {
			r.writeBlock(b, 0)
		}
		r.write("</dd>\n")
	}
	r.write("</dl>\n</div>\n")
}

func (r *renderer) writeTable(t *ast.Table) {
	r.write("<table class=\"tableblock frame-all grid-all stretch\">\n")
	if title := t.Attrs.Title; title != "" {
		r.writef("<caption class=\"title\">%s</caption>\n", escape(title))
	}
	if cs, ok := t.Attrs.Named["cols"]; ok {
		r.writef("<colgroup>\n")
		for range strings.Split(cs, ",") {
			r.write("<col>\n")
		}
		r.write("</colgroup>\n")
	}
	rows := t.Rows
	if len(rows) == 0 {
		r.write("</table>\n")
		return
	}
	start := 0
	if t.HasHeader {
		r.write("<thead>\n<tr>\n")
		for _, c := range rows[0].Cells {
			r.write("<th class=\"tableblock halign-left valign-top\">")
			r.writeInlines(c.Inlines)
			r.write("</th>\n")
		}
		r.write("</tr>\n</thead>\n")
		start = 1
	}
	r.write("<tbody>\n")
	for _, row := range rows[start:] {
		r.write("<tr>\n")
		for _, c := range row.Cells {
			r.write("<td class=\"tableblock halign-left valign-top\"><p class=\"tableblock\">")
			r.writeInlines(c.Inlines)
			r.write("</p></td>\n")
		}
		r.write("</tr>\n")
	}
	r.write("</tbody>\n</table>\n")
}

func (r *renderer) writeImageBlock(im *ast.ImageBlock) {
	classes := []string{"imageblock"}
	classes = append(classes, im.Attrs.Roles...)
	r.writef("<div class=%q>\n<div class=\"content\">\n", strings.Join(classes, " "))
	if im.Link != "" {
		r.writef("<a href=%q>", escapeAttr(im.Link))
	}
	r.writef("<img src=%q alt=%q", escapeAttr(im.Target), escapeAttr(im.Alt))
	if im.Width != "" {
		r.writef(" width=%q", escapeAttr(im.Width))
	}
	if im.Height != "" {
		r.writef(" height=%q", escapeAttr(im.Height))
	}
	r.write(">")
	if im.Link != "" {
		r.write("</a>")
	}
	r.write("\n</div>\n")
	if t := im.Attrs.Title; t != "" {
		r.writef("<div class=\"title\">Figure. %s</div>\n", escape(t))
	}
	r.write("</div>\n")
}

func (r *renderer) writeVideoBlock(v *ast.VideoBlock) {
	r.write("<div class=\"videoblock\">\n<div class=\"content\">\n")
	r.writef("<video src=%q controls></video>\n", escapeAttr(v.Target))
	r.write("</div>\n</div>\n")
}

func (r *renderer) writeAudioBlock(a *ast.AudioBlock) {
	r.write("<div class=\"audioblock\">\n<div class=\"content\">\n")
	r.writef("<audio src=%q controls></audio>\n", escapeAttr(a.Target))
	r.write("</div>\n</div>\n")
}

// ===================== inline rendering =====================

func (r *renderer) writeInlines(nodes []ast.Inline) {
	for _, n := range nodes {
		r.writeInline(n)
	}
}

func (r *renderer) writeInline(n ast.Inline) {
	switch v := n.(type) {
	case *ast.Text:
		r.write(escape(v.Value))
	case *ast.Strong:
		r.write("<strong>")
		r.writeInlines(v.Children)
		r.write("</strong>")
	case *ast.Emphasis:
		r.write("<em>")
		r.writeInlines(v.Children)
		r.write("</em>")
	case *ast.Mono:
		r.write("<code>")
		r.writeInlines(v.Children)
		r.write("</code>")
	case *ast.Highlight:
		if len(v.Roles) > 0 {
			r.writef("<span class=%q>", strings.Join(v.Roles, " "))
			r.writeInlines(v.Children)
			r.write("</span>")
		} else {
			r.write("<mark>")
			r.writeInlines(v.Children)
			r.write("</mark>")
		}
	case *ast.Superscript:
		r.write("<sup>")
		r.writeInlines(v.Children)
		r.write("</sup>")
	case *ast.Subscript:
		r.write("<sub>")
		r.writeInlines(v.Children)
		r.write("</sub>")
	case *ast.LineBreak:
		r.write("<br>\n")
	case *ast.Link:
		win := ""
		if v.Window != "" {
			win = fmt.Sprintf(" target=%q rel=\"noopener\"", escapeAttr(v.Window))
		}
		r.writef("<a href=%q%s>", escapeAttr(v.URL), win)
		if len(v.Text) == 0 {
			r.write(escape(v.URL))
		} else {
			r.writeInlines(v.Text)
		}
		r.write("</a>")
	case *ast.XRef:
		r.writef("<a href=\"#%s\">", escapeAttr(v.Target))
		if len(v.Text) > 0 {
			r.writeInlines(v.Text)
		} else {
			r.write(escape(v.Target))
		}
		r.write("</a>")
	case *ast.Anchor:
		r.writef("<a id=%q></a>", escapeAttr(v.ID))
	case *ast.InlineImage:
		r.writef("<span class=\"image\"><img src=%q alt=%q></span>",
			escapeAttr(v.Target), escapeAttr(v.Alt))
	case *ast.Footnote:
		id := v.ID
		if id == "" {
			id = fmt.Sprintf("_footnote_%d", len(r.footnotes)+1)
		}
		r.footnotes = append(r.footnotes, footnote{ID: id, Text: inlineToText(v.Text)})
		r.writef("<sup class=\"footnote\"><a id=%q href=\"#_footnotedef_%d\">[%d]</a></sup>",
			escapeAttr("_footnoteref_"+id), len(r.footnotes), len(r.footnotes))
	case *ast.AttributeRef:
		r.writef("{%s}", v.Name)
	case *ast.Entity:
		r.write(v.Raw)
	case *ast.Span:
		attrs := ""
		if v.ID != "" {
			attrs += fmt.Sprintf(" id=%q", escapeAttr(v.ID))
		}
		if len(v.Roles) > 0 {
			attrs += fmt.Sprintf(" class=%q", strings.Join(v.Roles, " "))
		}
		r.writef("<span%s>", attrs)
		r.writeInlines(v.Children)
		r.write("</span>")
	case *ast.RawInline:
		r.write(v.Content)
	}
}

func (r *renderer) writeFootnotes() {
	if len(r.footnotes) == 0 {
		return
	}
	r.write("<div id=\"footnotes\">\n<hr>\n")
	for i, fn := range r.footnotes {
		r.writef("<div class=\"footnote\" id=\"_footnotedef_%d\">\n", i+1)
		r.writef("<a href=%q>%d</a>. %s\n", "#_footnoteref_"+escapeAttr(fn.ID), i+1, escape(fn.Text))
		r.write("</div>\n")
	}
	r.write("</div>\n")
}

// ===================== utility functions =====================

func escape(s string) string {
	return html.EscapeString(s)
}

func escapeAttr(s string) string {
	return strings.ReplaceAll(html.EscapeString(s), "\"", "&quot;")
}

func inlineToText(nodes []ast.Inline) string {
	var b strings.Builder
	for _, n := range nodes {
		writeInlineText(&b, n)
	}
	return b.String()
}

func writeInlineText(b *strings.Builder, n ast.Inline) {
	switch v := n.(type) {
	case *ast.Text:
		b.WriteString(v.Value)
	case *ast.Strong:
		writeAllText(b, v.Children)
	case *ast.Emphasis:
		writeAllText(b, v.Children)
	case *ast.Mono:
		writeAllText(b, v.Children)
	case *ast.Highlight:
		writeAllText(b, v.Children)
	case *ast.Span:
		writeAllText(b, v.Children)
	case *ast.Link:
		writeAllText(b, v.Text)
	case *ast.XRef:
		writeAllText(b, v.Text)
	case *ast.AttributeRef:
		b.WriteString("{")
		b.WriteString(v.Name)
		b.WriteString("}")
	}
}

func writeAllText(b *strings.Builder, nodes []ast.Inline) {
	for _, n := range nodes {
		writeInlineText(b, n)
	}
}

// SortedRoles returns the role list with stable ordering (used for tests).
func SortedRoles(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

const defaultCSS = `
body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif; max-width: 56rem; margin: 1.5rem auto; padding: 0 1rem; color: #2b2b2b; line-height: 1.55; }
#header h1 { margin-bottom: 0.25rem; }
.subtitle { color: #666; margin-top: 0; font-weight: 500; }
.details { color: #666; font-size: 0.9rem; margin-bottom: 1.5rem; }
h2 { border-bottom: 1px solid #ddd; padding-bottom: 0.2rem; margin-top: 2rem; }
pre { background: #f4f4f6; padding: 0.75rem; overflow-x: auto; border-radius: 4px; }
code { background: #f0f0f2; padding: 0 0.2rem; border-radius: 3px; font-size: 0.95em; }
pre code { background: transparent; padding: 0; }
.admonitionblock { border-left: 4px solid #999; padding-left: 1rem; margin: 1rem 0; }
.admonitionblock.note { border-left-color: #468ee9; }
.admonitionblock.tip { border-left-color: #45a049; }
.admonitionblock.warning { border-left-color: #f0ad4e; }
.admonitionblock.caution { border-left-color: #d9534f; }
.admonitionblock.important { border-left-color: #b94a48; }
.admonitionblock td.icon { font-weight: bold; padding-right: 0.75rem; vertical-align: top; }
.admonitionblock table { border-collapse: collapse; }
.quoteblock { border-left: 4px solid #ccc; padding-left: 1rem; color: #555; font-style: italic; }
.exampleblock { border: 1px solid #ddd; padding: 1rem; border-radius: 4px; margin: 1rem 0; }
.sidebarblock { background: #fcfcef; border: 1px solid #ebe3ad; padding: 1rem; border-radius: 4px; }
table.tableblock { border-collapse: collapse; margin: 1rem 0; width: 100%; }
table.tableblock th, table.tableblock td { border: 1px solid #ccc; padding: 0.4rem 0.6rem; vertical-align: top; }
table.tableblock thead { background: #f4f4f6; }
.imageblock img { max-width: 100%; height: auto; }
.imageblock .title { color: #555; font-style: italic; text-align: center; }
#toc { background: #fbfbfb; border: 1px solid #eee; padding: 0.75rem 1rem; border-radius: 4px; margin-bottom: 1.5rem; }
#toctitle { font-weight: 700; margin-bottom: 0.5rem; }
#toc ul { padding-left: 1.25rem; margin: 0; }
.literalblock pre { background: #fafafa; }
mark { background: #fff3a3; padding: 0 0.1rem; }
hr { border: 0; border-top: 1px solid #ddd; }
`
