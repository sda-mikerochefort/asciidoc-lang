package parser

import (
	"strings"
	"testing"

	"github.com/eclipse/asciidoc-lang/tooling/ast"
)

func parse(t *testing.T, src string) *ast.Document {
	t.Helper()
	doc, report, err := Parse("test.adoc", src, Options{})
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if report.HasErrors() {
		var buf strings.Builder
		report.Render(&buf)
		t.Fatalf("unexpected errors:\n%s", buf.String())
	}
	return doc
}

func TestHeaderParsing(t *testing.T) {
	src := `= My Document: With Subtitle
Jane Doe <jane@example.com>; John Smith <john@example.com>
v1.0, 2026-05-21: First release
:doctype: article
:custom: value

Body text.
`
	doc := parse(t, src)
	if got := flatText(doc.Title); got != "My Document" {
		t.Errorf("title = %q, want %q", got, "My Document")
	}
	if doc.Subtitle != "With Subtitle" {
		t.Errorf("subtitle = %q", doc.Subtitle)
	}
	if len(doc.Authors) != 2 {
		t.Fatalf("expected 2 authors, got %d", len(doc.Authors))
	}
	if doc.Authors[0].Email != "jane@example.com" {
		t.Errorf("first author email = %q", doc.Authors[0].Email)
	}
	if doc.Revision.Number != "1.0" || doc.Revision.Date != "2026-05-21" || doc.Revision.Remark != "First release" {
		t.Errorf("revision parsed incorrectly: %+v", doc.Revision)
	}
	if doc.Attrs["custom"] != "value" {
		t.Errorf("attribute entry not stored")
	}
}

func TestSectionLevels(t *testing.T) {
	src := `= Title

== Section A

content

=== Subsection A.1

more content

== Section B
`
	doc := parse(t, src)
	if n := len(doc.Blocks); n != 2 {
		t.Fatalf("expected 2 top-level sections, got %d blocks", n)
	}
	secA, ok := doc.Blocks[0].(*ast.Section)
	if !ok {
		t.Fatalf("expected first block to be a section, got %T", doc.Blocks[0])
	}
	if secA.Level != 1 {
		t.Errorf("section A level = %d, want 1", secA.Level)
	}
	if secA.ID != "_section_a" {
		t.Errorf("section A id = %q, want %q", secA.ID, "_section_a")
	}
	var sub *ast.Section
	for _, b := range secA.Blocks {
		if s, ok := b.(*ast.Section); ok {
			sub = s
		}
	}
	if sub == nil || sub.Level != 2 {
		t.Errorf("expected nested level-2 section under A")
	}
}

func TestParagraphInlineMarkup(t *testing.T) {
	src := `Plain *bold* _italic_ ` + "`mono`" + ` ^sup^ ~sub~ #hl# end.`
	doc, _, err := Parse("t.adoc", src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Blocks) != 1 {
		t.Fatalf("expected one block, got %d", len(doc.Blocks))
	}
	p := doc.Blocks[0].(*ast.Paragraph)
	want := map[string]bool{
		"Strong": false, "Emphasis": false, "Mono": false,
		"Superscript": false, "Subscript": false, "Highlight": false,
	}
	for _, in := range p.Inlines {
		switch in.(type) {
		case *ast.Strong:
			want["Strong"] = true
		case *ast.Emphasis:
			want["Emphasis"] = true
		case *ast.Mono:
			want["Mono"] = true
		case *ast.Superscript:
			want["Superscript"] = true
		case *ast.Subscript:
			want["Subscript"] = true
		case *ast.Highlight:
			want["Highlight"] = true
		}
	}
	for k, ok := range want {
		if !ok {
			t.Errorf("missing %s in inline parse: %#v", k, p.Inlines)
		}
	}
}

func TestListsAndContinuation(t *testing.T) {
	src := `* one
* two
+
attached paragraph
* three
`
	doc := parse(t, src)
	if len(doc.Blocks) != 1 {
		t.Fatalf("got %d blocks", len(doc.Blocks))
	}
	l := doc.Blocks[0].(*ast.List)
	if l.Kind != "unordered" {
		t.Errorf("kind = %s", l.Kind)
	}
	if len(l.Items) != 3 {
		t.Fatalf("items = %d", len(l.Items))
	}
	if len(l.Items[1].Blocks) != 1 {
		t.Errorf("expected attached block on item 2, got %d", len(l.Items[1].Blocks))
	}
}

func TestDescriptionList(t *testing.T) {
	src := `Term 1::
Description 1
Term 2::
Description 2
`
	doc := parse(t, src)
	l, ok := doc.Blocks[0].(*ast.List)
	if !ok || l.Kind != "description" {
		t.Fatalf("expected description list, got %T %v", doc.Blocks[0], l)
	}
	if len(l.Items) != 2 {
		t.Errorf("items = %d", len(l.Items))
	}
}

func TestDelimitedListing(t *testing.T) {
	src := "[source,python]\n----\nprint('hi')\n----\n"
	doc := parse(t, src)
	l := doc.Blocks[0].(*ast.Listing)
	if l.Language != "python" {
		t.Errorf("language = %q", l.Language)
	}
	if got := strings.Join(l.Lines, "\n"); got != "print('hi')" {
		t.Errorf("lines = %q", got)
	}
}

func TestAdmonitionParagraph(t *testing.T) {
	src := "NOTE: This is a note.\nWith a second line.\n"
	doc := parse(t, src)
	a, ok := doc.Blocks[0].(*ast.Admonition)
	if !ok {
		t.Fatalf("expected Admonition, got %T", doc.Blocks[0])
	}
	if a.Kind != "NOTE" {
		t.Errorf("kind = %q", a.Kind)
	}
}

func TestTableHeader(t *testing.T) {
	src := `[cols="2", options="header"]
|===
| H1 | H2
| a  | b
| c  | d
|===
`
	doc := parse(t, src)
	tbl := doc.Blocks[0].(*ast.Table)
	if !tbl.HasHeader {
		t.Error("expected header")
	}
	if tbl.Cols != 2 {
		t.Errorf("cols = %d", tbl.Cols)
	}
	if len(tbl.Rows) != 3 {
		t.Errorf("rows = %d", len(tbl.Rows))
	}
}

func TestUnclosedBlockReportsError(t *testing.T) {
	src := "----\nunclosed listing\n"
	_, report, err := Parse("t.adoc", src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.HasErrors() {
		t.Error("expected unclosed-block error")
	}
}

func TestXRefValidation(t *testing.T) {
	src := `= Doc

== Real Section

See <<missing-section>>.
`
	_, report, err := Parse("t.adoc", src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range report.Entries() {
		if d.Code == "unresolved-xref" {
			found = true
		}
	}
	if !found {
		t.Error("expected unresolved-xref diagnostic")
	}
}

func TestAttributeReferenceSubstitution(t *testing.T) {
	src := `:project: AsciiDoc

Welcome to {project}.
`
	doc := parse(t, src)
	p := doc.Blocks[0].(*ast.Paragraph)
	text := flatText(p.Inlines)
	if !strings.Contains(text, "AsciiDoc") {
		t.Errorf("expected attribute substitution, got %q", text)
	}
}

func TestAutolink(t *testing.T) {
	src := "See https://example.com for more.\n"
	doc := parse(t, src)
	p := doc.Blocks[0].(*ast.Paragraph)
	var foundLink bool
	for _, n := range p.Inlines {
		if _, ok := n.(*ast.Link); ok {
			foundLink = true
		}
	}
	if !foundLink {
		t.Error("expected autolink to be parsed")
	}
}

func TestInlineMacroImage(t *testing.T) {
	src := "Inline image image:logo.png[Logo,32,32] here.\n"
	doc := parse(t, src)
	p := doc.Blocks[0].(*ast.Paragraph)
	var found bool
	for _, n := range p.Inlines {
		if img, ok := n.(*ast.InlineImage); ok {
			found = true
			if img.Target != "logo.png" || img.Alt != "Logo" {
				t.Errorf("image fields = %+v", img)
			}
		}
	}
	if !found {
		t.Error("expected InlineImage node")
	}
}

func TestThematicAndPageBreak(t *testing.T) {
	src := "para one\n\n'''\n\npara two\n\n<<<\n\npara three\n"
	doc := parse(t, src)
	var brs, pbs int
	for _, b := range doc.Blocks {
		switch b.(type) {
		case *ast.ThematicBreak:
			brs++
		case *ast.PageBreak:
			pbs++
		}
	}
	if brs != 1 || pbs != 1 {
		t.Errorf("breaks: thematic=%d page=%d", brs, pbs)
	}
}

func TestChecklist(t *testing.T) {
	src := "* [x] Done\n* [ ] Pending\n"
	doc := parse(t, src)
	l := doc.Blocks[0].(*ast.List)
	if l.Kind != "checklist" {
		t.Errorf("kind = %s", l.Kind)
	}
	if len(l.Items) != 2 {
		t.Fatalf("items = %d", len(l.Items))
	}
	if l.Items[0].Checked == nil || !*l.Items[0].Checked {
		t.Error("first item should be checked")
	}
	if l.Items[1].Checked == nil || *l.Items[1].Checked {
		t.Error("second item should be unchecked")
	}
}

func flatText(nodes []ast.Inline) string {
	var b strings.Builder
	for _, n := range nodes {
		switch v := n.(type) {
		case *ast.Text:
			b.WriteString(v.Value)
		case *ast.Strong:
			b.WriteString(flatText(v.Children))
		case *ast.Emphasis:
			b.WriteString(flatText(v.Children))
		case *ast.Mono:
			b.WriteString(flatText(v.Children))
		case *ast.Span:
			b.WriteString(flatText(v.Children))
		case *ast.Highlight:
			b.WriteString(flatText(v.Children))
		}
	}
	return b.String()
}
