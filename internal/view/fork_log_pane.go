package view

import (
	"bytes"
	"strings"

	"github.com/derailed/k9s/internal/model"
	"github.com/derailed/tcell/v2"
	"github.com/derailed/tview"
)

const (
	logPaneCacheFactor = 4
	logPaneHScroll     = 4
)

type logPaneLine struct {
	cells []model.LogCell
	width int
}

type LogPane struct {
	*tview.Box

	model       *model.FullLog
	top         int
	topSub      int
	hOff        int
	follow      bool
	wrap        bool
	columnLock  bool
	current     int
	textStyle   tcell.Style
	filterHL    tcell.Style
	searchHL    tcell.Style
	currentHL   tcell.Style
	cache       map[int]*logPaneLine
	gen         uint64
	lastHeight  int
	lastWidth   int
	onUnfollow  func()
	placeholder string
	bb          bytes.Buffer
}

func NewLogPane(m *model.FullLog) *LogPane {
	p := LogPane{
		Box:       tview.NewBox(),
		model:     m,
		current:   -1,
		textStyle: tcell.StyleDefault,
		filterHL:  tcell.StyleDefault.Foreground(tcell.PaletteColor(209)).Bold(true),
		searchHL:  tcell.StyleDefault.Background(tcell.ColorOrange).Foreground(tcell.ColorBlack),
		currentHL: tcell.StyleDefault.Background(tcell.ColorYellow).Foreground(tcell.ColorBlack).Bold(true),
		cache:     make(map[int]*logPaneLine),
	}

	return &p
}

func (p *LogPane) SetColors(fg, bg tcell.Color) {
	p.SetBackgroundColor(bg)
	p.textStyle = tcell.StyleDefault.Foreground(fg).Background(bg)
	p.Invalidate()
}

func (p *LogPane) SetPlaceholder(s string) {
	p.placeholder = s
}

func (p *LogPane) Invalidate() {
	clear(p.cache)
}

func (p *LogPane) Reset() {
	p.top, p.topSub, p.hOff, p.current = 0, 0, 0, -1
	p.Invalidate()
}

func (p *LogPane) SetFollow(b bool) {
	p.follow = b
}

func (p *LogPane) Follow() bool {
	return p.follow
}

func (p *LogPane) SetWrap(b bool) {
	p.wrap = b
	p.topSub = 0
	if b {
		p.hOff = 0
	}
}

func (p *LogPane) SetColumnLock(b bool) {
	p.columnLock = b
}

func (p *LogPane) SetCurrent(i int) {
	p.current = i
	p.Invalidate()
}

func (p *LogPane) Current() int {
	return p.current
}

func (p *LogPane) Top() int {
	return p.top
}

func (p *LogPane) Height() int {
	return p.lastHeight
}

func (p *LogPane) line(pos int) *logPaneLine {
	if l, ok := p.cache[pos]; ok {
		return l
	}
	if len(p.cache) > logPaneCacheFactor*max(p.lastHeight, 50) {
		p.Invalidate()
	}
	ln := logPaneLine{}
	idx, ok := p.model.ViewLine(pos)
	if !ok {
		return &ln
	}
	p.bb.Reset()
	p.model.RenderLine(idx, &p.bb)
	parsed := model.ParseLogLine(p.bb.Bytes(), p.textStyle, true)
	ln.cells, ln.width = parsed.Cells, parsed.Width
	p.highlight(&ln, parsed.Plain, pos)
	p.cache[pos] = &ln

	return &ln
}

func (p *LogPane) highlight(ln *logPaneLine, plain string, pos int) {
	filter, search := p.model.Matchers()
	if filter != nil {
		applyRanges(ln, filter.Ranges(plain), func(s tcell.Style) tcell.Style {
			fg, _, _ := p.filterHL.Decompose()
			return s.Foreground(fg).Bold(true)
		})
	}
	if search == nil {
		return
	}
	hl := p.searchHL
	if mp, ok := p.model.Match(p.current); ok && mp == pos {
		hl = p.currentHL
	}
	applyRanges(ln, search.Ranges(plain), func(tcell.Style) tcell.Style { return hl })
}

func applyRanges(ln *logPaneLine, rr [][2]int, fn func(tcell.Style) tcell.Style) {
	if len(rr) == 0 {
		return
	}
	j := 0
	for i := range ln.cells {
		off := ln.cells[i].Off
		for j < len(rr) && off >= rr[j][1] {
			j++
		}
		if j == len(rr) {
			return
		}
		if off >= rr[j][0] {
			ln.cells[i].Style = fn(ln.cells[i].Style)
		}
	}
}

func (p *LogPane) rows(ln *logPaneLine, width int) int {
	if !p.wrap || width <= 0 || ln.width <= width {
		return 1
	}
	n, w := 1, 0
	for _, c := range ln.cells {
		if w+c.W > width {
			n, w = n+1, 0
		}
		w += c.W
	}

	return n
}

func (p *LogPane) rowCells(ln *logPaneLine, sub, width int) []model.LogCell {
	if !p.wrap {
		return ln.cells
	}
	start, row, w := 0, 0, 0
	for i, c := range ln.cells {
		if w+c.W > width {
			if row == sub {
				return ln.cells[start:i]
			}
			row, w, start = row+1, 0, i
		}
		w += c.W
	}
	if row == sub {
		return ln.cells[start:]
	}

	return nil
}

func (p *LogPane) Draw(screen tcell.Screen) {
	p.DrawForSubclass(screen, p)
	x, y, width, height := p.GetInnerRect()
	if width <= 0 || height <= 0 {
		return
	}
	if g := p.model.Gen(); g != p.gen {
		p.gen = g
		p.Invalidate()
	}
	if width != p.lastWidth {
		p.Invalidate()
		p.topSub = 0
	}
	p.lastWidth, p.lastHeight = width, height
	if p.follow {
		p.scrollToEnd(width, height)
	}
	p.clamp(width, height)
	if p.placeholder != "" && p.model.Len() == 0 {
		fg, _, _ := p.textStyle.Decompose()
		tview.Print(screen, strings.TrimSpace(p.placeholder), x, y, width, tview.AlignLeft, fg)
		return
	}
	p.drawRows(screen, x, y, width, height)
}

func (p *LogPane) drawRows(screen tcell.Screen, x, y, width, height int) {
	vl := p.model.ViewLen()
	pos, sub := p.top, p.topSub
	for row := 0; row < height && pos < vl; {
		ln := p.line(pos)
		n := p.rows(ln, width)
		for ; sub < n && row < height; sub++ {
			p.drawCells(screen, x, y+row, width, p.rowCells(ln, sub, width))
			row++
		}
		pos, sub = pos+1, 0
	}
}

func (p *LogPane) drawCells(screen tcell.Screen, x, y, width int, cells []model.LogCell) {
	col, skip := 0, 0
	if !p.wrap {
		skip = p.hOff
	}
	for _, c := range cells {
		if skip > 0 {
			skip -= c.W
			continue
		}
		if col+c.W > width {
			return
		}
		screen.SetContent(x+col, y, c.R, nil, c.Style)
		for k := 1; k < c.W; k++ {
			screen.SetContent(x+col+k, y, 0, nil, c.Style)
		}
		col += c.W
	}
}

func (p *LogPane) scrollToEnd(width, height int) {
	vl := p.model.ViewLen()
	if !p.columnLock {
		p.hOff = 0
	}
	if vl == 0 {
		p.top, p.topSub = 0, 0
		return
	}
	if !p.wrap {
		p.top, p.topSub = max(0, vl-height), 0
		return
	}
	rows := 0
	for pos := vl - 1; pos >= 0; pos-- {
		n := p.rows(p.line(pos), width)
		if rows+n >= height {
			p.top, p.topSub = pos, rows+n-height
			return
		}
		rows += n
	}
	p.top, p.topSub = 0, 0
}

func (p *LogPane) clamp(width, height int) {
	vl := p.model.ViewLen()
	if p.top >= vl {
		p.top, p.topSub = max(0, vl-1), 0
	}
	if p.top < 0 {
		p.top, p.topSub = 0, 0
	}
	if p.topSub < 0 {
		p.topSub = 0
	}
	if p.wrap && vl > 0 {
		if n := p.rows(p.line(p.top), width); p.topSub >= n {
			p.topSub = n - 1
		}
	}
	if !p.wrap && vl > 0 && p.top > vl-height && !p.follow {
		p.top = max(0, vl-height)
	}
}

func (p *LogPane) ScrollTo(pos int) {
	p.top, p.topSub = pos, 0
	if h := p.lastHeight; h > 2 {
		p.top = max(0, pos-h/3)
	}
}

func (p *LogPane) unfollow() {
	if p.follow {
		p.follow = false
		if p.onUnfollow != nil {
			p.onUnfollow()
		}
	}
}

func (p *LogPane) scrollRows(n int) {
	if n < 0 {
		p.unfollow()
	}
	width := p.lastWidth
	for ; n > 0; n-- {
		if p.wrap {
			if p.topSub+1 < p.rows(p.line(p.top), width) {
				p.topSub++
				continue
			}
		}
		if p.top+1 >= p.model.ViewLen() {
			return
		}
		p.top, p.topSub = p.top+1, 0
	}
	for ; n < 0; n++ {
		if p.topSub > 0 {
			p.topSub--
			continue
		}
		if p.top == 0 {
			return
		}
		p.top--
		if p.wrap {
			p.topSub = p.rows(p.line(p.top), width) - 1
		}
	}
}

func (p *LogPane) Home() {
	p.unfollow()
	p.top, p.topSub = 0, 0
}

func (p *LogPane) End(follow bool) {
	p.follow = follow
	p.scrollToEnd(p.lastWidth, max(1, p.lastHeight))
}

func (p *LogPane) scrollH(n int) {
	if p.wrap {
		return
	}
	p.hOff = max(0, p.hOff+n)
}

func (p *LogPane) InputHandler() func(*tcell.EventKey, func(tview.Primitive)) {
	return p.WrapInputHandler(func(evt *tcell.EventKey, _ func(tview.Primitive)) {
		page := max(1, p.lastHeight-1)
		switch evt.Key() {
		case tcell.KeyRune:
			p.runeKey(evt.Rune())
		case tcell.KeyHome:
			p.Home()
		case tcell.KeyEnd:
			p.End(true)
		case tcell.KeyUp:
			p.scrollRows(-1)
		case tcell.KeyDown:
			p.scrollRows(1)
		case tcell.KeyLeft:
			p.scrollH(-logPaneHScroll)
		case tcell.KeyRight:
			p.scrollH(logPaneHScroll)
		case tcell.KeyPgDn, tcell.KeyCtrlF:
			p.scrollRows(page)
		case tcell.KeyPgUp, tcell.KeyCtrlB:
			p.scrollRows(-page)
		default:
		}
	})
}

func (p *LogPane) runeKey(r rune) {
	switch r {
	case 'g':
		p.Home()
	case 'G':
		p.End(true)
	case 'j':
		p.scrollRows(1)
	case 'k':
		p.scrollRows(-1)
	case 'h':
		p.scrollH(-logPaneHScroll)
	case 'l':
		p.scrollH(logPaneHScroll)
	}
}

func (p *LogPane) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	return p.WrapMouseHandler(func(action tview.MouseAction, evt *tcell.EventMouse, setFocus func(tview.Primitive)) (bool, tview.Primitive) {
		x, y := evt.Position()
		if !p.InRect(x, y) {
			return false, nil
		}
		switch action {
		case tview.MouseScrollUp:
			p.scrollRows(-3)
			return true, nil
		case tview.MouseScrollDown:
			p.scrollRows(3)
			return true, nil
		case tview.MouseLeftClick:
			setFocus(p)
			return true, nil
		default:
			return false, nil
		}
	})
}
