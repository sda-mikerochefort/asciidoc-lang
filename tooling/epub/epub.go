// Package epub renders a parsed AsciiDoc document as an EPUB 3.3 publication.
//
// The implementation conforms to the EPUB 3.3 specification
// (https://www.w3.org/TR/epub-33/): the resulting archive contains the
// mandatory `mimetype` file (stored), a `META-INF/container.xml`, an OPF
// package document with Dublin Core metadata, an XHTML navigation document
// (`nav` with `epub:type="toc"`), a CSS stylesheet, and one XHTML content
// document per top-level section (plus a frontmatter file if the document
// has a header).
//
// The renderer reuses the inline rendering from the html package by feeding
// the AST through an embedded-mode html.Render call to produce the XHTML
// body content for each section, wrapping it in an XHTML 1.1 / EPUB 3 host
// document afterward.
package epub

import (
	"archive/zip"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
	"github.com/eclipse/asciidoc-lang/tooling/html"
)

// Options controls EPUB rendering.
type Options struct {
	// Title is forced as the publication dc:title; otherwise the document
	// title (from the AsciiDoc header) is used.
	Title string
	// Authors overrides the AsciiDoc author list.
	Authors []string
	// Language sets the dc:language entry (default "en").
	Language string
	// Identifier is the dc:identifier value; if empty a content hash is used.
	Identifier string
	// PublishDate is the dc:date value (default: now).
	PublishDate time.Time
	// Publisher is the dc:publisher value (optional).
	Publisher string
	// CSS overrides the default stylesheet.
	CSS string
}

// Render writes an EPUB 3.3 archive to w.
func Render(w io.Writer, doc *ast.Document, opts Options) error {
	if opts.Language == "" {
		opts.Language = "en"
	}
	if opts.PublishDate.IsZero() {
		opts.PublishDate = time.Now().UTC()
	}
	if opts.Title == "" {
		opts.Title = inlinePlain(doc.Title)
		if opts.Title == "" {
			opts.Title = "Untitled"
		}
	}
	if len(opts.Authors) == 0 {
		for _, a := range doc.Authors {
			opts.Authors = append(opts.Authors, a.FullName())
		}
	}

	chapters := splitIntoChapters(doc)
	zw := zip.NewWriter(w)

	// 1. mimetype must be the first entry and stored (no compression).
	mt, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return err
	}
	if _, err := mt.Write([]byte("application/epub+zip")); err != nil {
		return err
	}

	// 2. container.xml
	if err := writeFile(zw, "META-INF/container.xml", containerXML); err != nil {
		return err
	}

	// 3. Generate chapter XHTML bodies first so we can hash for the
	//    identifier and reference the resulting filenames from the OPF.
	var chapterFiles []chapterFile
	for i, ch := range chapters {
		filename := fmt.Sprintf("EPUB/chapter%02d.xhtml", i+1)
		body, err := renderChapterBody(ch, doc)
		if err != nil {
			return err
		}
		xhtml := wrapXHTML(ch.Title, body, opts.Language)
		chapterFiles = append(chapterFiles, chapterFile{
			ID:    fmt.Sprintf("chap%02d", i+1),
			Path:  filename,
			Title: ch.Title,
			Body:  xhtml,
		})
	}

	// 4. Derive identifier (if not supplied) from a sha1 of the concatenated
	//    chapter bodies; this gives us a stable urn:uuid-like value for
	//    deterministic outputs.
	identifier := opts.Identifier
	if identifier == "" {
		h := sha1.New()
		for _, c := range chapterFiles {
			h.Write([]byte(c.Body))
		}
		identifier = "urn:asciidoc-lang:" + hex.EncodeToString(h.Sum(nil))[:16]
	}

	// 5. Write the chapter files.
	for _, c := range chapterFiles {
		if err := writeFile(zw, c.Path, c.Body); err != nil {
			return err
		}
	}

	// 6. Navigation document.
	nav := buildNavXHTML(chapterFiles, opts.Title, opts.Language)
	if err := writeFile(zw, "EPUB/nav.xhtml", nav); err != nil {
		return err
	}

	// 7. Stylesheet.
	css := opts.CSS
	if css == "" {
		css = defaultCSS
	}
	if err := writeFile(zw, "EPUB/style.css", css); err != nil {
		return err
	}

	// 8. Package document (OPF).
	pkg := buildPackageOPF(chapterFiles, identifier, opts)
	if err := writeFile(zw, "EPUB/package.opf", pkg); err != nil {
		return err
	}

	return zw.Close()
}

type chapter struct {
	Title string
	Block ast.Block
	// for the front-matter chapter (preamble + headers) Block is nil and
	// Inlines below holds the rendered XHTML.
	Inlines string
}

type chapterFile struct {
	ID    string
	Path  string
	Title string
	Body  string
}

// splitIntoChapters maps each top-level section to one EPUB chapter. Any
// preamble blocks that appear before the first section are bundled into a
// dedicated "Front Matter" chapter so they always have a navigable entry.
func splitIntoChapters(doc *ast.Document) []chapter {
	var chapters []chapter
	var preamble []ast.Block
	for _, b := range doc.Blocks {
		if _, ok := b.(*ast.Section); ok {
			break
		}
		preamble = append(preamble, b)
	}
	if len(doc.Title) > 0 || len(preamble) > 0 {
		chapters = append(chapters, chapter{
			Title: titleOrDefault(doc, "Front Matter"),
			Block: nil,
		})
	}
	for _, b := range doc.Blocks {
		if s, ok := b.(*ast.Section); ok {
			chapters = append(chapters, chapter{
				Title: inlinePlain(s.Title),
				Block: s,
			})
		}
	}
	if len(chapters) == 0 {
		// Document with no header and no sections: a single "Content" chapter.
		chapters = append(chapters, chapter{Title: "Content", Block: nil})
	}
	return chapters
}

func titleOrDefault(doc *ast.Document, fallback string) string {
	t := inlinePlain(doc.Title)
	if t != "" {
		return t
	}
	return fallback
}

// renderChapterBody produces the XHTML body fragment for a chapter. It reuses
// the html renderer with Standalone=false to produce a body fragment, then
// extracts just the portion we want.
func renderChapterBody(ch chapter, doc *ast.Document) (string, error) {
	// Build a synthetic Document that only carries the chapter's content so
	// the html renderer produces the right scope of output.
	sub := &ast.Document{Attrs: doc.Attrs}
	if ch.Block == nil {
		// front matter: copy blocks before the first section
		for _, b := range doc.Blocks {
			if _, ok := b.(*ast.Section); ok {
				break
			}
			sub.Blocks = append(sub.Blocks, b)
		}
		// include header inlines
		sub.Title = doc.Title
		sub.Subtitle = doc.Subtitle
		sub.Authors = doc.Authors
		sub.Revision = doc.Revision
	} else {
		sub.Blocks = []ast.Block{ch.Block}
	}
	var buf strings.Builder
	if err := html.Render(&buf, sub, html.Options{Standalone: false}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// inlinePlain reproduces the helper from html.inlineToText so this package
// stays independent of html's unexported helpers.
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

func writeFile(zw *zip.Writer, name, content string) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(content))
	return err
}

// =============== XML/XHTML templates ===============

const containerXML = `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="EPUB/package.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`

func wrapXHTML(title, body, lang string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE html>` + "\n")
	b.WriteString(`<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="`)
	b.WriteString(xmlAttr(lang))
	b.WriteString(`" xml:lang="`)
	b.WriteString(xmlAttr(lang))
	b.WriteString("\">\n")
	b.WriteString("<head>\n")
	b.WriteString(`<meta charset="utf-8"/>` + "\n")
	fmt.Fprintf(&b, "<title>%s</title>\n", xmlEscape(title))
	b.WriteString(`<link rel="stylesheet" type="text/css" href="style.css"/>` + "\n")
	b.WriteString("</head>\n<body epub:type=\"bodymatter\">\n")
	b.WriteString(htmlToXHTML(body))
	b.WriteString("\n</body>\n</html>\n")
	return b.String()
}

// htmlToXHTML closes the HTML void elements that the html renderer emits as
// `<br>`, `<hr>`, `<img>`, `<meta>`, `<col>` so the resulting fragment is
// valid XHTML required by EPUB.
func htmlToXHTML(s string) string {
	// Use a small targeted set of substitutions; the html renderer never
	// produces attributes after the tag name without a quote so a string
	// replace is unambiguous.
	for _, pair := range [][2]string{
		{"<br>", "<br/>"},
		{"<hr>", "<hr/>"},
		{"<col>", "<col/>"},
		{"<meta ", "<meta "},
	} {
		s = strings.ReplaceAll(s, pair[0], pair[1])
	}
	// Self-close <img ...> tags - replace closing ">" before another tag.
	s = closeVoidTag(s, "img")
	s = closeVoidTag(s, "meta")
	return s
}

// closeVoidTag turns `<tag attrs>` into `<tag attrs/>` for every occurrence.
func closeVoidTag(s, tag string) string {
	var out strings.Builder
	prefix := "<" + tag
	i := 0
	for i < len(s) {
		idx := strings.Index(s[i:], prefix)
		if idx < 0 {
			out.WriteString(s[i:])
			break
		}
		out.WriteString(s[i : i+idx])
		i += idx
		// find the matching '>'
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			out.WriteString(s[i:])
			break
		}
		segment := s[i : i+end]
		if strings.HasSuffix(segment, "/") {
			out.WriteString(segment)
			out.WriteString(">")
		} else {
			out.WriteString(segment)
			out.WriteString("/>")
		}
		i += end + 1
	}
	return out.String()
}

func buildNavXHTML(chapters []chapterFile, title, lang string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE html>` + "\n")
	b.WriteString(`<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="`)
	b.WriteString(xmlAttr(lang))
	b.WriteString(`" xml:lang="`)
	b.WriteString(xmlAttr(lang))
	b.WriteString("\">\n")
	b.WriteString("<head>\n")
	b.WriteString(`<meta charset="utf-8"/>` + "\n")
	fmt.Fprintf(&b, "<title>%s</title>\n", xmlEscape(title))
	b.WriteString(`<link rel="stylesheet" type="text/css" href="style.css"/>` + "\n")
	b.WriteString("</head>\n<body>\n")
	b.WriteString(`<nav epub:type="toc" id="toc">` + "\n")
	b.WriteString("<h1>Table of Contents</h1>\n<ol>\n")
	for _, c := range chapters {
		fmt.Fprintf(&b, `<li><a href="%s">%s</a></li>`+"\n",
			xmlAttr(stripEPUBPrefix(c.Path)), xmlEscape(c.Title))
	}
	b.WriteString("</ol>\n</nav>\n")
	b.WriteString(`<nav epub:type="landmarks" hidden="">` + "\n")
	b.WriteString("<h2>Landmarks</h2>\n<ol>\n")
	if len(chapters) > 0 {
		fmt.Fprintf(&b, `<li><a epub:type="bodymatter" href="%s">Body</a></li>`+"\n",
			xmlAttr(stripEPUBPrefix(chapters[0].Path)))
	}
	b.WriteString("</ol>\n</nav>\n")
	b.WriteString("</body>\n</html>\n")
	return b.String()
}

func stripEPUBPrefix(p string) string {
	return strings.TrimPrefix(p, "EPUB/")
}

func buildPackageOPF(chapters []chapterFile, identifier string, opts Options) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<package xmlns="http://www.idpf.org/2007/opf" version="3.0"`)
	b.WriteString(` unique-identifier="bookid" xml:lang="`)
	b.WriteString(xmlAttr(opts.Language))
	b.WriteString(`">` + "\n")

	// metadata
	b.WriteString(`<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">` + "\n")
	fmt.Fprintf(&b, `<dc:identifier id="bookid">%s</dc:identifier>`+"\n", xmlEscape(identifier))
	fmt.Fprintf(&b, "<dc:title>%s</dc:title>\n", xmlEscape(opts.Title))
	fmt.Fprintf(&b, "<dc:language>%s</dc:language>\n", xmlEscape(opts.Language))
	for i, a := range opts.Authors {
		fmt.Fprintf(&b, `<dc:creator id="author%d">%s</dc:creator>`+"\n", i+1, xmlEscape(a))
		fmt.Fprintf(&b, `<meta refines="#author%d" property="role" scheme="marc:relators">aut</meta>`+"\n", i+1)
	}
	if opts.Publisher != "" {
		fmt.Fprintf(&b, "<dc:publisher>%s</dc:publisher>\n", xmlEscape(opts.Publisher))
	}
	fmt.Fprintf(&b, "<dc:date>%s</dc:date>\n", opts.PublishDate.Format("2006-01-02"))
	fmt.Fprintf(&b, `<meta property="dcterms:modified">%s</meta>`+"\n",
		opts.PublishDate.UTC().Format("2006-01-02T15:04:05Z"))
	b.WriteString("</metadata>\n")

	// manifest
	b.WriteString("<manifest>\n")
	b.WriteString(`<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>` + "\n")
	b.WriteString(`<item id="css" href="style.css" media-type="text/css"/>` + "\n")
	for _, c := range chapters {
		fmt.Fprintf(&b, `<item id="%s" href="%s" media-type="application/xhtml+xml"/>`+"\n",
			xmlAttr(c.ID), xmlAttr(stripEPUBPrefix(c.Path)))
	}
	b.WriteString("</manifest>\n")

	// spine
	b.WriteString(`<spine>` + "\n")
	for _, c := range chapters {
		fmt.Fprintf(&b, `<itemref idref="%s"/>`+"\n", xmlAttr(c.ID))
	}
	b.WriteString("</spine>\n")
	b.WriteString("</package>\n")
	return b.String()
}

// =============== XML helpers ===============

func xmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		"\"", "&quot;",
		"'", "&apos;",
	)
	return r.Replace(s)
}

func xmlAttr(s string) string {
	return xmlEscape(s)
}

// =============== default CSS ===============

const defaultCSS = `@charset "UTF-8";
html, body { margin: 0; padding: 0; }
body { font-family: serif; line-height: 1.5; padding: 1em; }
h1, h2, h3, h4, h5, h6 { font-family: sans-serif; }
h1 { font-size: 1.8em; margin: 1em 0 0.4em; }
h2 { font-size: 1.4em; margin: 1.2em 0 0.4em; border-bottom: 1px solid #ccc; padding-bottom: 0.2em; }
h3 { font-size: 1.2em; margin: 1em 0 0.3em; }
p { margin: 0.5em 0; text-align: justify; orphans: 2; widows: 2; }
code { font-family: monospace; background: #f4f4f6; padding: 0 0.2em; border-radius: 3px; }
pre { background: #f4f4f6; padding: 0.6em; overflow: auto; border-radius: 4px; }
pre code { background: transparent; padding: 0; }
.admonitionblock { border-left: 4px solid #999; padding-left: 0.8em; margin: 0.8em 0; }
.admonitionblock.note { border-left-color: #468ee9; }
.admonitionblock.tip { border-left-color: #45a049; }
.admonitionblock.warning { border-left-color: #f0ad4e; }
.admonitionblock.caution { border-left-color: #d9534f; }
.admonitionblock.important { border-left-color: #b94a48; }
.quoteblock { border-left: 4px solid #ccc; padding-left: 0.8em; font-style: italic; }
.sidebarblock { background: #fcfcef; border: 1px solid #ebe3ad; padding: 0.6em 0.8em; border-radius: 4px; }
table.tableblock { border-collapse: collapse; width: 100%; }
table.tableblock th, table.tableblock td { border: 1px solid #aaa; padding: 0.3em 0.5em; vertical-align: top; }
table.tableblock thead { background: #f0f0f0; }
img { max-width: 100%; }
nav#toc ol { list-style-type: none; padding-left: 1em; }
`
