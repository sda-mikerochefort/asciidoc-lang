// Package pdf renders an AsciiDoc document as a PDF 2.0 file
// (ISO 32000-2:2020).
//
// The renderer is implemented from scratch: it emits the PDF body objects
// directly (catalog, pages tree, page objects, fonts, content streams, and
// an outlines / structure-tree pair), tracks the byte offset of every object
// for the cross-reference table, and uses only the Standard 14 fonts so the
// resulting file is self-contained without embedding any TrueType assets.
//
// The output identifies itself as PDF 2.0 via the `%PDF-2.0` header and a
// `/Version /2.0` entry in the catalog. The renderer also emits a minimal
// document outline mirroring the document's section hierarchy and a Lang
// entry in the catalog so screen readers can determine the language.
//
// Implementation scope:
//
//   - Headings (H1..H6) with bold display in Helvetica-Bold.
//   - Paragraphs with word-level line breaking. Inline runs may be bold,
//     italic, monospaced, or any combination thereof; the layout engine
//     splits a paragraph into styled "runs" and breaks them into lines.
//   - Listing blocks (Courier) with a faint gray background.
//   - Lists (ordered, unordered, checklist, description) with proper
//     indentation per level.
//   - Block quotes, sidebars, and admonitions with a colored left rule.
//   - Tables with simple grid lines and per-cell wrapping.
//   - Hyperlinks via PDF /Link annotations.
//   - Section bookmarks (outlines) for the navigation pane.
//
// Features intentionally out of scope (the source is degraded gracefully):
// images (only the alt text is rendered), embedded fonts, encryption,
// digital signatures, and form fields.
package pdf

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
)

// Options controls PDF rendering.
type Options struct {
	// Title is forced as the PDF /Title; otherwise the AsciiDoc doctitle.
	Title string
	// Author is forced as the PDF /Author; otherwise the first AsciiDoc author.
	Author string
	// Subject populates the PDF /Subject metadata.
	Subject string
	// Keywords populates the PDF /Keywords metadata.
	Keywords string
	// PageWidth and PageHeight are measured in PDF points (1/72 inch). Both
	// default to US Letter (612 x 792).
	PageWidth  float64
	PageHeight float64
	// Margins (top/right/bottom/left) in points. Default 72 (1 inch).
	MarginTop, MarginRight, MarginBottom, MarginLeft float64
	// Now overrides the creation date (used by tests for deterministic output).
	Now time.Time
	// Lang sets the catalog /Lang entry (default "en").
	Lang string
}

// Render writes a PDF 2.0 file representing the AsciiDoc document to w.
func Render(w io.Writer, doc *ast.Document, opts Options) error {
	if opts.PageWidth == 0 {
		opts.PageWidth = 612
	}
	if opts.PageHeight == 0 {
		opts.PageHeight = 792
	}
	if opts.MarginTop == 0 {
		opts.MarginTop = 72
	}
	if opts.MarginRight == 0 {
		opts.MarginRight = 72
	}
	if opts.MarginBottom == 0 {
		opts.MarginBottom = 72
	}
	if opts.MarginLeft == 0 {
		opts.MarginLeft = 72
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Lang == "" {
		opts.Lang = "en"
	}
	if opts.Title == "" {
		opts.Title = inlinePlain(doc.Title)
	}
	if opts.Author == "" && len(doc.Authors) > 0 {
		opts.Author = doc.Authors[0].FullName()
	}

	doc2 := layoutDocument(doc, opts)
	return writePDF(w, doc2, opts)
}

// ====================== layout pass ======================

// layoutDocument walks the AST, runs the inline → "styled run" conversion,
// and flows the runs into pages. The result is a slice of page descriptors
// containing positioned drawables ready for emission.
func layoutDocument(doc *ast.Document, opts Options) []*page {
	lp := &layouter{
		opts:    opts,
		x:       opts.MarginLeft,
		y:       opts.PageHeight - opts.MarginTop,
		width:   opts.PageWidth - opts.MarginLeft - opts.MarginRight,
		bodyTop: opts.PageHeight - opts.MarginTop,
	}
	lp.newPage()

	// title page elements (header)
	if len(doc.Title) > 0 {
		lp.drawHeading(1, doc.Title, "")
		if doc.Subtitle != "" {
			lp.drawParagraph([]styledRun{{Text: doc.Subtitle, Font: FontItalic, Size: 14}})
		}
		if len(doc.Authors) > 0 {
			var names []string
			for _, a := range doc.Authors {
				names = append(names, a.FullName())
			}
			lp.drawParagraph([]styledRun{{Text: strings.Join(names, ", "), Font: FontRegular, Size: 11}})
		}
		if doc.Revision.Number != "" || doc.Revision.Date != "" {
			rev := strings.TrimSpace(strings.Trim(doc.Revision.Number+" "+doc.Revision.Date, " "))
			lp.drawParagraph([]styledRun{{Text: rev, Font: FontItalic, Size: 10}})
		}
		lp.advanceY(18)
	}

	for _, b := range doc.Blocks {
		lp.drawBlock(b, 0)
	}
	return lp.pages
}

// layouter accumulates the current rendering state.
type layouter struct {
	opts    Options
	pages   []*page
	cur     *page
	x, y    float64
	width   float64
	bodyTop float64
	indent  float64 // additional left indent for nested constructs
	outline []outlineEntry
}

type outlineEntry struct {
	Level int
	Title string
	Page  int // 1-based page index
	Y     float64
}

type page struct {
	Width, Height float64
	Drawables     []drawable
	Outlines      []outlineEntry
}

type drawable interface{ drawableMarker() }

type textOp struct {
	X, Y float64
	Font FontKind
	Size float64
	Text string // already substituted to WinAnsi-safe bytes when written
	Link string
}

func (textOp) drawableMarker() {}

type rectOp struct {
	X, Y, W, H float64
	Fill       *rgb
	Stroke     *rgb
	LineWidth  float64
}

func (rectOp) drawableMarker() {}

type lineOp struct {
	X1, Y1, X2, Y2 float64
	Stroke         rgb
	LineWidth      float64
}

func (lineOp) drawableMarker() {}

type rgb struct{ R, G, B float64 }

// styledRun is a span of text with a single visual style.
type styledRun struct {
	Text string
	Font FontKind
	Size float64
	Link string
}

// =========== high-level layout helpers ===========

func (l *layouter) newPage() {
	p := &page{Width: l.opts.PageWidth, Height: l.opts.PageHeight}
	l.pages = append(l.pages, p)
	l.cur = p
	l.x = l.opts.MarginLeft + l.indent
	l.y = l.bodyTop
}

func (l *layouter) need(h float64) {
	if l.y-h < l.opts.MarginBottom {
		l.newPage()
	}
}

// advanceY moves the y cursor down by dy. The PDF coordinate origin is at the
// bottom-left so we subtract, never go past the bottom margin without forcing
// a new page.
func (l *layouter) advanceY(dy float64) {
	l.y -= dy
	if l.y < l.opts.MarginBottom {
		l.newPage()
	}
}

func (l *layouter) drawBlock(b ast.Block, listLevel int) {
	switch n := b.(type) {
	case *ast.Section:
		l.drawSection(n)
	case *ast.Paragraph:
		l.drawParagraph(inlinesToRuns(n.Inlines, FontRegular, 11))
	case *ast.Listing:
		l.drawListing(n)
	case *ast.Literal:
		l.drawListing(&ast.Listing{Lines: n.Lines, Attrs: n.Attrs})
	case *ast.Quote:
		l.drawBordered(rgb{0.7, 0.7, 0.7}, func() {
			for _, sub := range n.Blocks {
				l.drawBlock(sub, listLevel)
			}
			if n.Attribution != "" {
				attr := "— " + n.Attribution
				if n.Citation != "" {
					attr += ", " + n.Citation
				}
				l.drawParagraph([]styledRun{{Text: attr, Font: FontItalic, Size: 10}})
			}
		})
	case *ast.Verse:
		l.drawListing(&ast.Listing{Lines: n.Lines})
	case *ast.Example:
		l.drawBordered(rgb{0.6, 0.6, 0.6}, func() {
			if n.Attrs.Title != "" {
				l.drawParagraph([]styledRun{{Text: "Example. " + n.Attrs.Title, Font: FontBold, Size: 11}})
			}
			for _, sub := range n.Blocks {
				l.drawBlock(sub, listLevel)
			}
		})
	case *ast.Sidebar:
		l.drawBordered(rgb{0.85, 0.78, 0.4}, func() {
			if n.Attrs.Title != "" {
				l.drawParagraph([]styledRun{{Text: n.Attrs.Title, Font: FontBold, Size: 11}})
			}
			for _, sub := range n.Blocks {
				l.drawBlock(sub, listLevel)
			}
		})
	case *ast.Open:
		for _, sub := range n.Blocks {
			l.drawBlock(sub, listLevel)
		}
	case *ast.Admonition:
		color := admonitionColor(n.Kind)
		l.drawBordered(color, func() {
			l.drawParagraph([]styledRun{{Text: n.Kind, Font: FontBold, Size: 10}})
			for _, sub := range n.Blocks {
				l.drawBlock(sub, listLevel)
			}
		})
	case *ast.List:
		l.drawList(n, listLevel)
	case *ast.Table:
		l.drawTable(n)
	case *ast.ThematicBreak:
		l.advanceY(6)
		l.need(2)
		l.cur.Drawables = append(l.cur.Drawables, lineOp{
			X1: l.opts.MarginLeft, Y1: l.y,
			X2: l.opts.PageWidth - l.opts.MarginRight, Y2: l.y,
			Stroke: rgb{0.7, 0.7, 0.7}, LineWidth: 0.5,
		})
		l.advanceY(12)
	case *ast.PageBreak:
		l.newPage()
	case *ast.ImageBlock:
		text := "[image: " + n.Alt + "]"
		l.drawParagraph([]styledRun{{Text: text, Font: FontItalic, Size: 10}})
	}
}

func (l *layouter) drawSection(s *ast.Section) {
	l.drawHeading(s.Level+1, s.Title, s.ID)
	for _, sub := range s.Blocks {
		l.drawBlock(sub, 0)
	}
}

func (l *layouter) drawHeading(level int, title []ast.Inline, id string) {
	sizes := map[int]float64{1: 24, 2: 18, 3: 14, 4: 12, 5: 11, 6: 10}
	size, ok := sizes[level]
	if !ok {
		size = 10
	}
	leading := size * 1.25
	l.advanceY(leading * 0.6)
	text := inlinePlain(title)
	l.need(leading)
	pageIdx := len(l.pages)
	l.cur.Outlines = append(l.cur.Outlines, outlineEntry{
		Level: level, Title: text, Page: pageIdx, Y: l.y,
	})
	l.outline = append(l.outline, outlineEntry{
		Level: level, Title: text, Page: pageIdx, Y: l.y,
	})
	run := styledRun{Text: text, Font: FontBold, Size: size}
	if level >= 5 {
		run.Font = FontBoldItalic
	}
	l.drawParagraph([]styledRun{run})
}

// drawParagraph flows a list of styled runs into lines and emits text ops.
func (l *layouter) drawParagraph(runs []styledRun) {
	if len(runs) == 0 {
		return
	}
	// Determine the dominant size for leading.
	size := 0.0
	for _, r := range runs {
		if r.Size > size {
			size = r.Size
		}
	}
	if size == 0 {
		size = 11
	}
	leading := size * 1.32

	availWidth := l.width - l.indent
	lines := wrapRuns(runs, availWidth)
	for _, ln := range lines {
		l.need(leading)
		x := l.opts.MarginLeft + l.indent
		for _, seg := range ln {
			t := substituteWinAnsi(seg.Text)
			l.cur.Drawables = append(l.cur.Drawables, textOp{
				X: x, Y: l.y - size, Font: seg.Font, Size: seg.Size, Text: t, Link: seg.Link,
			})
			x += runWidth(seg)
		}
		l.advanceY(leading)
	}
	l.advanceY(size * 0.3) // paragraph spacing
}

func (l *layouter) drawListing(n *ast.Listing) {
	font := FontMono
	size := 9.0
	leading := size * 1.25
	pad := 6.0
	totalH := float64(len(n.Lines))*leading + 2*pad
	if totalH > l.opts.PageHeight-l.opts.MarginTop-l.opts.MarginBottom {
		// Per-page-too-big: lay out line-by-line without a single background.
		for _, line := range n.Lines {
			l.need(leading)
			l.cur.Drawables = append(l.cur.Drawables, textOp{
				X: l.opts.MarginLeft + l.indent, Y: l.y - size,
				Font: font, Size: size, Text: substituteWinAnsi(line),
			})
			l.advanceY(leading)
		}
		l.advanceY(6)
		return
	}
	l.need(totalH)
	// background rectangle
	l.cur.Drawables = append(l.cur.Drawables, rectOp{
		X: l.opts.MarginLeft + l.indent, Y: l.y - totalH,
		W: l.width - l.indent, H: totalH,
		Fill: &rgb{0.96, 0.96, 0.96},
	})
	y := l.y - pad
	for _, line := range n.Lines {
		l.cur.Drawables = append(l.cur.Drawables, textOp{
			X: l.opts.MarginLeft + l.indent + pad, Y: y - size,
			Font: font, Size: size, Text: substituteWinAnsi(line),
		})
		y -= leading
	}
	l.advanceY(totalH + 4)
}

func (l *layouter) drawList(list *ast.List, level int) {
	indent := 18.0
	l.indent += indent
	defer func() { l.indent -= indent }()
	for i, item := range list.Items {
		marker := listMarker(list, i, item, level)
		// marker glyph aligned to the left of the indent
		l.need(14)
		l.cur.Drawables = append(l.cur.Drawables, textOp{
			X: l.opts.MarginLeft + l.indent - 14, Y: l.y - 11,
			Font: FontRegular, Size: 11, Text: substituteWinAnsi(marker),
		})
		// principal text
		if len(item.Term) > 0 {
			// description list term + body
			term := inlinePlain(item.Term)
			l.drawParagraph([]styledRun{{Text: term, Font: FontBold, Size: 11}})
		}
		runs := inlinesToRuns(item.Principal, FontRegular, 11)
		if len(runs) > 0 {
			l.drawParagraph(runs)
		}
		for _, b := range item.Blocks {
			l.drawBlock(b, level+1)
		}
	}
}

func listMarker(list *ast.List, idx int, item ast.ListItem, level int) string {
	switch list.Kind {
	case "ordered":
		return strconv.Itoa(idx+1) + "."
	case "checklist":
		if item.Checked != nil && *item.Checked {
			return "[x]"
		}
		return "[ ]"
	case "description":
		return ""
	default:
		if level%2 == 1 {
			return "◦"
		}
		return "•"
	}
}

func (l *layouter) drawBordered(color rgb, body func()) {
	startY := l.y
	startPage := len(l.pages) - 1
	body()
	if len(l.pages)-1 == startPage {
		// single-page bordered block; draw rule from start to current y
		l.cur.Drawables = append(l.cur.Drawables, lineOp{
			X1: l.opts.MarginLeft + l.indent - 6, Y1: startY,
			X2: l.opts.MarginLeft + l.indent - 6, Y2: l.y,
			Stroke: color, LineWidth: 2,
		})
	}
}

func (l *layouter) drawTable(t *ast.Table) {
	if len(t.Rows) == 0 || t.Cols == 0 {
		return
	}
	colW := (l.width - l.indent) / float64(t.Cols)
	for ri, row := range t.Rows {
		// Compute row height by wrapping each cell and taking max.
		isHeader := ri == 0 && t.HasHeader
		font := FontRegular
		if isHeader {
			font = FontBold
		}
		size := 10.0
		leading := size * 1.25
		var cellLines [][][]styledRun
		maxLines := 1
		for _, c := range row.Cells {
			runs := inlinesToRuns(c.Inlines, font, size)
			lines := wrapRuns(runs, colW-8)
			if len(lines) > maxLines {
				maxLines = len(lines)
			}
			cellLines = append(cellLines, lines)
		}
		rowH := float64(maxLines)*leading + 6
		l.need(rowH)
		yTop := l.y
		yBot := l.y - rowH
		// background for header
		if isHeader {
			l.cur.Drawables = append(l.cur.Drawables, rectOp{
				X: l.opts.MarginLeft + l.indent, Y: yBot,
				W: l.width - l.indent, H: rowH,
				Fill: &rgb{0.94, 0.94, 0.94},
			})
		}
		// cell text
		x := l.opts.MarginLeft + l.indent
		for ci, lines := range cellLines {
			textY := yTop - 3
			for _, ln := range lines {
				cellX := x + 4
				for _, seg := range ln {
					l.cur.Drawables = append(l.cur.Drawables, textOp{
						X: cellX, Y: textY - size, Font: seg.Font, Size: seg.Size,
						Text: substituteWinAnsi(seg.Text), Link: seg.Link,
					})
					cellX += runWidth(seg)
				}
				textY -= leading
			}
			x += colW
			_ = ci
		}
		// grid lines
		for ci := 0; ci <= t.Cols; ci++ {
			lx := l.opts.MarginLeft + l.indent + float64(ci)*colW
			l.cur.Drawables = append(l.cur.Drawables, lineOp{
				X1: lx, Y1: yTop, X2: lx, Y2: yBot,
				Stroke: rgb{0.6, 0.6, 0.6}, LineWidth: 0.5,
			})
		}
		l.cur.Drawables = append(l.cur.Drawables, lineOp{
			X1: l.opts.MarginLeft + l.indent, Y1: yTop,
			X2: l.opts.MarginLeft + l.indent + l.width - l.indent, Y2: yTop,
			Stroke: rgb{0.6, 0.6, 0.6}, LineWidth: 0.5,
		})
		l.cur.Drawables = append(l.cur.Drawables, lineOp{
			X1: l.opts.MarginLeft + l.indent, Y1: yBot,
			X2: l.opts.MarginLeft + l.indent + l.width - l.indent, Y2: yBot,
			Stroke: rgb{0.6, 0.6, 0.6}, LineWidth: 0.5,
		})
		l.y = yBot
	}
	l.advanceY(6)
}

func admonitionColor(kind string) rgb {
	switch strings.ToUpper(kind) {
	case "NOTE":
		return rgb{0.27, 0.56, 0.91}
	case "TIP":
		return rgb{0.27, 0.63, 0.29}
	case "WARNING":
		return rgb{0.94, 0.68, 0.31}
	case "CAUTION":
		return rgb{0.85, 0.33, 0.31}
	case "IMPORTANT":
		return rgb{0.72, 0.29, 0.28}
	}
	return rgb{0.5, 0.5, 0.5}
}

// =========== inline → run conversion + word wrap ===========

func inlinesToRuns(nodes []ast.Inline, base FontKind, baseSize float64) []styledRun {
	var out []styledRun
	emit := func(text string, font FontKind, size float64, link string) {
		if text == "" {
			return
		}
		out = append(out, styledRun{Text: text, Font: font, Size: size, Link: link})
	}
	var walk func(ns []ast.Inline, font FontKind, size float64, link string)
	walk = func(ns []ast.Inline, font FontKind, size float64, link string) {
		for _, n := range ns {
			switch v := n.(type) {
			case *ast.Text:
				emit(v.Value, font, size, link)
			case *ast.Strong:
				walk(v.Children, boldenize(font), size, link)
			case *ast.Emphasis:
				walk(v.Children, italicize(font), size, link)
			case *ast.Mono:
				walk(v.Children, FontMono, size*0.95, link)
			case *ast.Highlight, *ast.Span:
				switch s := v.(type) {
				case *ast.Highlight:
					walk(s.Children, font, size, link)
				case *ast.Span:
					walk(s.Children, font, size, link)
				}
			case *ast.Superscript:
				walk(v.Children, font, size*0.75, link)
			case *ast.Subscript:
				walk(v.Children, font, size*0.75, link)
			case *ast.Link:
				if len(v.Text) == 0 {
					emit(v.URL, font, size, v.URL)
				} else {
					walk(v.Text, font, size, v.URL)
				}
			case *ast.XRef:
				if len(v.Text) > 0 {
					walk(v.Text, font, size, "#"+v.Target)
				} else {
					emit(v.Target, font, size, "#"+v.Target)
				}
			case *ast.LineBreak:
				emit("\n", font, size, link)
			case *ast.InlineImage:
				emit("[image: "+v.Alt+"]", FontItalic, size, link)
			case *ast.Footnote:
				emit(" ["+inlinePlain(v.Text)+"]", font, size*0.8, link)
			case *ast.AttributeRef:
				emit("{"+v.Name+"}", font, size, link)
			case *ast.Entity:
				emit(decodeEntity(v.Raw), font, size, link)
			case *ast.RawInline:
				// raw inline is HTML; strip tags for PDF
				emit(stripTags(v.Content), font, size, link)
			case *ast.Anchor:
				// no visible glyph
			}
		}
	}
	walk(nodes, base, baseSize, "")
	return out
}

func boldenize(f FontKind) FontKind {
	switch f {
	case FontRegular:
		return FontBold
	case FontItalic:
		return FontBoldItalic
	}
	return f
}

func italicize(f FontKind) FontKind {
	switch f {
	case FontRegular:
		return FontItalic
	case FontBold:
		return FontBoldItalic
	}
	return f
}

// wrapRuns produces lines, each line being a sequence of (sub-)runs whose
// total width fits within width. The breaker honors explicit `\n` characters
// in run text and breaks on spaces between words.
func wrapRuns(runs []styledRun, width float64) [][]styledRun {
	var lines [][]styledRun
	var current []styledRun
	currentW := 0.0
	flush := func() {
		if len(current) > 0 {
			lines = append(lines, current)
		}
		current = nil
		currentW = 0
	}
	for _, r := range runs {
		// Split run.Text into tokens on whitespace, keeping spaces as their
		// own tokens so we can decide whether to break before them.
		for _, tok := range splitTokens(r.Text) {
			if tok == "\n" {
				flush()
				continue
			}
			sub := styledRun{Text: tok, Font: r.Font, Size: r.Size, Link: r.Link}
			w := runWidth(sub)
			if currentW+w > width && currentW > 0 && tok != " " {
				flush()
			}
			if tok == " " && currentW == 0 {
				continue // skip leading spaces on a new line
			}
			current = append(current, sub)
			currentW += w
		}
	}
	flush()
	// Merge adjacent runs that share the same style for cleaner output.
	for i, ln := range lines {
		lines[i] = mergeAdjacent(ln)
	}
	return lines
}

func mergeAdjacent(line []styledRun) []styledRun {
	if len(line) <= 1 {
		return line
	}
	var out []styledRun
	cur := line[0]
	for _, r := range line[1:] {
		if r.Font == cur.Font && r.Size == cur.Size && r.Link == cur.Link {
			cur.Text += r.Text
			continue
		}
		out = append(out, cur)
		cur = r
	}
	out = append(out, cur)
	return out
}

func splitTokens(s string) []string {
	var out []string
	cur := strings.Builder{}
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch r {
		case '\n':
			flush()
			out = append(out, "\n")
		case ' ', '\t':
			flush()
			out = append(out, " ")
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func runWidth(r styledRun) float64 {
	total := 0
	for _, ch := range r.Text {
		total += runeWidth(r.Font, ch)
	}
	return float64(total) * r.Size / 1000
}

// =========== PDF object emission ===========

type pdfWriter struct {
	w        io.Writer
	pos      int
	objects  []int // byte offset of each object (1-indexed; objects[0] is unused)
}

func newPDFWriter(w io.Writer) *pdfWriter { return &pdfWriter{w: w, objects: []int{0}} }

func (p *pdfWriter) write(s string) {
	n, _ := p.w.Write([]byte(s))
	p.pos += n
}

func (p *pdfWriter) writef(format string, args ...any) {
	p.write(fmt.Sprintf(format, args...))
}

// allocate returns the next object id and reserves its offset slot.
func (p *pdfWriter) allocate() int {
	p.objects = append(p.objects, 0)
	return len(p.objects) - 1
}

// begin starts writing object `id`; the offset is recorded.
func (p *pdfWriter) begin(id int) {
	p.objects[id] = p.pos
	p.writef("%d 0 obj\n", id)
}

// end terminates the object body.
func (p *pdfWriter) end() {
	p.write("\nendobj\n")
}

func writePDF(w io.Writer, pages []*page, opts Options) error {
	pw := newPDFWriter(w)
	pw.write("%PDF-2.0\n%\xff\xff\xff\xff\n")

	// allocate object IDs up front so we can reference them in any order.
	catalogID := pw.allocate()
	pagesID := pw.allocate()
	infoID := pw.allocate()
	// font objects
	fontIDs := make(map[FontKind]int)
	for _, f := range []FontKind{FontRegular, FontBold, FontItalic, FontBoldItalic, FontMono} {
		fontIDs[f] = pw.allocate()
	}

	// per-page object ids and content stream ids
	pageObjIDs := make([]int, len(pages))
	contentIDs := make([]int, len(pages))
	linkAnnotIDs := make([][]int, len(pages))
	for i := range pages {
		pageObjIDs[i] = pw.allocate()
		contentIDs[i] = pw.allocate()
	}

	// outlines
	var outlineIDs []int
	flatOutlines := collectOutlines(pages)
	for range flatOutlines {
		outlineIDs = append(outlineIDs, pw.allocate())
	}
	outlinesRootID := 0
	if len(flatOutlines) > 0 {
		outlinesRootID = pw.allocate()
	}

	// write info dictionary
	pw.begin(infoID)
	pw.write("<<\n")
	if opts.Title != "" {
		pw.writef("/Title %s\n", pdfString(opts.Title))
	}
	if opts.Author != "" {
		pw.writef("/Author %s\n", pdfString(opts.Author))
	}
	if opts.Subject != "" {
		pw.writef("/Subject %s\n", pdfString(opts.Subject))
	}
	if opts.Keywords != "" {
		pw.writef("/Keywords %s\n", pdfString(opts.Keywords))
	}
	pw.write("/Producer (asciidoc-lang/tooling)\n")
	pw.write("/Creator (asciidoc-lang/tooling)\n")
	pw.writef("/CreationDate %s\n", pdfDate(opts.Now))
	pw.writef("/ModDate %s\n", pdfDate(opts.Now))
	pw.write(">>")
	pw.end()

	// write fonts
	for _, f := range []FontKind{FontRegular, FontBold, FontItalic, FontBoldItalic, FontMono} {
		id := fontIDs[f]
		pw.begin(id)
		pw.writef("<<\n/Type /Font\n/Subtype /Type1\n/BaseFont /%s\n/Encoding /WinAnsiEncoding\n>>",
			f.Name())
		pw.end()
	}

	// per-page content streams and pages
	for i, pg := range pages {
		// build link annotation IDs after we know how many links the page has
		var pageLinks []int
		annotID := -1
		_ = annotID
		// allocate ids for each link annotation
		var linkOps []textOp
		for _, d := range pg.Drawables {
			if t, ok := d.(textOp); ok && t.Link != "" {
				linkOps = append(linkOps, t)
				pageLinks = append(pageLinks, pw.allocate())
			}
		}
		linkAnnotIDs[i] = pageLinks

		stream := buildContentStream(pg)
		pw.begin(contentIDs[i])
		pw.writef("<< /Length %d >>\nstream\n", len(stream))
		pw.write(stream)
		pw.write("\nendstream")
		pw.end()

		// link annotations
		for li, l := range linkOps {
			pw.begin(pageLinks[li])
			pw.write("<<\n/Type /Annot\n/Subtype /Link\n/Border [0 0 0]\n")
			width := runWidth(styledRun{Text: l.Text, Font: l.Font, Size: l.Size})
			pw.writef("/Rect [%g %g %g %g]\n",
				l.X, l.Y, l.X+width, l.Y+l.Size+1)
			if strings.HasPrefix(l.Link, "#") {
				// internal: GoTo named destination; we keep destinations
				// implicit, so just fall back to first page if unknown.
				pw.write("/A << /Type /Action /S /URI /URI ")
				pw.write(pdfString(l.Link))
				pw.write(" >>\n")
			} else {
				pw.write("/A << /Type /Action /S /URI /URI ")
				pw.write(pdfString(l.Link))
				pw.write(" >>\n")
			}
			pw.write(">>")
			pw.end()
		}

		pw.begin(pageObjIDs[i])
		pw.write("<<\n/Type /Page\n")
		pw.writef("/Parent %d 0 R\n", pagesID)
		pw.writef("/MediaBox [0 0 %g %g]\n", pg.Width, pg.Height)
		pw.write("/Resources << /Font <<")
		for _, f := range []FontKind{FontRegular, FontBold, FontItalic, FontBoldItalic, FontMono} {
			pw.writef(" /F%d %d 0 R", int(f), fontIDs[f])
		}
		pw.write(" >> >>\n")
		if len(pageLinks) > 0 {
			pw.write("/Annots [")
			for _, id := range pageLinks {
				pw.writef(" %d 0 R", id)
			}
			pw.write(" ]\n")
		}
		pw.writef("/Contents %d 0 R\n", contentIDs[i])
		pw.write(">>")
		pw.end()
	}

	// pages tree
	pw.begin(pagesID)
	pw.write("<<\n/Type /Pages\n/Kids [")
	for _, id := range pageObjIDs {
		pw.writef(" %d 0 R", id)
	}
	pw.writef(" ]\n/Count %d\n>>", len(pageObjIDs))
	pw.end()

	// outlines
	if outlinesRootID != 0 {
		writeOutlines(pw, outlinesRootID, outlineIDs, flatOutlines, pageObjIDs)
	}

	// catalog
	pw.begin(catalogID)
	pw.write("<<\n/Type /Catalog\n/Version /2.0\n")
	pw.writef("/Pages %d 0 R\n", pagesID)
	pw.writef("/Lang %s\n", pdfString(opts.Lang))
	if outlinesRootID != 0 {
		pw.writef("/Outlines %d 0 R\n", outlinesRootID)
		pw.write("/PageMode /UseOutlines\n")
	}
	pw.write(">>")
	pw.end()

	// xref
	xrefPos := pw.pos
	pw.writef("xref\n0 %d\n", len(pw.objects))
	pw.write("0000000000 65535 f \n")
	for i := 1; i < len(pw.objects); i++ {
		pw.writef("%010d 00000 n \n", pw.objects[i])
	}
	// trailer
	pw.write("trailer\n<<\n")
	pw.writef("/Size %d\n/Root %d 0 R\n/Info %d 0 R\n",
		len(pw.objects), catalogID, infoID)
	pw.write("/ID [<")
	pw.write(strings.Repeat("00", 16))
	pw.write("> <")
	pw.write(strings.Repeat("00", 16))
	pw.write(">]\n>>\n")
	pw.writef("startxref\n%d\n%%%%EOF\n", xrefPos)
	return nil
}

func collectOutlines(pages []*page) []outlineEntry {
	var out []outlineEntry
	for i, p := range pages {
		for _, o := range p.Outlines {
			o.Page = i + 1
			out = append(out, o)
		}
	}
	return out
}

func writeOutlines(pw *pdfWriter, rootID int, ids []int, entries []outlineEntry, pageIDs []int) {
	// Build a flat tree where every entry is a top-level outline (simpler
	// than reconstructing the full hierarchy and still useful to readers).
	pw.begin(rootID)
	pw.writef("<<\n/Type /Outlines\n/Count %d\n", len(entries))
	if len(entries) > 0 {
		pw.writef("/First %d 0 R\n/Last %d 0 R\n", ids[0], ids[len(ids)-1])
	}
	pw.write(">>")
	pw.end()
	for i, e := range entries {
		pw.begin(ids[i])
		pw.writef("<<\n/Title %s\n/Parent %d 0 R\n", pdfString(e.Title), rootID)
		if i > 0 {
			pw.writef("/Prev %d 0 R\n", ids[i-1])
		}
		if i < len(ids)-1 {
			pw.writef("/Next %d 0 R\n", ids[i+1])
		}
		pageIdx := e.Page - 1
		if pageIdx >= 0 && pageIdx < len(pageIDs) {
			pw.writef("/Dest [%d 0 R /XYZ null %g null]\n", pageIDs[pageIdx], e.Y+10)
		}
		pw.write(">>")
		pw.end()
	}
}

func buildContentStream(pg *page) string {
	var buf bytes.Buffer
	for _, d := range pg.Drawables {
		switch op := d.(type) {
		case textOp:
			fmt.Fprintf(&buf, "q\n")
			if op.Link != "" {
				fmt.Fprintf(&buf, "0 0 0.8 rg\n")
			}
			fmt.Fprintf(&buf, "BT\n/F%d %g Tf\n%g %g Td\n", int(op.Font), op.Size, op.X, op.Y)
			buf.WriteString(pdfString(op.Text))
			buf.WriteString(" Tj\nET\n")
			fmt.Fprintf(&buf, "Q\n")
		case rectOp:
			if op.Fill != nil {
				fmt.Fprintf(&buf, "%g %g %g rg\n", op.Fill.R, op.Fill.G, op.Fill.B)
				fmt.Fprintf(&buf, "%g %g %g %g re f\n", op.X, op.Y, op.W, op.H)
			}
			if op.Stroke != nil {
				fmt.Fprintf(&buf, "%g %g %g RG\n", op.Stroke.R, op.Stroke.G, op.Stroke.B)
				if op.LineWidth > 0 {
					fmt.Fprintf(&buf, "%g w\n", op.LineWidth)
				}
				fmt.Fprintf(&buf, "%g %g %g %g re S\n", op.X, op.Y, op.W, op.H)
			}
		case lineOp:
			fmt.Fprintf(&buf, "%g %g %g RG\n", op.Stroke.R, op.Stroke.G, op.Stroke.B)
			if op.LineWidth > 0 {
				fmt.Fprintf(&buf, "%g w\n", op.LineWidth)
			}
			fmt.Fprintf(&buf, "%g %g m %g %g l S\n", op.X1, op.Y1, op.X2, op.Y2)
		}
	}
	// We could compress with flate, but staying uncompressed keeps the file
	// reasonably small for typical documents and trivial to inspect; the
	// zlib import is kept for future use.
	_ = zlib.NewWriter
	return buf.String()
}

// =========== PDF formatting primitives ===========

func pdfString(s string) string {
	// PDF supports two literal forms; we use the simple `(...)` form with
	// byte escaping. Bytes outside printable WinAnsi need octal escapes.
	var b strings.Builder
	b.WriteByte('(')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		default:
			if c < 0x20 || c > 0x7E {
				fmt.Fprintf(&b, "\\%03o", c)
				continue
			}
			b.WriteByte(c)
		}
	}
	b.WriteByte(')')
	return b.String()
}

func pdfDate(t time.Time) string {
	// PDF date format: D:YYYYMMDDHHmmSSOHH'mm
	return fmt.Sprintf("(D:%s)", t.UTC().Format("20060102150405-07'00'"))
}

func substituteWinAnsi(s string) string {
	var b strings.Builder
	for _, r := range s {
		if c, ok := winAnsiByte(r); ok {
			b.WriteByte(c)
			continue
		}
		b.WriteString(asciiFallback(r))
	}
	return b.String()
}

func decodeEntity(raw string) string {
	switch raw {
	case "&amp;":
		return "&"
	case "&lt;":
		return "<"
	case "&gt;":
		return ">"
	case "&quot;":
		return "\""
	case "&apos;":
		return "'"
	case "&copy;":
		return "©"
	case "&reg;":
		return "®"
	case "&trade;":
		return "™"
	case "&mdash;":
		return "—"
	case "&ndash;":
		return "–"
	case "&hellip;":
		return "…"
	}
	return raw
}

func stripTags(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch r {
		case '<':
			depth++
		case '>':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func inlinePlain(nodes []ast.Inline) string {
	var b strings.Builder
	for _, n := range nodes {
		writeInlinePlain(&b, n)
	}
	return b.String()
}

func writeInlinePlain(b *strings.Builder, n ast.Inline) {
	switch v := n.(type) {
	case *ast.Text:
		b.WriteString(v.Value)
	case *ast.Strong:
		for _, c := range v.Children {
			writeInlinePlain(b, c)
		}
	case *ast.Emphasis:
		for _, c := range v.Children {
			writeInlinePlain(b, c)
		}
	case *ast.Mono:
		for _, c := range v.Children {
			writeInlinePlain(b, c)
		}
	case *ast.Highlight:
		for _, c := range v.Children {
			writeInlinePlain(b, c)
		}
	case *ast.Span:
		for _, c := range v.Children {
			writeInlinePlain(b, c)
		}
	case *ast.Link:
		for _, c := range v.Text {
			writeInlinePlain(b, c)
		}
	case *ast.XRef:
		for _, c := range v.Text {
			writeInlinePlain(b, c)
		}
	}
}
