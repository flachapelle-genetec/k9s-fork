package view

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/derailed/k9s/internal/client"
	"github.com/derailed/k9s/internal/config"
	"github.com/derailed/k9s/internal/config/data"
	"github.com/derailed/k9s/internal/dao"
	"github.com/derailed/k9s/internal/model"
	"github.com/derailed/k9s/internal/slogs"
	"github.com/derailed/k9s/internal/ui"
	"github.com/derailed/k9s/internal/view/cmd"
	"github.com/derailed/tcell/v2"
	"github.com/derailed/tview"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	keyAmpersand     = tcell.Key('&')
	forkFilterFmt    = "<[filter:bg:r]&%s[fg:bg:-]> "
	forkCountFmt     = "[[count:bg:b]%s[fg:bg:-]] "
	forkCanceledMsg  = "🏁 [red::b]Stream exited! No more logs..."
	forkWaitingMsg   = "[orange::d]" + logMessage
	forkMarkFmt      = "[%s:-:b]%s[-:-:-]"
	forkPendingLabel = "…"
)

func init() {
	tcell.KeyNames[keyAmpersand] = "&"
}

type FullLog struct {
	*tview.Flex

	app         *App
	model       *model.FullLog
	pane        *LogPane
	indicator   *LogIndicator
	actions     *ui.KeyActions
	searchBuff  *model.FishBuff
	filterBuff  *model.FishBuff
	watchers    []*forkBuffWatcher
	cancelFn    context.CancelFunc
	mx          sync.Mutex
	pendingJump bool
}

var _ model.Component = (*FullLog)(nil)

func NewFullLog(gvr *client.GVR, opts *dao.LogOptions) *FullLog {
	return &FullLog{
		Flex:       tview.NewFlex(),
		model:      model.NewFullLog(gvr, opts),
		actions:    ui.NewKeyActions(),
		searchBuff: model.NewFishBuff('/', model.FilterBuffer),
		filterBuff: model.NewFishBuff('&', model.FilterBuffer),
	}
}

func (*FullLog) SetCommand(*cmd.Interpreter)            {}
func (*FullLog) SetFilter(string, bool)                 {}
func (*FullLog) SetLabelSelector(labels.Selector, bool) {}

func (l *FullLog) Init(ctx context.Context) (err error) {
	if l.app, err = extractApp(ctx); err != nil {
		return err
	}
	cfg := l.app.Config.K9s.Logger
	l.model.Configure(cfg)
	l.model.Init(l.app.factory)

	l.SetBorder(true)
	l.SetDirection(tview.FlexRow)

	l.indicator = NewLogIndicator(l.app.Config, l.app.Styles, l.model.HasDefaultContainer())
	l.AddItem(l.indicator, 1, 1, false)
	if !l.model.HasDefaultContainer() {
		l.indicator.ToggleAllContainers()
	}
	l.indicator.Refresh()

	l.pane = NewLogPane(l.model)
	l.pane.SetPlaceholder(forkWaitingMsg)
	l.pane.SetWrap(l.indicator.TextWrap())
	l.pane.SetFollow(l.indicator.AutoScroll())
	l.pane.SetColumnLock(l.indicator.ColumnLock())
	l.pane.onUnfollow = l.autoScrollOff
	l.pane.SetInputCapture(l.keyboard)
	l.AddItem(l.pane, 0, 1, true)

	l.bindKeys()
	l.StylesChanged(l.app.Styles)
	l.toggleFullScreen()
	l.model.ToggleShowTimestamp(l.indicator.Timestamp())
	l.updateTitle()

	return nil
}

func (*FullLog) Name() string { return logTitle }

func (l *FullLog) Model() *model.FullLog { return l.model }

func (l *FullLog) Pane() *LogPane { return l.pane }

func (l *FullLog) Indicator() *LogIndicator { return l.indicator }

func (l *FullLog) InCmdMode() bool {
	return l.searchBuff.InCmdMode() || l.filterBuff.InCmdMode()
}

func (l *FullLog) Hints() model.MenuHints {
	return l.actions.Hints()
}

func (*FullLog) ExtraHints() map[string]string {
	return nil
}

func (l *FullLog) Start() {
	l.model.AddListener(l)
	l.app.Styles.AddListener(l)
	l.watchers = []*forkBuffWatcher{
		{log: l, buff: l.searchBuff, apply: l.applySearch},
		{log: l, buff: l.filterBuff, apply: l.applyFilter},
	}
	for _, w := range l.watchers {
		w.buff.AddListener(w)
	}
	l.model.Start(l.getContext())
	l.updateTitle()
}

func (l *FullLog) Stop() {
	l.model.RemoveListener(l)
	l.model.Stop()
	l.cancel()
	l.app.Styles.RemoveListener(l)
	for _, w := range l.watchers {
		w.buff.RemoveListener(w)
		w.buff.RemoveListener(l.app.Prompt())
	}
	l.watchers = nil
}

func (l *FullLog) StylesChanged(s *config.Styles) {
	l.SetBackgroundColor(s.Views().Log.BgColor.Color())
	l.pane.SetColors(s.Views().Log.FgColor.Color(), s.Views().Log.BgColor.Color())
}

func (l *FullLog) FullLogChanged() {
	l.app.QueueUpdateDraw(func() {
		l.checkJump()
		l.updateTitle()
	})
}

func (l *FullLog) FullLogCleared() {
	l.app.QueueUpdateDraw(func() {
		l.pane.Reset()
		l.updateTitle()
	})
}

func (l *FullLog) FullLogFailed(err error) {
	l.model.AppendMarker("[red::b]" + tview.Escape(err.Error()) + "[-::-]")
	l.app.QueueUpdateDraw(func() {
		l.app.Flash().Err(err)
	})
}

func (l *FullLog) FullLogCanceled() {
	slog.Debug("Logs watcher canceled!")
	l.model.AppendMarker("")
	l.model.AppendMarker(forkCanceledMsg)
}

func (l *FullLog) cancel() {
	l.mx.Lock()
	defer l.mx.Unlock()

	if l.cancelFn != nil {
		l.cancelFn()
		l.cancelFn = nil
	}
}

func (l *FullLog) getContext() context.Context {
	l.cancel()
	l.mx.Lock()
	defer l.mx.Unlock()

	var ctx context.Context
	ctx, l.cancelFn = context.WithCancel(context.Background())

	return ctx
}

func (l *FullLog) bindKeys() {
	l.actions.Bulk(ui.KeyMap{
		ui.Key0:         ui.NewKeyAction("all", l.sinceCmd(-1), true),
		ui.Key1:         ui.NewKeyAction("head", l.sinceCmd(0), true),
		ui.Key2:         ui.NewKeyAction("1m", l.sinceCmd(60), true),
		ui.Key3:         ui.NewKeyAction("5m", l.sinceCmd(5*60), true),
		ui.Key4:         ui.NewKeyAction("15m", l.sinceCmd(15*60), true),
		ui.Key5:         ui.NewKeyAction("30m", l.sinceCmd(30*60), true),
		ui.Key6:         ui.NewKeyAction("1h", l.sinceCmd(60*60), true),
		ui.KeySlash:     ui.NewSharedKeyAction("Search", l.activateCmd(l.searchBuff), true),
		keyAmpersand:    ui.NewSharedKeyAction("Filter", l.activateCmd(l.filterBuff), true),
		ui.KeyN:         ui.NewKeyAction("Next Match", l.nextMatchCmd, true),
		ui.KeyShiftN:    ui.NewKeyAction("Prev Match", l.prevMatchCmd, true),
		tcell.KeyEnter:  ui.NewSharedKeyAction("Newline", l.newlineCmd, false),
		tcell.KeyEscape: ui.NewKeyAction("Back", l.resetCmd, false),
		ui.KeyQ:         ui.NewKeyAction("Back", l.resetCmd, false),
		ui.KeyShiftC:    ui.NewKeyAction("Clear", l.clearCmd, true),
		ui.KeyM:         ui.NewKeyAction("Mark", l.markCmd, true),
		ui.KeyS:         ui.NewKeyAction("Toggle AutoScroll", l.toggleAutoScrollCmd, true),
		ui.KeyShiftL:    ui.NewKeyAction("Toggle ColumnLock", l.toggleColumnLockCmd, true),
		ui.KeyF:         ui.NewKeyAction("Toggle FullScreen", l.toggleFullScreenCmd, true),
		ui.KeyT:         ui.NewKeyAction("Toggle Timestamp", l.toggleTimestampCmd, true),
		ui.KeyW:         ui.NewKeyAction("Toggle Wrap", l.toggleTextWrapCmd, true),
		tcell.KeyCtrlS:  ui.NewKeyAction("Save", l.saveCmd, true),
		ui.KeyC:         ui.NewKeyAction("Copy", l.copyCmd, true),
	})
	if l.model.HasDefaultContainer() {
		l.actions.Add(ui.KeyA, ui.NewKeyAction("Toggle AllContainers", l.toggleAllContainersCmd, true))
	}
}

func (l *FullLog) keyboard(evt *tcell.EventKey) *tcell.EventKey {
	if a, ok := l.actions.Get(ui.AsKey(evt)); ok {
		return a.Action(evt)
	}

	return evt
}

func (l *FullLog) SendKeys(kk ...tcell.Key) {
	for _, k := range kk {
		evt := tcell.NewEventKey(k, ' ', tcell.ModNone)
		if k >= ' ' && k < tcell.KeyDEL {
			evt = tcell.NewEventKey(tcell.KeyRune, rune(k), tcell.ModNone)
		}
		if e := l.keyboard(evt); e != nil {
			l.pane.InputHandler()(e, func(tview.Primitive) {})
		}
	}
}

func (l *FullLog) activateCmd(buff *model.FishBuff) ui.ActionHandler {
	return func(evt *tcell.EventKey) *tcell.EventKey {
		if l.app.InCmdMode() {
			return evt
		}
		l.app.ResetPrompt(buff)

		return nil
	}
}

func (l *FullLog) applySearch(q string) {
	if err := l.model.SetSearch(q); err != nil {
		l.app.Flash().Err(err)
		return
	}
	l.pane.SetCurrent(-1)
	l.mx.Lock()
	l.pendingJump = q != ""
	l.mx.Unlock()
	l.checkJump()
	l.updateTitle()
}

func (l *FullLog) applyFilter(q string) {
	if err := l.model.SetFilter(q); err != nil {
		l.app.Flash().Err(err)
		return
	}
	l.pane.Reset()
	l.mx.Lock()
	l.pendingJump = l.model.SearchQuery() != ""
	l.mx.Unlock()
	l.updateTitle()
}

func (l *FullLog) checkJump() {
	l.mx.Lock()
	defer l.mx.Unlock()

	if !l.pendingJump {
		return
	}
	filtering, searching := l.model.Pending()
	if l.pane.Follow() {
		if filtering || searching {
			return
		}
		l.pendingJump = false
		if n := l.model.MatchCount(); n > 0 {
			l.jumpTo(n-1, false)
		}
		return
	}
	i, ok := l.model.NextMatch(l.pane.Top())
	if !ok {
		l.pendingJump = searching || filtering
		return
	}
	if pos, _ := l.model.Match(i); pos < l.pane.Top() && (searching || filtering) {
		return
	}
	l.pendingJump = false
	l.jumpTo(i, true)
}

func (l *FullLog) jumpTo(i int, unfollow bool) {
	pos, ok := l.model.Match(i)
	if !ok {
		return
	}
	if unfollow {
		l.pane.unfollow()
	}
	if !l.pane.Follow() {
		l.pane.ScrollTo(pos)
	}
	l.pane.SetCurrent(i)
}

func (l *FullLog) nextMatchCmd(evt *tcell.EventKey) *tcell.EventKey {
	return l.stepMatch(evt, 1)
}

func (l *FullLog) prevMatchCmd(evt *tcell.EventKey) *tcell.EventKey {
	return l.stepMatch(evt, -1)
}

func (l *FullLog) stepMatch(evt *tcell.EventKey, dir int) *tcell.EventKey {
	if l.model.SearchQuery() == "" {
		return evt
	}
	n := l.model.MatchCount()
	if n == 0 {
		l.app.Flash().Warn("No matches found")
		return nil
	}
	l.mx.Lock()
	l.pendingJump = false
	l.mx.Unlock()

	var i int
	switch cur := l.pane.Current(); {
	case cur >= 0 && cur < n:
		i = (cur + dir + n) % n
	case dir > 0:
		i, _ = l.model.NextMatch(l.pane.Top())
	default:
		i, _ = l.model.PrevMatch(l.pane.Top() + max(0, l.pane.Height()-1))
	}
	l.jumpTo(i, true)
	l.updateTitle()

	return nil
}

func (l *FullLog) newlineCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.InCmdMode() {
		return evt
	}
	l.model.AppendMarker("")

	return nil
}

func (l *FullLog) resetCmd(evt *tcell.EventKey) *tcell.EventKey {
	switch {
	case l.model.SearchQuery() != "":
		l.searchBuff.Reset()
		l.applySearch("")
	case l.model.FilterQuery() != "":
		l.filterBuff.Reset()
		l.applyFilter("")
	default:
		return l.app.PrevCmd(evt)
	}

	return nil
}

func (l *FullLog) sinceCmd(n int) ui.ActionHandler {
	return func(*tcell.EventKey) *tcell.EventKey {
		ctx := l.getContext()
		if n == 0 {
			l.model.Head(ctx)
		} else {
			l.model.SetSinceSeconds(ctx, int64(n))
		}
		l.updateTitle()

		return nil
	}
}

func (l *FullLog) toggleAllContainersCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.app.InCmdMode() {
		return evt
	}
	l.indicator.ToggleAllContainers()
	l.model.ToggleAllContainers(l.getContext())
	l.updateTitle()

	return nil
}

func (l *FullLog) clearCmd(*tcell.EventKey) *tcell.EventKey {
	l.model.Clear()

	return nil
}

func (l *FullLog) markCmd(*tcell.EventKey) *tcell.EventKey {
	_, _, w, _ := l.GetRect()
	fg := l.app.Styles.Views().Log.FgColor.String()
	l.model.AppendMarker(fmt.Sprintf(forkMarkFmt, fg, strings.Repeat("-", max(1, w-4))))

	return nil
}

func (l *FullLog) autoScrollOff() {
	if l.indicator.AutoScroll() {
		l.indicator.ToggleAutoScroll()
	}
}

func (l *FullLog) toggleAutoScrollCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.app.InCmdMode() {
		return evt
	}
	l.indicator.ToggleAutoScroll()
	if l.indicator.AutoScroll() {
		l.pane.End(true)
	} else {
		l.pane.SetFollow(false)
	}

	return nil
}

func (l *FullLog) toggleColumnLockCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.app.InCmdMode() {
		return evt
	}
	l.indicator.ToggleColumnLock()
	l.pane.SetColumnLock(l.indicator.ColumnLock())

	return nil
}

func (l *FullLog) toggleTimestampCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.app.InCmdMode() {
		return evt
	}
	l.indicator.ToggleTimestamp()
	l.model.ToggleShowTimestamp(l.indicator.Timestamp())
	l.indicator.Refresh()

	return nil
}

func (l *FullLog) toggleTextWrapCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.app.InCmdMode() {
		return evt
	}
	l.indicator.ToggleTextWrap()
	l.pane.SetWrap(l.indicator.TextWrap())

	return nil
}

func (l *FullLog) toggleFullScreenCmd(evt *tcell.EventKey) *tcell.EventKey {
	if l.app.InCmdMode() {
		return evt
	}
	l.indicator.ToggleFullScreen()
	l.toggleFullScreen()

	return nil
}

func (l *FullLog) toggleFullScreen() {
	fs := l.indicator.FullScreen()
	l.SetFullScreen(fs)
	l.SetBorder(!fs)
	if fs {
		l.pane.SetBorderPadding(0, 0, 0, 0)
	} else {
		l.pane.SetBorderPadding(0, 0, 1, 1)
	}
}

func (l *FullLog) copyCmd(evt *tcell.EventKey) *tcell.EventKey {
	var sb strings.Builder
	if err := l.writeView(&sb); err != nil {
		l.app.Flash().Err(err)
		return evt
	}
	if err := clipboardWrite(sb.String()); err != nil {
		l.app.Flash().Err(err)
		return evt
	}
	l.app.Flash().Info("Content copied to clipboard...")

	return nil
}

func (l *FullLog) saveCmd(*tcell.EventKey) *tcell.EventKey {
	path, err := l.saveView(l.app.Config.K9s.ContextScreenDumpDir())
	if err != nil {
		l.app.Flash().Err(err)
		return nil
	}
	l.app.Flash().Infof("Log %s saved successfully!", path)

	return nil
}

func (l *FullLog) saveView(dir string) (string, error) {
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	f := fmt.Sprintf("%s-%d.log", l.model.GetPath(), time.Now().UnixNano())
	path := filepath.Join(dir, data.SanitizeFileName(f))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := file.Close(); err != nil {
			slog.Error("Closing Log file failed", slogs.Path, path, slogs.Error, err)
		}
	}()
	w := bufio.NewWriterSize(file, 1<<20)
	if err := l.writeView(w); err != nil {
		return "", err
	}

	return path, w.Flush()
}

type stringWriter interface {
	WriteString(string) (int, error)
}

func (l *FullLog) writeView(w stringWriter) error {
	var bb bytes.Buffer
	n := l.model.ViewLen()
	for pos := range n {
		idx, ok := l.model.ViewLine(pos)
		if !ok {
			break
		}
		bb.Reset()
		l.model.RenderLine(idx, &bb)
		if _, err := w.WriteString(model.StripLogLine(bb.Bytes()) + "\n"); err != nil {
			return err
		}
	}

	return nil
}

func (l *FullLog) updateTitle() {
	styles := l.app.Styles.Frame()
	title := " Logs"
	if l.model.LogOptions().Previous {
		title = " Previous Logs"
	}
	path, co, since := l.model.GetPath(), l.model.GetContainer(), l.sinceLabel()
	if co == "" {
		title += ui.SkinTitle(fmt.Sprintf(logFmt, path, since), &styles)
	} else {
		title += ui.SkinTitle(fmt.Sprintf(logCoFmt, path, co, since), &styles)
	}
	filtering, searching := l.model.Pending()
	if q := l.model.FilterQuery(); q != "" {
		title += ui.SkinTitle(fmt.Sprintf(forkFilterFmt, tview.Escape(q)), &styles)
		title += ui.SkinTitle(fmt.Sprintf(forkCountFmt, pendingCount(l.model.ViewLen(), filtering)), &styles)
	}
	if q := l.model.SearchQuery(); q != "" {
		title += ui.SkinTitle(fmt.Sprintf(ui.SearchFmt, tview.Escape(q)), &styles)
		title += ui.SkinTitle(fmt.Sprintf(forkCountFmt, l.matchLabel(searching)), &styles)
	}
	l.SetTitle(title)
}

func (l *FullLog) sinceLabel() string {
	if l.model.IsHead() {
		return "head"
	}
	switch s := l.model.SinceSeconds(); {
	case s >= 60*60:
		return fmt.Sprintf("%dh", s/(60*60))
	case s > 0:
		return fmt.Sprintf("%dm", s/60)
	default:
		return "all"
	}
}

func (l *FullLog) matchLabel(pending bool) string {
	n := l.model.MatchCount()
	cur := l.pane.Current()
	if cur < 0 || cur >= n {
		return pendingCount(n, pending)
	}

	return fmt.Sprintf("%d/%s", cur+1, pendingCount(n, pending))
}

func pendingCount(n int, pending bool) string {
	if pending {
		return fmt.Sprintf("%d%s", n, forkPendingLabel)
	}

	return fmt.Sprintf("%d", n)
}

type forkBuffWatcher struct {
	log   *FullLog
	buff  *model.FishBuff
	apply func(string)
}

func (w *forkBuffWatcher) BufferCompleted(text, _ string) {
	w.apply(text)
}

func (*forkBuffWatcher) BufferChanged(_, _ string) {}

func (w *forkBuffWatcher) BufferActive(state bool, k model.BufferKind) {
	w.log.app.BufferActive(state, k)
}
