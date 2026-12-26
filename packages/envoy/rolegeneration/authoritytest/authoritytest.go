// Package authoritytest is the conformance suite that every rolegeneration Backend passes, and every fake of one.
//
// Run takes a function that opens a new empty store for each case. The suite checks the Backend's own rules (a create
// only where no copy exists, one winner of many replaces from one read, no repeated token, a creation time that the
// store sets and keeps) and, through a rolegeneration.Authority over it, the body's rules and the advance's.
package authoritytest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolegeneration"
)

// Store is one empty store under test.
type Store struct {
	// Backend reads and writes the store's copy.
	Backend rolegeneration.Backend
	// Reopen returns a new Backend over the same store, as a restart of the process that reads it does.
	Reopen func(t testing.TB) rolegeneration.Backend
	// Delete removes the copy, as an operator does outside the package.
	Delete func(t testing.TB)
}

const (
	racers = 8
	rounds = 20
)

const clockSkew = 10 * time.Minute

// Run runs every case of the suite, each against a new empty store that open returns.
func Run(t *testing.T, open func(t *testing.T) Store) {
	cases := []struct {
		name string
		run  func(t *testing.T, s Store)
	}{
		{"ACreateLandsOnlyWhereNoCopyExists", createOnlyWhereNoCopyExists},
		{"OneOfManyCreatesWins", oneCreateWins},
		{"OneOfManyReplacesFromOneReadWins", oneReplaceWins},
		{"NoTokenRepeatsWhenBytesRepeat", noTokenRepeatsWhenBytesRepeat},
		{"ARecreatedCopyHasANewToken", recreatedCopyHasANewToken},
		{"TheStoreSetsTheCreationTimeAndKeepsIt", storeSetsCreationTime},
		{"AReadByTokenReadsThatVersion", readByToken},
		{"AnUnreadableBodyIsRefusedAndNeverWrittenOver", unreadableBodyIsRefused},
		{"ABodyOfTheLimitIsWrittenAndOneByteOverIsRefused", bodyLimit},
		{"AdvanceIsIdempotentOnItsRecoveryID", advanceIsIdempotent},
		{"ConcurrentAdvancesWithOneIDMakeOneStep", concurrentAdvancesWithOneID},
		{"ConcurrentAdvancesWithTwoIDsMakeTwoSteps", concurrentAdvancesWithTwoIDs},
		{"AdvanceRefusesAMissingCopy", advanceRefusesAMissingCopy},
		{"CreateAtOnlyCreates", createAtOnlyCreates},
		{"AdvanceClearsFromAndStamp", advanceClearsFromAndStamp},
		{"TheGenerationStopsAtItsMaximum", generationStopsAtItsMaximum},
		{"AStaleReplaceMakesAdvanceReadAgain", staleReplaceMakesAdvanceReadAgain},
		{"AnAdvanceWhoseIDLandedFirstMakesNoSecondStep", advanceWhoseIDLandedFirst},
		{"AnUnclearAdvanceConvergesThroughItsRecoveryID", unclearAdvanceConverges},
		{"AnUnclearCreateConverges", unclearCreateConverges},
		{"AFailedWriteChangesNothingAndARetryConverges", failedWriteConverges},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(t, open(t))
		})
	}
}

func createOnlyWhereNoCopyExists(t *testing.T, s Store) {
	ctx := t.Context()
	if v, err := s.Backend.Current(ctx); !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Fatalf("Current of an empty store = %+v, %v; want ErrNoObject", v, err)
	}
	first := encode(t, moving(1, "A"))
	made, err := s.Backend.Create(ctx, first)
	if err != nil || made.Token == "" {
		t.Fatalf("Create in an empty store = %+v, %v; want a version with a token", made, err)
	}
	if v, err := s.Backend.Create(ctx, encode(t, moving(2, "B"))); !errors.Is(err, rolegeneration.ErrPrecondition) {
		t.Fatalf("Create over a copy = %+v, %v; want ErrPrecondition", v, err)
	}
	current := current(t, s.Backend)
	if !bytes.Equal(current.Raw, first) || current.Token != made.Token {
		t.Errorf("after a refused Create the store holds %s at token %s, want %s at %s", current.Raw, current.Token, first, made.Token)
	}
}

func oneCreateWins(t *testing.T, s Store) {
	for round := range rounds {
		s.Delete(t)
		race(t, s.Backend, round, func(ctx context.Context, i int, raw []byte) (rolegeneration.Version, error) {
			return s.Backend.Create(ctx, raw)
		})
	}
}

func oneReplaceWins(t *testing.T, s Store) {
	create(t, s.Backend, encode(t, moving(1, "start")))
	for round := range rounds {
		read := current(t, s.Backend)
		race(t, s.Backend, round, func(ctx context.Context, i int, raw []byte) (rolegeneration.Version, error) {
			return s.Backend.Replace(ctx, read.Token, raw)
		})
	}
}

func race(t *testing.T, backend rolegeneration.Backend, round int, write func(ctx context.Context, i int, raw []byte) (rolegeneration.Version, error)) {
	t.Helper()
	ctx := t.Context()
	var (
		versions [racers]rolegeneration.Version
		errs     [racers]error
		bodies   [racers][]byte
		wg       sync.WaitGroup
	)
	start := make(chan struct{})
	for i := range racers {
		bodies[i] = encode(t, moving(int64(round)+2, fmt.Sprintf("round-%d-writer-%d", round, i)))
		wg.Go(func() {
			<-start
			versions[i], errs[i] = write(ctx, i, bodies[i])
		})
	}
	close(start)
	wg.Wait()

	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner >= 0:
			t.Fatalf("round %d: writes %d and %d of one race both landed", round, winner, i)
		case err == nil:
			winner = i
		case !errors.Is(err, rolegeneration.ErrPrecondition):
			t.Fatalf("round %d: write %d, which another write of its race beat = %v, want ErrPrecondition", round, i, err)
		}
	}
	if winner < 0 {
		t.Fatalf("round %d: none of %d racing writes landed", round, racers)
	}
	got := current(t, backend)
	if !bytes.Equal(got.Raw, bodies[winner]) || got.Token != versions[winner].Token {
		t.Fatalf("round %d: the store holds %s at token %s, want the winner's %s at %s", round, got.Raw, got.Token, bodies[winner], versions[winner].Token)
	}
}

func noTokenRepeatsWhenBytesRepeat(t *testing.T, s Store) {
	ctx := t.Context()
	a, b := encode(t, moving(1, "A")), encode(t, moving(1, "B"))
	first := create(t, s.Backend, a)
	second := replace(t, s.Backend, first.Token, b)
	third := replace(t, s.Backend, second.Token, a)
	if first.Token == second.Token || second.Token == third.Token || third.Token == first.Token {
		t.Fatalf("writes of A, then B, then A again gave tokens %q, %q and %q, want three different tokens", first.Token, second.Token, third.Token)
	}
	if v, err := s.Backend.Replace(ctx, first.Token, b); !errors.Is(err, rolegeneration.ErrPrecondition) {
		t.Fatalf("a replace from the first write of A, after A was written again = %+v, %v; want ErrPrecondition", v, err)
	}
	if got := current(t, s.Backend); !bytes.Equal(got.Raw, a) || got.Token != third.Token {
		t.Errorf("the store holds %s at token %s, want %s at %s", got.Raw, got.Token, a, third.Token)
	}
}

func recreatedCopyHasANewToken(t *testing.T, s Store) {
	ctx := t.Context()
	a := encode(t, moving(1, "A"))
	first := create(t, s.Backend, a)
	s.Delete(t)
	if v, err := s.Backend.Current(ctx); !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Fatalf("Current after the copy was deleted = %+v, %v; want ErrNoObject", v, err)
	}
	again := create(t, s.Backend, a)
	if again.Token == first.Token {
		t.Fatalf("the copy created again with the same bytes has the deleted copy's token %s", first.Token)
	}
	if v, err := s.Backend.Replace(ctx, first.Token, encode(t, moving(2, "B"))); !errors.Is(err, rolegeneration.ErrPrecondition) {
		t.Fatalf("a replace from the deleted copy's token = %+v, %v; want ErrPrecondition", v, err)
	}
}

func storeSetsCreationTime(t *testing.T, s Store) {
	ctx := t.Context()
	before := time.Now()
	made := create(t, s.Backend, encode(t, moving(1, "A")))
	after := time.Now()
	read := current(t, s.Backend)
	if read.Created.IsZero() {
		t.Fatal("the store answered no creation time")
	}
	if read.Created.Before(before.Add(-clockSkew)) || read.Created.After(after.Add(clockSkew)) {
		t.Errorf("the creation time %s is not within %s of the create, from %s to %s", read.Created, clockSkew, before, after)
	}
	if !made.Created.IsZero() && !made.Created.Equal(read.Created) {
		t.Errorf("Create answered the creation time %s, and a read %s", made.Created, read.Created)
	}
	time.Sleep(10 * time.Millisecond)
	for name, backend := range map[string]rolegeneration.Backend{"a reread": s.Backend, "a reread after a restart": s.Reopen(t)} {
		again, err := backend.Current(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if again.Token != read.Token || !again.Created.Equal(read.Created) {
			t.Errorf("%s answered token %s created %s, want %s created %s", name, again.Token, again.Created, read.Token, read.Created)
		}
		pinned, err := backend.At(ctx, read.Token)
		if err != nil || !pinned.Created.Equal(read.Created) {
			t.Errorf("%s by token answered %+v, %v; want the creation time %s", name, pinned, err, read.Created)
		}
	}
}

func readByToken(t *testing.T, s Store) {
	ctx := t.Context()
	a, b := encode(t, moving(1, "A")), encode(t, moving(2, "B"))
	create(t, s.Backend, a)
	first := current(t, s.Backend)
	samePin(t, s.Backend, first)
	replace(t, s.Backend, first.Token, b)
	second := current(t, s.Backend)
	samePin(t, s.Backend, second)

	old, err := s.Backend.At(ctx, first.Token)
	switch {
	case errors.Is(err, rolegeneration.ErrNoObject):
	case err != nil:
		t.Errorf("At the replaced version's token = %v, want that version or ErrNoObject", err)
	case old.Token != first.Token || !bytes.Equal(old.Raw, first.Raw) || !old.Created.Equal(first.Created):
		t.Errorf("At the replaced version's token answered %s at %s created %s, want %s at %s created %s",
			old.Raw, old.Token, old.Created, first.Raw, first.Token, first.Created)
	}
}

func samePin(t *testing.T, backend rolegeneration.Backend, want rolegeneration.Version) {
	t.Helper()
	got, err := backend.At(t.Context(), want.Token)
	if err != nil {
		t.Fatalf("At the current token %s: %v", want.Token, err)
	}
	if got.Token != want.Token || !bytes.Equal(got.Raw, want.Raw) || !got.Created.Equal(want.Created) {
		t.Errorf("At the current token answered %s at %s created %s, want %s at %s created %s",
			got.Raw, got.Token, got.Created, want.Raw, want.Token, want.Created)
	}
}

func unreadableBodyIsRefused(t *testing.T, s Store) {
	ctx := t.Context()
	valid := string(encode(t, moving(3, "A")))
	for _, raw := range []string{
		valid[:len(valid)/2],
		strings.Replace(valid, `"stamp":null`, `"stamp":null,"holder":"x"`, 1),
		strings.Replace(valid, `"A"`, `"`+strings.Repeat("x", rolegeneration.MaxBodyBytes)+`"`, 1),
	} {
		counted := newCounting(s.Backend)
		authority := rolegeneration.NewAuthority(counted)
		put(t, s.Backend, []byte(raw))
		before := current(t, s.Backend)
		if _, err := authority.Read(ctx); !errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Read of %.80s = %v, want ErrUnreadable", raw, err)
		}
		if got, err := authority.Advance(ctx, "B"); !errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("Advance(B) on %.80s = %d, %v; want ErrUnreadable", raw, got, err)
		}
		if got, err := authority.CreateAt(ctx, "B", 1); !errors.Is(err, rolegeneration.ErrUnreadable) {
			t.Errorf("CreateAt(B, 1) on %.80s = %d, %v; want ErrUnreadable", raw, got, err)
		}
		if n := counted.replaces.Load(); n != 0 {
			t.Errorf("%d replaces were sent over %.80s, want none", n, raw)
		}
		if after := current(t, s.Backend); after.Token != before.Token || !bytes.Equal(after.Raw, before.Raw) {
			t.Errorf("the copy changed from %.80s at %s to %.80s at %s", before.Raw, before.Token, after.Raw, after.Token)
		}
	}
}

func bodyLimit(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	fits := strings.Repeat("x", rolegeneration.MaxBodyBytes-len(encode(t, moving(1, "x")))+1)
	if got, err := authority.CreateAt(ctx, fits+"x", 1); !errors.Is(err, rolegeneration.ErrWriteRefused) || errors.Is(err, rolegeneration.ErrUnreadable) {
		t.Fatalf("CreateAt with a body one byte over the limit = %d, %v; want ErrWriteRefused and not ErrUnreadable", got, err)
	}
	if n := counted.creates.Load(); n != 0 {
		t.Fatalf("a body one byte over the limit sent %d creates, want none", n)
	}
	if got, err := authority.CreateAt(ctx, fits, 1); err != nil || got != 1 {
		t.Fatalf("CreateAt with a body of exactly the limit = %d, %v; want 1", got, err)
	}
	read, err := authority.Read(ctx)
	if err != nil || len(read.Raw) != rolegeneration.MaxBodyBytes || read.Body.RecoveryID != fits {
		t.Fatalf("Read of a body of exactly the limit = %d bytes, %v; want %d bytes with its recovery id", len(read.Raw), err, rolegeneration.MaxBodyBytes)
	}
	if got, err := authority.Advance(ctx, fits+"x"); !errors.Is(err, rolegeneration.ErrWriteRefused) {
		t.Fatalf("Advance to a body one byte over the limit = %d, %v; want ErrWriteRefused", got, err)
	}
	if n := counted.replaces.Load(); n != 0 {
		t.Fatalf("an advance to a body one byte over the limit sent %d replaces, want none", n)
	}
	if after := current(t, s.Backend); after.Token != read.Token {
		t.Errorf("a refused advance moved the copy from token %s to %s", read.Token, after.Token)
	}
}

func advanceIsIdempotent(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	put(t, s.Backend, encode(t, moving(3, "A")))
	if got, err := authority.Advance(ctx, "A"); err != nil || got != 3 {
		t.Fatalf("Advance(A) on {3, A} = %d, %v; want 3", got, err)
	}
	if n := counted.replaces.Load(); n != 0 {
		t.Fatalf("Advance(A) on {3, A} sent %d replaces, want none", n)
	}
	if got, err := authority.Advance(ctx, "B"); err != nil || got != 4 {
		t.Fatalf("Advance(B) on {3, A} = %d, %v; want 4", got, err)
	}
	stepped := current(t, s.Backend)
	if got, err := authority.Advance(ctx, "B"); err != nil || got != 4 {
		t.Fatalf("Advance(B) again on {4, B} = %d, %v; want 4", got, err)
	}
	if again := current(t, s.Backend); again.Token != stepped.Token || !bytes.Equal(again.Raw, stepped.Raw) {
		t.Errorf("the repeated Advance(B) moved the copy from %s at %s to %s at %s", stepped.Raw, stepped.Token, again.Raw, again.Token)
	}
	if n := counted.landed.Load(); n != 1 {
		t.Errorf("%d replaces landed, want the one of the first Advance(B)", n)
	}
}

func concurrentAdvancesWithOneID(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	put(t, s.Backend, encode(t, moving(1, "Z")))
	const callers = 20
	var (
		results [callers]int64
		errs    [callers]error
		wg      sync.WaitGroup
	)
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			<-start
			results[i], errs[i] = authority.Advance(ctx, "A")
		})
	}
	close(start)
	wg.Wait()
	for i := range callers {
		if errs[i] != nil || results[i] != 2 {
			t.Errorf("caller %d: Advance(A) on {1, Z} = %d, %v; want 2", i, results[i], errs[i])
		}
	}
	if got := current(t, s.Backend); !bytes.Equal(got.Raw, encode(t, moving(2, "A"))) {
		t.Errorf("the store holds %s, want {2, A, moving, null, null}", got.Raw)
	}
	if n := counted.landed.Load(); n != 1 {
		t.Errorf("%d replaces landed, want exactly 1", n)
	}
}

func concurrentAdvancesWithTwoIDs(t *testing.T, s Store) {
	ctx := t.Context()
	authority := rolegeneration.NewAuthority(s.Backend)
	put(t, s.Backend, encode(t, moving(1, "Z")))
	const rounds = 10
	g := int64(1)
	for round := range rounds {
		ids := [2]string{fmt.Sprintf("round-%d-a", round), fmt.Sprintf("round-%d-b", round)}
		var (
			results [2]int64
			errs    [2]error
			wg      sync.WaitGroup
		)
		start := make(chan struct{})
		for i := range ids {
			wg.Go(func() {
				<-start
				results[i], errs[i] = authority.Advance(ctx, ids[i])
			})
		}
		close(start)
		wg.Wait()
		for i := range ids {
			if errs[i] != nil {
				t.Fatalf("round %d: Advance(%s) from %d: %v", round, ids[i], g, errs[i])
			}
		}
		if sorted := slices.Sorted(slices.Values(results[:])); !slices.Equal(sorted, []int64{g + 1, g + 2}) {
			t.Fatalf("round %d: the advances from %d answered %v, want %d and %d", round, g, results, g+1, g+2)
		}
		last := ids[0]
		if results[1] == g+2 {
			last = ids[1]
		}
		if got := body(t, current(t, s.Backend)); got.Generation != g+2 || got.RecoveryID != last {
			t.Fatalf("round %d: the store holds {%d, %s}, want {%d, %s}, the id whose advance answered %d", round, got.Generation, got.RecoveryID, g+2, last, g+2)
		}
		g += 2
	}
}

func advanceRefusesAMissingCopy(t *testing.T, s Store) {
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	if got, err := authority.Advance(t.Context(), "A"); !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Fatalf("Advance(A) with no copy = %d, %v; want ErrNoObject", got, err)
	}
	if n := counted.creates.Load() + counted.replaces.Load(); n != 0 {
		t.Errorf("Advance(A) with no copy sent %d writes, want none", n)
	}
	if v, err := s.Backend.Current(t.Context()); !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Errorf("Advance(A) made a missing copy: %+v, %v", v, err)
	}
}

func createAtOnlyCreates(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	if got, err := authority.CreateAt(ctx, "A", 5); err != nil || got != 5 {
		t.Fatalf("CreateAt(A, 5) with no copy = %d, %v; want 5", got, err)
	}
	made := current(t, s.Backend)
	if !bytes.Equal(made.Raw, encode(t, moving(5, "A"))) {
		t.Fatalf("CreateAt(A, 5) stored %s, want {5, A, moving, null, null}", made.Raw)
	}
	if got, err := authority.CreateAt(ctx, "B", 1); err != nil || got != 5 {
		t.Fatalf("CreateAt(B, 1) on {5, A} = %d, %v; want 5, the existing generation", got, err)
	}
	if again := current(t, s.Backend); again.Token != made.Token || !bytes.Equal(again.Raw, made.Raw) {
		t.Errorf("CreateAt(B, 1) moved the copy from %s at %s to %s at %s", made.Raw, made.Token, again.Raw, again.Token)
	}
	if n := counted.landed.Load(); n != 1 {
		t.Errorf("%d writes landed, want only the first create", n)
	}
	for _, at := range []int64{0, rolegeneration.MaxGeneration + 1} {
		if got, err := authority.CreateAt(ctx, "C", at); err == nil {
			t.Errorf("CreateAt(C, %d) = %d, want a refusal", at, got)
		}
	}
}

func advanceClearsFromAndStamp(t *testing.T, s Store) {
	from, stamp := int64(6), "serving:7:t:n"
	put(t, s.Backend, encode(t, rolegeneration.Body{Generation: 7, RecoveryID: "A", State: rolegeneration.Serving, From: &from, Stamp: &stamp}))
	if got, err := rolegeneration.NewAuthority(s.Backend).Advance(t.Context(), "B"); err != nil || got != 8 {
		t.Fatalf("Advance(B) on {7, A, serving} = %d, %v; want 8", got, err)
	}
	if got := current(t, s.Backend); !bytes.Equal(got.Raw, encode(t, moving(8, "B"))) {
		t.Errorf("the store holds %s, want {8, B, moving, null, null}", got.Raw)
	}
}

func generationStopsAtItsMaximum(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	put(t, s.Backend, encode(t, moving(rolegeneration.MaxGeneration-1, "A")))
	if got, err := authority.Advance(ctx, "B"); err != nil || got != rolegeneration.MaxGeneration {
		t.Fatalf("Advance(B) from 2^53-2 = %d, %v; want 2^53-1", got, err)
	}
	if got, err := authority.Advance(ctx, "C"); !errors.Is(err, rolegeneration.ErrMaxGeneration) {
		t.Fatalf("Advance(C) from 2^53-1 = %d, %v; want ErrMaxGeneration", got, err)
	}
	if n := counted.replaces.Load(); n != 1 {
		t.Errorf("%d replaces were sent, want only the one to 2^53-1", n)
	}
}

func competingReplace(t *testing.T, s Store, recoveryID string) *counting {
	t.Helper()
	put(t, s.Backend, encode(t, moving(4, "A")))
	counted := newCounting(s.Backend)
	conflict := encode(t, moving(5, recoveryID))
	var once sync.Once
	counted.beforeReplace = func() {
		once.Do(func() { put(t, s.Backend, conflict) })
	}
	return counted
}

func staleReplaceMakesAdvanceReadAgain(t *testing.T, s Store) {
	counted := competingReplace(t, s, "X")
	if got, err := rolegeneration.NewAuthority(counted).Advance(t.Context(), "B"); err != nil || got != 6 {
		t.Fatalf("Advance(B) on {4, A}, with {5, X} landing before its replace = %d, %v; want 6", got, err)
	}
	if n, landed := counted.replaces.Load(), counted.landed.Load(); n != 2 || landed != 1 {
		t.Errorf("Advance(B) sent %d replaces of which %d landed, want the stale one refused and one landed", n, landed)
	}
	if got := current(t, s.Backend); !bytes.Equal(got.Raw, encode(t, moving(6, "B"))) {
		t.Errorf("the store holds %s, want {6, B, moving, null, null}", got.Raw)
	}
}

func advanceWhoseIDLandedFirst(t *testing.T, s Store) {
	counted := competingReplace(t, s, "B")
	if got, err := rolegeneration.NewAuthority(counted).Advance(t.Context(), "B"); err != nil || got != 5 {
		t.Fatalf("Advance(B) on {4, A}, with {5, B} landing before its replace = %d, %v; want 5", got, err)
	}
	if landed := counted.landed.Load(); landed != 0 {
		t.Errorf("%d replaces of Advance(B) landed, want none", landed)
	}
	if got := current(t, s.Backend); !bytes.Equal(got.Raw, encode(t, moving(5, "B"))) {
		t.Errorf("the store holds %s, want the other advance's {5, B, moving, null, null}", got.Raw)
	}
}

func unclearAdvanceConverges(t *testing.T, s Store) {
	ctx := t.Context()
	put(t, s.Backend, encode(t, moving(4, "A")))
	counted := newCounting(s.Backend)
	counted.fail(loseAnswer)
	authority := rolegeneration.NewAuthority(counted)
	if got, err := authority.Advance(ctx, "B"); err == nil {
		t.Fatalf("Advance(B) whose answer was lost = %d, want an error", got)
	}
	if got := body(t, current(t, s.Backend)); got.Generation != 5 || got.RecoveryID != "B" {
		t.Fatalf("the write whose answer was lost left {%d, %s}, want {5, B}", got.Generation, got.RecoveryID)
	}
	if got, err := authority.Advance(ctx, "B"); err != nil || got != 5 {
		t.Fatalf("Advance(B) again after its lost answer = %d, %v; want 5", got, err)
	}
	if n := counted.landed.Load(); n != 1 {
		t.Errorf("%d replaces landed, want only the one whose answer was lost", n)
	}
}

func unclearCreateConverges(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	counted.fail(loseAnswer)
	authority := rolegeneration.NewAuthority(counted)
	if got, err := authority.CreateAt(ctx, "bootstrap", 3); err == nil {
		t.Fatalf("CreateAt(bootstrap, 3) whose answer was lost = %d, want an error", got)
	}
	made := current(t, s.Backend)
	if got, err := authority.CreateAt(ctx, "bootstrap", 3); err != nil || got != 3 {
		t.Fatalf("CreateAt(bootstrap, 3) again after its lost answer = %d, %v; want 3", got, err)
	}
	if again := current(t, s.Backend); again.Token != made.Token || !bytes.Equal(again.Raw, encode(t, moving(3, "bootstrap"))) {
		t.Errorf("the store holds %s at %s, want {3, bootstrap} at the lost create's token %s", again.Raw, again.Token, made.Token)
	}
	if n := counted.landed.Load(); n != 1 {
		t.Errorf("%d creates landed, want only the one whose answer was lost", n)
	}
}

func failedWriteConverges(t *testing.T, s Store) {
	ctx := t.Context()
	counted := newCounting(s.Backend)
	authority := rolegeneration.NewAuthority(counted)
	counted.fail(refuseBeforeWriting)
	if got, err := authority.CreateAt(ctx, "bootstrap", 1); err == nil {
		t.Fatalf("CreateAt(bootstrap, 1) whose write failed = %d, want an error", got)
	}
	if v, err := s.Backend.Current(ctx); !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Fatalf("a create that failed before writing left %+v, %v; want no copy", v, err)
	}
	if got, err := authority.CreateAt(ctx, "bootstrap", 1); err != nil || got != 1 {
		t.Fatalf("CreateAt(bootstrap, 1) again = %d, %v; want 1", got, err)
	}
	before := current(t, s.Backend)
	counted.fail(refuseBeforeWriting)
	if got, err := authority.Advance(ctx, "B"); err == nil {
		t.Fatalf("Advance(B) whose write failed = %d, want an error", got)
	}
	if after := current(t, s.Backend); after.Token != before.Token {
		t.Fatalf("an advance that failed before writing moved the copy from %s to %s", before.Token, after.Token)
	}
	if got, err := authority.Advance(ctx, "B"); err != nil || got != 2 {
		t.Fatalf("Advance(B) again = %d, %v; want 2", got, err)
	}
	if n := counted.landed.Load(); n != 2 {
		t.Errorf("%d writes landed, want the create and the advance once each", n)
	}
}

type failure int32

const (
	noFailure failure = iota
	loseAnswer
	refuseBeforeWriting
)

type counting struct {
	rolegeneration.Backend
	creates       atomic.Int32
	replaces      atomic.Int32
	landed        atomic.Int32
	next          atomic.Int32
	beforeReplace func()
}

func newCounting(b rolegeneration.Backend) *counting { return &counting{Backend: b} }

func (c *counting) fail(f failure) { c.next.Store(int32(f)) }

func (c *counting) Create(ctx context.Context, raw []byte) (rolegeneration.Version, error) {
	c.creates.Add(1)
	return c.write(func() (rolegeneration.Version, error) { return c.Backend.Create(ctx, raw) })
}

func (c *counting) Replace(ctx context.Context, token string, raw []byte) (rolegeneration.Version, error) {
	c.replaces.Add(1)
	if c.beforeReplace != nil {
		c.beforeReplace()
	}
	return c.write(func() (rolegeneration.Version, error) { return c.Backend.Replace(ctx, token, raw) })
}

func (c *counting) write(write func() (rolegeneration.Version, error)) (rolegeneration.Version, error) {
	f := failure(c.next.Swap(int32(noFailure)))
	if f == refuseBeforeWriting {
		return rolegeneration.Version{}, errors.New("authoritytest: the store could not be reached")
	}
	v, err := write()
	if err != nil {
		return v, err
	}
	c.landed.Add(1)
	if f == loseAnswer {
		return rolegeneration.Version{}, errors.New("authoritytest: the store's answer was lost")
	}
	return v, nil
}

func current(t testing.TB, b rolegeneration.Backend) rolegeneration.Version {
	t.Helper()
	v, err := b.Current(context.WithoutCancel(t.Context()))
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	return v
}

func create(t testing.TB, b rolegeneration.Backend, raw []byte) rolegeneration.Version {
	t.Helper()
	v, err := b.Create(t.Context(), raw)
	if err != nil {
		t.Fatalf("Create %s: %v", raw, err)
	}
	return v
}

func replace(t testing.TB, b rolegeneration.Backend, token string, raw []byte) rolegeneration.Version {
	t.Helper()
	v, err := b.Replace(t.Context(), token, raw)
	if err != nil {
		t.Fatalf("Replace %s from %s: %v", raw, token, err)
	}
	return v
}

func put(t testing.TB, b rolegeneration.Backend, raw []byte) {
	t.Helper()
	v, err := b.Current(t.Context())
	switch {
	case errors.Is(err, rolegeneration.ErrNoObject):
		create(t, b, raw)
	case err != nil:
		t.Fatalf("Current: %v", err)
	default:
		replace(t, b, v.Token, raw)
	}
}

func body(t testing.TB, v rolegeneration.Version) rolegeneration.Body {
	t.Helper()
	b, err := rolegeneration.Decode(v.Raw)
	if err != nil {
		t.Fatalf("the stored body %s does not decode: %v", v.Raw, err)
	}
	return b
}

func encode(t testing.TB, b rolegeneration.Body) []byte {
	t.Helper()
	raw, err := b.Encode()
	if err != nil {
		t.Fatalf("encode %+v: %v", b, err)
	}
	return raw
}

func moving(generation int64, recoveryID string) rolegeneration.Body {
	return rolegeneration.Body{Generation: generation, RecoveryID: recoveryID, State: rolegeneration.Moving}
}
