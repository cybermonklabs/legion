package signinends_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
	service.Forget(4)
	away := errors.New("the service is away")
	c.refuses = map[signinends.Step]error{signinends.Whole: away}
	steps, err := c.read(t, service)
	require.ErrorIs(t, err, away)
	require.Equal(t, []string{"broken [] at 0"}, steps)

	service.Forget(0)
	c.refuses = nil
	before := len(service.Requests())
	steps, err = c.read(t, service)
	require.NoError(t, err)
	require.Equal(t, []string{"whole [1 2 3 4] at 0", "caught_up [] at 4"}, steps)
	require.Equal(t, []string{"changes h1 3", "page 0", "page 2", "changes h1 4"}, since(service, before))
}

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
			before := len(service.Requests())
			for range 3 {
				service.End("token", "another one")
				steps, err = c.read(t, service)
				require.ErrorIs(t, err, signinends.ErrBroken)
				require.Empty(t, steps)
				require.Empty(t, since(service, before), "a list in doubt is not asked for")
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
		}, "entry 9 has another ID than before", []string{"doubted [] at 0", "unknown [] at 0"}},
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
				require.Equal(t, row.want, c.order, "no end, and no position of such a list")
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
		"many":      {[]signinends.Kind{"k1", "k2", "k3", "k4", "k5", "k6", "k7"}, "does not know: k1, k2, k3, k4, k5, and 2 more"},
		"long ones": {[]signinends.Kind{signinends.Kind(strings.Repeat("k", 5000))}, "does not know: " + strings.Repeat("k", 40)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}}
			_, err := c.read(t, &scripted{unknown: &signinends.UnsupportedKindError{Count: 7, Kinds: row.kinds, Latest: at(9)}})
			require.Error(t, err)
			require.Equal(t, "the sign-in service ended 7 records of a kind that this program "+row.want, c.replies[0].Why)
		})
	}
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

func TestAMalformedReplyPutsTheListInDoubt(t *testing.T) {
	t.Parallel()
	for malformed, want := range map[string][]string{
		"the changes": {"doubted [] at 0"},
		"a page":      {"broken [] at 0", "doubted [] at 0"},
	} {
		t.Run(malformed, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}}
			steps, err := c.read(t, &scripted{
				pages: []signinends.Page{{Position: at(2), Entries: entries(1, 2), Last: true}}, malformed: malformed,
				restart: &signinends.RestartError{Reason: signinclient.ReasonGap, Latest: at(5)},
			})
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, want, steps)
			require.Contains(t, c.replies[slices.Index(want, "doubted [] at 0")].Why, "breaks the format")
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
		"a lower number":            {signinclient.ReasonConflict, at(1), signinends.Doubted},
		"another ID at that number": {signinclient.ReasonConflict, signinends.Position{History: "h1", Number: 2, EntryID: "other"}, signinends.Doubted},
		"another ID before the end": {signinclient.ReasonConflict, at(9), signinends.Doubted},
		"a latest entry of a long ID": {
			signinclient.ReasonGap, signinends.Position{History: "h1", Number: 9, EntryID: strings.Repeat("e", signinends.MaxPlaceID+1)}, signinends.Doubted,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked}}
			_, err := c.read(t, &scripted{restart: &signinends.RestartError{Reason: row.reason, Latest: row.latest}, malformed: "a page"})
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Equal(t, row.want, c.replies[0].Step)
			require.Less(t, len(c.replies[0].Why), 200)
			for _, seen := range c.stored.Seen {
				require.LessOrEqual(t, len(seen.EntryID), signinends.MaxPlaceID, "no index takes this position")
			}
		})
	}
}

func TestAnEntryWithALongIDPutsTheListInDoubtAndLeavesNoEnd(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		number int64
		length int
	}{
		"1024 bytes":                  {4, signinends.MaxPlaceID},
		"1025 bytes":                  {4, signinends.MaxPlaceID + 1},
		"1025 bytes of the last one":  {5, signinends.MaxPlaceID + 1},
		"1025 bytes of the first one": {3, signinends.MaxPlaceID + 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			after, last := entries(3, 4, 5), at(5)
			after[row.number-3].ID = strings.Repeat("e", row.length)
			last.EntryID = after[2].ID
			whole := signinends.Page{Position: last, Entries: slices.Concat(entries(1, 2), after), Last: true}
			changes := signinends.Changes{Position: last, Entries: after}
			doubted := []string{"doubted [] at 0"}
			for what, reads := range map[string]struct {
				client *scripted
				start  signinends.Start
				fits   string
				stops  []string
			}{
				"the changes":             {&scripted{changes: changes}, signinends.Start{Position: at(2)}, "current [3 4 5] at 5", doubted},
				"the changes after a gap": {&scripted{changes: changes, pages: []signinends.Page{whole}}, signinends.Start{Position: at(2), Broken: true}, "whole [1 2 3 4 5] at 0", doubted},
				"a page":                  {&scripted{changes: signinends.Changes{Position: last}, pages: []signinends.Page{whole}}, signinends.Start{}, "whole [1 2 3 4 5] at 0", doubted},
				"two pages": {
					&scripted{changes: signinends.Changes{Position: last}, pages: []signinends.Page{
						{Position: last, Entries: slices.Concat(entries(1, 2), after[:2]), Next: signinends.Cursor{At: last, After: 4}}, {Position: last, Entries: after[2:], Last: true},
					}}, signinends.Start{}, "whole [1 2 3 4 5] at 0", doubted,
				},
				"the known kinds": {
					&scripted{unknown: &signinends.UnsupportedKindError{Count: 1, Known: after, Latest: at(6)}}, signinends.Start{Position: at(2)},
					"unknown [3 4 5] at 0", []string{"doubted [] at 0", "unknown [] at 0"},
				},
			} {
				c := &consumer{stored: reads.start}
				steps, err := c.read(t, reads.client)
				if row.length == signinends.MaxPlaceID {
					require.Equal(t, reads.fits, steps[0], what)
					continue
				}
				require.ErrorIs(t, err, signinends.ErrBroken, what)
				require.Equal(t, reads.stops, steps, what)
				require.Contains(t, err.Error(), fmt.Sprintf("entry %d has an ID of 1025 bytes, and the most is 1024", row.number), what)
				require.Equal(t, reads.start.Position, c.stored.Position, what)
			}
		})
	}
}

func TestAHistoryWithALongIDGivesNoEnd(t *testing.T) {
	t.Parallel()
	place := signinends.Position{History: strings.Repeat("h", signinends.MaxPlaceID+1), Number: 1, EntryID: "e1"}
	c := &consumer{stored: signinends.Start{Asked: asked}}
	_, err := c.read(t, &scripted{pages: []signinends.Page{{Position: place, Entries: entries(1), Last: true}}})
	require.ErrorIs(t, err, signinends.ErrBroken)
	require.Equal(t, []string{"doubted [] at 0"}, c.order)
}

func TestAnEntryIDThatStandsOnTwoPagesGivesNoEnd(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		kind signinends.Kind
		want []string
	}{
		"beside known kinds":     {"token", []string{"seen [] at 4", "doubted [] at 0"}},
		"beside an unknown kind": {signinendstest.UnknownKind, []string{"seen [] at 4", "doubted [] at 0", "unknown [] at 0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := listOf(3)
			service.End(row.kind, "the last one")
			service.Rename(3, "h1-2")
			c := &consumer{stored: signinends.Start{Asked: asked}}
			_, err := c.read(t, service)
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.ErrorContains(t, err, "entry 3 has the ID of another entry")
			require.Equal(t, row.want, c.order)
		})
	}
}

func TestAnEntryAfterTheLastPageWithTheIDOfAnEarlierOneIsADoubt(t *testing.T) {
	t.Parallel()
	after := entries(3, 4)
	after[0].ID = "e1"
	for name, row := range map[string]struct {
		client scripted
		want   []string
	}{
		"beside known kinds": {scripted{changes: signinends.Changes{Position: at(4), Entries: after}}, []string{"whole [1 2] at 0", "doubted [] at 0"}},
		"beside an unknown kind": {
			scripted{unknown: &signinends.UnsupportedKindError{Count: 1, Known: after, Latest: at(5)}}, []string{"whole [1 2] at 0", "doubted [] at 0", "unknown [] at 0"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row.client.pages = []signinends.Page{{Position: at(2), Entries: entries(1, 2), Last: true}}
			c := &consumer{stored: signinends.Start{Asked: asked}}
			steps, err := c.read(t, &row.client)
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.ErrorContains(t, err, "entry 3 has the ID of another entry")
			require.Equal(t, row.want, steps)
		})
	}
}

func TestAContradictionGivesNoEndAlsoWhereNobodyCanStoreTheOtherID(t *testing.T) {
	t.Parallel()
	after := entries(3, 4, 5)
	after[1].ID = strings.Repeat("e", signinends.MaxPlaceID+1)
	c := &consumer{stored: signinends.Start{Position: at(2), Asked: asked, Seen: []signinends.Position{at(4), at(5)}}}
	steps, err := c.read(t, &scripted{
		changes: signinends.Changes{Position: at(5), Entries: after}, pages: []signinends.Page{{Position: at(5), Entries: slices.Concat(entries(1, 2), after), Last: true}},
	})
	require.ErrorIs(t, err, signinends.ErrBroken)
	require.Equal(t, []string{"doubted [] at 0"}, steps)
	require.Equal(t, []signinends.Position{at(4), at(5)}, c.stored.Seen)
}

func TestASignedPositionWithTheIDOfTheAppliedEntryIsADoubt(t *testing.T) {
	t.Parallel()
	c := follower(t, listOf(2))
	c.stored.Seen = []signinends.Position{{History: "h1", Number: 5, EntryID: c.stored.Position.EntryID}}
	steps, err := c.read(t, listOf(6))
	require.ErrorIs(t, err, signinends.ErrBroken)
	require.Equal(t, []string{"doubted [] at 0"}, steps)
}

func TestTheServicesWaitGoesToTheCaller(t *testing.T) {
	t.Parallel()
	const wait = 3 * time.Second
	for name, row := range map[string]struct {
		client *scripted
		start  signinends.Start
		want   error
	}{
		"a good reply": {&scripted{changes: signinends.Changes{Position: at(2), Wait: wait}}, signinends.Start{Position: at(2)}, nil},
		"a whole list that is no good": {
			&scripted{restart: &signinends.RestartError{Reason: signinclient.ReasonGap, Latest: at(3), Wait: wait}, malformed: "a page"}, signinends.Start{Position: at(2)}, signinends.ErrBroken,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := signinends.Reader{Client: row.client}.Read(t.Context(), row.start, func(context.Context, signinends.Reply) error { return nil })
			require.ErrorIs(t, err, row.want)
			require.Equal(t, wait, got)
		})
	}
}

func TestAStoredDoubtAsksTheServiceNothing(t *testing.T) {
	t.Parallel()
	for name, position := range map[string]signinends.Position{"before the first position": {}, "after an applied one": {History: "h1", Number: 1, EntryID: "h1-1"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := listOf(3)
			c := &consumer{stored: signinends.Start{Position: position, Broken: true, Doubted: true, Asked: asked}}
			_, err := c.read(t, service)
			require.ErrorIs(t, err, signinends.ErrBroken)
			require.Empty(t, c.order)
			require.Empty(t, service.Requests())
		})
	}
}
