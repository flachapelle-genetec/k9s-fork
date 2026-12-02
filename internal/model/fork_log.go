package model

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/derailed/k9s/internal"
	"github.com/derailed/k9s/internal/client"
	"github.com/derailed/k9s/internal/config"
	"github.com/derailed/k9s/internal/dao"
	"github.com/derailed/k9s/internal/slogs"
)

const (
	fullLogTick      = 50 * time.Millisecond
	fullLogScanBatch = 4096
	fullLogStepLines = 250_000
)

type FullLogListener interface {
	FullLogChanged()
	FullLogCleared()
	FullLogFailed(error)
	FullLogCanceled()
}

type logIndex struct {
	matcher *LogMatcher
	hits    []uint32
	scanned int
}

func (x *logIndex) reset() {
	if x.matcher == nil {
		x.hits, x.scanned = nil, 0
		return
	}
	x.hits, x.scanned = make([]uint32, 0, 1024), 0
}

type FullLog struct {
	factory    dao.Factory
	gvr        *client.GVR
	logOptions *dao.LogOptions
	store      *LogStore
	listeners  []FullLogListener
	streamFn   context.CancelFunc
	workerFn   context.CancelFunc
	wake       chan struct{}
	mx         sync.RWMutex
	filter     logIndex
	search     logIndex
	gen        uint64
	notified   int
	dirty      bool
}

func NewFullLog(gvr *client.GVR, opts *dao.LogOptions) *FullLog {
	return &FullLog{
		gvr:        gvr,
		logOptions: opts,
		store:      NewLogStore(),
		wake:       make(chan struct{}, 1),
	}
}

func (l *FullLog) GVR() *client.GVR { return l.gvr }

func (l *FullLog) Store() *LogStore { return l.store }

func (l *FullLog) LogOptions() *dao.LogOptions { return l.logOptions }

func (l *FullLog) Init(f dao.Factory) { l.factory = f }

func (l *FullLog) Configure(opts config.Logger) {
	l.mx.Lock()
	defer l.mx.Unlock()

	l.logOptions.SinceSeconds = opts.SinceSeconds
	l.logOptions.LogBufferSize = opts.LogBufferSize
	l.logOptions.ShowTimestamp = opts.ShowTime
}

func (l *FullLog) GetPath() string { return l.logOptions.Path }

func (l *FullLog) GetContainer() string { return l.logOptions.Container }

func (l *FullLog) HasDefaultContainer() bool { return l.logOptions.DefaultContainer != "" }

func (l *FullLog) IsHead() bool {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.logOptions.Head
}

func (l *FullLog) SinceSeconds() int64 {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.logOptions.SinceSeconds
}

func (l *FullLog) ShowTimestamp() bool {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.logOptions.ShowTimestamp
}

func (l *FullLog) ToggleShowTimestamp(b bool) {
	l.mx.Lock()
	l.logOptions.ShowTimestamp = b
	l.resetIndexes()
	l.mx.Unlock()
	l.kick()
	l.fireChanged()
}

func (l *FullLog) Head(ctx context.Context) {
	l.mx.Lock()
	l.logOptions.Head = true
	l.mx.Unlock()
	l.Restart(ctx)
}

func (l *FullLog) SetSinceSeconds(ctx context.Context, i int64) {
	l.mx.Lock()
	l.logOptions.SinceSeconds, l.logOptions.Head = i, false
	l.mx.Unlock()
	l.Restart(ctx)
}

func (l *FullLog) ToggleAllContainers(ctx context.Context) {
	l.logOptions.ToggleAllContainers()
	l.Restart(ctx)
}

func (l *FullLog) Start(ctx context.Context) {
	l.startWorker()
	if err := l.load(ctx); err != nil {
		slog.Error("Tail logs failed!", slogs.Error, err)
		l.fireFailed(err)
	}
}

func (l *FullLog) Stop() {
	l.cancelStream()
	l.mx.Lock()
	if l.workerFn != nil {
		l.workerFn()
		l.workerFn = nil
	}
	l.mx.Unlock()
}

func (l *FullLog) Restart(ctx context.Context) {
	l.cancelStream()
	l.Clear()
	l.Start(ctx)
}

func (l *FullLog) Clear() {
	l.store.Clear()
	l.mx.Lock()
	l.gen++
	l.notified = 0
	l.resetIndexes()
	l.mx.Unlock()
	l.fireCleared()
}

func (l *FullLog) AppendMarker(line string) {
	l.store.AppendRaw(line)
	l.kick()
}

func (l *FullLog) Append(item *dao.LogItem) {
	l.store.Append(item)
}

func (l *FullLog) resetIndexes() {
	l.gen++
	l.filter.reset()
	l.search.reset()
}

func (l *FullLog) SetFilter(q string) error {
	m, err := l.matcherFor(q)
	if err != nil {
		return err
	}
	l.mx.Lock()
	l.filter.matcher = m
	l.resetIndexes()
	l.mx.Unlock()
	l.kick()
	l.fireChanged()

	return nil
}

func (l *FullLog) SetSearch(q string) error {
	m, err := l.matcherFor(q)
	if err != nil {
		return err
	}
	l.mx.Lock()
	l.search.matcher = m
	l.gen++
	l.search.reset()
	l.mx.Unlock()
	l.kick()
	l.fireChanged()

	return nil
}

func (*FullLog) matcherFor(q string) (*LogMatcher, error) {
	if q == "" {
		return nil, nil
	}

	return NewLogMatcher(q)
}

func (l *FullLog) FilterQuery() string {
	l.mx.RLock()
	defer l.mx.RUnlock()

	if l.filter.matcher == nil {
		return ""
	}
	return l.filter.matcher.Query()
}

func (l *FullLog) SearchQuery() string {
	l.mx.RLock()
	defer l.mx.RUnlock()

	if l.search.matcher == nil {
		return ""
	}
	return l.search.matcher.Query()
}

func (l *FullLog) Matchers() (filter, search *LogMatcher) {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.filter.matcher, l.search.matcher
}

func (l *FullLog) Gen() uint64 {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.gen
}

func (l *FullLog) Len() int {
	return l.store.Len()
}

func (l *FullLog) ViewLen() int {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.viewLen()
}

func (l *FullLog) viewLen() int {
	if l.filter.matcher != nil {
		return len(l.filter.hits)
	}

	return l.store.Len()
}

func (l *FullLog) ViewLine(pos int) (int, bool) {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return l.viewLine(pos)
}

func (l *FullLog) viewLine(pos int) (int, bool) {
	if l.filter.matcher != nil {
		if pos < 0 || pos >= len(l.filter.hits) {
			return 0, false
		}
		return int(l.filter.hits[pos]), true
	}
	if pos < 0 || pos >= l.store.Len() {
		return 0, false
	}

	return pos, true
}

func (l *FullLog) Pending() (filtering, searching bool) {
	l.mx.RLock()
	defer l.mx.RUnlock()

	n := l.store.Len()
	filtering = l.filter.matcher != nil && l.filter.scanned < n
	searching = l.search.matcher != nil && (filtering || l.search.scanned < l.viewLen())

	return
}

func (l *FullLog) MatchCount() int {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return len(l.search.hits)
}

func (l *FullLog) Match(i int) (int, bool) {
	l.mx.RLock()
	defer l.mx.RUnlock()

	if i < 0 || i >= len(l.search.hits) {
		return 0, false
	}

	return int(l.search.hits[i]), true
}

func (l *FullLog) NextMatch(pos int) (int, bool) {
	l.mx.RLock()
	defer l.mx.RUnlock()

	hh := l.search.hits
	if len(hh) == 0 {
		return 0, false
	}
	i := sort.Search(len(hh), func(i int) bool { return int(hh[i]) >= pos })
	if i == len(hh) {
		return 0, true
	}

	return i, true
}

func (l *FullLog) PrevMatch(pos int) (int, bool) {
	l.mx.RLock()
	defer l.mx.RUnlock()

	hh := l.search.hits
	if len(hh) == 0 {
		return 0, false
	}
	i := sort.Search(len(hh), func(i int) bool { return int(hh[i]) > pos }) - 1
	if i < 0 {
		return len(hh) - 1, true
	}

	return i, true
}

func (l *FullLog) RenderLine(idx int, bb *bytes.Buffer) bool {
	return l.store.Render(idx, l.ShowTimestamp(), bb)
}

func (l *FullLog) load(ctx context.Context) error {
	accessor, err := dao.AccessorFor(l.factory, l.gvr)
	if err != nil {
		return err
	}
	loggable, ok := accessor.(dao.Loggable)
	if !ok {
		return fmt.Errorf("resource %s is not Loggable", l.gvr)
	}
	l.cancelStream()
	ctx = context.WithValue(ctx, internal.KeyFactory, l.factory)
	ctx = dao.WithFullLogs(ctx)
	ctx, cancel := context.WithCancel(ctx)
	l.mx.Lock()
	l.streamFn = cancel
	l.mx.Unlock()

	cc, err := loggable.TailLogs(ctx, l.logOptions)
	if err != nil {
		slog.Error("Tail logs failed", slogs.Error, err)
		l.cancelStream()
		l.fireFailed(err)
	}
	for _, c := range cc {
		go l.ingest(ctx, c)
	}

	return nil
}

func (l *FullLog) cancelStream() {
	l.mx.Lock()
	defer l.mx.Unlock()

	if l.streamFn != nil {
		l.streamFn()
		l.streamFn = nil
	}
}

func (l *FullLog) ingest(ctx context.Context, c dao.LogChan) {
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-c:
			if !ok {
				return
			}
			if item == dao.ItemEOF {
				l.fireCanceled()
				return
			}
			l.store.Append(item)
		}
	}
}

func (l *FullLog) kick() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *FullLog) startWorker() {
	l.mx.Lock()
	defer l.mx.Unlock()

	if l.workerFn != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.workerFn = cancel
	go l.work(ctx)
}

func (l *FullLog) work(ctx context.Context) {
	t := time.NewTicker(fullLogTick)
	defer t.Stop()
	last := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.wake:
		}
		more := l.Step()
		if l.needsNotify() && time.Since(last) >= fullLogTick {
			last = time.Now()
			l.fireChanged()
		}
		if more {
			l.kick()
		}
	}
}

func (l *FullLog) needsNotify() bool {
	l.mx.Lock()
	defer l.mx.Unlock()

	n := l.store.Len()
	if n != l.notified || l.dirty {
		l.notified, l.dirty = n, false
		return true
	}

	return false
}

func (l *FullLog) Step() bool {
	budget := fullLogStepLines
	more := l.scanFilter(&budget)
	if l.scanSearch(&budget) {
		more = true
	}

	return more
}

type scanJob struct {
	matcher  *LogMatcher
	from, to int
	gen      uint64
	showTime bool
}

func (l *FullLog) scanFilter(budget *int) bool {
	l.mx.RLock()
	job := scanJob{matcher: l.filter.matcher, from: l.filter.scanned, gen: l.gen, showTime: l.logOptions.ShowTimestamp}
	l.mx.RUnlock()
	if job.matcher == nil {
		return false
	}
	n := l.store.Len()
	job.to = min(n, job.from+*budget)
	if job.from >= job.to {
		return false
	}
	*budget -= job.to - job.from
	hits := l.scan(job, func(pos int) (int, bool) { return pos, true })

	l.mx.Lock()
	defer l.mx.Unlock()
	if l.gen != job.gen || l.filter.scanned != job.from {
		return true
	}
	for _, h := range hits {
		l.filter.hits = append(l.filter.hits, uint32(h))
	}
	l.filter.scanned, l.dirty = job.to, true

	return job.to < n
}

func (l *FullLog) scanSearch(budget *int) bool {
	if *budget <= 0 {
		return true
	}
	l.mx.RLock()
	job := scanJob{matcher: l.search.matcher, from: l.search.scanned, gen: l.gen, showTime: l.logOptions.ShowTimestamp}
	vl := l.viewLen()
	l.mx.RUnlock()
	if job.matcher == nil {
		return false
	}
	job.to = min(vl, job.from+*budget)
	if job.from >= job.to {
		return false
	}
	*budget -= job.to - job.from
	hits := l.scan(job, l.ViewLine)

	l.mx.Lock()
	defer l.mx.Unlock()
	if l.gen != job.gen || l.search.scanned != job.from {
		return true
	}
	for _, h := range hits {
		l.search.hits = append(l.search.hits, uint32(h))
	}
	l.search.scanned, l.dirty = job.to, true

	return job.to < vl
}

func (l *FullLog) scan(job scanJob, resolve func(int) (int, bool)) []int {
	var (
		hits   []int
		plains = make([]string, 0, fullLogScanBatch)
		bb     bytes.Buffer
	)
	for start := job.from; start < job.to; start += fullLogScanBatch {
		end := min(job.to, start+fullLogScanBatch)
		plains = plains[:0]
		for pos := start; pos < end; pos++ {
			bb.Reset()
			if idx, ok := resolve(pos); ok {
				l.store.Render(idx, job.showTime, &bb)
			}
			plains = append(plains, StripLogLine(bb.Bytes()))
		}
		for _, i := range job.matcher.MatchBatch(plains) {
			hits = append(hits, start+i)
		}
	}

	return hits
}

func (l *FullLog) AddListener(listener FullLogListener) {
	l.mx.Lock()
	defer l.mx.Unlock()

	l.listeners = append(l.listeners, listener)
}

func (l *FullLog) RemoveListener(listener FullLogListener) {
	l.mx.Lock()
	defer l.mx.Unlock()

	for i, lis := range l.listeners {
		if lis == listener {
			l.listeners = append(l.listeners[:i], l.listeners[i+1:]...)
			return
		}
	}
}

func (l *FullLog) snapshot() []FullLogListener {
	l.mx.RLock()
	defer l.mx.RUnlock()

	return append([]FullLogListener(nil), l.listeners...)
}

func (l *FullLog) fireChanged() {
	for _, lis := range l.snapshot() {
		lis.FullLogChanged()
	}
}

func (l *FullLog) fireCleared() {
	for _, lis := range l.snapshot() {
		lis.FullLogCleared()
	}
}

func (l *FullLog) fireFailed(err error) {
	for _, lis := range l.snapshot() {
		lis.FullLogFailed(err)
	}
}

func (l *FullLog) fireCanceled() {
	for _, lis := range l.snapshot() {
		lis.FullLogCanceled()
	}
}
