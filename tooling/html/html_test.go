package html

import (
	"bytes"
	"strings"
	"testing"

	"github.com/eclipse/asciidoc-lang/tooling/parser"
)

func render(t *testing.T, src string) string {
	t.Helper()
	doc, report, err := parser.Parse("test.adoc", src, parser.Options{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if report.HasErrors() {
		var buf strings.Builder
		report.Render(&buf)
		t.Fatalf("parse errors:\n%s", buf.String())
	}
	var buf bytes.Buffer
	if err := Render(&buf, doc, Options{Standalone: false}); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func TestRenderParagraph(t *testing.T) {
	out := render(t, "Hello *world*!\n")
	if !strings.Contains(out, "<p>Hello <strong>world</strong>!</p>") {
		t.Errorf("paragraph output mismatch:\n%s", out)
	}
}

func TestRenderSectionWithID(t *testing.T) {
	out := render(t, "= Doc\n\n[#intro]\n== Introduction\n\nHi.\n")
	if !strings.Contains(out, `<h2 id="intro">Introduction</h2>`) {
		t.Errorf("expected anchored section heading:\n%s", out)
	}
}

func TestRenderListing(t *testing.T) {
	src := "[source,go]\n----\nfmt.Println(\"hi\")\n----\n"
	out := render(t, src)
	if !strings.Contains(out, `<code class="language-go" data-lang="go">`) {
		t.Errorf("expected language attribute, got:\n%s", out)
	}
	if !strings.Contains(out, "fmt.Println(&#34;hi&#34;)") {
		t.Errorf("expected escaped content")
	}
}

func TestRenderAdmonition(t *testing.T) {
	out := render(t, "TIP: be kind\n")
	if !strings.Contains(out, `admonitionblock tip`) {
		t.Errorf("expected tip class, got:\n%s", out)
	}
}

func TestRenderTable(t *testing.T) {
	src := "[cols=\"2\",options=\"header\"]\n|===\n| H1 | H2\n| a | b\n|===\n"
	out := render(t, src)
	if !strings.Contains(out, "<thead>") {
		t.Errorf("expected <thead>")
	}
	if !strings.Contains(out, "<th class=\"tableblock halign-left valign-top\">H1") {
		t.Errorf("expected header cell, got:\n%s", out)
	}
}

func TestRenderXRefAndLink(t *testing.T) {
	src := "= Doc\n\n[#intro]\n== Introduction\n\nSee https://example.com[example] and <<intro>>.\n"
	out := render(t, src)
	if !strings.Contains(out, `href="https://example.com"`) {
		t.Errorf("expected external link")
	}
	if !strings.Contains(out, `href="#intro"`) {
		t.Errorf("expected xref")
	}
}

func TestRenderChecklist(t *testing.T) {
	out := render(t, "* [x] one\n* [ ] two\n")
	if !strings.Contains(out, `ulist checklist`) {
		t.Errorf("expected checklist class:\n%s", out)
	}
	if !strings.Contains(out, "&#10003;") {
		t.Errorf("expected check mark")
	}
}

func TestRenderHardBreak(t *testing.T) {
	out := render(t, "line one +\nline two\n")
	if !strings.Contains(out, "<br>") {
		t.Errorf("expected <br>:\n%s", out)
	}
}
