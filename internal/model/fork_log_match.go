package model

import (
	"regexp"
	"strings"

	"github.com/derailed/k9s/internal"
	"github.com/sahilm/fuzzy"
)

type LogMatcher struct {
	query   string
	rx      *regexp.Regexp
	inverse bool
	fuzzy   string
}

func NewLogMatcher(q string) (*LogMatcher, error) {
	m := LogMatcher{query: q}
	if f, ok := internal.IsFuzzySelector(q); ok {
		m.fuzzy = strings.TrimSpace(f)
		return &m, nil
	}
	if internal.IsInverseSelector(q) {
		m.inverse, q = true, q[1:]
	}
	rx, err := regexp.Compile(`(?i)` + q)
	if err != nil {
		rx, err = regexp.Compile(`(?i)` + regexp.QuoteMeta(q))
	}
	m.rx = rx

	return &m, err
}

func (m *LogMatcher) Query() string {
	return m.query
}

func (m *LogMatcher) MatchBatch(plains []string) []int {
	if m.fuzzy != "" {
		mm := fuzzy.FindNoSort(m.fuzzy, plains)
		out := make([]int, 0, len(mm))
		for _, x := range mm {
			out = append(out, x.Index)
		}
		return out
	}
	out := make([]int, 0, len(plains)/4)
	for i, p := range plains {
		if m.rx.MatchString(p) != m.inverse {
			out = append(out, i)
		}
	}

	return out
}

func (m *LogMatcher) Match(plain string) bool {
	if m.fuzzy != "" {
		return len(fuzzy.FindNoSort(m.fuzzy, []string{plain})) > 0
	}

	return m.rx.MatchString(plain) != m.inverse
}

func (m *LogMatcher) Ranges(plain string) [][2]int {
	if m.fuzzy != "" {
		mm := fuzzy.FindNoSort(m.fuzzy, []string{plain})
		if len(mm) == 0 {
			return nil
		}
		rr := make([][2]int, 0, len(mm[0].MatchedIndexes))
		for _, i := range mm[0].MatchedIndexes {
			rr = append(rr, [2]int{i, i + 1})
		}
		return rr
	}
	if m.inverse {
		return nil
	}
	locs := m.rx.FindAllStringIndex(plain, -1)
	rr := make([][2]int, 0, len(locs))
	for _, l := range locs {
		if l[1] > l[0] {
			rr = append(rr, [2]int{l[0], l[1]})
		}
	}

	return rr
}
