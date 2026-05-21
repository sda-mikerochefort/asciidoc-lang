// Command asciidoc is a small CLI wrapper around the Go AsciiDoc processor.
//
// Usage:
//
//	asciidoc convert [-o out.html] [-a name=value]... [--embedded] [--no-css] file.adoc
//	asciidoc validate [-a name=value]... [--strict] file.adoc
//	asciidoc dump-ast file.adoc
//
// Run `asciidoc -h` for the full list of flags.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/eclipse/asciidoc-lang/tooling/epub"
	"github.com/eclipse/asciidoc-lang/tooling/html"
	"github.com/eclipse/asciidoc-lang/tooling/parser"
	"github.com/eclipse/asciidoc-lang/tooling/pdf"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "convert":
		err = runConvert(args)
	case "validate":
		err = runValidate(args)
	case "dump-ast":
		err = runDumpAST(args)
	case "-h", "--help", "help":
		usage(os.Stdout)
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "asciidoc: %v\n", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `asciidoc - a Go-based AsciiDoc processor

Usage:
  asciidoc convert  [flags] <file.adoc>   Convert an AsciiDoc file to HTML5.
  asciidoc validate [flags] <file.adoc>   Parse and report diagnostics only.
  asciidoc dump-ast          <file.adoc>  Print the AST as JSON (for debugging).

Common flags (convert/validate):
  -o, --output <path>      Output path (default: derived from input, or stdout with "-").
  -a, --attribute name=val Set or override a document attribute (repeatable).
      --base-dir <path>    Base directory for include:: resolution.
      --safe-mode <mode>   safe (default), secure, or unsafe.
      --strict             Treat warnings as errors (validate, convert).
      --format <fmt>       Output format: html (default), epub, pdf.
      --embedded           HTML only: emit only the <body> content.
      --no-css             HTML/EPUB only: skip the bundled stylesheet.
      --lang <code>        Output language code (default "en").
      --quiet              Suppress diagnostics on stderr.`)
}

// flags shared by convert/validate.
type sharedFlags struct {
	attrs    attrFlag
	output   string
	baseDir  string
	safeMode string
	strict   bool
	embedded bool
	noCSS    bool
	lang     string
	quiet    bool
	format   string
}

func newFlagSet(name string) (*flag.FlagSet, *sharedFlags) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	sf := &sharedFlags{}
	fs.Var(&sf.attrs, "a", "set a document attribute (name=value or !name to unset); repeatable")
	fs.Var(&sf.attrs, "attribute", "set a document attribute (name=value or !name to unset); repeatable")
	fs.StringVar(&sf.output, "o", "", "output path")
	fs.StringVar(&sf.output, "output", "", "output path")
	fs.StringVar(&sf.baseDir, "base-dir", "", "base directory for include resolution")
	fs.StringVar(&sf.safeMode, "safe-mode", "safe", "safe mode: safe, secure, or unsafe")
	fs.BoolVar(&sf.strict, "strict", false, "treat warnings as errors")
	fs.BoolVar(&sf.embedded, "embedded", false, "emit only body content")
	fs.BoolVar(&sf.noCSS, "no-css", false, "skip default stylesheet")
	fs.StringVar(&sf.lang, "lang", "en", "html lang attribute")
	fs.BoolVar(&sf.quiet, "quiet", false, "suppress diagnostics on stderr")
	fs.StringVar(&sf.format, "format", "html", "output format: html, epub, or pdf")
	fs.StringVar(&sf.format, "f", "html", "output format (shorthand)")
	return fs, sf
}

func runConvert(args []string) error {
	fs, sf := newFlagSet("convert")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("convert: expected exactly one input file")
	}
	in := fs.Arg(0)

	doc, report, err := parser.ParseFile(in, parser.Options{
		BaseDir:    sf.baseDir,
		Attributes: sf.attrs.values,
		SafeMode:   sf.safeMode,
	})
	if err != nil {
		return err
	}
	if !sf.quiet {
		report.Render(os.Stderr)
	}
	if report.HasErrors() {
		return errors.New("conversion aborted: parse errors found")
	}
	if sf.strict {
		if e, w := report.Counts(); e > 0 || w > 0 {
			return fmt.Errorf("strict mode: %d error(s), %d warning(s)", e, w)
		}
	}

	format := strings.ToLower(sf.format)
	if format != "html" && format != "epub" && format != "pdf" {
		return fmt.Errorf("convert: unknown format %q (expected html, epub, or pdf)", sf.format)
	}

	out := sf.output
	if out == "" {
		out = defaultOutput(in, format)
	}
	var w io.Writer
	if out == "-" {
		w = os.Stdout
	} else {
		f, err := os.Create(out)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}

	switch format {
	case "html":
		opts := html.Options{
			Standalone: !sf.embedded,
			Lang:       sf.lang,
		}
		if sf.noCSS {
			opts.EmbeddedCSS = "/* css disabled */"
		}
		return html.Render(w, doc, opts)
	case "epub":
		opts := epub.Options{Language: sf.lang}
		if sf.noCSS {
			opts.CSS = "/* css disabled */"
		}
		return epub.Render(w, doc, opts)
	case "pdf":
		opts := pdf.Options{Lang: sf.lang}
		return pdf.Render(w, doc, opts)
	}
	return nil
}

func runValidate(args []string) error {
	fs, sf := newFlagSet("validate")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("validate: expected exactly one input file")
	}
	in := fs.Arg(0)
	_, report, err := parser.ParseFile(in, parser.Options{
		BaseDir:    sf.baseDir,
		Attributes: sf.attrs.values,
		SafeMode:   sf.safeMode,
	})
	if err != nil {
		return err
	}
	report.Render(os.Stdout)
	errs, warns := report.Counts()
	fmt.Fprintf(os.Stdout, "\n%d error(s), %d warning(s)\n", errs, warns)
	if errs > 0 || (sf.strict && warns > 0) {
		os.Exit(1)
	}
	return nil
}

func runDumpAST(args []string) error {
	if len(args) != 1 {
		return errors.New("dump-ast: expected exactly one input file")
	}
	doc, report, err := parser.ParseFile(args[0], parser.Options{})
	if err != nil {
		return err
	}
	report.Render(os.Stderr)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// attrFlag implements flag.Value for repeated -a/--attribute options.
type attrFlag struct {
	values map[string]string
}

func (a *attrFlag) String() string {
	if a.values == nil {
		return ""
	}
	parts := make([]string, 0, len(a.values))
	for k, v := range a.values {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ",")
}

func (a *attrFlag) Set(value string) error {
	if a.values == nil {
		a.values = map[string]string{}
	}
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "!") {
		// signal "unset" by mapping to empty value with a leading "!"
		a.values["!"+value[1:]] = ""
		return nil
	}
	idx := strings.IndexByte(value, '=')
	if idx < 0 {
		// boolean attribute (set without value)
		a.values[value] = ""
		return nil
	}
	a.values[value[:idx]] = value[idx+1:]
	return nil
}

func defaultOutput(in, format string) string {
	base := filepath.Base(in)
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		base = base[:dot]
	}
	ext := ".html"
	switch format {
	case "epub":
		ext = ".epub"
	case "pdf":
		ext = ".pdf"
	}
	return filepath.Join(filepath.Dir(in), base+ext)
}
