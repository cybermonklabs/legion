package markcheck

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

var probeStart = time.Now()

var probe struct {
	sync.Mutex
	lines []string
	n     map[string]int
	total map[string]time.Duration
	most  map[string]time.Duration
}

func timed(name string) func() {
	at := time.Now()
	return func() {
		took := time.Since(at)
		probe.Lock()
		defer probe.Unlock()
		if probe.n == nil {
			probe.n, probe.total, probe.most = map[string]int{}, map[string]time.Duration{}, map[string]time.Duration{}
		}
		probe.n[name]++
		probe.total[name] += took
		probe.most[name] = max(probe.most[name], took)
		if took > 150*time.Millisecond && len(probe.lines) < 600 {
			probe.lines = append(probe.lines, fmt.Sprintf("SLOW %7.2fs %-28s took %v", at.Sub(probeStart).Seconds(), name, took.Round(time.Millisecond)))
		}
	}
}

func note(format string, args ...any) {
	probe.Lock()
	defer probe.Unlock()
	probe.lines = append(probe.lines, fmt.Sprintf("NOTE %7.2fs ", time.Since(probeStart).Seconds())+fmt.Sprintf(format, args...))
}

func probed() string {
	probe.Lock()
	defer probe.Unlock()
	out := ""
	for _, l := range probe.lines {
		out += l + "\n"
	}
	for name, n := range probe.n {
		out += fmt.Sprintf("MEAN %-28s n=%d mean=%v most=%v\n", name, n, (probe.total[name] / time.Duration(n)).Round(time.Microsecond), probe.most[name].Round(time.Millisecond))
	}
	probe.lines, probe.n = nil, nil
	return out
}

type probedSlice struct{ *slice }

func (s probedSlice) LogEnd(ctx context.Context) (marks.Position, error) {
	defer timed("LogEnd")()
	return s.slice.LogEnd(ctx)
}
func (s probedSlice) FirstHeld(ctx context.Context) (rules.Copy, error) {
	defer timed("FirstHeld")()
	return s.slice.FirstHeld(ctx)
}
func (s probedSlice) LastOfList(ctx context.Context, session string) (marks.List, error) {
	defer timed("LastOfList")()
	return s.slice.LastOfList(ctx, session)
}
func (s probedSlice) Answered(ctx context.Context) ([]marks.Name, error) {
	defer timed("Answered")()
	return s.slice.Answered(ctx)
}
func (s probedSlice) Answer(ctx context.Context, owner, session string) (markstore.Value, error) {
	defer timed("Answer")()
	return s.slice.Answer(ctx, owner, session)
}
func (s probedSlice) Write(ctx context.Context, change marks.Change) error {
	defer timed("Write")()
	return s.slice.Write(ctx, change)
}
func (s probedSlice) Record(ctx context.Context, session string) (marks.Record, error) {
	defer timed("Record")()
	return s.slice.Record(ctx, session)
}

type probedStore struct{ *markstore.Store }

func (s probedStore) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	defer timed("store.Read")()
	return s.Store.Read(ctx, owner, session)
}
func (s probedStore) Since(ctx context.Context, from markstore.Position) (markstore.News, error) {
	defer timed("store.Since")()
	news, err := s.Store.Since(ctx, from)
	if len(news.Entries) > 50 || news.IsWhole || err != nil {
		note("Since(%d) -> %d entries whole=%v err=%v", from.Number, len(news.Entries), news.IsWhole, err)
	}
	return news, err
}
