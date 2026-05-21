package pdf

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/asciidoc-lang/tooling/parser"
)

const sampleSrc = `= PDF Test Document
Author Name

A first paragraph with *bold*, _italic_, and ` + "`mono`" + ` runs.

== Section One

Some body text under section one.

----
package main

func main() {
  println("hello")
}
----

* item one
* item two
* item three

== Section Two

Visit https://example.com[example].
`

func renderPDF(t *testing.T) []byte {
	t.Helper()
	doc, _, err := parser.Parse("test.adoc", sampleSrc, parser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, doc, Options{Now: time.Date(2026, 5, 21, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPDFHeader(t *testing.T) {
	out := renderPDF(t)
	if !bytes.HasPrefix(out, []byte("%PDF-2.0\n")) {
		t.Errorf("PDF header missing or wrong version: %q", out[:20])
	}
	if !bytes.HasSuffix(bytes.TrimRight(out, "\n"), []byte("%%EOF")) {
		t.Errorf("PDF must end with %%%%EOF, tail: %q", out[len(out)-30:])
	}
}

func TestPDFContainsExpectedObjects(t *testing.T) {
	out := string(renderPDF(t))
	for _, marker := range []string{
		"/Type /Catalog",
		"/Type /Pages",
		"/Type /Page",
		"/Type /Font",
		"/Subtype /Type1",
		"/BaseFont /Helvetica",
		"/Encoding /WinAnsiEncoding",
		"/Producer (asciidoc-lang/tooling)",
		"/Version /2.0",
		"xref",
		"trailer",
		"startxref",
	} {
		if !strings.Contains(out, marker) {
			t.Errorf("PDF missing expected token %q", marker)
		}
	}
}

func TestPDFOutlinesContainSections(t *testing.T) {
	out := string(renderPDF(t))
	if !strings.Contains(out, "/Type /Outlines") {
		t.Error("PDF missing outlines dictionary")
	}
	if !strings.Contains(out, "Section One") {
		t.Errorf("expected Section One in outlines:\n%s", out)
	}
}

func TestPDFLinkAnnotation(t *testing.T) {
	out := string(renderPDF(t))
	if !strings.Contains(out, "/Type /Annot") || !strings.Contains(out, "/Subtype /Link") {
		t.Error("PDF missing link annotation for external URL")
	}
}

func TestWinAnsiSubstitution(t *testing.T) {
	cases := []struct {
		in   string
		want byte
	}{
		{"—", 0x97}, // em-dash
		{"–", 0x96}, // en-dash
		{"…", 0x85}, // ellipsis
		{"™", 0x99}, // trademark
		{"©", 0xA9}, // copyright (unchanged)
	}
	for _, c := range cases {
		out := substituteWinAnsi(c.in)
		if len(out) != 1 || out[0] != c.want {
			t.Errorf("substituteWinAnsi(%q) = %x, want %x", c.in, out, c.want)
		}
	}
	// Arrow should fall back to ASCII
	if got := substituteWinAnsi("→"); got != "->" {
		t.Errorf("arrow fallback = %q", got)
	}
}

func TestPDFPagination(t *testing.T) {
	// Generate a long doc and verify multiple pages are produced.
	var b strings.Builder
	b.WriteString("= Long Doc\n\n")
	for i := 0; i < 100; i++ {
		b.WriteString("A line of repeated paragraph text to fill the page so we can confirm pagination behavior.\n\n")
	}
	doc, _, err := parser.Parse("long.adoc", b.String(), parser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, doc, Options{}); err != nil {
		t.Fatal(err)
	}
	pageCount := strings.Count(buf.String(), "/Type /Page\n")
	if pageCount < 2 {
		t.Errorf("expected multi-page output, got %d /Type /Page entries", pageCount)
	}
}
