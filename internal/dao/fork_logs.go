package dao

import (
	"bytes"
	"context"
	"sync"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const forkSecondPrefix = len("2006-01-02T15:04:05")

type forkLogKey struct{}

type forkStream struct {
	podOpts *v1.PodLogOptions
	lastSec []byte
}

type forkFullLogs struct {
	mx      sync.Mutex
	streams map[*LogOptions]*forkStream
}

func WithFullLogs(ctx context.Context) context.Context {
	return context.WithValue(ctx, forkLogKey{}, &forkFullLogs{streams: make(map[*LogOptions]*forkStream)})
}

func forkStateFrom(ctx context.Context) *forkFullLogs {
	s, _ := ctx.Value(forkLogKey{}).(*forkFullLogs)
	return s
}

func forkLossless(ctx context.Context) bool {
	return forkStateFrom(ctx) != nil
}

func forkAdjustPodLogOptions(ctx context.Context, opts *LogOptions, o *v1.PodLogOptions) {
	s := forkStateFrom(ctx)
	if s == nil || o == nil || o.LimitBytes != nil {
		return
	}
	o.TailLines = nil
	s.mx.Lock()
	s.streams[opts] = &forkStream{podOpts: o}
	s.mx.Unlock()
}

func forkSend(ctx context.Context, opts *LogOptions, out chan<- *LogItem, item *LogItem) bool {
	select {
	case <-ctx.Done():
		return false
	case out <- item:
	}
	if s := forkStateFrom(ctx); s != nil {
		s.track(opts, item)
	}

	return true
}

func (s *forkFullLogs) track(opts *LogOptions, item *LogItem) {
	if item.IsError || len(item.Bytes) < forkSecondPrefix {
		return
	}
	s.mx.Lock()
	st, ok := s.streams[opts]
	s.mx.Unlock()
	if !ok {
		return
	}
	sec := item.Bytes[:forkSecondPrefix]
	if bytes.Equal(sec, st.lastSec) {
		return
	}
	t, err := time.Parse(time.RFC3339Nano, item.GetTimestamp())
	if err != nil {
		return
	}
	st.lastSec = append(st.lastSec[:0], sec...)
	st.podOpts.SinceSeconds = nil
	st.podOpts.SinceTime = &metav1.Time{Time: t}
}
