package signinends_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/signinclient"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

var asked = time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)

type consumer struct {
	stored  signinends.Start
	replies []signinends.Reply
	order   []string
	refuses map[signinends.Step]error
}

func (c *consumer) apply(_ context.Context, reply signinends.Reply) error {
	if err := c.refuses[reply.Step]; err != nil {
		return err
	}
	c.order = append(c.order, step(reply))
	if reply.Step == signinends.Seen {
		c.stored.Seen = append(c.stored.Seen, reply.Position)
		return nil
	}
	c.replies = append(c.replies, reply)
	switch reply.Step {
	case signinends.Current, signinends.CaughtUp:
		for _, seen := range c.stored.Seen {
			if !slices.Contains(reply.Seen, seen) || seen.Number > reply.Position.Number {
				return fmt.Errorf("the position %v goes unseen", seen)
			}
		}
		c.stored = signinends.Start{Position: reply.Position, Asked: c.stored.Asked}
	case signinends.Broken:
		c.stored.Broken = true
	case signinends.Doubted:
		c.stored.Broken, c.stored.Doubted = true, true
	}
	return nil
}

// read answers each step but Seen, which stands in order.
func (c *consumer) read(t *testing.T, client signinends.Client) ([]string, error) {
	t.Helper()
	c.stored.Seen = slices.Clone(c.stored.Seen)
	c.stored.Asked = c.stored.Asked.Add(time.Second)
	start := c.stored
	c.replies, c.order = nil, nil
	_, err := signinends.Reader{Client: client}.Read(t.Context(), start, c.apply)
	var steps []string
	for _, reply := range c.replies {
		require.Equal(t, start, reply.Start)
		steps = append(steps, step(reply))
	}
	return steps, err
}

func step(reply signinends.Reply) string {
	var numbers []int64
	for _, end := range reply.Ends {
		numbers = append(numbers, end.Number)
	}
	return fmt.Sprintf("%s %v at %d", reply.Step, numbers, reply.Position.Number)
}

func listOf(ends int) *signinendstest.Service {
	service := signinendstest.New("h1")
	for i := range ends {
		service.End("token", fmt.Sprintf("token-%d", i+1))
	}
	return service
}

func follower(t *testing.T, service *signinendstest.Service) *consumer {
	t.Helper()
	c := &consumer{stored: signinends.Start{Asked: asked}}
	_, err := c.read(t, service)
	require.NoError(t, err)
	steps, err := c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{fmt.Sprintf("current [] at %d", service.Position().Number)}, steps)
	return c
}

func since(service *signinendstest.Service, before int) []string { return service.Requests()[before:] }

func TestTheFirstStartReadsTheWholeListAndOpensWithTheNextConfirmation(t *testing.T) {
	t.Parallel()
	service := listOf(5)
	c := &consumer{stored: signinends.Start{Asked: asked}}
	steps, err := c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"whole [1 2 3 4 5] at 0", "caught_up [] at 5"}, steps)
	require.Equal(t, []string{"page 0", "page 2", "page 4", "changes h1 5"}, service.Requests())
	require.Empty(t, c.replies[0].Signed, "the signature of a page is no proof of a position")
	require.Contains(t, string(c.replies[1].Signed), "changes h1 5")

	steps, err = c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"current [] at 5"}, steps)
}

func TestTheFirstStartOnAnEmptyList(t *testing.T) {
	t.Parallel()
	service := listOf(0)
	c := &consumer{stored: signinends.Start{Asked: asked}}
	steps, err := c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"whole [] at 0", "caught_up [] at 0"}, steps)
	require.Equal(t, signinends.Position{History: "h1"}, c.stored.Position)
	service.End("token", "token-1")
	steps, err = c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"current [1] at 1"}, steps)
}

type endsAfterTheLastPage struct {
	*signinendstest.Service
}

func (s endsAfterTheLastPage) Snapshot(ctx context.Context, from signinends.Cursor, highest signinends.Position) (signinends.Page, error) {
	page, err := s.Service.Snapshot(ctx, from, highest)
	if page.Last {
		s.End("token", "a late one")
	}
	return page, err
}

func TestAnEndDuringTheReadOfTheWholeListFollowsOnIt(t *testing.T) {
	t.Parallel()
	c := &consumer{stored: signinends.Start{Asked: asked}}
	steps, err := c.read(t, endsAfterTheLastPage{listOf(3)})
	require.NoError(t, err)
	require.Equal(t, []string{"whole [1 2 3] at 0", "caught_up [4] at 4"}, steps)
}

func TestEachEndGoesOverOnceAndInOrder(t *testing.T) {
	t.Parallel()
	service := listOf(1)
	c := follower(t, service)
	service.End("credential", "credential-2")
	service.End("binding", "ses_example", "7")
	steps, err := c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"current [2 3] at 3"}, steps)
	require.Equal(t, `["ses_example","7"]`, c.replies[0].Ends[1].RecordID)
	steps, err = c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"current [] at 3"}, steps)
}

func TestAListThatDoesNotGoOnIsStoppedBeforeItIsReadWhole(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		does func(*signinendstest.Service)
		why  string
		want []string
	}{
		"a-gap": {func(s *signinendstest.Service) {
			s.End("token", "token-4")
			s.End("token", "token-5")
			s.Skip(true)
		}, "entry 5 follows on entry 3", []string{"broken [] at 0", "whole [1 2 3 4 5] at 0", "caught_up [] at 5"}},
		"a-position-too-old": {func(s *signinendstest.Service) {
			s.End("token", "token-4")
			s.Forget(4)
		}, "(gap)", []string{"broken [] at 0", "whole [1 2 3 4] at 0", "caught_up [] at 4"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := listOf(3)
			c := follower(t, service)
			row.does(service)
			before := len(service.Requests())
			steps, err := c.read(t, service)
			require.NoError(t, err)
			require.Equal(t, row.want, steps)
			require.Contains(t, c.replies[0].Why, row.why)
			require.Equal(t, service.Position(), c.stored.Position)
			requests := since(service, before)
			require.Equal(t, []string{"changes h1 3", "page 0"}, requests[:2])
			steps, err = c.read(t, service)
			require.NoError(t, err)
			require.Equal(t, []string{fmt.Sprintf("current [] at %d", service.Position().Number)}, steps)
		})
	}
}

func TestAStoppedListIsReadWholeAlsoWhereItGoesOnAgain(t *testing.T) {
	t.Parallel()
	service := listOf(3)
	c := follower(t, service)
	service.End("token", "token-4")
	service.Skip(true)
	away := errors.New("the service is away")
	c.refuses = map[signinends.Step]error{signinends.Whole: away}
	steps, err := c.read(t, service)
	require.ErrorIs(t, err, away)
	require.Equal(t, []string{"broken [] at 0"}, steps)

	service.Skip(false)
	c.refuses = nil
	before := len(service.Requests())
	steps, err = c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"whole [1 2 3 4] at 0", "caught_up [] at 4"}, steps)
	require.Equal(t, []string{"changes h1 3", "page 0", "page 2", "changes h1 4"}, since(service, before))
}

// forget is what somebody has the caller do who has looked at the service.
func (c *consumer) forget() { c.stored = signinends.Start{Asked: c.stored.Asked} }

func TestADoubtEndsOnlyWhereTheCallerForgetsItsPosition(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		does func(*signinendstest.Service)
		why  string
	}{
		"fewer entries":             {func(s *signinendstest.Service) { s.Rewind(1) }, "the list has gone back from entry 3 to entry 1"},
		"a new history":             {func(s *signinendstest.Service) { s.Restore("h2") }, "the service has begun another history"},
		"a new and shorter history": {func(s *signinendstest.Service) { s.Restore("h2"); s.Rewind(1) }, "the service has begun another history"},
		"another entry at the applied place": {
			func(s *signinendstest.Service) { s.Rewind(2); s.End("token", "another one") }, "entry 3 has another ID than before",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := listOf(3)
			c := follower(t, service)
			applied := c.stored.Position
			row.does(service)
			steps, err := c.read(t, service)
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, []string{"doubted [] at 0"}, steps)
			require.Equal(t, row.why, c.replies[0].Why)
			for range 3 {
				service.End("token", "another one")
				steps, err = c.read(t, service)
				require.ErrorIs(t, err, signinends.ErrBroken, "later replies of a list that contradicts the applied position")
				require.Empty(t, steps)
				require.Equal(t, applied, c.stored.Position)
			}
			c.forget()
			_, err = c.read(t, service)
			require.NoError(t, err)
			steps, err = c.read(t, service)
			require.NoError(t, err)
			require.Equal(t, []string{fmt.Sprintf("current [] at %d", service.Position().Number)}, steps)
		})
	}
}

func TestAPositionThatIsNotAppliedAtOnceIsHandedOverFirst(t *testing.T) {
	t.Parallel()
	service := listOf(3)
	c := &consumer{stored: signinends.Start{Asked: asked}}
	requireOrder := func(when string, want ...string) {
		t.Helper()
		_, _ = c.read(t, service)
		require.Equal(t, want, c.order, when)
	}
	requireOrder("at the first page", "seen [] at 3", "whole [1 2 3] at 0", "caught_up [] at 3")
	require.Empty(t, c.stored.Seen)
	service.End("token", "token-4")
	requireOrder("where nothing is wrong", "current [4] at 4")
	service.End("token", "token-5")
	service.Forget(5)
	requireOrder("at a gap", "seen [] at 5", "broken [] at 0", "whole [1 2 3 4 5] at 0", "caught_up [] at 5")
	service.End(signinendstest.UnknownKind, "room-6")
	requireOrder("at a kind that is not known", "seen [] at 6", "unknown [] at 0")
	require.Equal(t, []signinends.Position{service.Position()}, c.stored.Seen)
	requireOrder("where it is stored", "unknown [] at 0")

	c.forget()
	requireOrder("at such a kind on a page", "seen [] at 6", "unknown [1 2 3 4 5] at 0")
}

func TestAListThatIsBehindAPositionThatItHadSignedIsInDoubt(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		does func(*signinendstest.Service)
		why  string
		want []string
	}{
		"fewer entries":    {func(s *signinendstest.Service) { s.Rewind(5) }, "the list has gone back from entry 9 to entry 5", []string{"doubted [] at 0"}},
		"another last one": {func(s *signinendstest.Service) { s.Rewind(8); s.End("token", "another one") }, "entry 9 has another ID than before", []string{"doubted [] at 0"}},
		"another one in between": {func(s *signinendstest.Service) {
			s.Rewind(8)
			s.End("token", "another one")
			s.End("token", "token-10")
		},
			"entry 9 has another ID than before", []string{"doubted [] at 0"}},
		"another one before a kind that is not known": {func(s *signinendstest.Service) {
			s.Rewind(8)
			s.End("token", "another one")
			s.End(signinendstest.UnknownKind, "room-10")
		}, "entry 9 has another ID than before", []string{"doubted [] at 0"}},
		"more entries": {func(s *signinendstest.Service) { s.End("token", "token-10") }, "", []string{"whole [1 2 3 4 5 6 7 8 9 10] at 0", "caught_up [] at 10"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := listOf(2)
			c := follower(t, service)
			for number := 3; number <= 9; number++ {
				service.End("token", fmt.Sprintf("token-%d", number))
			}
			service.Forget(9)
			c.refuses = map[signinends.Step]error{signinends.Whole: errors.New("the program ends")}
			_, err := c.read(t, service)
			require.Error(t, err)
			require.Equal(t, []string{"seen [] at 9", "broken [] at 0"}, c.order)

			c.refuses = nil
			service.Forget(0)
			row.does(service)
			steps, err := c.read(t, service)
			require.Equal(t, row.want, steps)
			if row.why == "" {
				require.NoError(t, err)
				require.Empty(t, c.stored.Seen)
				return
			}
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Contains(t, err.Error(), row.why)
			require.Equal(t, int64(2), c.stored.Position.Number)
		})
	}
}

// stopped is a program that ends after the first page.
type stopped struct {
	*signinendstest.Service
}

func (s stopped) Snapshot(ctx context.Context, from signinends.Cursor, highest signinends.Position) (signinends.Page, error) {
	if from != (signinends.Cursor{}) {
		return signinends.Page{}, errors.New("the program ends")
	}
	return s.Service.Snapshot(ctx, from, highest)
}

func TestAnEntryThatTheServiceReplacedIsFoundAfterARestartBetweenThePages(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		replaced bool
		want     []string
	}{
		"another entry": {true, []string{"doubted [] at 0"}},
		"the same":      {false, []string{"whole [1 2 3 4 5 6 7 8 9 10 11 12] at 0", "caught_up [] at 12"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := listOf(9)
			nine := service.Position()
			c := &consumer{stored: signinends.Start{Asked: asked}}
			_, err := c.read(t, stopped{service})
			require.Error(t, err)
			taken := service.Rewind(5)
			if !row.replaced {
				service.Return(taken)
			}
			for service.Position().Number < 12 {
				service.End("token", "a later one")
			}
			_, err = c.read(t, stopped{service})
			require.Error(t, err)
			require.Equal(t, []signinends.Position{nine, service.Position()}, c.stored.Seen)
			steps, err := c.read(t, service)
			require.Equal(t, row.want, steps)
			require.Equal(t, row.replaced, errors.Is(err, signinends.ErrBroken))
			if row.replaced {
				require.Equal(t, []string{"seen [] at 9", row.want[0]}, c.order, "the other entry is stored too, and no end")
				require.Equal(t, service.Position().History, c.stored.Seen[2].History)
				require.NotEqual(t, nine, c.stored.Seen[2])
			}
		})
	}
}

type anotherEntry struct {
	*signinendstest.Service
	at int64
}

func (s anotherEntry) Changes(context.Context, signinends.Position, signinends.Position) (signinends.Changes, error) {
	return signinends.Changes{}, &signinends.RestartError{Reason: signinclient.ReasonGap, Latest: s.Position()}
}

func (s anotherEntry) Snapshot(ctx context.Context, from signinends.Cursor, highest signinends.Position) (signinends.Page, error) {
	page, err := s.Service.Snapshot(ctx, from, highest)
	for i := range page.Entries {
		if page.Entries[i].Number == s.at {
			page.Entries[i].ID = "another entry"
		}
	}
	return page, err
}

func TestAListWithAnotherEntryAtAnAppliedPlaceStaysStopped(t *testing.T) {
	t.Parallel()
	service := listOf(3)
	c := follower(t, service)
	service.End("token", "token-4")
	steps, err := c.read(t, anotherEntry{service, 3})
	require.ErrorIs(t, err, signinends.ErrBroken)
	require.Equal(t, []string{"broken [] at 0", "doubted [] at 0"}, steps)
}

func TestTheListGoesOnFromItsPositionOnceAnUnknownKindIsKnown(t *testing.T) {
	t.Parallel()
	service := listOf(1)
	c := follower(t, service)
	at := c.stored.Position
	service.End("token", "token-2")
	service.End(signinendstest.UnknownKind, "room-3")
	service.End("token", "token-4")
	for range 2 {
		steps, err := c.read(t, service)
		var unsupported *signinends.UnsupportedKindError
		require.ErrorAs(t, err, &unsupported)
		require.Equal(t, []string{"unknown [2 4] at 0"}, steps)
		require.Equal(t, 1, c.replies[0].Unknown)
		require.Empty(t, c.replies[0].Signed)
		require.Contains(t, c.replies[0].Why, "1 records of a kind")
		require.Equal(t, at, c.stored.Position)
	}
	service.Learn("person")
	for _, want := range [][]string{{"current [2 3 4] at 4"}, {"current [] at 4"}} {
		steps, err := c.read(t, service)
		require.NoError(t, err)
		require.Equal(t, want, steps)
	}
}

func TestAnUnknownKindInTheWholeListLeavesItsKnownEnds(t *testing.T) {
	t.Parallel()
	service := listOf(3)
	service.End(signinendstest.UnknownKind, "room-4")
	service.End("token", "token-5")
	c := &consumer{stored: signinends.Start{Asked: asked}}
	steps, err := c.read(t, service)
	require.Error(t, err)
	require.Equal(t, []string{"unknown [1 2 3] at 0"}, steps)
	require.Equal(t, 1, c.replies[0].Unknown)
	require.Zero(t, c.stored.Position)
}

func TestTheKindsThatAreNotKnownAreNamedInABoundedText(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		kinds []signinends.Kind
		want  string
	}{
		"two":       {[]signinends.Kind{"room", "desk"}, "does not know: room, desk"},
		"no word":   {nil, "does not know"},
		"many":      {[]signinends.Kind{"k1", "k2", "k3", "k4", "k5", "k6", "k7"}, "does not know: k1, k2, k3, k4, k5, and 2 more"},
		"long ones": {[]signinends.Kind{signinends.Kind(strings.Repeat("k", 5000))}, "does not know: " + strings.Repeat("k", 40)},
		"no text":   {[]signinends.Kind{"ro\x00om"}, "does not know: ro?om"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}}
			_, err := c.read(t, &scripted{unknown: &signinends.UnsupportedKindError{Count: 7, Kinds: row.kinds}})
			require.Error(t, err)
			require.Equal(t, "the sign-in service ended 7 records of a kind that this program "+row.want, c.replies[0].Why)
		})
	}
}

// namesNoPlace is a client that does not say at which position an end of an unknown kind stood.
type namesNoPlace struct {
	*signinendstest.Service
}

func (s namesNoPlace) Snapshot(ctx context.Context, from signinends.Cursor, highest signinends.Position) (signinends.Page, error) {
	page, err := s.Service.Snapshot(ctx, from, highest)
	var unsupported *signinends.UnsupportedKindError
	if errors.As(err, &unsupported) {
		unsupported.Latest = signinends.Position{}
	}
	return page, err
}

func TestEntriesOfAHistoryThatNobodyNamesAreNotCompared(t *testing.T) {
	t.Parallel()
	service := listOf(2)
	service.PageSize = 3
	service.End(signinendstest.UnknownKind, "room-3")
	c := &consumer{stored: signinends.Start{Asked: asked, Seen: []signinends.Position{{History: "h1", Number: 1, EntryID: "other"}}}}
	_, err := c.read(t, namesNoPlace{service})
	require.Error(t, err)
	require.Equal(t, []string{"unknown [1 2] at 0"}, c.order)
	require.Empty(t, c.replies[0].History)
}

func TestTheReadEndsWithAnErrorOfItsCaller(t *testing.T) {
	t.Parallel()
	for step, requests := range map[signinends.Step][]string{
		signinends.Broken:   {"changes h1 1"},
		signinends.Whole:    {"changes h1 1", "page 0"},
		signinends.CaughtUp: {"changes h1 1", "page 0", "changes h1 2"},
	} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			service := listOf(1)
			c := follower(t, service)
			service.End("token", "token-2")
			service.Forget(2)
			refused := errors.New("the database is away")
			c.refuses = map[signinends.Step]error{step: refused}
			before := len(service.Requests())
			_, err := c.read(t, service)
			require.ErrorIs(t, err, refused)
			require.Equal(t, requests, since(service, before))
		})
	}
}

func TestAnUnansweredRequestHandsNothingOver(t *testing.T) {
	t.Parallel()
	service := listOf(2)
	c := follower(t, service)
	away := errors.New("the service is away")
	service.Fail(away)
	steps, err := c.read(t, service)
	require.ErrorIs(t, err, away)
	require.Empty(t, steps)
}

type scripted struct {
	pages     []signinends.Page
	changes   signinends.Changes
	malformed string
	restart   *signinends.RestartError
	unknown   *signinends.UnsupportedKindError
}

func (s *scripted) Snapshot(context.Context, signinends.Cursor, signinends.Position) (signinends.Page, error) {
	if s.malformed == "a page" {
		return signinends.Page{}, fmt.Errorf("read a page: %w", signinends.ErrMalformed)
	}
	page := s.pages[0]
	s.pages = s.pages[1:]
	return page, nil
}

func (s *scripted) Changes(context.Context, signinends.Position, signinends.Position) (signinends.Changes, error) {
	if s.malformed == "the changes" {
		return signinends.Changes{}, fmt.Errorf("read the changes: %w", signinends.ErrMalformed)
	}
	if s.restart != nil {
		return signinends.Changes{}, s.restart
	}
	if s.unknown != nil {
		return signinends.Changes{}, s.unknown
	}
	return s.changes, nil
}

func entries(numbers ...int64) []signinends.Entry {
	var all []signinends.Entry
	for _, number := range numbers {
		all = append(all, signinends.Entry{Number: number, ID: fmt.Sprintf("e%d", number), Kind: "token", RecordID: fmt.Sprintf("token-%d", number)})
	}
	return all
}

func at(number int64) signinends.Position {
	return signinends.Position{History: "h1", Number: number, EntryID: fmt.Sprintf("e%d", number)}
}

func again(id string, number int64, of []signinends.Entry) []signinends.Entry {
	entry := entries(number)[0]
	entry.ID = id
	return append(of, entry)
}

func TestPagesThatMakeNoWholeListStopIt(t *testing.T) {
	t.Parallel()
	first := signinends.Page{Position: at(3), Entries: entries(1, 2), Next: signinends.Cursor{At: at(3), After: 2}}
	gaps := []string{"an entry past the position", "no entry 1", "a missing entry", "a last page too early"}
	for name, pages := range map[string][]signinends.Page{
		"two positions":               {first, {Position: at(4), Entries: entries(3, 4), Last: true}},
		"a page again":                {first, {Position: at(3), Entries: entries(2, 3), Last: true}},
		"an entry past the position":  {{Position: at(3), Entries: entries(1, 4), Last: true}},
		"a last entry of another ID":  {{Position: signinends.Position{History: "h1", Number: 3, EntryID: "other"}, Entries: entries(1, 2, 3), Last: true}},
		"a cursor of another list":    {{Position: at(3), Entries: entries(1, 2), Next: signinends.Cursor{At: at(4), After: 2}}},
		"a cursor that skips entries": {{Position: at(3), Entries: entries(1), Next: signinends.Cursor{At: at(3), After: 2}}},
		"a cursor that stands still":  {{Position: at(3), Next: signinends.Cursor{At: at(3)}}},
		"no entry 1":                  {{Position: at(3), Entries: entries(2, 3), Last: true}},
		"a missing entry":             {{Position: at(3), Entries: entries(1, 3), Last: true}},
		"a last page too early":       {{Position: at(3), Entries: entries(1, 2), Last: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Asked: asked}}
			steps, err := c.read(t, &scripted{pages: pages})
			require.ErrorIs(t, err, signinends.ErrBroken)
			want := "doubted [] at 0"
			if slices.Contains(gaps, name) {
				want = "broken [] at 0"
			}
			require.Equal(t, []string{want}, steps)
			require.NotEmpty(t, c.replies[0].Why)
		})
	}
}

func TestARepeatedEntryIDAtAPageBoundaryIsRefused(t *testing.T) {
	t.Parallel()
	ending := func(id string) signinends.Position {
		return signinends.Position{History: "h1", Number: 3, EntryID: id}
	}
	for name, pages := range map[string][]signinends.Page{
		"the last ID of the page before": {
			{Position: ending("e2"), Entries: entries(1, 2), Next: signinends.Cursor{At: ending("e2"), After: 2}},
			{Position: ending("e2"), Entries: again("e2", 3, nil), Last: true},
		},
		"an earlier ID of the page before": {
			{Position: ending("e1"), Entries: entries(1, 2), Next: signinends.Cursor{At: ending("e1"), After: 2}},
			{Position: ending("e1"), Entries: again("e1", 3, nil), Last: true},
		},
		"the list's last ID at another number": {
			{Position: ending("e3"), Entries: again("e3", 2, entries(1)), Next: signinends.Cursor{At: ending("e3"), After: 2}},
			{Position: ending("e3"), Entries: entries(3), Last: true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Asked: asked}}
			steps, err := c.read(t, &scripted{pages: pages})
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, []string{"doubted [] at 0"}, steps)
			require.Equal(t, "entry 3 has the ID of another entry", c.replies[0].Why)
		})
	}
}

func TestTheWholeListMayEndWithAnEmptyPage(t *testing.T) {
	t.Parallel()
	c := &consumer{stored: signinends.Start{Asked: asked}}
	steps, err := c.read(t, &scripted{pages: []signinends.Page{
		{Position: at(2), Entries: entries(1, 2), Next: signinends.Cursor{At: at(2), After: 2}}, {Position: at(2), Last: true},
	}, changes: signinends.Changes{Position: at(2)}})
	require.NoError(t, err)
	require.Equal(t, []string{"whole [1 2] at 0", "caught_up [] at 2"}, steps)
}

func TestAMalformedReplyPutsTheListInDoubt(t *testing.T) {
	t.Parallel()
	for malformed, want := range map[string][]string{
		"the changes": {"doubted [] at 0", "whole [1 2] at 0"},
		"a page":      {"broken [] at 0", "doubted [] at 0"},
	} {
		t.Run(malformed, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}}
			steps, err := c.read(t, &scripted{
				pages: []signinends.Page{{Position: at(2), Entries: entries(1, 2), Last: true}}, changes: signinends.Changes{Position: at(5)}, malformed: malformed,
			})
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, want, steps)
			require.Contains(t, c.replies[slices.Index(want, "doubted [] at 0")].Why, "breaks the format")
		})
	}
}

func TestChangesThatDoNotFollowOneByOneStopTheList(t *testing.T) {
	t.Parallel()
	gaps := []string{"a missing entry", "a position past the entries", "a position with no entry"}
	for name, changes := range map[string]signinends.Changes{
		"a missing entry":             {Position: at(5), Entries: entries(4, 5)},
		"an entry again":              {Position: at(3), Entries: entries(2, 3)},
		"a position past the entries": {Position: at(4), Entries: entries(3)},
		"a position with no entry":    {Position: at(3)},
		"an older position":           {Position: at(1)},
		"another history":             {Position: signinends.Position{History: "h2", Number: 2, EntryID: "e2"}},
		"another entry":               {Position: signinends.Position{History: "h1", Number: 2, EntryID: "other"}},
		"an entry ID again":           {Position: signinends.Position{History: "h1", Number: 4, EntryID: "e3"}, Entries: again("e3", 4, entries(3))},
		"the ID of the last entry":    {Position: signinends.Position{History: "h1", Number: 3, EntryID: "e2"}, Entries: again("e2", 3, nil)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stop := errors.New("no further")
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}, refuses: map[signinends.Step]error{signinends.Current: stop}}
			_, err := c.read(t, &scripted{changes: changes, pages: []signinends.Page{{}}})
			require.NotErrorIs(t, err, stop)
			require.NotEmpty(t, c.replies)
			want := signinends.Doubted
			if slices.Contains(gaps, name) {
				want = signinends.Broken
			}
			require.Equal(t, want, c.replies[0].Step)
			require.NotEmpty(t, c.replies[0].Why)
		})
	}
}

func TestAPositionThatTheServiceRefusesIsAGapOrADoubt(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		reason signinclient.Reason
		latest signinends.Position
		want   signinends.Step
	}{
		"forgotten":                 {signinclient.ReasonGap, at(9), signinends.Broken},
		"another history":           {signinclient.ReasonHistory, signinends.Position{History: "h2", Number: 1, EntryID: "e1"}, signinends.Doubted},
		"no word of the latest":     {signinclient.ReasonGap, signinends.Position{}, signinends.Doubted},
		"a lower number":            {signinclient.ReasonConflict, at(1), signinends.Doubted},
		"a gap at a lower number":   {signinclient.ReasonGap, at(1), signinends.Doubted},
		"another ID at that number": {signinclient.ReasonConflict, signinends.Position{History: "h1", Number: 2, EntryID: "other"}, signinends.Doubted},
		"another ID before the end": {signinclient.ReasonConflict, at(9), signinends.Doubted},
		"a reason of no text":       {"refused\x00\xff", at(9), signinends.Doubted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}}
			_, err := c.read(t, &scripted{restart: &signinends.RestartError{Reason: row.reason, Latest: row.latest}, malformed: "a page"})
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, row.want, c.replies[0].Step)
			require.NotContains(t, c.replies[0].Why, "\x00")
			require.True(t, utf8.ValidString(c.replies[0].Why), "no database stores %q", c.replies[0].Why)
		})
	}
}

func TestAnEntryThatNobodyCanStorePutsTheListInDoubtAndKeepsTheOtherEnds(t *testing.T) {
	t.Parallel()
	most := strings.Repeat("a", signinends.MaxRecordID)
	record := func(id string) func(*signinends.Entry) { return func(entry *signinends.Entry) { entry.RecordID = id } }
	for name, row := range map[string]struct {
		damage func(*signinends.Entry)
		fits   bool
		why    string
	}{
		"2048 bytes":                    {record(most), true, ""},
		"2048 bytes of two each":        {record(strings.Repeat("\u00e9", signinends.MaxRecordID/2)), true, ""},
		"2047 bytes with escapes":       {record(signinendstest.RecordID("s", strings.Repeat(`"`, (signinends.MaxRecordID-8)/2))), true, ""},
		"2049 bytes":                    {record(most + "a"), false, "the record of entry 4 has an ID of 2049 bytes, and the most is 2048"},
		"2050 bytes of two each":        {record(strings.Repeat("\u00e9", signinends.MaxRecordID/2+1)), false, "the record of entry 4 has an ID of 2050 bytes, and the most is 2048"},
		"no record":                     {record(""), false, "the record of entry 4 has an ID that is empty or no text"},
		"a zero byte in the record":     {record("token\x004"), false, "the record of entry 4 has an ID that is empty or no text"},
		"damaged text in the record":    {record("token\xff4"), false, "the record of entry 4 has an ID that is empty or no text"},
		"an entry ID of 1024 bytes":     {func(entry *signinends.Entry) { entry.ID = strings.Repeat("e", signinends.MaxPlaceID) }, true, ""},
		"an entry ID of 1025 bytes":     {func(entry *signinends.Entry) { entry.ID = strings.Repeat("e", signinends.MaxPlaceID+1) }, false, "entry 4 has an ID of 1025 bytes, and the most is 1024"},
		"no entry ID":                   {func(entry *signinends.Entry) { entry.ID = "" }, false, "entry 4 has an ID that is empty or no text"},
		"a zero byte in the entry's ID": {func(entry *signinends.Entry) { entry.ID = "e\x004" }, false, "entry 4 has an ID that is empty or no text"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			after := entries(3, 4, 5)
			row.damage(&after[1])
			whole := signinends.Page{Position: at(5), Entries: slices.Concat(entries(1, 2), after), Last: true}
			for what, reads := range map[string]struct {
				client *scripted
				start  signinends.Start
				fits   string
				stops  []string
			}{
				"the changes": {
					&scripted{changes: signinends.Changes{Position: at(5), Entries: after}, pages: []signinends.Page{whole}},
					signinends.Start{Position: at(2)}, "current [3 4 5] at 5", []string{"doubted [] at 0", "whole [3 5] at 0", "whole [1 2 3 5] at 0"},
				},
				"the changes after a doubt": {
					&scripted{changes: signinends.Changes{Position: at(5), Entries: after}, pages: []signinends.Page{whole}},
					signinends.Start{Position: at(2), Broken: true, Doubted: true}, "whole [1 2 3 4 5] at 0", []string{"whole [3 5] at 0", "whole [1 2 3 5] at 0"},
				},
				"a page": {
					&scripted{changes: signinends.Changes{Position: at(5)}, pages: []signinends.Page{whole}},
					signinends.Start{}, "whole [1 2 3 4 5] at 0", []string{"doubted [] at 0", "whole [1 2 3 5] at 0"},
				},
				"the first of two pages": {
					&scripted{changes: signinends.Changes{Position: at(5)}, pages: []signinends.Page{
						{Position: at(5), Entries: slices.Concat(entries(1, 2), after[:2]), Next: signinends.Cursor{At: at(5), After: 4}}, {Position: at(5), Entries: after[2:], Last: true},
					}},
					signinends.Start{}, "whole [1 2 3 4 5] at 0", []string{"doubted [] at 0", "whole [1 2 3 5] at 0"},
				},
				"the known kinds": {
					&scripted{unknown: &signinends.UnsupportedKindError{Count: 1, Known: after}},
					signinends.Start{Position: at(2)}, "unknown [3 4 5] at 0", []string{"doubted [] at 0", "unknown [3 5] at 0"},
				},
			} {
				c := &consumer{stored: reads.start}
				steps, err := c.read(t, reads.client)
				if row.fits {
					require.Equal(t, reads.fits, steps[0], what)
					continue
				}
				require.ErrorIs(t, err, signinends.ErrBroken, what)
				require.Equal(t, reads.stops, steps, what)
				require.Contains(t, err.Error(), row.why, what)
				for _, reply := range c.replies {
					if reply.Step == signinends.Doubted {
						require.Equal(t, row.why, reply.Why, what)
					}
				}
				require.Equal(t, reads.start.Position, c.stored.Position, what)
			}
		})
	}
}

func TestAContradictionGivesNoEndAlsoWhereNobodyCanStoreTheOtherID(t *testing.T) {
	t.Parallel()
	after := entries(3, 4, 5)
	after[1].ID = strings.Repeat("e", signinends.MaxPlaceID+1)
	c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked, Seen: []signinends.Position{at(4)}}}
	steps, err := c.read(t, &scripted{
		changes: signinends.Changes{Position: at(5), Entries: after}, pages: []signinends.Page{{Position: at(5), Entries: slices.Concat(entries(1, 2), after), Last: true}},
	})
	require.ErrorIs(t, err, signinends.ErrBroken)
	require.Equal(t, []string{"doubted [] at 0"}, steps)
	require.Equal(t, []signinends.Position{at(4)}, c.stored.Seen)
}

func TestASignedPositionWithTheIDOfTheAppliedEntryIsADoubt(t *testing.T) {
	t.Parallel()
	c := follower(t, listOf(2))
	c.stored.Seen = []signinends.Position{{History: "h1", Number: 5, EntryID: c.stored.Position.EntryID}}
	steps, err := c.read(t, listOf(6))
	require.ErrorIs(t, err, signinends.ErrBroken)
	require.Equal(t, []string{"doubted [] at 0"}, steps)
}

func TestTheLatestOfAConflictIsKeptOnlyWhereNothingIsApplied(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		applied signinends.Position
		want    []signinends.Position
	}{"nothing is applied": {signinends.Position{}, []signinends.Position{at(4), at(9)}}, "an entry is applied": {at(2), []signinends.Position{at(4)}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: row.applied, Asked: asked, Seen: []signinends.Position{at(4)}}}
			_, err := c.read(t, conflicting{})
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, row.want, c.stored.Seen)
		})
	}
}

// conflicting is a service at entry 9 whose list has another entry at the highest position.
type conflicting struct{}

func (conflicting) Changes(context.Context, signinends.Position, signinends.Position) (signinends.Changes, error) {
	return signinends.Changes{}, &signinends.RestartError{Reason: signinclient.ReasonConflict, Latest: at(9)}
}

func (conflicting) Snapshot(context.Context, signinends.Cursor, signinends.Position) (signinends.Page, error) {
	return signinends.Page{}, &signinends.RestartError{Reason: signinclient.ReasonConflict, Latest: at(9)}
}

func TestAWholeListWithoutAHistoryIsRefused(t *testing.T) {
	t.Parallel()
	for _, history := range []string{"", "h\x002", strings.Repeat("h", signinends.MaxPlaceID+1)} {
		place := signinends.Position{History: history, Number: 1, EntryID: "e1"}
		c := &consumer{stored: signinends.Start{Position: at(2), Broken: true, Asked: asked}}
		steps, err := c.read(t, &scripted{changes: signinends.Changes{Position: at(2)}, pages: []signinends.Page{{Position: place, Entries: entries(1), Last: true}}})
		require.ErrorIs(t, err, signinends.ErrBroken)
		require.Equal(t, []string{"doubted [] at 0"}, steps)
	}
}

func TestTheServicesWaitGoesToTheCaller(t *testing.T) {
	t.Parallel()
	wait, err := signinends.Reader{Client: &scripted{changes: signinends.Changes{Position: at(2), Wait: 3 * time.Second}}}.
		Read(t.Context(), signinends.Start{Position: at(2), Asked: asked}, func(context.Context, signinends.Reply) error { return nil })
	require.NoError(t, err)
	require.Equal(t, 3*time.Second, wait)
}
