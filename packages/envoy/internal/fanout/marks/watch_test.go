package marks_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/metrics"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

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
		r.passes(marks.AskEvery)
		require.Equal(r, []string{"ses_a"}, r.looksAt())
		require.Empty(r, other.looksAt())
		r.passes(marks.AskEvery)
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

func TestTheMarksAreComparedOnceAMinuteWhateverTheListDoes(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(), r.slice)
		watch.Attach(r.marks, ownsAll)
		r.frozen()
		r.slice.states(marks.List{})
		r.slice.fail("answered", errNoLeader)
		r.passes(marks.CompareEvery - time.Second)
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
		r.passes(marks.AskEvery - time.Second)
		r.works()
		require.Zero(r, r.slice.count("read mail"), "nothing is known of the answer yet")
		r.slice.heals()
		r.passes(time.Second)
		r.works()
		require.Equal(r, r.waits(first), r.answer())

		r.stores(mailOf(session), r.encoded(r.none(second, 8)))
		r.slice.fail("answered", errNoLeader)
		r.passes(marks.CompareEvery)
		r.works()
		r.slice.heals()
		r.arrives()
		r.works()
		require.Equal(r, r.waits(second), r.answer(), "the slice still knows of the answer")
	})
}

func TestAListOfAnswersThatHangsHoldsBackNoComparison(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(), r.slice)
		watch.Attach(r.marks, ownsAll)
		r.frozen()
		r.slice.hang("answered")
		r.slice.states(marks.List{})
		r.passes(marks.CompareEvery)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
		asked := r.slice.count("answered")
		r.passes(marks.CompareEvery)
		r.works()
		require.Greater(r, r.slice.count("answered"), asked, "a list that nobody answers is given up and asked for again")
	})
}

func TestASliceThatHasLeftTheWatchIsCountedNoLonger(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(), r.slice)
		registry := metrics.New()
		watch.Register(registry)
		watch.Attach(r.marks, ownsAll)
		r.frozen()
		require.Contains(r, string(registry.Text("envoy_marks_standing")), "envoy_marks_standing 1")
		watch.Detach(r.marks)
		require.Contains(r, string(registry.Text("envoy_marks_standing")), "envoy_marks_standing 0")
	})
}

func TestASliceIsAskedNothingOnceRunHasReturned(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(), r.slice)
		watch.Attach(r.marks, ownsAll)
		r.frozen()
		r.slice.then(func(call string) {
			if call == "answered" {
				time.Sleep(3 * time.Second)
			}
		})
		r.passes(marks.CompareEvery + time.Second)
		watch.Detach(r.marks)
		r.stops()
		r.slice.memory.Store(0)
		r.passes(2 * marks.CompareEvery)
		require.Zero(r, r.slice.memory.Load(), "the slice left while the list was read")
	})
}

func TestDetachWaitsForWhatIsAskedAndAdmitsNothingMore(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(), r.slice)
		r.stores(mailOf("ses_a"), r.encoded(r.none(first, 7)))
		r.stores(mailOf("ses_b"), r.encoded(r.none(first, 7)))
		var slice sync.Mutex
		var asked, askedLate atomic.Int64
		var hasForgotten, hasLeft atomic.Bool
		reached, goesOn := make(chan struct{}), make(chan struct{})
		watch.Attach(r.marks, func(string) bool {
			slice.Lock()
			defer slice.Unlock()
			if hasForgotten.Load() {
				askedLate.Add(1)
			}
			if asked.Add(1) == 1 {
				close(reached)
				<-goesOn
			}
			return true
		})
		<-reached
		go func() {
			watch.Detach(r.marks)
			hasLeft.Store(true)
			hasForgotten.Store(true)
		}()
		time.Sleep(time.Second)
		require.False(r, hasLeft.Load(), "the slice is still asked")
		require.Contains(r, string(metricsOf(watch)), "envoy_marks_standing 0", "the watch goes on meanwhile")
		close(goesOn)
		time.Sleep(3 * marks.CompareEvery)
		require.True(r, hasLeft.Load())
		require.Zero(r, askedLate.Load())
	})
}

func TestDetachWaitsForTheFirstMarksThatAttachGives(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		watch := watched(r.T, newNews(markstore.News{IsWhole: true, Next: at(4), Entries: entriesOf("ses_a", "ses_b", "ses_c")}), r.slice)
		other := newRig(r.T)
		watch.Attach(other.marks, owns("ses_of_another_slice"))
		synctest.Wait()
		var asked atomic.Int64
		var hasLeft atomic.Bool
		reached, goesOn := make(chan struct{}), make(chan struct{})
		go watch.Attach(r.marks, func(string) bool {
			require.False(r, hasLeft.Load(), "the slice has forgotten its state")
			if asked.Add(1) == 1 {
				close(reached)
				<-goesOn
			}
			return true
		})
		<-reached
		go func() {
			watch.Detach(r.marks)
			hasLeft.Store(true)
		}()
		time.Sleep(time.Second)
		require.False(r, hasLeft.Load(), "the slice is still asked")
		close(goesOn)
		synctest.Wait()
		require.True(r, hasLeft.Load())
		require.EqualValues(r, 3, asked.Load())
	})
}

func TestASliceThatLeavesWhileAnotherIsAskedIsAskedNoMore(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		news := newNews()
		watch := watched(r.T, news, r.slice)
		slices := []*rig{r, newRig(r.T)}
		asked := make([]atomic.Int64, len(slices))
		reached, goesOn := make(chan int, len(slices)), make(chan struct{})
		for n, slice := range slices {
			watch.Attach(slice.marks, func(session string) bool {
				asked[n].Add(1)
				reached <- n
				<-goesOn
				slice.marks.NewestRose(session)
				slice.marks.Measure()
				return true
			})
		}
		r.passes(time.Second)
		news.mu.Lock()
		news.news = []markstore.News{{Next: at(4), Entries: entriesOf(session)}}
		news.mu.Unlock()
		r.passes(marks.AskEvery)
		first := <-reached
		left := 1 - first
		watch.Detach(slices[left].marks)
		close(goesOn)
		r.passes(3 * marks.AskEvery)
		require.EqualValues(r, 1, asked[first].Load())
		require.Zero(r, asked[left].Load())
	})
}

func metricsOf(watch *marks.Watch) []byte {
	registry := metrics.New()
	watch.Register(registry)
	return registry.Text("envoy_marks_standing")
}

func TestASliceThatStartsWhileTheStoreIsKnownToBeSilentWakesAtOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.stores(mailOf(session), r.encoded(r.none(first, 7)))
		news := newNews(markstore.News{IsWhole: true, Next: at(3), Entries: entriesOf(session)})
		watch := watched(r.T, news, r.slice)
		news.fail("since", errNoLeader)
		r.store.hang("read")
		r.passes(marks.AskEvery)
		synctest.Wait()
		news.hang("since")
		r.has(session, 8)
		watch.Attach(r.marks, ownsAll)
		r.works()
		require.Equal(r, r.waits(first), r.answer(), "no time has passed")
		require.Zero(r, r.store.count("read"))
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
		r.passes(marks.AskEvery)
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
		r.passes(marks.AskEvery)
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
		r.passes(marks.AskEvery)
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
