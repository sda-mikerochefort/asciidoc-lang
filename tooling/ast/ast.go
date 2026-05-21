// Package ast defines the node model for a parsed AsciiDoc document.
//
// The model is loosely aligned with the Abstract Semantic Graph (ASG)
// described in the AsciiDoc language specification (see spec/outline.adoc):
// blocks form the vertical structure while inline nodes describe horizontal
// runs of marked text inside a block.
package ast

// Position records the source location of a node so that downstream
// validators and converters can produce helpful diagnostics.
type Position struct {
	File string
	Line int // 1-based
	Col  int // 1-based, optional
}

// Attributes captures the metadata shared by every block: positional and
// named entries, plus the well-known shorthands (id, roles, options, style).
type Attributes struct {
	ID         string
	Style      string
	Roles      []string
	Options    []string
	Title      string             // raw block title (before inline parsing)
	Positional []string           // 1-based positional values (index 0 == arg 1)
	Named      map[string]string  // key=value pairs
}

// Get returns the named attribute, then falls back to the positional value at
// the supplied 1-based index when no name matches.
func (a Attributes) Get(name string, pos int) string {
	if a.Named != nil {
		if v, ok := a.Named[name]; ok {
			return v
		}
	}
	if pos >= 1 && pos <= len(a.Positional) {
		return a.Positional[pos-1]
	}
	return ""
}

// HasOption reports whether the given option flag is set.
func (a Attributes) HasOption(name string) bool {
	for _, o := range a.Options {
		if o == name {
			return true
		}
	}
	return false
}

// Block is the interface satisfied by every block-level node.
type Block interface {
	blockNode()
	Pos() Position
}

// BlockBase is embedded by every concrete block type. It carries the source
// position and discharges the [Block] interface contract.
type BlockBase struct{ P Position }

func (b BlockBase) Pos() Position { return b.P }
func (BlockBase) blockNode()      {}

// Document is the root block element of an AsciiDoc document.
type Document struct {
	BlockBase
	Title    []Inline
	Subtitle string
	Authors  []Author
	Revision Revision
	Attrs    map[string]string // document-level attributes (after header)
	Blocks   []Block
}

// Author models an entry from the implicit author line or an explicit
// `author` attribute entry.
type Author struct {
	FirstName  string
	MiddleName string
	LastName   string
	Email      string
}

// FullName returns the author's display name.
func (a Author) FullName() string {
	out := a.FirstName
	if a.MiddleName != "" {
		if out != "" {
			out += " "
		}
		out += a.MiddleName
	}
	if a.LastName != "" {
		if out != "" {
			out += " "
		}
		out += a.LastName
	}
	return out
}

// Revision captures the implicit revision line (number, date, remark).
type Revision struct {
	Number string
	Date   string
	Remark string
}

// Section is a heading-anchored compound block.
type Section struct {
	BlockBase
	Level  int
	ID     string
	Title  []Inline
	Attrs  Attributes
	Blocks []Block
}

// Paragraph is the default leaf block.
type Paragraph struct {
	BlockBase
	Inlines []Inline
	Attrs   Attributes
}

// Admonition wraps a paragraph or compound block with a kind label
// (NOTE, TIP, WARNING, CAUTION, IMPORTANT).
type Admonition struct {
	BlockBase
	Kind   string
	Blocks []Block
	Attrs  Attributes
}

// Listing represents a source-code / listing block (delimited by `----`).
type Listing struct {
	BlockBase
	Language string
	Lines    []string
	Attrs    Attributes
}

// Literal represents a literal block (delimited by `....`) or an indented
// literal paragraph.
type Literal struct {
	BlockBase
	Lines []string
	Attrs Attributes
}

// Quote represents a delimited quote block (delimiter `____`).
type Quote struct {
	BlockBase
	Attribution string
	Citation    string
	Blocks      []Block
	Attrs       Attributes
}

// Verse is a verse-style block (delimiter `____` with `verse` style).
type Verse struct {
	BlockBase
	Attribution string
	Citation    string
	Lines       []string
	Attrs       Attributes
}

// Example is a delimited example block (`====`).
type Example struct {
	BlockBase
	Blocks      []Block
	Attrs       Attributes
	Collapsible bool
}

// Sidebar is a delimited sidebar (`****`).
type Sidebar struct {
	BlockBase
	Blocks []Block
	Attrs  Attributes
}

// Open is a delimited open block (`--`).
type Open struct {
	BlockBase
	Blocks []Block
	Attrs  Attributes
}

// Passthrough is a delimited passthrough block (`++++`).
type Passthrough struct {
	BlockBase
	Lines []string
	Attrs Attributes
}

// ThematicBreak is a horizontal rule (`'''` or `---`).
type ThematicBreak struct {
	BlockBase
}

// PageBreak forces a page break (`<<<`).
type PageBreak struct {
	BlockBase
}

// ImageBlock is the block image macro (`image::target[]`).
type ImageBlock struct {
	BlockBase
	Target string
	Alt    string
	Width  string
	Height string
	Link   string
	Attrs  Attributes
}

// VideoBlock is the block video macro (`video::target[]`).
type VideoBlock struct {
	BlockBase
	Target string
	Attrs  Attributes
}

// AudioBlock is the block audio macro (`audio::target[]`).
type AudioBlock struct {
	BlockBase
	Target string
	Attrs  Attributes
}

// TOCMacro requests an in-flow table of contents.
type TOCMacro struct {
	BlockBase
}

// List models any of the standard list types (ordered, unordered, checklist).
type List struct {
	BlockBase
	Kind  string // "ordered" | "unordered" | "checklist" | "description"
	Items []ListItem
	Attrs Attributes
}

// ListItem is a single entry within a List.
type ListItem struct {
	Marker    string
	Term      []Inline // populated only for description lists
	Principal []Inline
	Checked   *bool // populated only for checklists
	Blocks    []Block
}

// Table is a delimited table block (`|===`).
type Table struct {
	BlockBase
	HasHeader bool
	HasFooter bool
	Rows      []TableRow
	Cols      int
	Attrs     Attributes
}

// TableRow is a row of cells inside a Table.
type TableRow struct {
	Cells []TableCell
}

// TableCell holds either inline content (default) or nested blocks
// (when the cell uses the AsciiDoc cell style).
type TableCell struct {
	Style   byte // 'd', 's', 'e', 'm', 'l', 'a', 'h'
	Inlines []Inline
	Blocks  []Block
}

// Inline is the interface satisfied by every inline-level node.
type Inline interface {
	inlineNode()
}

type inlineBase struct{}

func (inlineBase) inlineNode() {}

// Text is uninterpreted character data.
type Text struct {
	inlineBase
	Value string
}

// Strong models *bold* text.
type Strong struct {
	inlineBase
	Children []Inline
}

// Emphasis models _italic_ text.
type Emphasis struct {
	inlineBase
	Children []Inline
}

// Mono models `monospaced` text.
type Mono struct {
	inlineBase
	Children []Inline
}

// Highlight models #marked# text.
type Highlight struct {
	inlineBase
	Children []Inline
	Roles    []string
}

// Superscript models ^super^ text.
type Superscript struct {
	inlineBase
	Children []Inline
}

// Subscript models ~sub~ text.
type Subscript struct {
	inlineBase
	Children []Inline
}

// LineBreak models a forced hard line break (` +` at end of line).
type LineBreak struct {
	inlineBase
}

// Link models a URL macro or autolink.
type Link struct {
	inlineBase
	URL    string
	Text   []Inline
	Window string
}

// XRef models a cross-reference (`<<id>>` or `xref:id[]`).
type XRef struct {
	inlineBase
	Target string
	Text   []Inline
}

// Anchor models an inline anchor that registers an id at this location.
type Anchor struct {
	inlineBase
	ID      string
	Reftext string
}

// InlineImage models `image:target[]`.
type InlineImage struct {
	inlineBase
	Target string
	Alt    string
	Attrs  Attributes
}

// Footnote models `footnote:[text]`.
type Footnote struct {
	inlineBase
	ID   string
	Text []Inline
}

// AttributeRef is an unresolved `{attr}` reference. The parser eagerly
// substitutes known refs, so any remaining reference is preserved verbatim
// in the converted output (matching Asciidoctor's "warn" fallback).
type AttributeRef struct {
	inlineBase
	Name string
}

// Entity is a character reference such as `&copy;` or `&#8212;`.
type Entity struct {
	inlineBase
	Raw string // raw HTML entity literal (e.g. "&copy;")
}

// Span groups inline children under one or more roles ([.role]#text#).
type Span struct {
	inlineBase
	ID       string
	Roles    []string
	Children []Inline
}

// RawInline is raw output emitted verbatim by inline converters
// (the inline counterpart of a passthrough block).
type RawInline struct {
	inlineBase
	Content string
}
