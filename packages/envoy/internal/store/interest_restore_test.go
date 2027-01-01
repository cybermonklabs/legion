package store

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type rowKeptChanging struct {
	natsgo.KeyValue
	before func()
}

func (kv *rowKeptChanging) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return rowKeptChangingJS{KeyValue: inner, kv: kv}
}

type rowKeptChangingJS struct {
	jetstream.KeyValue
	kv *rowKeptChanging
}

func (j rowKeptChangingJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.before()
	return j.KeyValue.Update(ctx, key, value, revision)
}

// TestTopicsAreStoredAgainOnARowThatAnotherWriterChanged: two topics are taken out of a session's row,
// and before they are stored again, another write changes the row. The topics come back beside what
// that write stored, except those that the session has unsubscribed from. A stopped session stays
// stopped, and one whose row is gone gets none. The topics also come back where the row changes under as
// many attempts as any other write of a row makes. Where it changes under every attempt, nothing comes
// back and one line at WARN says so.
func TestTopicsAreStoredAgainOnARowThatAnotherWriterChanged(t *testing.T) {
	t.Parallel()
	const id, kept, first, second, other = "ses_restored", "notifications.kept", "notifications.first", "notifications.second", "notifications.other"
	unsubscribes := func(topics ...string) func(t *testing.T, reg *Registry) {
		return func(t *testing.T, reg *Registry) {
			if _, err := reg.Remove(t.Context(), id, topics, RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("unsubscribe from %v: %v", topics, err)
			}
		}
	}
	for _, row := range []struct {
		name    string
		between func(t *testing.T, reg *Registry)
		loses   int
		want    []string
		stopped bool
	}{
		{name: "nothing else is written", want: []string{first, kept, second}},
		{name: "another topic is stored", between: func(t *testing.T, reg *Registry) { upsertOrFail(t, reg, id, other) }, want: []string{first, kept, other, second}},
		{name: "the session unsubscribes from one of them", between: unsubscribes(first), want: []string{kept, second}},
		{name: "the session unsubscribes from a topic it follows", between: unsubscribes(kept), want: []string{first, second}},
		{name: "another removal takes one of them", between: func(t *testing.T, reg *Registry) {
			removal, err := reg.RemoveTopics(t.Context(), id, []string{second}, nil)
			if err != nil {
				t.Fatalf("remove %s: %v", second, err)
			}
			removal.End()
		}, want: []string{first, kept, second}},
		{name: "the session stops", between: func(t *testing.T, reg *Registry) { reapGone(t, reg, InterestSweep{Stopped: 1}) }, want: []string{first, kept, second}, stopped: true},
		{name: "the session unsubscribes from everything", between: unsubscribes(), want: []string{}},
		{name: "the session's row is gone", between: func(t *testing.T, reg *Registry) {
			if err := reg.interests().Legacy().Delete(id); err != nil {
				t.Fatalf("delete the session's row: %v", err)
			}
		}},
		{name: "the row changes under the first attempts", loses: interestWriteAttempts, between: func(t *testing.T, reg *Registry) { upsertOrFail(t, reg, id, other) }, want: []string{first, kept, other, second}},
		{name: "the row changes under every attempt", loses: restoreAttempts, between: func(t *testing.T, reg *Registry) { upsertOrFail(t, reg, id, other) }, want: []string{kept, other}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			clock := &manualClock{at: registryClockStart}
			var logs bytes.Buffer
			reg := openRegistry(t, conn, WithClock(clock.Now), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
			changing := &rowKeptChanging{KeyValue: reg.interests().Legacy(), before: func() {}}
			useKV(t, reg, changing)
			writer := openRegistry(t, conn, WithClock(clock.Now))
			upsertOrFail(t, reg, id, kept, first, second)

			removal, err := reg.RemoveTopics(t.Context(), id, []string{first, second}, nil)
			if err != nil || !slices.Equal(slices.Sorted(slices.Values(removal.Taken)), []string{first, second}) {
				t.Fatalf("take the two topics: %+v, %v", removal, err)
			}
			defer removal.End()
			attempts := 0
			switch {
			case row.loses > 0:
				changing.before = func() {
					if attempts++; attempts > row.loses {
						return
					}
					clock.Set(clock.Now().Add(InterestRefreshAge))
					row.between(t, writer)
				}
			case row.between != nil:
				clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
				row.between(t, reg)
			}
			restored, err := removal.Restore(context.WithoutCancel(t.Context()), []string{first, second}, nil)
			changing.before = func() {}
			if err != nil {
				t.Fatalf("store the topics again: %v", err)
			}

			stored, _, err := reg.FromLeader(t.Context(), id)
			if row.want == nil {
				if !errors.Is(err, natsgo.ErrKeyNotFound) || len(restored) != 0 {
					t.Fatalf("the session has the row %+v (%v) and %v restored, want no row", stored, err, restored)
				}
				return
			}
			if err != nil || !slices.Equal(slices.Sorted(slices.Values(stored.Topics)), row.want) || stored.Stopped != row.stopped {
				t.Fatalf("the row holds %v, stopped %t (%v), want %v, stopped %t", stored.Topics, stored.Stopped, err, row.want, row.stopped)
			}
			for _, topic := range []string{first, second} {
				if slices.Contains(restored, topic) != slices.Contains(row.want, topic) {
					t.Errorf("the restore answers %v for a row of %v", restored, stored.Topics)
				}
			}
			warned, want := strings.Count(logs.String(), "could not store topics again"), 0
			if row.loses == restoreAttempts {
				want = 1
			}
			if warned != want || row.loses > 0 && attempts != min(row.loses+1, restoreAttempts) {
				t.Errorf("the registry warned %d times after %d attempts, want %d warnings: %s", warned, attempts, want, logs.String())
			}
		})
	}
}

// TestARemovalThatAnotherOneOvertook: a removal has read the row and is about to write it, and another
// one takes the same topic first. The overtaken one reads the row again and finds no topic to take.
// Where it is the session's unsubscribe, the topic is not stored again after that. Where it is a
// removal like the other one, the other one alone can store the topic again, and does.
func TestARemovalThatAnotherOneOvertook(t *testing.T) {
	t.Parallel()
	const id, kept, left = "ses_overtaken", "notifications.kept", "notifications.left"
	for _, row := range []struct {
		name      string
		overtaken func(t *testing.T, reg *Registry) error
		want      []string
	}{
		{"the session's unsubscribe", func(t *testing.T, reg *Registry) error {
			_, err := reg.Remove(t.Context(), id, []string{left}, RoleReleaseAuthority{}, nil)
			return err
		}, []string{kept}},
		{"a removal of the same kind", func(t *testing.T, reg *Registry) error {
			second, err := reg.RemoveTopics(t.Context(), id, []string{left}, nil)
			if err != nil {
				return err
			}
			defer second.End()
			if len(second.Taken) != 0 {
				t.Errorf("the overtaken removal took %v, want none", second.Taken)
			}
			return nil
		}, []string{kept, left}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			reg := openRegistry(t, conn)
			changing := &rowKeptChanging{KeyValue: reg.interests().Legacy(), before: func() {}}
			useKV(t, reg, changing)
			upsertOrFail(t, reg, id, kept, left)
			var removal *TopicRemoval
			changing.before = func() {
				changing.before = func() {}
				var err error
				if removal, err = reg.RemoveTopics(t.Context(), id, []string{left}, nil); err != nil || !slices.Equal(removal.Taken, []string{left}) {
					t.Fatalf("take the topic before the other removal writes: %+v, %v", removal, err)
				}
			}
			if err := row.overtaken(t, reg); err != nil {
				t.Fatalf("the overtaken removal: %v", err)
			}
			if removal == nil {
				t.Fatal("the overtaken removal wrote nothing, so no other one overtook it")
			}
			defer removal.End()
			if _, err := removal.Restore(t.Context(), removal.Taken, nil); err != nil {
				t.Fatalf("store the topic again: %v", err)
			}
			if stored, _, err := reg.FromLeader(t.Context(), id); err != nil || !slices.Equal(slices.Sorted(slices.Values(stored.Topics)), row.want) {
				t.Fatalf("the row holds %v (%v), want %v", stored.Topics, err, row.want)
			}
		})
	}
}
