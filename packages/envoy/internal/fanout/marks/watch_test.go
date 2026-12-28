package marks_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type fakeNews struct {
	asked    []markstore.Position
	news     []markstore.News
	complete string
}

func (n *fakeNews) Since(_ context.Context, from markstore.Position) (markstore.News, error) {
	n.asked = append(n.asked, from)
	if len(n.news) == 0 {
		return markstore.News{}, errors.New("no leader")
	}
	next := n.news[0]
	n.news = n.news[1:]
	return next, nil
}

func (n *fakeNews) Read(_ context.Context, owner, _ string) (markstore.Reading, error) {
	value, err := native.EncodeComplete(native.Complete{Store: n.complete})
	if err != nil {
		return markstore.Reading{}, err
	}
	return markstore.Reading{Owner: owner, Store: "marks-1", Complete: markstore.Value{Data: value, Revision: 1}}, nil
}

func entriesOf(sessions ...string) []markstore.Entry {
	entries := make([]markstore.Entry, len(sessions))
	for i, session := range sessions {
		entries[i] = markstore.Entry{Owner: owner, Session: session}
	}
	return entries
}

func at(number uint64) markstore.Position {
	return markstore.Position{Store: "marks-1", Number: number}
}

func (r *rig) looksAt() []string {
	r.t.Helper()
	r.slice.looked = nil
	r.work()
	slices.Sort(r.slice.looked)
	return r.slice.looked
}

func TestTheWatchGivesEachSliceTheNewMarksOfItsSessions(t *testing.T) {
	r, other := newRig(t), newRig(t)
	news := &fakeNews{complete: "marks-1", news: []markstore.News{
		{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a", "ses_b")},
		{Next: at(4), Entries: entriesOf("ses_a")},
		{Next: at(4)},
	}}
	watch := marks.NewWatch(news, nil, time.Now)
	watch.Attach(r.marks, func(session string) bool { return session == "ses_a" })
	watch.Attach(other.marks, func(session string) bool { return session == "ses_b" })
	ctx := context.Background()

	require.NoError(t, watch.Ask(ctx))
	require.Equal(t, []string{"ses_a"}, r.looksAt())
	require.Equal(t, []string{"ses_b"}, other.looksAt())
	require.NoError(t, watch.Ask(ctx))
	require.Equal(t, []string{"ses_a"}, r.looksAt())
	require.Empty(t, other.looksAt())
	require.NoError(t, watch.Ask(ctx))
	require.Empty(t, r.looksAt())
	require.Equal(t, []markstore.Position{{}, at(3), at(4)}, news.asked)
}

func TestASliceThatStartsGetsTheKnownMarksAtOnceAndHasTheStoreReadWhole(t *testing.T) {
	r := newRig(t)
	news := &fakeNews{complete: "marks-1", news: []markstore.News{{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a")}}}
	watch := marks.NewWatch(news, nil, time.Now)
	ctx := context.Background()
	require.NoError(t, watch.Ask(ctx))

	watch.Attach(r.marks, func(string) bool { return true })
	require.Equal(t, []string{"ses_a"}, r.looksAt(), "without an answer of the store")
	require.Error(t, watch.Ask(ctx))
	require.Error(t, watch.Ask(ctx))
	require.Equal(t, []markstore.Position{{}, {}, {}}, news.asked, "a whole reading that failed is tried again")
}

func TestAnAnswerOfTheStoreBringsBackTheMarksThatItSaidNothingAbout(t *testing.T) {
	r := newRig(t)
	watch := marks.NewWatch(&fakeNews{complete: "marks-1", news: []markstore.News{{Next: at(3)}}}, nil, time.Now)
	watch.Attach(r.marks, func(string) bool { return true })
	r.store.isDown = true
	r.set(first)
	require.Error(t, r.marks.Work(context.Background()))
	require.Empty(t, r.looksAt())
	require.NoError(t, watch.Ask(context.Background()))
	r.store.isDown = false
	require.Equal(t, []string{session}, r.looksAt())
}

func TestAWholeReadingGivesTheMarksThatHaveGoneOrCannotBeRead(t *testing.T) {
	r := newRig(t)
	news := &fakeNews{complete: "marks-1", news: []markstore.News{
		{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a", "ses_b")},
		{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a", "ses_c")},
		{Next: at(3)},
	}}
	watch := marks.NewWatch(news, nil, time.Now)
	watch.Attach(r.marks, func(string) bool { return true })
	ctx := context.Background()
	require.NoError(t, watch.Ask(ctx))
	r.looksAt()
	require.NoError(t, watch.Ask(ctx))
	require.Equal(t, []string{"ses_a", "ses_b", "ses_c"}, r.looksAt())
	require.Equal(t, []markstore.Position{{}, at(3)}, news.asked)

	late := newRig(t)
	watch.Attach(late.marks, func(string) bool { return true })
	require.Equal(t, []string{"ses_a", "ses_c"}, late.looksAt())
}

func TestTheMetricsAreThereFromTheStartAndFollowTheMarks(t *testing.T) {
	r := newRig(t)
	quiet := markstore.News{Next: at(3)}
	news := &fakeNews{complete: "marks-0", news: []markstore.News{quiet, quiet}}
	watch := marks.NewWatch(news, rules.Owners{owner: {}}, func() time.Time { return r.now })
	registry := metrics.New()
	watch.Register(registry)
	served := func() string {
		return string(registry.Text("envoy_marks_standing", "envoy_marks_oldest_seconds", "envoy_marks_mail_waits_seconds", "envoy_marks_owner_incomplete"))
	}
	require.Contains(t, served(), "envoy_marks_standing 0\n")
	require.Contains(t, served(), "envoy_marks_oldest_seconds 0\n")
	require.Contains(t, served(), "envoy_marks_mail_waits_seconds 0\n")

	watch.Attach(r.marks, func(string) bool { return true })
	r.frozen()
	require.Contains(t, served(), "envoy_marks_standing 1\n")
	require.Contains(t, served(), "envoy_marks_mail_waits_seconds 0\n")
	r.now = r.now.Add(time.Hour)
	r.arrives()
	r.work()
	r.now = r.now.Add(time.Minute)
	require.Contains(t, served(), "envoy_marks_oldest_seconds 3660\n")
	require.Contains(t, served(), "envoy_marks_mail_waits_seconds 60\n")

	require.NoError(t, watch.Ask(context.Background()))
	require.Contains(t, served(), `envoy_marks_owner_incomplete{owner="theorem-session"} 1`)
	news.complete = "marks-1"
	require.NoError(t, watch.Ask(context.Background()))
	require.Contains(t, served(), `envoy_marks_owner_incomplete{owner="theorem-session"} 0`)
}

func TestTheMarksServeEverySeriesOfTheirList(t *testing.T) {
	registry := metrics.New()
	marks.NewWatch(&fakeNews{}, nil, time.Now).Register(registry)
	var served strings.Builder
	for _, series := range registry.Series() {
		fmt.Fprintf(&served, "# TYPE %s %s\n", series.Name, series.Type)
	}
	listed, err := os.ReadFile(filepath.Join("testdata", "served-series.txt"))
	require.NoError(t, err)
	require.ElementsMatch(t, strings.Split(string(listed), "\n"), strings.Split(served.String(), "\n"))
}
