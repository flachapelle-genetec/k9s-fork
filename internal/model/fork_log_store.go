package model

import (
	"bytes"
	"sync"

	"github.com/derailed/k9s/internal/dao"
)

const logChunkSize = 4 << 20

var logPodPalette = []string{
	"teal",
	"green",
	"purple",
	"lime",
	"blue",
	"yellow",
	"fushia",
	"aqua",
}

type LogSource struct {
	Pod             string
	Container       string
	SingleContainer bool
	Color           string
	Raw             bool
}

type logRef struct {
	chunk uint32
	off   uint32
	n     uint32
	src   uint32
}

type logSourceKey struct {
	pod, container string
	single         bool
}

type LogStore struct {
	mx      sync.RWMutex
	chunks  [][]byte
	refs    []logRef
	sources []LogSource
	srcIdx  map[logSourceKey]uint32
	colors  map[string]string
	gen     uint64
	bytes   int64
}

func NewLogStore() *LogStore {
	s := LogStore{}
	s.reset()

	return &s
}

func (s *LogStore) reset() {
	s.chunks, s.refs = nil, nil
	s.sources = []LogSource{{Raw: true}}
	s.srcIdx = make(map[logSourceKey]uint32)
	s.colors = make(map[string]string)
	s.bytes = 0
}

func (s *LogStore) Clear() {
	s.mx.Lock()
	defer s.mx.Unlock()

	s.reset()
	s.gen++
}

func (s *LogStore) Gen() uint64 {
	s.mx.RLock()
	defer s.mx.RUnlock()

	return s.gen
}

func (s *LogStore) Len() int {
	s.mx.RLock()
	defer s.mx.RUnlock()

	return len(s.refs)
}

func (s *LogStore) Size() int64 {
	s.mx.RLock()
	defer s.mx.RUnlock()

	return s.bytes
}

func (s *LogStore) Append(item *dao.LogItem) int {
	if item == nil || item.IsEmpty() {
		return s.Len()
	}
	bb := bytes.TrimRight(item.Bytes, "\r\n")

	s.mx.Lock()
	defer s.mx.Unlock()

	ref := s.write(bb)
	ref.src = s.sourceFor(item)
	s.refs = append(s.refs, ref)
	s.bytes += int64(len(bb))

	return len(s.refs)
}

func (s *LogStore) AppendRaw(line string) int {
	s.mx.Lock()
	defer s.mx.Unlock()

	ref := s.write([]byte(line))
	s.refs = append(s.refs, ref)
	s.bytes += int64(len(line))

	return len(s.refs)
}

func (s *LogStore) write(bb []byte) logRef {
	n := len(bb)
	if n > logChunkSize {
		c := make([]byte, n)
		copy(c, bb)
		s.chunks = append(s.chunks, c)
		return logRef{chunk: uint32(len(s.chunks) - 1), n: uint32(n)}
	}
	last := len(s.chunks) - 1
	if last < 0 || cap(s.chunks[last])-len(s.chunks[last]) < n || cap(s.chunks[last]) != logChunkSize {
		s.chunks = append(s.chunks, make([]byte, 0, logChunkSize))
		last = len(s.chunks) - 1
	}
	off := len(s.chunks[last])
	s.chunks[last] = append(s.chunks[last], bb...)

	return logRef{chunk: uint32(last), off: uint32(off), n: uint32(n)}
}

func (s *LogStore) sourceFor(item *dao.LogItem) uint32 {
	k := logSourceKey{pod: item.Pod, container: item.Container, single: item.SingleContainer}
	if i, ok := s.srcIdx[k]; ok {
		return i
	}
	src := LogSource{
		Pod:             item.Pod,
		Container:       item.Container,
		SingleContainer: item.SingleContainer,
		Color:           s.colorFor(item.ID()),
	}
	s.sources = append(s.sources, src)
	i := uint32(len(s.sources) - 1)
	s.srcIdx[k] = i

	return i
}

func (s *LogStore) colorFor(id string) string {
	if c, ok := s.colors[id]; ok {
		return c
	}
	var idx int
	for i, r := range id {
		idx += i * int(r)
	}
	s.colors[id] = logPodPalette[idx%len(logPodPalette)]

	return s.colors[id]
}

func (s *LogStore) Line(i int) (raw []byte, src LogSource, ok bool) {
	s.mx.RLock()
	defer s.mx.RUnlock()

	if i < 0 || i >= len(s.refs) {
		return nil, LogSource{}, false
	}
	r := s.refs[i]
	c := s.chunks[r.chunk]

	return c[r.off : r.off+r.n : r.off+r.n], s.sources[r.src], true
}

func (s *LogStore) Render(i int, showTime bool, bb *bytes.Buffer) bool {
	raw, src, ok := s.Line(i)
	if !ok {
		return false
	}
	if src.Raw {
		bb.Write(raw)
		return true
	}
	item := dao.LogItem{
		Pod:             src.Pod,
		Container:       src.Container,
		SingleContainer: src.SingleContainer,
		Bytes:           raw,
	}
	item.Render(src.Color, showTime, bb)

	return true
}
