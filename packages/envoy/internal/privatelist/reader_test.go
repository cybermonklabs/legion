package privatelist

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/visible"
)

const noStream = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`

type desk struct {
	*Reader
	t         *testing.T
	began     time.Time
	now       time.Time
	questions *script
	values    *script
	heard     []string
	endings   []error
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	began := time.Now()
	d := &desk{t: t, began: began, now: began, questions: &script{t: t}, values: &script{t: t}}
	d.Reader = New(&nats.Conn{}, clocktest.WithNow(clock.Real(), func() time.Time { return d.now }),
		func(err error) { d.endings = append(d.endings, err) },
		func(value bus.StreamValue) {
			d.heard = append(d.heard, fmt.Sprintf("%s %d", strings.TrimPrefix(value.Subject, prefix), value.Seq))
		})
	d.Reader.questions = bus.JetStreamAPI{Requests: d.questions}
	d.Reader.values = bus.JetStreamAPI{Requests: d.values}
	return d
}

func (d *desk) answers(asked time.Duration, answer string, values ...string) {
	d.t.Helper()
	d.questions.answers, d.values.answers = []string{answer}, values
	d.ask(d.t.Context(), d.began.Add(asked))
	require.Empty(d.t, d.values.answers, "no reading of the whole list took these answers")
}

func (d *desk) at(after time.Duration) { d.now = d.began.Add(after) }

func (d *desk) requireList(want visible.PrivateList, why string) {
	d.t.Helper()
	require.Equal(d.t, want, d.Now(), why)
}

func whole(projects ...string) visible.PrivateList {
	return visible.PrivateList{State: visible.ListWhole, Projects: projects}
}

func listOf(t *testing.T, store string, last uint64, projects ...string) []string {
	t.Helper()
	answers := []string{state(t, store, last, append(slices.Clone(projects), bus.PrivateProjectsSyncedKey)...)}
	for _, project := range projects {
		answers = append(answers, stored(t, project, last, "", "123 committed"))
	}
	return append(answers, stored(t, bus.PrivateProjectsSyncedKey, last, conditional, writtenAt), state(t, store, last))
}

func TestAReadingCountsForAMinuteByEachOfTwoClocks(t *testing.T) {
	setBack := func(began time.Time, d time.Duration) time.Time { return clocktest.AfterSleep(t, began.Add(d), -d) }
	for _, row := range []struct {
		name string
		now  func(began time.Time) time.Time
		want visible.PrivateList
	}{
		{"at_once", func(began time.Time) time.Time { return began }, whole("AA")},
		{"after_a_minute", func(began time.Time) time.Time { return began.Add(countsFor) }, whole("AA")},
		{"after_more_than_a_minute", func(began time.Time) time.Time { return began.Add(countsFor + 1) }, visible.PrivateList{}},
		{"after_a_minute_of_sleep", func(began time.Time) time.Time { return clocktest.AfterSleep(t, began, countsFor) }, whole("AA")},
		{"after_a_longer_sleep", func(began time.Time) time.Time { return clocktest.AfterSleep(t, began, countsFor+1) }, visible.PrivateList{}},
		{"after_a_minute_with_the_wall_clock_set_back", func(began time.Time) time.Time { return setBack(began, countsFor) }, whole("AA")},
		{"after_more_with_the_wall_clock_set_back", func(began time.Time) time.Time { return setBack(began, countsFor+1) }, visible.PrivateList{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newDesk(t)
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
			d.now = row.now(d.began)
			d.requireList(row.want, row.name)
		})
	}
}

func TestTheAgeCountsFromTheSendingOfTheLastAnsweredQuestion(t *testing.T) {
	d := newDesk(t)
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
	d.at(15 * time.Second)
	d.answers(10*time.Second, state(t, "private-a", 9))
	d.at(16 * time.Second)
	d.answers(5*time.Second, state(t, "private-a", 9))
	d.at(10*time.Second + countsFor)
	d.requireList(whole("AA"), "a late answer to an earlier question makes the reading no older")
	d.at(10*time.Second + countsFor + 1)
	d.requireList(visible.PrivateList{}, "the answer came five seconds after its question")
}

func TestAReadingCountsFromItsLastQuestion(t *testing.T) {
	d := newDesk(t)
	d.values.before = func() { d.at(20 * time.Second) }
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
	d.at(20*time.Second + countsFor)
	d.requireList(whole("AA"), "its last question found the list as it was read")
	d.at(20*time.Second + countsFor + 1)
	d.requireList(visible.PrivateList{}, "its last question went out after twenty seconds")
}

func TestALowerNumberIsNoAnswerWhileTheReadingCounts(t *testing.T) {
	d := newDesk(t)
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA", "BB")...)
	d.at(time.Second)
	d.answers(time.Second, state(t, "private-a", 8))
	d.at(countsFor)
	d.answers(countsFor, state(t, "private-a", 8))
	d.requireList(whole("AA", "BB"), "a server that is behind brings no older list")
	d.at(countsFor + 1)
	d.requireList(visible.PrivateList{}, "and does not renew the reading")
	d.answers(countsFor+1, state(t, "private-a", 8), listOf(t, "private-a", 8, "AA")...)
	d.requireList(whole("AA"), "a restored list, once the reading has run out")
	require.Equal(t, []error{nil, nil}, d.endings)
}

func TestAReadingThatRanOutIsMadeAnewAlsoForTheSameNumber(t *testing.T) {
	d := newDesk(t)
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
	d.at(countsFor + 1)
	d.answers(countsFor+1, state(t, "private-a", 9), listOf(t, "private-a", 9, "BB")...)
	d.requireList(whole("BB"), "a restored list can have come to the same number")
}

func TestAQuestionWithoutAnAnswerRenewsNothing(t *testing.T) {
	for name, answers := range map[string][]string{
		"no_answer":         nil,
		"a_follower":        {byFollower(t, state(t, "private-a", 10))},
		"a_server_too_busy": {`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`},
		"no_state":          {`{}`},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDesk(t)
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
			d.at(countsFor)
			d.questions.answers = answers
			d.ask(t.Context(), d.now)
			d.requireList(whole("AA"), "the last answer is a minute old")
			d.at(countsFor + 1)
			d.requireList(visible.PrivateList{}, "the last answer is older than a minute")
			require.Equal(t, []error{nil}, d.endings)
		})
	}
}

func TestAServerBehindAShownChangeBringsNoOldListBack(t *testing.T) {
	d := newDesk(t)
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
	d.at(time.Second)
	d.values.before = func() { d.requireList(visible.PrivateList{}, "the values behind the change are not read yet") }
	d.answers(time.Second, state(t, "private-a", 10))
	d.requireList(visible.PrivateList{}, "the values behind the change were not read")
	d.at(2 * time.Second)
	d.answers(2*time.Second, state(t, "private-a", 9))
	d.requireList(visible.PrivateList{}, "a server that is behind")
	d.answers(2*time.Second, state(t, "private-a", 10), listOf(t, "private-a", 10, "AA", "BB")...)
	d.requireList(whole("AA", "BB"), "the values are read")
}

func TestALateAnswerBringsNoOldListBack(t *testing.T) {
	t.Parallel()
	another := append([]string{state(t, "private-b", 3)}, listOf(t, "private-b", 3, "AA", "BB")...)
	again := lastWritten(t, afterRestore, append([]string{state(t, "private-a", 9)}, listOf(t, "private-a", 9, "AA", "BB")...)...)
	for _, row := range []struct {
		name        string
		change      []string
		asked       time.Duration
		during, end visible.PrivateList
	}{
		{"another_store_and_an_earlier_question", another, time.Second, visible.PrivateList{}, whole("AA", "BB")},
		{"another_store_and_a_later_question", another, 3 * time.Second, whole("AA"), visible.PrivateList{}},
		{"the_same_number_and_an_earlier_question", again, time.Second, visible.PrivateList{}, whole("AA", "BB")},
		{"the_same_number_and_a_later_question", again, 3 * time.Second, whole("AA"), visible.PrivateList{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
			d.at(2 * time.Second)
			d.values.before = func() {
				d.requireList(visible.PrivateList{}, "the leader has shown another list, and its values are not read yet")
				require.False(t, d.answered(version{store: "private-a", last: 9}, d.began.Add(row.asked)), "one reading at a time")
				d.requireList(row.during, "an answer that names the list from before")
			}
			d.answers(2*time.Second, row.change[0], row.change[1:]...)
			d.requireList(row.end, "the values are read")
		})
	}
}

func TestAListThatComesBackToItsNumberAtAnotherTimeIsReadAgain(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]uint64{"the_same_number": 9, "one_number_higher": 10} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA", "BB")...)
			d.at(time.Second)
			d.answers(time.Second, state(t, "private-a", 8))
			d.requireList(whole("AA", "BB"), "a lower number is no answer yet")
			d.at(2 * time.Second)
			restored := lastWritten(t, afterRestore, append([]string{state(t, "private-a", last)}, listOf(t, "private-a", last, "AA", "CC")...)...)
			d.answers(2*time.Second, restored[0], restored[1:]...)
			d.requireList(whole("AA", "CC"), "a project that became private after the restore")
		})
	}
}

func TestAReadingCountsOnlyForWhatTheLeaderShowsAtItsEnd(t *testing.T) {
	for _, row := range []struct {
		name  string
		shown version
		later time.Duration
		want  visible.PrivateList
	}{
		{"the_same", version{store: "private-a", last: 9}, time.Second, whole("AA")},
		{"the_same_number_at_another_time", version{"private-a", 9, afterRestore}, time.Second, visible.PrivateList{}},
		{"the_same_number_at_another_time_before_the_last_question", version{"private-a", 9, afterRestore}, -time.Second, whole("AA")},
		{"an_older_number", version{store: "private-a", last: 8}, time.Second, whole("AA")},
		{"a_newer_number", version{store: "private-a", last: 10}, time.Second, visible.PrivateList{}},
		{"another_store", version{store: "private-b", last: 9}, time.Second, visible.PrivateList{}},
		{"another_store_before_the_last_question", version{store: "private-b", last: 9}, -time.Second, whole("AA")},
		{"no_store", version{}, time.Second, visible.PrivateList{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newDesk(t)
			d.at(5 * time.Second)
			d.values.before = func() {
				require.False(t, d.answered(row.shown, d.now.Add(row.later)), "one reading at a time")
			}
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
			d.requireList(row.want, row.name)
		})
	}
	d := newDesk(t)
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 10, "AA", "BB")...)
	d.requireList(whole("AA", "BB"), "the list changed between the question and the reading")
}

func TestAReadingOfTheLostConnectionSaysNothingOfTheNewOne(t *testing.T) {
	d := newDesk(t)
	d.values.before = func() { d.conn.Reconnects++ }
	d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA", "BB")...)
	d.requireList(visible.PrivateList{}, "the reading began on the lost connection")
	d.answers(0, state(t, "private-a", 8), listOf(t, "private-a", 8, "AA")...)
	d.requireList(whole("AA"), "a list that was restored while nobody was connected")
}

func TestAReadingIsMadeAgainOnlyWhereThatCanHelp(t *testing.T) {
	d := newDesk(t)
	d.answers(0, state(t, "private-a", 9))
	d.requireList(visible.PrivateList{}, "the index was not read")
	d.answers(0, state(t, "private-a", 9), state(t, "private-a", 9, "AA"), stored(t, "AA", 9, "", "123 committed"))
	d.requireList(partial, "no synced")
	d.answers(0, state(t, "private-a", 9))
	d.requireList(partial, "no synced, and no change")
	d.answers(0, state(t, "private-a", 10), listOf(t, "private-a", 10, "AA")...)
	d.requireList(whole("AA"), "synced")
	require.Len(t, d.endings, 3)
	require.ErrorContains(t, d.endings[0], "the script has no more answers")
	require.ErrorIs(t, d.endings[1], ErrUnsynced)
	require.NoError(t, d.endings[2])
}

func TestEachEntryIsHeardOnceForEachNumberAndTime(t *testing.T) {
	d := newDesk(t)
	hears := func(heard ...string) {
		t.Helper()
		require.Equal(t, heard, d.heard)
		require.ErrorIs(t, d.endings[len(d.endings)-1], ErrProvenance)
		d.heard = nil
	}
	d.answers(0, state(t, "private-a", 4), state(t, "private-a", 4, "AA", "BB", "CC", "synced"),
		stored(t, "AA", 1, plainDelete, ""), stored(t, "BB", 2, "", "123 committed"), stored(t, "CC", 3, "", "124 committed"), stored(t, "synced", 4, "", "by hand"))
	hears("AA 1", "BB 2", "CC 3", "synced 4")

	d.answers(0, state(t, "private-a", 5), state(t, "private-a", 5, "AA", "BB", "CC", "synced"),
		stored(t, "AA", 1, plainDelete, ""), stored(t, "BB", 2, "", "123 committed"), stored(t, "CC", 5, "", "125 committed"), stored(t, "synced", 4, "", "by hand"))
	hears("CC 5")

	index := lastWritten(t, afterRestore, state(t, "private-a", 5), state(t, "private-a", 5, "AA", "BB", "CC", "synced"))
	d.answers(0, index[0], index[1], stored(t, "AA", 1, plainDelete, ""), stored(t, "BB", 2, "", "123 committed"),
		lastWritten(t, afterRestore, stored(t, "CC", 5, "", "126 committed"))[0], stored(t, "synced", 4, "", "by hand"))
	hears("CC 5")

	d.answers(0, state(t, "private-b", 1), state(t, "private-b", 1, "AA"), stored(t, "AA", 1, plainDelete, ""))
	hears("AA 1")
}

func TestAnEntryIsHeardWithItsHeaderBlockAsStored(t *testing.T) {
	const twoBlocks = conditional + "NATS/1.0\r\nOther: 1\r\n\r\n"
	d := newDesk(t)
	var heard []string
	d.stored = func(value bus.StreamValue) { heard = append(heard, string(value.Header)) }
	d.answers(0, state(t, "private-a", 3), state(t, "private-a", 3, "AA", "synced"), stored(t, "AA", 2, deleted, ""), stored(t, "synced", 3, twoBlocks, ""))
	require.Equal(t, []string{deleted, twoBlocks}, heard)
	require.ErrorIs(t, d.endings[0], ErrProvenance)
}

func TestACallWaitsOnlyForTheFirstReadingOfItsConnection(t *testing.T) {
	await := func(d *desk) (<-chan visible.PrivateList, time.Time) {
		got := make(chan visible.PrivateList, 1)
		ctx, cancel := context.WithTimeout(d.t.Context(), 4*time.Second)
		d.t.Cleanup(cancel)
		go func() { got <- d.Await(ctx) }()
		synctest.Wait()
		return got, time.Now()
	}
	t.Run("a_leader_that_does_not_answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			got, began := await(newDesk(t))
			require.Equal(t, visible.PrivateList{}, <-got)
			require.Equal(t, 4*time.Second, time.Since(began), "the call ends it")
		})
	})
	t.Run("a_whole_list", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := newDesk(t)
			got, began := await(d)
			require.Empty(t, got)
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
			require.Equal(t, whole("AA"), <-got)
			d.answers(0, state(t, "private-a", 10))
			got, _ = await(d)
			require.Equal(t, visible.PrivateList{}, <-got, "a list that a change has made unread keeps nobody waiting")
			require.Zero(t, time.Since(began))
		})
	})
	t.Run("no_store", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := newDesk(t)
			got, began := await(d)
			d.answers(0, noStream)
			require.Equal(t, visible.PrivateList{}, <-got)
			require.Zero(t, time.Since(began))
		})
	})
	t.Run("a_denied_question", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := newDesk(t)
			got, began := await(d)
			deny := func() {
				d.Reader.questions.Requests = denying{}
				d.ask(t.Context(), d.began)
				d.Reader.questions.Requests = d.questions
			}
			deny()
			require.Equal(t, visible.PrivateList{}, <-got)
			require.Zero(t, time.Since(began))
			d.answers(0, state(t, "private-a", 9), listOf(t, "private-a", 9, "AA")...)
			d.requireList(whole("AA"), "a question that NATS takes again is answered")
			deny()
			d.requireList(whole("AA"), "a denied question takes no list away")
		})
	})
}

type denying struct{}

func (denying) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	return nil, fmt.Errorf("ask %s: %w", subject, bus.ErrPublishDenied)
}

type counted struct {
	t          *testing.T
	answers    bool
	mu         sync.Mutex
	last       uint64
	open, most int
}

func (c *counted) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	c.mu.Lock()
	c.last, c.open = c.last+1, c.open+1
	c.most = max(c.most, c.open)
	last := c.last
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.open--
	}()
	if c.answers {
		return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(state(c.t, "private-a", last)))}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAReaderHasFewRequestsOpenAtATime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		answers                   bool
		mostQuestions, mostValues int
	}{
		{"no_question_is_answered", false, int(bus.RequestTimeout/askEvery) + 1, 0},
		{"each_question_shows_a_change_and_no_reading_ends", true, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := New(&nats.Conn{}, clock.Real(), func(error) {}, nil)
				questions, values := &counted{t: t, answers: row.answers}, &counted{t: t}
				r.questions = bus.JetStreamAPI{Requests: questions}
				r.values = bus.JetStreamAPI{Requests: limited{values, r.values.Requests.(limited).wait}}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute+time.Millisecond)
				defer cancel()
				r.Run(ctx)
				require.EqualValues(t, 61, questions.last, "one question a second")
				require.LessOrEqual(t, questions.most, row.mostQuestions)
				require.Equal(t, row.mostValues, values.most)
			})
		})
	}
}
