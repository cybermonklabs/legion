package nativeclient

import (
	"flag"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

var EverySearch = flag.Bool("every", false, "play each search at its full depth and to its end")

type Search struct {
	Plays        atomic.Int64
	begun, ended atomic.Int64

	mu         sync.Mutex
	complaints map[string]searchComplaint
}

type searchComplaint struct {
	what, play string
	times      int
}

func NewSearch(t *testing.T, depth string, values ...any) *Search {
	s, mode := &Search{complaints: map[string]searchComplaint{}}, "ordinary"
	if *EverySearch {
		mode = "full"
	}
	t.Cleanup(func() {
		for _, kind := range slices.Sorted(maps.Keys(s.complaints)) {
			c := s.complaints[kind]
			t.Errorf("SEARCH %s | complaint, %d times | %s: %s", t.Name(), c.times, c.what, c.play)
		}
		end := "each to its end"
		if short := s.begun.Load() - s.ended.Load(); short > 0 {
			end = fmt.Sprintf("%d CUT SHORT", short)
		}
		t.Logf("SEARCH %s | %s depth | %s | %d plays in %d parts, %s", t.Name(), mode, fmt.Sprintf(depth, values...), s.Plays.Load(), s.begun.Load(), end)
	})
	return s
}

func (s *Search) Part() (ends func()) {
	s.begun.Add(1)
	return func() { s.ended.Add(1) }
}

var searchNumbers = regexp.MustCompile(`^([0-9]+: )|\b(0x[0-9a-f]+|([0-9]+(\.[0-9]+)?(ns|µs|ms|h|m|s)?)+)`)

func (s *Search) Complains(t testing.TB, times int, what, play string) {
	if s == nil || !*EverySearch {
		t.Errorf("%s (%d times): %s", what, times, play)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kind := searchNumbers.ReplaceAllString(what, "${1}#")
	c := s.complaints[kind]
	if c.times == 0 || len(play) < len(c.play) {
		c.what, c.play = what, play
	}
	c.times += times
	s.complaints[kind] = c
}

func (s *Search) Stops(t testing.TB, what, play string) {
	if s.Complains(t, 1, what, play); s == nil || !*EverySearch {
		t.FailNow()
	}
}

type searchListener struct {
	testing.TB
	search *Search
	play   string
}

func (s *Search) Listens(t testing.TB, play string) testing.TB {
	if !*EverySearch {
		return t
	}
	return searchListener{t, s, play}
}

func (l searchListener) Error(values ...any) { l.Errorf("%s", fmt.Sprint(values...)) }

func (l searchListener) Errorf(format string, values ...any) {
	what, how, _ := strings.Cut(strings.TrimPrefix(fmt.Sprintf(format, values...), l.play+": "), "\n")
	l.search.Complains(l.TB, 1, what, strings.TrimSuffix(l.play+"\n"+how, "\n"))
}

func (l searchListener) Fatal(values ...any) {
	l.Error(values...)
	l.SkipNow()
}

func (l searchListener) Fatalf(format string, values ...any) {
	l.Errorf(format, values...)
	l.SkipNow()
}

func (s *Search) hears(t *testing.T, h *leaseHand, play func() string) {
	if s == nil || !*EverySearch {
		h.tellsOnce(t, play)
		return
	}
	h.wrong = func(what string) { s.Complains(t, 1, what, play()) }
	h.odd = h.wrong
}
