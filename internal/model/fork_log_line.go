package model

import (
	"bytes"
	"regexp"
	"unicode/utf8"

	"github.com/derailed/tcell/v2"
	"github.com/derailed/tview"
	runewidth "github.com/mattn/go-runewidth"
)

const logTabSize = 4

var (
	logColorTagRX  = regexp.MustCompile(`^\[([a-zA-Z]+|#[0-9a-zA-Z]{6}|\-)?:([a-zA-Z]+|#[0-9a-zA-Z]{6}|\-)?:([lbdru]+|\-)?\]`)
	logEscapeTagRX = regexp.MustCompile(`^\[([a-zA-Z0-9_,;: \-."#]+)\[(\[*)\]`)
)

type LogCell struct {
	R     rune
	W     int
	Off   int
	Style tcell.Style
}

type LogLine struct {
	Cells []LogCell
	Plain string
	Width int
}

func ParseLogLine(text []byte, base tcell.Style, withCells bool) LogLine {
	if bytes.IndexByte(text, 0x1b) >= 0 {
		text = tview.TranslateANSI(text)
	}
	p := logLineParser{base: base, style: base, withCells: withCells}
	p.plain.Grow(len(text))
	if withCells {
		p.cells = make([]LogCell, 0, len(text))
	}
	p.parse(text)

	return LogLine{Cells: p.cells, Plain: p.plain.String(), Width: p.width}
}

type logLineParser struct {
	base, style tcell.Style
	withCells   bool
	cells       []LogCell
	plain       bytes.Buffer
	width       int
}

func (p *logLineParser) parse(text []byte) {
	for i := 0; i < len(text); {
		if text[i] == '[' {
			if n := p.tag(text[i:]); n > 0 {
				i += n
				continue
			}
		}
		r, size := utf8.DecodeRune(text[i:])
		i += size
		p.addRune(r)
	}
}

func (p *logLineParser) tag(text []byte) int {
	if len(text) > 256 {
		text = text[:256]
	}
	if m := logColorTagRX.FindSubmatchIndex(text); m != nil {
		if p.withCells {
			p.style = logOverlayStyle(p.base, logGroup(text, m, 1), logGroup(text, m, 2), logGroup(text, m, 3))
		}
		return m[1]
	}
	if m := logEscapeTagRX.FindIndex(text); m != nil {
		for _, r := range string(text[:m[1]-2]) {
			p.addRune(r)
		}
		p.addRune(']')
		return m[1]
	}

	return 0
}

func logGroup(text []byte, m []int, g int) string {
	if m[2*g] < 0 {
		return ""
	}

	return string(text[m[2*g]:m[2*g+1]])
}

func (p *logLineParser) addRune(r rune) {
	off := p.plain.Len()
	switch {
	case r == '\t':
		p.plain.WriteRune(r)
		for range logTabSize {
			p.addCell(' ', 1, off)
		}
		return
	case r == '\n' || r == '\r':
		return
	case r < 0x20 || r == 0x7f:
		return
	}
	p.plain.WriteRune(r)
	w := runewidth.RuneWidth(r)
	if w == 0 {
		return
	}
	p.addCell(r, w, off)
}

func (p *logLineParser) addCell(r rune, w, off int) {
	p.width += w
	if p.withCells {
		p.cells = append(p.cells, LogCell{R: r, W: w, Off: off, Style: p.style})
	}
}

func logOverlayStyle(style tcell.Style, fg, bg, attrs string) tcell.Style {
	_, _, defAttr := style.Decompose()
	if fg != "" && fg != "-" {
		style = style.Foreground(tcell.GetColor(fg))
	}
	if bg != "" && bg != "-" {
		style = style.Background(tcell.GetColor(bg))
	}
	switch attrs {
	case "":
	case "-":
		style = style.Bold(defAttr&tcell.AttrBold > 0).
			Blink(defAttr&tcell.AttrBlink > 0).
			Reverse(defAttr&tcell.AttrReverse > 0).
			Underline(defAttr&tcell.AttrUnderline > 0).
			Dim(defAttr&tcell.AttrDim > 0)
	default:
		style = style.Normal()
		for _, f := range attrs {
			switch f {
			case 'l':
				style = style.Blink(true)
			case 'b':
				style = style.Bold(true)
			case 'd':
				style = style.Dim(true)
			case 'r':
				style = style.Reverse(true)
			case 'u':
				style = style.Underline(true)
			}
		}
	}

	return style
}

func StripLogLine(text []byte) string {
	return ParseLogLine(text, tcell.StyleDefault, false).Plain
}
