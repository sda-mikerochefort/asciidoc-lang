package pdf

// Standard 14 fonts are PDF readers' built-in fonts and never need to be
// embedded in the file. We use Helvetica family for body text and Courier
// for monospaced runs. The width tables below come from the Adobe Font
// Metrics (AFM) files distributed with the Acrobat Software Development Kit.
// Values are in PDF font units (1/1000 of em).

// FontKind selects one of the four standard fonts the renderer uses.
type FontKind int

const (
	FontRegular FontKind = iota
	FontBold
	FontItalic
	FontBoldItalic
	FontMono
)

// Name returns the PDF base-font name corresponding to the kind.
func (f FontKind) Name() string {
	switch f {
	case FontBold:
		return "Helvetica-Bold"
	case FontItalic:
		return "Helvetica-Oblique"
	case FontBoldItalic:
		return "Helvetica-BoldOblique"
	case FontMono:
		return "Courier"
	default:
		return "Helvetica"
	}
}

// runeWidth returns the width of r in font units for the given font kind.
// Characters outside the WinAnsi encoding fall back to the average lowercase
// width so layout estimates do not blow up; the rendering pipeline replaces
// such characters with WinAnsi-safe equivalents before emitting the page
// content stream.
func runeWidth(f FontKind, r rune) int {
	if f == FontMono {
		return 600 // Courier is uniform width
	}
	if r >= 0 && int(r) < len(helveticaWidths) {
		w := helveticaWidths[r]
		if w != 0 {
			if f == FontBold || f == FontBoldItalic {
				return adjustBold(r, w)
			}
			return w
		}
	}
	// Latin-1 supplement characters (0x80-0xFF) often have widths similar to
	// the lowercase average.
	return 500
}

// adjustBold applies a small per-glyph bump to approximate the slightly
// wider Helvetica-Bold metrics without shipping a full second AFM table.
// The 10% bump approximates the typical Helvetica-Bold vs Helvetica spread.
func adjustBold(r rune, w int) int {
	return (w * 11) / 10
}

// helveticaWidths maps a Unicode code point (limited to the WinAnsi-mappable
// range) to its width in Helvetica. The table is sparse: zero values fall
// back to the lookup above. Indices outside 0..255 are zero except for a
// handful of common typographic characters used by the substitution pass.
var helveticaWidths = func() []int {
	t := make([]int, 0x2200)
	// space and basic punctuation
	t[0x0020] = 278
	t[0x0021] = 278
	t[0x0022] = 355
	t[0x0023] = 556
	t[0x0024] = 556
	t[0x0025] = 889
	t[0x0026] = 667
	t[0x0027] = 191
	t[0x0028] = 333
	t[0x0029] = 333
	t[0x002A] = 389
	t[0x002B] = 584
	t[0x002C] = 278
	t[0x002D] = 333
	t[0x002E] = 278
	t[0x002F] = 278
	// digits
	for r := rune('0'); r <= '9'; r++ {
		t[r] = 556
	}
	t[0x003A] = 278
	t[0x003B] = 278
	t[0x003C] = 584
	t[0x003D] = 584
	t[0x003E] = 584
	t[0x003F] = 556
	t[0x0040] = 1015
	// uppercase letters
	upper := []int{
		667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833,
		722, 778, 667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611,
	}
	for i, w := range upper {
		t[rune('A'+i)] = w
	}
	t[0x005B] = 278
	t[0x005C] = 278
	t[0x005D] = 278
	t[0x005E] = 469
	t[0x005F] = 556
	t[0x0060] = 333
	// lowercase letters
	lower := []int{
		556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833,
		556, 556, 556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500,
	}
	for i, w := range lower {
		t[rune('a'+i)] = w
	}
	t[0x007B] = 334
	t[0x007C] = 260
	t[0x007D] = 334
	t[0x007E] = 584
	// Latin-1 supplement (common letters used in European text)
	for r := rune(0x00C0); r <= 0x00FF; r++ {
		if r < 0x00E0 {
			t[r] = 667
		} else {
			t[r] = 556
		}
	}
	t[0x00A0] = 278  // nbsp
	t[0x00A9] = 737  // copyright
	t[0x00AE] = 737  // registered
	t[0x00B0] = 400  // degree
	t[0x00B7] = 278  // middle dot
	// Common typographic characters that we keep in the source after
	// substitution; they get remapped to WinAnsi at write time but we still
	// want sane widths for line breaking.
	t[0x2013] = 556 // en dash
	t[0x2014] = 1000 // em dash
	t[0x2018] = 222 // left single quote
	t[0x2019] = 222 // right single quote / apostrophe
	t[0x201C] = 333 // left double quote
	t[0x201D] = 333 // right double quote
	t[0x2022] = 350 // bullet
	t[0x2026] = 1000 // ellipsis
	t[0x2122] = 1000 // trademark
	return t
}()

// winAnsiByte returns the WinAnsiEncoding byte for r if one exists. The
// second return value is false when the rune cannot be represented; callers
// substitute an ASCII approximation in that case.
func winAnsiByte(r rune) (byte, bool) {
	if r < 0x80 {
		return byte(r), true
	}
	if b, ok := winAnsiMap[r]; ok {
		return b, true
	}
	// Latin-1 supplement above 0x9F is identical between Unicode and WinAnsi.
	if r >= 0xA0 && r <= 0xFF {
		return byte(r), true
	}
	return 0, false
}

// winAnsiMap covers the printable characters in the Windows-1252 (WinAnsi)
// supplemental range (0x80-0x9F) that differ from ISO-8859-1.
var winAnsiMap = map[rune]byte{
	0x20AC: 0x80, // euro
	0x201A: 0x82, // single low-9 quote
	0x0192: 0x83, // f hook
	0x201E: 0x84, // double low-9 quote
	0x2026: 0x85, // ellipsis
	0x2020: 0x86, // dagger
	0x2021: 0x87, // double dagger
	0x02C6: 0x88, // modifier circumflex
	0x2030: 0x89, // per mille
	0x0160: 0x8A, // S caron
	0x2039: 0x8B, // single left guillemet
	0x0152: 0x8C, // OE ligature
	0x017D: 0x8E, // Z caron
	0x2018: 0x91, // left single quote
	0x2019: 0x92, // right single quote
	0x201C: 0x93, // left double quote
	0x201D: 0x94, // right double quote
	0x2022: 0x95, // bullet
	0x2013: 0x96, // en dash
	0x2014: 0x97, // em dash
	0x02DC: 0x98, // small tilde
	0x2122: 0x99, // trademark
	0x0161: 0x9A, // s caron
	0x203A: 0x9B, // single right guillemet
	0x0153: 0x9C, // oe ligature
	0x017E: 0x9E, // z caron
	0x0178: 0x9F, // Y diaeresis
}

// asciiFallback returns a printable ASCII approximation for characters that
// cannot be represented in WinAnsiEncoding (e.g., arrows, mathematical
// operators). Anything not in the table is replaced with `?` so missing
// glyphs are still visible to the reader.
func asciiFallback(r rune) string {
	switch r {
	case 0x2192:
		return "->"
	case 0x2190:
		return "<-"
	case 0x21D2:
		return "=>"
	case 0x21D0:
		return "<="
	case 0x2194:
		return "<->"
	case 0x2713:
		return "[x]"
	case 0x2717:
		return "[ ]"
	case 0x00D7:
		return "x"
	case 0x00F7:
		return "/"
	}
	return "?"
}
