package stored

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/pagedread"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type hurried struct {
	clock.Clock
	now    time.Time
	step   time.Duration
	rested []time.Duration
}

func (h *hurried) Now() time.Time {
	h.now = h.now.Add(h.step)
	return h.now
}

func (h *hurried) Sleep(ctx context.Context, rest time.Duration) error {
	h.rested = append(h.rested, rest)
	return ctx.Err()
}

type pagedRig struct {
	t        *testing.T
	database *store.Store
	clock    *hurried
	open     int
	begun    int
	begunBy  []int
	onBegin  func(begun int) (cancelled bool)
	onPrint  func(part string, found any)
}

func newPagedRig(t *testing.T) *pagedRig {
	t.Helper()
	database, _ := seedTexts(t)
	for _, slug := range []string{"one", "two", "three"} {
		seedVersions(t, database, slug, "first "+slug+"\n\n"+singleQuotes, "second "+slug+"\n")
	}
	return &pagedRig{t: t, database: database, onBegin: func(int) bool { return false }, onPrint: func(string, any) {}}
}

type pagedTx struct {
	pgx.Tx
	rig       *pagedRig
	cancelled *bool
}

func (p pagedTx) Rollback(ctx context.Context) error {
	p.rig.open--
	return p.Tx.Rollback(ctx)
}

func (p pagedTx) Query(ctx context.Context, statement string, args ...any) (pgx.Rows, error) {
	rows, err := p.Tx.Query(ctx, statement, args...)
	if err == nil && *p.cancelled {
		*p.cancelled = false
		return cancelledRows{rows}, nil
	}
	return rows, err
}

type cancelledRows struct{ pgx.Rows }

func (cancelledRows) Err() error { return &pgconn.PgError{Code: pgerrcode.SerializationFailure} }

func (r *pagedRig) compare(ctx context.Context, after Position) (printed, error) {
	r.t.Helper()
	editor := findingMoreQuestions()
	places := editor.PlacesFunc
	editor.PlacesFunc = func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		if r.open > 0 {
			r.t.Errorf("a transaction is open while a copy reads")
		}
		return places(ctx, pieces)
	}
	r.clock, r.begun = &hurried{Clock: clock.Real(), step: printedEvery}, 0
	out := printed{Small: map[string]SmallTexts{}}
	_, err := Comparison{
		Documents: compare.Documents{Pmdoc: doctext.Go(), Editor: editor, Listed: compare.Spellings},
		Clock:     r.clock, Options: Options{Seed: 7, SmallTexts: 4, After: after, Rest: 9}, size: sizes{1, 1, 1, 2},
		Print: func(part string, found any) error {
			err := out.print(part, found)
			r.onPrint(part, found)
			return err
		},
	}.Run(ctx, func(ctx context.Context) (pgx.Tx, error) {
		tx, err := r.database.Pool.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		r.open++
		r.begun++
		cancelled := r.onBegin(r.begun)
		return pagedTx{tx, r, &cancelled}, nil
	})
	return out, err
}

func (r *pagedRig) whole() (whole printed, positions []Position) {
	r.t.Helper()
	r.onPrint = func(_ string, found any) {
		if position, ok := found.(Position); ok && !slices.Contains(positions, position) {
			positions = append(positions, position)
			r.begunBy = append(r.begunBy, r.begun)
		}
	}
	whole, err := r.compare(r.t.Context(), Position{})
	r.onPrint = func(string, any) {}
	if err != nil || len(positions) != 9 || whole.Documents.Texts != 5 || whole.Asked.Versions.Different != 3 {
		r.t.Fatalf("a whole run: %v, %d positions, %+v and %+v; want one position for each of the four documents and five small texts", err, len(positions), whole.Documents, whole.Asked)
	}
	return whole, positions
}

func TestAStoppedRunGoesOnFromTheLastPositionThatItPrinted(t *testing.T) {
	t.Parallel()
	rig := newPagedRig(t)
	whole, positions := rig.whole()
	for _, stop := range positions {
		ctx, cancel := context.WithCancel(t.Context())
		rig.onPrint = func(_ string, found any) {
			if found == any(stop) {
				cancel()
			}
		}
		before, err := rig.compare(ctx, Position{})
		rig.onPrint = func(string, any) {}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a run that is stopped after %v: %v, want its stop", stop, err)
		}
		written, err := json.Marshal(before.Position)
		if err != nil {
			t.Fatal(err)
		}
		var after Position
		if err := json.Unmarshal(written, &after); err != nil || after != stop {
			t.Fatalf("the position %s, read again: %v, %v; want %v", written, after, err, stop)
		}
		rest, err := rig.compare(t.Context(), after)
		if err != nil {
			t.Fatalf("go on after %v: %v", stop, err)
		}
		if documents, versions := before.Documents.Texts+rest.Documents.Texts, before.Asked.Versions.Different+rest.Asked.Versions.Different; documents != whole.Documents.Texts || versions != whole.Asked.Versions.Different {
			t.Errorf("a run stopped after %v and its rest: %d documents and %d versions with other questions, want %d and %d", stop, documents, versions, whole.Documents.Texts, whole.Asked.Versions.Different)
		}
		if rows := before.Asked.Comments.Rows + rest.Asked.Comments.Rows + before.Asked.Questions.Rows + rest.Asked.Questions.Rows; rows != 5 {
			t.Errorf("a run stopped after %v and its rest: %d small texts, want each of the five once", stop, rows)
		}
	}
	for _, written := range []string{"documents", "zebra:1", "documents:", "small-texts:x"} {
		if err := new(Position).UnmarshalText([]byte(written)); err == nil {
			t.Errorf("the position %q is taken", written)
		}
	}
}

func TestAPageThatAReplicaCancelsIsReadAgain(t *testing.T) {
	t.Parallel()
	rig := newPagedRig(t)
	whole, _ := rig.whole()
	rig.onBegin = func(begun int) bool { return begun%2 == 0 }
	again, err := rig.compare(t.Context(), Position{})
	if err != nil || again.Reads.ReadAgain == 0 {
		t.Fatalf("a replica that cancels each page once: %v and %+v, want a whole run that read pages again", err, again.Reads)
	}
	if again.Documents.Texts != whole.Documents.Texts || again.Asked.Versions.Rows != whole.Asked.Versions.Rows || again.Asked.Versions.Different != whole.Asked.Versions.Different ||
		again.Reads.Rows != whole.Reads.Rows || again.Reads.Bytes != whole.Reads.Bytes || again.Small[comments].Sampled != whole.Small[comments].Sampled ||
		!maps.Equal(again.Asked.Comments.Forms, whole.Asked.Comments.Forms) {
		t.Errorf("a replica that cancels each page once: %+v, %+v and %+v; want what one reading of each page gives: %+v, %+v and %+v",
			again.Documents, again.Asked, again.Reads, whole.Documents, whole.Asked, whole.Reads)
	}
	rig.onBegin = func(begun int) bool { return begun > 1 }
	if _, err := rig.compare(t.Context(), Position{}); err == nil || rig.begun != 1+pagedread.Attempts {
		t.Errorf("a replica that always cancels: %v after %d transactions, want its error after %d", err, rig.begun, 1+pagedread.Attempts)
	}
}

func TestTheRunRestsAndStopsWhereTheDatabaseGetsSlower(t *testing.T) {
	t.Parallel()
	rig := newPagedRig(t)
	_, positions := rig.whole()
	if len(rig.clock.rested) != rig.begun || slices.Min(rig.clock.rested) != 9*printedEvery {
		t.Errorf("after %d transactions of a minute it rested %v, want nine minutes after each", rig.begun, rig.clock.rested)
	}
	slowFrom := func(transaction int, step time.Duration) (Position, error) {
		rig.onBegin = func(begun int) bool {
			if begun >= transaction {
				rig.clock.step = step
			}
			return false
		}
		out, err := rig.compare(t.Context(), Position{})
		return out.Position, err
	}
	twoDocuments := rig.begunBy[1]
	if last, err := slowFrom(twoDocuments+1, 4*printedEvery); !errors.Is(err, pagedread.ErrSlower) || last != positions[1] {
		t.Errorf("pages four times as long from the third document on: %v after %v, want a stop after %v", err, last, positions[1])
	}
	if _, err := slowFrom(twoDocuments+1, 2*printedEvery); err != nil {
		t.Errorf("pages twice as long: %v, want a whole run", err)
	}
}
