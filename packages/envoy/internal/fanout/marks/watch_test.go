package marks_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

var errNoLeader = errors.New("no leader")

// fakeNews gives each of news once, and then nothing new.
type fakeNews struct {
	*calls
	mu       sync.Mutex
	asked    []markstore.Position
	news     []markstore.News
	complete string
}

func newNews(news ...markstore.News) *fakeNews {
	return &fakeNews{calls: newCalls(), complete: "marks-1", news: news}
}

func (n *fakeNews) Since(ctx context.Context, from markstore.Position) (markstore.News, error) {
	if err := n.call(ctx, "since", ""); err != nil {
		return markstore.News{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = append(n.asked, from)
	if len(n.news) == 0 {
		return markstore.News{Next: from}, nil
	}
	next := n.news[0]
	n.news = n.news[1:]
	return next, nil
}

func (n *fakeNews) Read(ctx context.Context, owner, _ string) (markstore.Reading, error) {
	if err := n.call(ctx, "complete", owner); err != nil {
		return markstore.Reading{}, err
	}
	value, err := native.EncodeComplete(native.Complete{Store: n.complete})
	return markstore.Reading{Owner: owner, Store: "marks-1", Complete: markstore.Value{Data: value, Revision: 1}}, err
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

func ownsAll(string) bool                { return true }
func owns(only string) func(string) bool { return func(session string) bool { return session == only } }

// looksAt are the sessions whose marks were worked on since the last call.
func (r *rig) looksAt() []string {
	r.Helper()
	r.works()
	r.slice.mu.Lock()
	looked := r.slice.looked
	r.slice.looked = nil
	r.slice.mu.Unlock()
	slices.Sort(looked)
	return slices.Compact(looked)
}

// watched runs a watch over news and answers until the test ends.
func watched(t *testing.T, news *fakeNews, answers marks.Answers) *marks.Watch {
	watch := marks.NewWatch(news, answers, rules.Owners{owner: {}}, time.Now)
	go watch.Run(t.Context(), func(error) {})
	synctest.Wait()
	return watch
}

func TestTheWatchGivesEachSliceTheNewMarksOfItsSessions(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		other := newRig(r.T)
		news := newNews(markstore.News{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a", "ses_b")})
		watch := watched(r.T, news, r.slice)
		watch.Attach(r.marks, owns("ses_a"))
		require.Equal(r, []string{"ses_a"}, r.looksAt(), "a mark that the watch knows")
		watch.Attach(other.marks, owns("ses_b"))
		require.Equal(r, []string{"ses_b"}, other.looksAt())
		require.Empty(r, r.looksAt(), "a slice that starts makes no other work")

		news.mu.Lock()
		news.news = []markstore.News{{Next: at(4), Entries: entriesOf("ses_a")}}
		news.asked = nil
		news.mu.Unlock()
		time.Sleep(marks.AskEvery)
		require.Equal(r, []string{"ses_a"}, r.looksAt())
		require.Empty(r, other.looksAt())
		time.Sleep(marks.AskEvery)
		require.Empty(r, r.looksAt())
		require.Equal(r, []markstore.Position{at(3), at(4)}, news.asked)
	})
}

func TestASliceThatStartsHasBothStoresReadAtOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.stores(mailOf("ses_c"), r.encoded(r.none(first, 7)))
		r.stores(mailOf("ses_of_another_slice"), r.encoded(r.none(first, 7)))
		news := newNews(markstore.News{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a")}, markstore.News{Next: at(4), Entries: entriesOf("ses_b")})
		watch := watched(r.T, news, r.slice)
		require.Zero(r, r.slice.count("answered"), "no slice asks for it")
		watch.Attach(r.marks, func(session string) bool { return session != "ses_of_another_slice" })
		require.Equal(r, []string{"ses_a", "ses_b", "ses_c"}, r.looksAt(), "no time has passed")
	})
}

func TestNeitherStoreHoldsBackWhatTheOtherSays(t *testing.T) {
	t.Parallel()
	for hangs, want := range map[string]string{"since": "ses_answered", "answered": "ses_marked"} {
		t.Run(hangs, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.stores(mailOf("ses_answered"), r.encoded(r.none(first, 7)))
				news := newNews(markstore.News{}, markstore.News{Next: at(4), Entries: entriesOf("ses_marked")})
				watch := watched(r.T, news, r.slice)
				news.hang(hangs)
				r.slice.hang(hangs)
				watch.Attach(r.marks, ownsAll)
				require.Equal(r, []string{want}, r.looksAt())
			})
		})
	}
}

func TestTheWatchHasEachSliceCompareItsMarksOnceAMinute(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(), r.slice)
		watch.Attach(r.marks, ownsAll)
		r.frozen()
		r.slice.list = marks.List{}
		r.slice.fail("answered", errNoLeader)
		time.Sleep(marks.CompareEvery - time.Second)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
		r.worksAgain()
		require.Equal(r, r.waits(first), r.answer(), "also while the list of answers cannot be read")
		require.Equal(r, 1, r.slice.count("answered"))
	})
}

func TestAListOfAnswersThatFailsIsReadAgainSoonAndTakesNothingAway(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.stores(mailOf(session), r.encoded(r.none(first, 7)))
		news := newNews()
		news.fail("since", errNoLeader)
		r.store.hang("read")
		watch := watched(r.T, news, r.slice)
		r.slice.fail("answered", errNoLeader)
		watch.Attach(r.marks, ownsAll)
		r.arrives()
		time.Sleep(marks.AskEvery - time.Second)
		r.works()
		require.Zero(r, r.slice.count("read mail"), "nothing is known of the answer yet")
		r.slice.heals()
		time.Sleep(time.Second)
		r.works()
		require.Equal(r, r.waits(first), r.answer())

		r.stores(mailOf(session), r.encoded(r.none(second, 8)))
		r.slice.fail("answered", errNoLeader)
		time.Sleep(marks.CompareEvery)
		r.works()
		r.slice.heals()
		r.arrives()
		r.works()
		require.Equal(r, r.waits(second), r.answer(), "the slice still knows of the answer")
	})
}

func TestASilentStoreIsAskedByTheWatchAlone(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		news := newNews()
		watch := watched(r.T, news, r.slice)
		watch.Attach(r.marks, ownsAll)
		r.frozen()
		news.fail("since", errNoLeader)
		r.store.hang("read")
		time.Sleep(marks.AskEvery)
		r.works()
		r.arrives()
		r.works()
		require.Equal(r, r.waits(first), r.answer())
		r.set(second)
		r.works()
		require.Zero(r, r.store.count("read"))

		news.heals()
		r.store.heals()
		r.slice.mu.Lock()
		r.slice.record.Place.Number = 8
		r.slice.mu.Unlock()
		time.Sleep(marks.AskEvery)
		r.works()
		require.Equal(r, r.none(second, 8), r.answer())
	})
}

func TestAWholeReadingGivesTheMarksThatHaveGone(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		news := newNews(markstore.News{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a", "ses_b")}, markstore.News{Next: at(3)},
			markstore.News{IsWhole: true, Next: at(3), Entries: entriesOf("ses_a", "ses_c")})
		watch := watched(r.T, news, r.slice)
		watch.Attach(r.marks, ownsAll)
		require.Equal(r, []string{"ses_a", "ses_b"}, r.looksAt())
		time.Sleep(marks.AskEvery)
		require.Equal(r, []string{"ses_a", "ses_b", "ses_c"}, r.looksAt())

		late := newRig(r.T)
		watch.Attach(late.marks, ownsAll)
		require.Equal(r, []string{"ses_a", "ses_c"}, late.looksAt())
	})
}

func TestTheMetricsFollowTheMarks(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		news := newNews()
		news.complete = "marks-0"
		watch := marks.NewWatch(news, r.slice, rules.Owners{owner: {}}, r.clock)
		registry := metrics.New()
		watch.Register(registry)
		serves := func(lines ...string) {
			r.Helper()
			text := string(registry.Text("envoy_marks_standing", "envoy_marks_oldest_seconds", "envoy_marks_mail_waits_seconds", "envoy_marks_owner_incomplete"))
			var served []string
			for line := range strings.Lines(text) {
				if !strings.HasPrefix(line, "#") {
					served = append(served, strings.TrimSpace(line))
				}
			}
			require.ElementsMatch(r, lines, served)
		}
		incomplete := `envoy_marks_owner_incomplete{owner="theorem-session"} `
		serves("envoy_marks_standing 0", "envoy_marks_oldest_seconds 0", "envoy_marks_mail_waits_seconds 0")

		watch.Attach(r.marks, ownsAll)
		r.frozen()
		serves("envoy_marks_standing 1", "envoy_marks_oldest_seconds 0", "envoy_marks_mail_waits_seconds 0")
		r.goesOn(time.Hour)
		r.arrives()
		r.works()
		r.goesOn(time.Minute)
		serves("envoy_marks_standing 1", "envoy_marks_oldest_seconds 3660", "envoy_marks_mail_waits_seconds 60")

		marked := []string{"envoy_marks_standing 1", "envoy_marks_oldest_seconds 3660", "envoy_marks_mail_waits_seconds 60"}
		require.NoError(r, watch.Ask(r.Context()))
		serves(append(marked, incomplete+"1")...)
		news.fail("complete", errNoLeader)
		require.Error(r, watch.Ask(r.Context()))
		serves(marked...)
		news.heals()
		require.NoError(r, watch.Ask(r.Context()))
		serves(append(marked, incomplete+"1")...)
		news.fail("since", errNoLeader)
		require.Error(r, watch.Ask(r.Context()))
		serves(marked...)
		news.heals()
		news.complete = "marks-1"
		require.NoError(r, watch.Ask(r.Context()))
		serves(append(marked, incomplete+"0")...)
	})
}

func TestTheMarksServeEverySeriesOfTheirList(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	marks.NewWatch(newNews(), nil, nil, time.Now).Register(registry)
	var served strings.Builder
	for _, series := range registry.Series() {
		fmt.Fprintf(&served, "# TYPE %s %s\n", series.Name, series.Type)
	}
	listed, err := os.ReadFile(filepath.Join("testdata", "served-series.txt"))
	require.NoError(t, err)
	require.ElementsMatch(t, strings.Split(string(listed), "\n"), strings.Split(served.String(), "\n"))
}
