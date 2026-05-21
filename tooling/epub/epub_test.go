package epub

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/eclipse/asciidoc-lang/tooling/parser"
)

const sampleSrc = `= My Book
Jane Doe

This is the preamble.

== Chapter One

Body of chapter one with *bold* text.

== Chapter Two

Body of chapter two.
`

func renderEPUB(t *testing.T) *zip.Reader {
	t.Helper()
	doc, _, err := parser.Parse("test.adoc", sampleSrc, parser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, doc, Options{Identifier: "urn:test:1"}); err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMimetypeIsFirstAndUncompressed(t *testing.T) {
	r := renderEPUB(t)
	if len(r.File) == 0 || r.File[0].Name != "mimetype" {
		t.Fatalf("first entry is not mimetype: %+v", r.File[0])
	}
	if r.File[0].Method != zip.Store {
		t.Errorf("mimetype must use Store (no compression), got method %d", r.File[0].Method)
	}
	rc, err := r.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	if string(data) != "application/epub+zip" {
		t.Errorf("mimetype content = %q", data)
	}
}

func TestContainerAndPackageWellFormed(t *testing.T) {
	r := renderEPUB(t)
	expected := []string{
		"META-INF/container.xml",
		"EPUB/package.opf",
		"EPUB/nav.xhtml",
		"EPUB/style.css",
		"EPUB/chapter01.xhtml",
	}
	have := map[string]bool{}
	for _, f := range r.File {
		have[f.Name] = true
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		// XML files should parse
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".opf") || strings.HasSuffix(f.Name, ".xhtml") {
			dec := xml.NewDecoder(bytes.NewReader(data))
			for {
				_, err := dec.Token()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("%s is malformed XML: %v", f.Name, err)
					break
				}
			}
		}
	}
	for _, p := range expected {
		if !have[p] {
			t.Errorf("archive missing %s", p)
		}
	}
}

func TestPackageMetadata(t *testing.T) {
	r := renderEPUB(t)
	body := readFile(t, r, "EPUB/package.opf")
	for _, want := range []string{
		`<dc:title>My Book</dc:title>`,
		`<dc:identifier id="bookid">urn:test:1</dc:identifier>`,
		`<dc:creator id="author1">Jane Doe</dc:creator>`,
		`<itemref idref="chap01"/>`,
		`properties="nav"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("package.opf missing %q", want)
		}
	}
}

func TestNavListsChapters(t *testing.T) {
	r := renderEPUB(t)
	body := readFile(t, r, "EPUB/nav.xhtml")
	if !strings.Contains(body, `epub:type="toc"`) {
		t.Error("nav.xhtml missing toc nav element")
	}
	if !strings.Contains(body, "Chapter One") || !strings.Contains(body, "Chapter Two") {
		t.Errorf("nav.xhtml missing chapter entries:\n%s", body)
	}
}

func TestChapterUsesXHTMLVoidElements(t *testing.T) {
	r := renderEPUB(t)
	body := readFile(t, r, "EPUB/chapter01.xhtml")
	if strings.Contains(body, "<br>") || strings.Contains(body, "<hr>") {
		t.Errorf("chapter contains HTML void tags; EPUB requires XHTML self-closing:\n%s", body)
	}
}

func readFile(t *testing.T, r *zip.Reader, name string) string {
	t.Helper()
	for _, f := range r.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			b, _ := io.ReadAll(rc)
			return string(b)
		}
	}
	t.Fatalf("file %s not found in archive", name)
	return ""
}
