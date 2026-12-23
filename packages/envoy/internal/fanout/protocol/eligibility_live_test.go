//go:build natslive

// Eligibility: the head in force on a context's head subject, applied at its sequence, as the
// store's head-record adapter reads it; the follow state at an earlier position; direct mail by
// subject, the broker's wake lane, the listener's notice and the merge-state copy among it; the
// session contexts each copy names; the publisher-source check before any copy; and the lane rule,
// over what a nats-server stores on the two lanes.

package protocol_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// memoryBucket is envoy_context_records as a test fills it: each key's value, read in the bucket's
// own account, whose source names no API prefix.
type memoryBucket map[string][]byte

func (b memoryBucket) Value(_ context.Context, key string, _ uint64) ([]byte, bool, error) {
	value, ok := b[key]
	return value, ok, nil
}

func (memoryBucket) SourcePrefix(context.Context) (string, error) { return "", nil }

// holdContext fills bucket with h's context's authority parts and the text of each topic h named,
// as the catch-up service stores them.
func holdContext(t *testing.T, bucket memoryBucket, h *contextHeads) {
	t.Helper()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(h.sid, h.sc.Scope, h.sc.ReadOnly, h.sc.Projects)
	if err != nil {
		t.Fatalf("the authority parts: %v", err)
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(h.sid, h.ctx, uint64(n))
		if err != nil {
			t.Fatal(err)
		}
		bucket[key] = part
	}
	for d, topic := range h.texts {
		key, err := native.ContextTopicKey(h.sid, h.ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		text, err := listenerwire.EncodeCatchupTopicText(topic)
		if err != nil {
			t.Fatal(err)
		}
		bucket[key] = text
	}
}

// The state table "The rule in force", one row each: which message of a context's head subject
// is a record, and which record is in force, each message read by the store's head-record adapter
// from what the bucket's source stored and the bucket holds, as an owner reads it. A probe on the
// followed topic after the messages shows whether the context takes copies, and the registration
// markers show which registrations applied.
func TestTheRuleInForceDecidesEachCase(t *testing.T) {
	const sid, topic, beta = "ses_a", "notifications.team.alpha", "notifications.team.beta"
	sc := scope("INFRA")
	ctx, err := native.ContextID(sid, sc.Scope, sc.ReadOnly, sc.Projects)
	if err != nil {
		t.Fatal(err)
	}
	header := func(src protocol.Source, key, value string) protocol.Source {
		src.Header = map[string][]string{key: {value}}
		return src
	}
	rows := []struct {
		name string
		// epoch is the adapter's current epoch, 1 where 0.
		epoch uint64
		// heads are the messages of the head subject, in stored order.
		heads func(h *contextHeads) []protocol.Source
		// want is the status in force, StatusNone for a context no record speaks for, wantCopied
		// whether the probe is copied, wantMarkers how many registration markers the messages owe,
		// and wantRevision the revision of the newest head read, 0 for none.
		want         listenerwire.FanoutContextStatus
		wantCopied   bool
		wantMarkers  int
		wantRevision uint64
	}{
		{
			name: "a message whose Nats-Stream-Source names another stream: no record",
			heads: func(h *contextHeads) []protocol.Source {
				src := h.register(10, topic)
				other := "KV_envoy_other_records" + src.Header["Nats-Stream-Source"][0][len(store.ContextRecordsStream):]
				return []protocol.Source{header(src, "Nats-Stream-Source", other)}
			},
		},
		{
			name: "a message the source did not store, with no Nats-Stream-Source: no record",
			heads: func(h *contextHeads) []protocol.Source {
				src := h.register(10, topic)
				src.Header = nil
				return []protocol.Source{src}
			},
		},
		{
			name: "a delete marker: no record, the registration stays in force",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, topic)
				marker := h.again(11)
				marker.Header["KV-Operation"], marker.Data = []string{"DEL"}, nil
				return []protocol.Source{reg, marker}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 1,
		},
		{
			name: "a purge marker: no record, the registration stays in force",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, topic)
				marker := h.again(11)
				marker.Header["KV-Operation"], marker.Data = []string{"PURGE"}, nil
				return []protocol.Source{reg, marker}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 1,
		},
		{
			name:  "a message that names an earlier epoch: a record from before that restore, which takes no effect after one of a later epoch",
			epoch: 2,
			heads: func(h *contextHeads) []protocol.Source {
				h.epoch = 2
				reg := h.register(10, topic)
				h.epoch = 1
				return []protocol.Source{reg, h.retire(11)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 1,
		},
		{
			name:  "a record of an earlier epoch before any of a later one is in force",
			epoch: 2,
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 1,
		},
		{
			name: "newest sourced head a registration's commit: in force",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 1,
		},
		{
			name: "a confirmation repeats the change in force: no effect, the registration before it stays in force",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic), h.confirm(11, 10)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 2,
		},
		{
			name: "a collection record repeats the change in force: no effect",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic), h.collect(11)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 2,
		},
		{
			name: "the same head a restore stores again: no effect",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic), h.again(11)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 2,
		},
		{
			name: "a creation record: no effect",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.create(9)}
			},
		},
		{
			name: "a creation record, then a registration's commit: the registration in force",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.create(9), h.register(10, topic)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 1, wantRevision: 2,
		},
		{
			name: "a catch-up retirement commit: retired",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic), h.retire(11)}
			},
			want: listenerwire.FanoutContextStatusRetired, wantMarkers: 1, wantRevision: 2,
		},
		{
			name: "a head that carries lost: unknown, and nothing is copied from its loss mark's record on",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, topic), h.lose(11, listenerwire.CatchupLostKept, nil)}
			},
			want: protocol.StatusUnknown, wantMarkers: 1, wantRevision: 2,
		},
		{
			name: "a head that carries lost whatever its status, a retirement's: unknown",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, topic)
				retired := h.retire(11)
				return []protocol.Source{reg, retired, h.lose(12, listenerwire.CatchupLostStale, nil)}
			},
			want: protocol.StatusUnknown, wantMarkers: 1, wantRevision: 3,
		},
		{
			name: "a later change that keeps the loss mark: still unknown",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, topic)
				lost := h.lose(11, listenerwire.CatchupLostStale, nil)
				return []protocol.Source{reg, lost, h.follow(12, beta)}
			},
			want: protocol.StatusUnknown, wantMarkers: 1, wantRevision: 3,
		},
		{
			name: "a registration's commit after a loss mark: in force, and the loss ends",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, topic)
				lost := h.lose(11, listenerwire.CatchupLostStale, nil)
				return []protocol.Source{reg, lost, h.register(12, topic)}
			},
			want: listenerwire.FanoutContextStatusRegistered, wantCopied: true, wantMarkers: 2, wantRevision: 3,
		},
		{
			name: "no record: unknown",
			heads: func(*contextHeads) []protocol.Source {
				return nil
			},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newContext(t, sid, ctx, sc)
				heads := row.heads(h)
				bucket := memoryBucket{}
				holdContext(t, bucket, h)
				adapter := store.NewHeadRecords(bucket, row.epoch)
				p := onePartition(t, protocol.Config{})
				key := protocol.ContextKey{Session: sid, Context: ctx}
				markers := 0
				for _, src := range heads {
					var known *protocol.ContextState
					if st, ok := p.Context(key); ok {
						known = &st
					}
					rec, err := adapter.Record(t.Context(), src, known)
					if err != nil {
						t.Fatalf("the adapter read the message at %d: %v", src.Seq, err)
					}
					src.Context = rec
					result := step(t, p, src)
					markers += len(writesOf(result.Writes, protocol.WriteMarker))
				}
				got, known := p.Context(key)
				if got.Status != row.want || got.Revision != row.wantRevision {
					t.Errorf("in force: status %q at revision %d (known %t); want %q at %d", got.Status, got.Revision, known, row.want, row.wantRevision)
				}
				if markers != row.wantMarkers {
					t.Errorf("the heads owe %d registration markers, want %d", markers, row.wantMarkers)
				}
				probe := step(t, p, source(100, topic, at(100)))
				if copied := len(writesOf(probe.Writes, protocol.WriteCopy)) == 1; copied != row.wantCopied {
					t.Errorf("the probe on the followed topic is copied: %t, want %t", copied, row.wantCopied)
				}
			})
		})
	}
}

// The follow state at an earlier position P, one row each, read from the head records stored after
// P (protocol.Partition.DecideAt): a topic's state at P is the flag "followed just before" of the
// first record after P that touches it and takes effect, or the state in force where none follows;
// a confirmation and a collection record take no effect and are skipped; before a loss mark, a
// topic no record between P and the mark touches has the mark's state when its lost is kept, and is
// unknown when it is stale; a topic followed at P whose text the bucket does not hold leaves a source
// that matches no other topic unknown; and a context whose scope nothing holds is unknown at P. A
// source whose state is unknown for a context is copied nowhere for it and counted context_lost.
func TestTheFollowStateAtAnEarlierPositionIsReadFromTheHeadRecordsAfterIt(t *testing.T) {
	const sid = "ses_a"
	const alpha, beta, gamma, delta = "notifications.team.alpha", "notifications.team.beta", "notifications.team.gamma", "notifications.team.delta"
	ctx := ctxID(1)
	key := protocol.ContextKey{Session: sid, Context: ctx}
	// history is the context's heads: a registration of alpha and beta at 10, its confirmation at
	// 12, an unfollow of alpha at 20, that head's collection record at 22, and a follow of gamma at
	// 30.
	history := func(h *contextHeads) []protocol.Source {
		return []protocol.Source{h.register(10, alpha, beta), h.confirm(12, 10), h.unfollow(20, alpha), h.collect(22), h.follow(30, gamma)}
	}
	rows := []struct {
		name string
		// heads are the context's heads, which the partition applies in order; at is P, and
		// subject the source's there.
		heads   func(h *contextHeads) []protocol.Source
		at      uint64
		subject string
		// wantCopied is whether the source is copied to the context at P, and wantLost whether it is
		// counted context_lost for it.
		wantCopied, wantLost bool
	}{
		{name: "a topic unfollowed after P was followed at P", heads: history, at: 15, subject: alpha, wantCopied: true},
		{name: "a topic first followed after P was not followed at P", heads: history, at: 15, subject: gamma},
		{name: "a topic no record after P touches has the state in force", heads: history, at: 15, subject: beta, wantCopied: true},
		{name: "after the unfollow, the topic is not followed", heads: history, at: 25, subject: alpha},
		{name: "before the registration, the context was not registered", heads: history, at: 5, subject: beta},
		{name: "a confirmation after P takes no effect and is skipped", heads: history, at: 11, subject: alpha, wantCopied: true},
		{name: "a collection record after P takes no effect and is skipped", heads: history, at: 21, subject: alpha},
		{
			name: "before a kept loss mark, a topic no record between P and it touches has the mark's state",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, alpha)
				kept := *h.head
				kept.Follows = []string{h.digest(alpha), h.digest(beta)}
				slices.Sort(kept.Follows)
				return []protocol.Source{reg, h.lose(40, listenerwire.CatchupLostKept, &kept)}
			},
			at: 35, subject: beta, wantCopied: true,
		},
		{
			name: "before a stale loss mark, a topic no record between P and it touches is unknown",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, alpha), h.lose(40, listenerwire.CatchupLostStale, nil)}
			},
			at: 35, subject: alpha, wantLost: true,
		},
		{
			name: "before a stale loss mark, a topic a record between P and it touches has that record's before-image",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, alpha, beta), h.unfollow(30, beta), h.lose(40, listenerwire.CatchupLostStale, nil)}
			},
			at: 25, subject: beta, wantCopied: true,
		},
		{
			name: "before a stale loss mark, a source of an untouched topic is unknown though another topic is known",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, alpha, beta), h.unfollow(30, beta), h.lose(40, listenerwire.CatchupLostStale, nil)}
			},
			at: 25, subject: alpha, wantLost: true,
		},
		{
			name: "before a kept loss mark, a source of no topic whose text the bucket holds is unknown when a followed topic has none",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, beta)
				kept := *h.head
				kept.Follows = []string{h.digest(beta), h.digest(delta)}
				slices.Sort(kept.Follows)
				delete(h.texts, h.digest(delta))
				return []protocol.Source{reg, h.lose(40, listenerwire.CatchupLostKept, &kept)}
			},
			at: 35, subject: alpha, wantLost: true,
		},
		{
			name: "before a kept loss mark, a source of a followed topic whose text the bucket holds is copied though another has none",
			heads: func(h *contextHeads) []protocol.Source {
				reg := h.register(10, beta)
				kept := *h.head
				kept.Follows = []string{h.digest(beta), h.digest(delta)}
				slices.Sort(kept.Follows)
				delete(h.texts, h.digest(delta))
				return []protocol.Source{reg, h.lose(40, listenerwire.CatchupLostKept, &kept)}
			},
			at: 35, subject: beta, wantCopied: true,
		},
		{
			name: "after a loss mark, before a registration ends it, the context is unknown",
			heads: func(h *contextHeads) []protocol.Source {
				return []protocol.Source{h.register(10, alpha), h.lose(40, listenerwire.CatchupLostKept, nil)}
			},
			at: 45, subject: alpha, wantLost: true,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{})
				heads := row.heads(newContext(t, sid, ctx, scope("INFRA")))
				var later []protocol.Source
				for _, src := range heads {
					step(t, p, src)
					if src.Seq > row.at {
						later = append(later, src)
					}
				}
				result, err := p.DecideAt(source(row.at, row.subject, at(int(row.at))), later)
				if err != nil {
					t.Fatalf("DecideAt: %v", err)
				}
				if copied := len(writesOf(result.Writes, protocol.WriteCopy)) == 1; copied != row.wantCopied {
					t.Errorf("the source on %s at %d is copied: %t, want %t", row.subject, row.at, copied, row.wantCopied)
				}
				if lost := slices.Contains(result.ContextLost, key); lost != row.wantLost {
					t.Errorf("the source on %s at %d is counted context_lost: %t, want %t", row.subject, row.at, lost, row.wantLost)
				}
			})
		})
	}

	t.Run("a context whose scope nothing holds is unknown at P, direct mail included", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			h := newContext(t, sid, ctx, scope("INFRA"))
			h.register(10, alpha)
			mark := h.lose(40, listenerwire.CatchupLostKept, nil)
			mark.Context.Scope = nil
			result, err := p.DecideAt(source(35, contracts.AgentSubject("INFRA", sid), at(35)), []protocol.Source{mark})
			if err != nil {
				t.Fatalf("DecideAt: %v", err)
			}
			if len(result.Writes) != 0 || !slices.Contains(result.ContextLost, key) {
				t.Errorf("direct mail at 35 owes %+v and counts context_lost for %v, want no copy and the context counted", result.Writes, result.ContextLost)
			}
		})
	})

	t.Run("a copy at P names the contexts of its session the follow state at P copies it to", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			first, second, third := newContext(t, sid, ctxID(1), scope("INFRA")), newContext(t, sid, ctxID(2), scope("INFRA")), newContext(t, sid, ctxID(3), scope("INFRA"))
			step(t, p, first.register(1, alpha))
			step(t, p, second.register(2, alpha))
			step(t, p, third.register(3))
			later := []protocol.Source{third.follow(11, alpha), first.unfollow(12, alpha)}
			for _, src := range later {
				step(t, p, src)
			}
			result, err := p.DecideAt(source(10, alpha, at(10)), later)
			if err != nil {
				t.Fatalf("DecideAt: %v", err)
			}
			copies := writesOf(result.Writes, protocol.WriteCopy)
			if len(copies) != 2 || copies[0].Context != ctxID(1) || copies[1].Context != ctxID(2) {
				t.Fatalf("the source at 10 is copied to %+v, want the first and second contexts, which followed it then", copies)
			}
			for _, w := range copies {
				if !slices.Equal(w.SessionContexts, []string{ctxID(1), ctxID(2)}) {
					t.Errorf("the copy to %s names %q, want the first and second contexts", w.Context, w.SessionContexts)
				}
			}
		})
	})
}

// A follow applies at its own sequence, with no later source to carry it: the state the owner's
// batch stores holds it as soon as the head is decided, and the next source on the topic, however
// long after, is copied.
func TestAQuietFollowAppliesWithNoLaterTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sid, topic = "ses_a", "notifications.team.alpha"
		ctx := ctxID(1)
		p := onePartition(t, protocol.Config{})
		h := newContext(t, sid, ctx, scope("INFRA"))
		step(t, p, h.register(1))
		step(t, p, h.follow(2, topic))
		state := p.State()
		if state.Applied != (protocol.Position{StreamID: streamA, Seq: 2}) {
			t.Fatalf("the partition applied %+v, want the follow at 2", state.Applied)
		}
		if got := state.Contexts[protocol.ContextKey{Session: sid, Context: ctx}].Topics; !slices.Equal(got, []string{topic}) {
			t.Fatalf("the state after the quiet follow holds topics %q, want %q", got, topic)
		}
		later := step(t, p, source(9000, topic, at(86400)))
		if got := copiedTo(later.Writes, map[string]string{ctx: "c1"}); !slices.Equal(got, []string{sid + "/c1"}) {
			t.Fatalf("a source on the topic a day later is copied to %q, want the following context", got)
		}
	})
}

// An unfollow stops copies at its sequence and a later follow starts them again at its own, so the
// sources between the two reach no copy, and the copies owed before the unfollow stay owed.
func TestAnUnfollowAndAReFollowLeaveAGapWithNoCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sid, topic = "ses_a", "notifications.team.alpha"
		ctx := ctxID(1)
		p := onePartition(t, protocol.Config{})
		h := newContext(t, sid, ctx, scope("INFRA"))
		steps := []struct {
			src    func() protocol.Source
			copied bool
		}{
			{func() protocol.Source { return h.register(1, topic) }, false},
			{func() protocol.Source { return source(2, topic, at(2)) }, true},
			{func() protocol.Source { return h.unfollow(3, topic) }, false},
			{func() protocol.Source { return source(4, topic, at(4)) }, false},
			{func() protocol.Source { return source(5, topic, at(5)) }, false},
			{func() protocol.Source { return h.follow(6, topic) }, false},
			{func() protocol.Source { return source(7, topic, at(7)) }, true},
		}
		for _, s := range steps {
			src := s.src()
			result := step(t, p, src)
			if copied := len(writesOf(result.Writes, protocol.WriteCopy)) > 0; copied != s.copied {
				t.Errorf("source %d (%s) is copied: %t, want %t", src.Seq, src.Subject, copied, s.copied)
			}
		}
	})
}

// A project-less direct message, notifications.agent._.<sid>, goes from its subject alone to every
// registered context of <sid> whose scope permits project-less mail, whatever its projects and
// follows, with no origin project; it reaches no context of a scope that permits nothing, no
// retired context, no other session's context, and no context of a session of another partition.
func TestAProjectlessDirectMessageReachesEveryContextOfItsSessionAndNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sid, other := sessionsOf(t, 0, 2, 2)
		elsewhere := sessionsOfOtherPartition(t, 0, 2)
		p, err := protocol.New(config(protocol.Config{}, 0, 2), protocol.State{})
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3", ctxID(4): "c4", ctxID(5): "c5", ctxID(6): "c6"}
		step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 2, sid, ctxID(2), scope("LEGION"), "notifications.team.>"))
		step(t, p, registration(t, 3, sid, ctxID(3), scope()))
		retired := newContext(t, sid, ctxID(4), scope("INFRA"))
		step(t, p, retired.register(4))
		step(t, p, retired.retire(5))
		step(t, p, registration(t, 6, other, ctxID(5), scope("INFRA"), "notifications.agent.>"))
		step(t, p, registration(t, 7, sid, ctxID(6), protocol.Scope{Scope: native.ProjectScopeReadNone, ReadOnly: true, Projects: []string{"INFRA"}}))

		result := step(t, p, source(10, contracts.AgentSubject(contracts.NoProject, sid), at(10)))
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{sid + "/c1", sid + "/c2", sid + "/c3"}) {
			t.Fatalf("the project-less direct message is copied to %q, want c1, c2 and c3 of its session", got)
		}
		for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
			if w.OriginProject != "" || w.OriginSubject != contracts.AgentSubject(contracts.NoProject, sid) {
				t.Errorf("the copy to %s names origin %q of project %q, want the stored subject and no project", names[w.Context], w.OriginSubject, w.OriginProject)
			}
		}
		away := step(t, p, source(11, contracts.AgentSubject(contracts.NoProject, elsewhere), at(11)))
		if len(away.Writes) != 0 {
			t.Fatalf("a project-less direct message of another partition's session owes %+v here, want nothing", away.Writes)
		}
	})
}

// Direct mail of a session under a project, notifications.agent.<project>.<sid>, goes from its
// subject alone to each registered context of <sid> whose scope sees the project, and to no
// follower of the subject in another session.
func TestADirectMessageReachesEachContextOfItsSessionWhoseScopeSeesItsProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3"}
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("LEGION")))
		step(t, p, registration(t, 3, "ses_b", ctxID(3), scope("INFRA"), "notifications.agent.>", "notifications.>"))
		result := step(t, p, source(10, contracts.AgentSubject("INFRA", "ses_a"), at(10)))
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{"ses_a/c1"}) {
			t.Fatalf("direct mail of ses_a under INFRA is copied to %q, want ses_a's INFRA context alone", got)
		}
		if w := writesOf(result.Writes, protocol.WriteCopy)[0]; w.OriginProject != "INFRA" {
			t.Errorf("the copy names origin project %q, want INFRA", w.OriginProject)
		}
	})
}

// Each copy names every context of its session that the same source is copied to, from the state
// at the source's own position, and a marker names none: two contexts that follow the topic before
// the source are named on both copies, a third that follows it only after the source is named on
// neither, and a context of another session is named on its own copy alone.
func TestEachCopyCarriesTheSessionContextsItsSourceIsCopiedToAndNoMarkerDoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const topic = "notifications.team.alpha"
		p := onePartition(t, protocol.Config{})
		reg := step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA"), topic))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("INFRA"), topic))
		third := newContext(t, "ses_a", ctxID(3), scope("INFRA"))
		step(t, p, third.register(3))
		step(t, p, registration(t, 4, "ses_b", ctxID(4), scope("INFRA"), topic))
		result := step(t, p, source(10, topic, at(10)))
		step(t, p, third.follow(11, topic))

		want := map[string][]string{
			ctxID(1): {ctxID(1), ctxID(2)},
			ctxID(2): {ctxID(1), ctxID(2)},
			ctxID(4): {ctxID(4)},
		}
		copies := writesOf(result.Writes, protocol.WriteCopy)
		if len(copies) != len(want) {
			t.Fatalf("the source owes %d copies, want %d", len(copies), len(want))
		}
		for _, w := range copies {
			if !slices.Equal(w.SessionContexts, want[w.Context]) {
				t.Errorf("the copy to %s/%s names session contexts %q, want %q", w.Session, w.Context, w.SessionContexts, want[w.Context])
			}
		}
		for _, w := range writesOf(reg.Writes, protocol.WriteMarker) {
			if w.SessionContexts != nil {
				t.Errorf("the %s marker names session contexts %q, want none", w.Marker, w.SessionContexts)
			}
			if w.Marker != native.MarkerRegistration || w.Source != (protocol.Position{StreamID: streamA, Seq: 1}) {
				t.Errorf("the registration owes marker %q for %+v, want a registration marker for its own record", w.Marker, w.Source)
			}
		}
	})
}

// Every decision of what a context's scope permits is the contracts' predicate the core is given,
// with the origin project's visibility from the reader it is given: a core missing either is
// refused; a predicate that permits nothing leaves direct mail, a project-less direct message, an
// agent input above the cut and a topic copied nowhere, each asked of it once with the context's
// approve-only flag and the copy's origin project, subject and that project's visibility; and under
// native.ScopePermits a topic of a public, a private and an unread project reaches a context of each
// scope as its rules say.
func TestEveryScopeDecisionIsTheGivenPredicates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if _, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, Visibility: testVisibility{}}, protocol.State{}); err == nil {
			t.Fatal("a core with no scope predicate was made")
		}
		if _, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits}, protocol.State{}); err == nil {
			t.Fatal("a core with no visibility reader was made")
		}
		type asked struct {
			approveOnly      bool
			project, subject string
			visibility       native.ProjectVisibility
		}
		var asks []asked
		denyAll := func(scope string, readOnly, approveOnly bool, projects []string, originProject, originSubject string, visibility native.ProjectVisibility) bool {
			asks = append(asks, asked{approveOnly, originProject, originSubject, visibility})
			return false
		}
		p := onePartition(t, protocol.Config{AgentInputAfter: &protocol.Position{StreamID: streamA, Seq: 1}, ScopePermits: denyAll})
		approving := scope("INFRA")
		approving.ApproveOnly = true
		step(t, p, registration(t, 1, "ses_a", ctxID(1), approving, "notifications.team.>"))
		sources := []asked{
			{true, "INFRA", contracts.AgentSubject("INFRA", "ses_a"), native.ProjectVisibilityPrivate},
			{true, "", contracts.AgentSubject(contracts.NoProject, "ses_a"), native.ProjectVisibilityUnknown},
			{true, "INFRA", agentInput(t, "infra", "ses_a"), native.ProjectVisibilityPrivate},
			{true, "", "notifications.team.alpha", native.ProjectVisibilityUnknown},
		}
		for i, s := range sources {
			asks = nil
			result := step(t, p, source(uint64(10+i), s.subject, at(10+i)))
			if copies := writesOf(result.Writes, protocol.WriteCopy); len(copies) != 0 {
				t.Errorf("%s is copied under a predicate that permits nothing", s.subject)
			}
			if !slices.Equal(asks, []asked{s}) {
				t.Errorf("%s asked the predicate %v, want once %v", s.subject, asks, s)
			}
		}

		settled := onePartition(t, protocol.Config{})
		scopes := []protocol.Scope{
			{Scope: native.ProjectScopePublic},
			{Scope: native.ProjectScopePerson, Projects: []string{privateProject}},
			{Scope: native.ProjectScopeNamed},
			{Scope: native.ProjectScopeReadPerson, ReadOnly: true, Projects: []string{publicProject, privateProject}},
		}
		for i, sc := range scopes {
			step(t, settled, registration(t, uint64(i+1), "ses_a", ctxID(i+1), sc, "notifications.dispatch.>", "notifications.team.>"))
		}
		names := map[string]string{ctxID(1): "public", ctxID(2): "person", ctxID(3): "named", ctxID(4): "read-person"}
		issue := func(project string) string {
			return "notifications.dispatch.issue." + project + "." + project + "-1.updated"
		}
		cases := []struct {
			subject string
			want    []string
		}{
			{issue(publicProject), []string{"ses_a/public"}},
			{issue(privateProject), []string{"ses_a/person"}},
			{issue(unreadProject), nil},
			{"notifications.team.alpha", []string{"ses_a/public", "ses_a/person", "ses_a/named"}},
		}
		for i, c := range cases {
			result := step(t, settled, source(uint64(10+i), c.subject, at(10+i)))
			if got := copiedTo(result.Writes, names); !slices.Equal(got, c.want) {
				t.Errorf("%s is copied to %q, want %q", c.subject, got, c.want)
			}
		}
	})
}

// sessionsOf is n session ids of partition among partitions.
func sessionsOf(t *testing.T, partition, partitions uint32, n int) (string, string) {
	t.Helper()
	var out []string
	for i := 0; len(out) < n; i++ {
		sid := "ses_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if native.FanoutPartition(sid, partitions) == partition {
			out = append(out, sid)
		}
	}
	return out[0], out[1]
}

// sessionsOfOtherPartition is a session id of a partition other than partition.
func sessionsOfOtherPartition(t *testing.T, partition, partitions uint32) string {
	t.Helper()
	for i := 0; ; i++ {
		sid := "ses_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if native.FanoutPartition(sid, partitions) != partition {
			return sid
		}
	}
}

// publisherSourceVector is one vector of the shared publisher-source table,
// packages/contracts/fixtures/envoy-native/publisher-source.json.
type publisherSourceVector struct {
	Source        string `json:"source"`
	OriginSubject string `json:"origin_subject"`
	Allowed       bool   `json:"allowed"`
}

// publisherSourceVectors are the shared table's vectors, which native's vector test runs against
// the table itself.
func publisherSourceVectors(t *testing.T) []publisherSourceVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "envoy-native", "publisher-source.json"))
	if err != nil {
		t.Fatalf("read the shared publisher-source vectors: %v", err)
	}
	var vectors struct {
		Vectors []publisherSourceVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the shared publisher-source vectors: %v", err)
	}
	return vectors.Vectors
}

// publishedBy is a stored body whose envelope names source as its publisher, or names none where
// source is empty, and carries payload.
func publishedBy(t *testing.T, source, payload string) []byte {
	t.Helper()
	fields := map[string]string{"payload": payload}
	if source != "" {
		fields["source"] = source
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// checkedCore is a core of one partition with the source check on or off under allowed, and one
// context, ses_a's c1, of scope INFRA, following every notification, which every subject the core
// routes into mailboxes among the shared vectors reaches: an issue of INFRA, ses_a's direct mail,
// and acme/widget's events, whose set in force is INFRA, read by a pass 3 s before seq 4.
func checkedCore(t *testing.T, check bool, allowed protocol.PublisherSourceAllowed) *protocol.Partition {
	t.Helper()
	p := onePartition(t, protocol.Config{SourceCheck: check, PublisherSourceAllowed: allowed})
	step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA"), "notifications.>"))
	step(t, p, authorityChange(t, 2, at(0), "acme", "widget", "INFRA"))
	step(t, p, passRecord(t, 3, at(0), []string{"INFRA"}, nil))
	return p
}

// decideSource is what a checkedCore owes for publisher's envelope on subject at seq 4, carrying
// acme/widget's event as its payload. A source on a writer's lane carries that lane's writer's
// Nats-Msg-Id under a nonce of its own (writtenOnLane), so the lane rule copies it and the table
// alone decides it.
func decideSource(t *testing.T, check bool, allowed protocol.PublisherSourceAllowed, publisher, subject string) protocol.Result {
	t.Helper()
	src := source(4, subject, at(3))
	if form := writerForm(subject); form != "" {
		src = writtenOnLane(4, subject, at(3), form)
	}
	src.Data = publishedBy(t, publisher, fanouttest.RepositoryPayload("acme/widget"))
	return step(t, checkedCore(t, check, allowed), src)
}

// forgedOnce reports whether result withholds its source as forged and does nothing else for it: no
// copy, no marker, no wake, and one withholding under forged_source naming no context.
func forgedOnce(result protocol.Result) bool {
	return len(result.Writes) == 0 && slices.Equal(result.Withheld, []protocol.Withheld{{Source: result.Source, Reason: protocol.WithheldForgedSource}})
}

// forgedCount is how many withholdings of result are under forged_source.
func forgedCount(result protocol.Result) int {
	n := 0
	for _, w := range result.Withheld {
		if w.Reason == protocol.WithheldForgedSource {
			n++
		}
	}
	return n
}

// With the check on, every source of the shared vectors is decided as the table says on its
// origin subject, against the same core with the check off. On a subject the core routes into a
// mailbox, to a context whose scope and topics take it, a source the table refuses is withheld,
// with no copy or marker in any mailbox and one count under forged_source, and one it allows is
// copied as before; at least one refused github vector stands on such a subject. On a subject the
// core never routes, among them the role send endpoints, a role's lane and the CI lane, a source
// makes no copy and no forged_source count, allowed or refused, since the check runs only before a
// copy.
func TestEveryPublisherSourceVectorIsCopiedOrWithheldAsTheTableSays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		names := map[string]string{ctxID(1): "c1"}
		routed, refusedGitHub := 0, 0
		for _, v := range publisherSourceVectors(t) {
			before := decideSource(t, false, nil, v.Source, v.OriginSubject)
			checked := decideSource(t, true, native.PublisherSourceAllowed, v.Source, v.OriginSubject)
			copiedBefore := copiedTo(before.Writes, names)
			for _, never := range []string{"envoy.roles.v1.send.", "notifications.role.", "notifications.ci."} {
				if strings.HasPrefix(v.OriginSubject, never) && len(copiedBefore) != 0 {
					t.Errorf("%s on %s is copied to %q with the check off, want no copy: the core never routes %s", v.Source, v.OriginSubject, copiedBefore, never)
				}
			}
			switch {
			case len(copiedBefore) == 0:
				if got := copiedTo(checked.Writes, names); len(got) != 0 || forgedCount(checked) != 0 {
					t.Errorf("%q on %s, which the core never routes, is copied to %q and counted forged %d times, want neither", v.Source, v.OriginSubject, got, forgedCount(checked))
				}
			case v.Allowed:
				routed++
				if got := copiedTo(checked.Writes, names); !slices.Equal(got, copiedBefore) || forgedCount(checked) != 0 {
					t.Errorf("%q on %s, which the table allows, is copied to %q and counted forged %d times, want %q as before and no count", v.Source, v.OriginSubject, got, forgedCount(checked), copiedBefore)
				}
			default:
				routed++
				if v.Source == "github" {
					refusedGitHub++
				}
				if !forgedOnce(checked) {
					t.Errorf("%q on %s, which the table refuses, owes %+v and withholds %+v, want nothing but one withholding under forged_source", v.Source, v.OriginSubject, checked.Writes, checked.Withheld)
				}
			}
		}
		if routed < 15 {
			t.Errorf("%d vectors stand on a subject the core routes into a mailbox, want at least the 15 there when this was written", routed)
		}
		if refusedGitHub == 0 {
			t.Error("no refused github vector stands on a subject the core routes into a mailbox")
		}
	})
}

// The core follows the table it is given, not lanes of its own: under a test-local table that
// moves the dispatch row onto notifications.team. and the github row onto notifications.dispatch.,
// dispatch is withheld as forged on Dispatch's issue subject and copied on a team topic, and github
// is withheld on acme/widget's push and copied on Dispatch's issue subject.
func TestTheCoreFollowsAMutantTableThatMovesEachFixedLane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mutant := func(source, subject string) bool {
			lanes := map[string]string{"dispatch": "notifications.team.", "github": "notifications.dispatch."}
			if source == "" || source == "agent" {
				return true
			}
			lane, ok := lanes[source]
			return ok && strings.HasPrefix(subject, lane)
		}
		names := map[string]string{ctxID(1): "c1"}
		for _, row := range []struct {
			source, subject string
			copied          bool
		}{
			{"dispatch", "notifications.dispatch.issue.INFRA.INFRA-12.updated", false},
			{"dispatch", "notifications.team.alpha", true},
			{"github", "notifications.github.acme.widget.push", false},
			{"github", "notifications.dispatch.issue.INFRA.INFRA-12.updated", true},
		} {
			result := decideSource(t, true, mutant, row.source, row.subject)
			switch got := copiedTo(result.Writes, names); {
			case row.copied && !slices.Equal(got, []string{"ses_a/c1"}):
				t.Errorf("%s on %s under the mutant table is copied to %q and withheld %+v, want a copy in c1", row.source, row.subject, got, result.Withheld)
			case !row.copied && !forgedOnce(result):
				t.Errorf("%s on %s under the mutant table owes %+v and withholds %+v, want one withholding under forged_source", row.source, row.subject, result.Writes, result.Withheld)
			}
		}
	})
}

// While the check is off the core judges no source by the table: github on ses_a's direct mail,
// which the table refuses there, is copied as before, under a table that refuses every source and
// is never asked.
func TestASourceTheTableRefusesIsCopiedWhileTheCheckIsOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		refuseAll := func(string, string) bool {
			asked++
			return false
		}
		result := decideSource(t, false, refuseAll, "github", contracts.AgentSubject("INFRA", "ses_a"))
		if got := copiedTo(result.Writes, map[string]string{ctxID(1): "c1"}); !slices.Equal(got, []string{"ses_a/c1"}) || len(result.Withheld) != 0 {
			t.Fatalf("github on ses_a's direct mail with the check off is copied to %q and withheld %+v, want a copy in c1", got, result.Withheld)
		}
		if asked != 0 {
			t.Fatalf("the table was asked %d times with the check off, want never", asked)
		}
	})
}

// A core whose check is on takes the table it judges by, and one without it is refused.
func TestACoreWhoseCheckIsOnTakesItsTable(t *testing.T) {
	if _, err := protocol.New(config(protocol.Config{SourceCheck: true}, 0, 1), protocol.State{}); err == nil {
		t.Fatal("a core with the check on and no table was made")
	}
}

// An envelope whose source key its readers disagree on names no publisher every reader reads, so
// the table cannot judge it: one that names source twice and one that names it beside a key
// differing only in case, each on ses_a's direct mail, are withheld once under ambiguous_key, and
// one that holds a "__proto__" key once under prototype_key, none of them under forged_source,
// while the check is on; each is copied as before while it is off.
func TestAnEnvelopeWhoseSourceKeyReadersDisagreeOnIsWithheldUnderItsKeysReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		subject := contracts.AgentSubject("INFRA", "ses_a")
		for _, row := range []struct {
			body   string
			reason protocol.WithheldReason
		}{
			{`{"source":"agent","source":"github"}`, protocol.WithheldAmbiguousKey},
			{`{"source":"agent","Source":"github"}`, protocol.WithheldAmbiguousKey},
			{`{"source":"agent","__proto__":{"source":"github"}}`, protocol.WithheldPrototypeKey},
		} {
			src := source(4, subject, at(3))
			src.Data = []byte(row.body)
			on := step(t, checkedCore(t, true, native.PublisherSourceAllowed), src)
			if len(on.Writes) != 0 || !slices.Equal(on.Withheld, []protocol.Withheld{{Source: on.Source, Reason: row.reason}}) {
				t.Errorf("%s with the check on owes %+v and withholds %+v, want nothing but one withholding under %s", row.body, on.Writes, on.Withheld, row.reason)
			}
			if got := copiedTo(step(t, checkedCore(t, false, nil), src).Writes, map[string]string{ctxID(1): "c1"}); !slices.Equal(got, []string{"ses_a/c1"}) {
				t.Errorf("%s with the check off is copied to %q, want c1", row.body, got)
			}
		}
	})
}

// With the check on, a forged source is withheld wherever the core would copy it: from a moved
// session's backfill, a team topic and acme/widget's push among its sources, with no authority read
// for the push and no marker, and from a rebuild's decision at an earlier position, while a source
// the table allows beside each is copied.
func TestAForgedSourceIsWithheldFromABackfillAndARebuild(t *testing.T) {
	const sid, topic = "ses_a", "notifications.team.alpha"
	sourced := func(seq uint64, subject, publisher string) protocol.Source {
		src := source(seq, subject, at(int(seq)))
		src.Data = publishedBy(t, publisher, fanouttest.RepositoryPayload("acme/widget"))
		return src
	}
	t.Run("backfill", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{SourceCheck: true, PublisherSourceAllowed: native.PublisherSourceAllowed})
			step(t, p, source(1, "notifications.team.start", at(1)))
			transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: 10}
			step(t, p, newContext(t, sid, ctxID(1), scope("INFRA")).registerAt(20, at(20), &transfer, "notifications.team.>", "notifications.github.>"))
			result, err := p.Resume(protocol.Read{Sources: []protocol.Source{
				sourced(11, topic, "github"), sourced(12, "notifications.github.acme.widget.push", "dispatch"), sourced(13, topic, "agent"),
			}, FirstSeq: 1})
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if result.Pending != nil {
				t.Fatalf("the backfill holds %+v, want no authority read for a forged push", result.Pending)
			}
			var copied []uint64
			for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
				copied = append(copied, w.Source.Seq)
			}
			if !slices.Equal(copied, []uint64{13}) || len(markersIn(result.Writes, nil)) != 1 {
				t.Fatalf("the backfill copies %v with markers %q, want 13 alone and the registration marker", copied, markersIn(result.Writes, nil))
			}
			want := []protocol.Withheld{
				{Source: protocol.Position{StreamID: streamA, Seq: 11}, Session: sid, Context: ctxID(1), Reason: protocol.WithheldForgedSource},
				{Source: protocol.Position{StreamID: streamA, Seq: 12}, Session: sid, Context: ctxID(1), Reason: protocol.WithheldForgedSource},
			}
			if !slices.Equal(result.Withheld, want) {
				t.Fatalf("the backfill withholds %+v, want %+v", result.Withheld, want)
			}
		})
	})
	t.Run("rebuild", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{SourceCheck: true, PublisherSourceAllowed: native.PublisherSourceAllowed})
			step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA"), topic))
			step(t, p, source(9, "notifications.team.later", at(9)))
			forged, err := p.DecideAt(sourced(5, topic, "github"), nil)
			if err != nil {
				t.Fatalf("DecideAt: %v", err)
			}
			if !forgedOnce(forged) {
				t.Fatalf("a rebuild of github on a team topic owes %+v and withholds %+v, want one withholding under forged_source", forged.Writes, forged.Withheld)
			}
			allowed, err := p.DecideAt(sourced(6, topic, "agent"), nil)
			if err != nil {
				t.Fatalf("DecideAt: %v", err)
			}
			if got := copiedTo(allowed.Writes, map[string]string{ctxID(1): "c1"}); !slices.Equal(got, []string{sid + "/c1"}) {
				t.Fatalf("a rebuild of agent on a team topic is copied to %q, want c1", got)
			}
		})
	})
}

// envoyLanes is a test-local table that adds an envoy row on the broker's wake lane and the
// listener's notice to the shared table, as INFRA-9529 adds its rows.
func envoyLanes(source, subject string) bool {
	if source == "envoy" {
		return strings.HasPrefix(subject, native.BrokerWakePrefix) || strings.HasPrefix(subject, native.NoticePrefix)
	}
	return native.PublisherSourceAllowed(source, subject)
}

// With the check on, the merge-state copy that names one session reaches only that session's
// contexts whose authority admits its repository, and the listener's notice only that session's
// contexts whose scope permits its project, each from its subject alone and never by a follow.
// ses_a has c1, of scope INFRA, which acme/widget's set in force names, and c2, consented to LEGION,
// whose scope permits project-less mail but not INFRA; ses_b follows every GitHub subject,
// acme/widget's events and Envoy's lanes. The merge-state copy reaches c1 and is withheld from c2
// under the authority rule, the INFRA notice reaches c1, the project-less notice reaches c1 and c2
// with no origin project, and ses_b gets none of them.
func TestTheMergeStateCopyAndTheNoticeReachOnlyTheirSessionsAdmittedContexts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{SourceCheck: true, PublisherSourceAllowed: envoyLanes})
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3"}
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), protocol.Scope{Scope: native.ProjectScopeConsented, Projects: []string{"LEGION"}}))
		step(t, p, registration(t, 3, "ses_b", ctxID(3), scope("INFRA"), "notifications.github.>", "notifications.github.acme.widget.>", "notifications.envoy.>"))
		step(t, p, authorityChange(t, 4, at(0), "acme", "widget", "INFRA"))
		step(t, p, passRecord(t, 5, at(0), []string{"INFRA", "LEGION"}, nil))

		mergeState, err := native.MergeStateSubject("acme", "widget", "7", "ses_a")
		if err != nil {
			t.Fatal(err)
		}
		merged := source(6, mergeState, at(3))
		merged.Data = fanouttest.GitHubEvent(t, mergeState, fanouttest.RepositoryPayload("acme/widget"))
		result := step(t, p, merged)
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{"ses_a/c1"}) {
			t.Errorf("the merge-state copy for ses_a is copied to %q, want c1 alone", got)
		}
		withheld := []protocol.Withheld{{Source: result.Source, Session: "ses_a", Context: ctxID(2), Reason: protocol.WithheldOutsideProjects}}
		if !slices.Equal(result.Withheld, withheld) {
			t.Errorf("the merge-state copy is withheld from %+v, want %+v", result.Withheld, withheld)
		}

		for i, c := range []struct {
			project string
			want    []string
		}{
			{"INFRA", []string{"ses_a/c1"}},
			{contracts.NoProject, []string{"ses_a/c1", "ses_a/c2"}},
		} {
			subject, err := native.NoticeSubject(c.project, "ses_a")
			if err != nil {
				t.Fatal(err)
			}
			notice := writtenOnLane(uint64(7+i), subject, at(4+i), "notice.kept")
			notice.Data = publishedBy(t, "envoy", "a notice")
			result := step(t, p, notice)
			if got := copiedTo(result.Writes, names); !slices.Equal(got, c.want) {
				t.Errorf("the notice on %s is copied to %q, want %q", subject, got, c.want)
			}
			origin := c.project
			if origin == contracts.NoProject {
				origin = ""
			}
			for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
				if w.OriginProject != origin {
					t.Errorf("the notice's copy to %s names origin project %q, want %q", names[w.Context], w.OriginProject, origin)
				}
			}
		}
	})
}

// The merge-state copy is judged by the repository its event's own payload names, not by its
// subject's owner and name tokens, which write a dot in a name as an underscore and only select the
// authority key: acme/site.io and acme/site_io share the key acme.site_io, whose record lists
// acme/site.io under PROJA and acme/site_io under PROJB. Of ses_a's c1, of scope PROJA, and c2, of
// scope PROJB, acme/site.io's merge-state copy for ses_a reaches c1 alone and is withheld from c2.
func TestAMergeStateCopyIsJudgedByTheRepositoryItsEventNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2"}
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("PROJA")))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("PROJB")))
		step(t, p, newAuthorityLog(t).changeShared(3, at(0), "acme", map[string]string{"site.io": "PROJA", "site_io": "PROJB"}))
		step(t, p, passRecord(t, 4, at(0), []string{"PROJA", "PROJB"}, nil))
		subject, err := native.MergeStateSubject("acme", "site.io", "7", "ses_a")
		if err != nil {
			t.Fatal(err)
		}
		src := source(5, subject, at(3))
		src.Data = fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/site.io"))
		result := step(t, p, src)
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{"ses_a/c1"}) {
			t.Errorf("acme/site.io's merge-state copy is copied to %q, want c1, whose authority admits acme/site.io, alone", got)
		}
		withheld := []protocol.Withheld{{Source: result.Source, Session: "ses_a", Context: ctxID(2), Reason: protocol.WithheldOutsideProjects}}
		if !slices.Equal(result.Withheld, withheld) {
			t.Errorf("acme/site.io's merge-state copy is withheld from %+v, want %+v", result.Withheld, withheld)
		}
	})
}

// With the check on, the broker's wake of ses_a, published by envoy on
// notifications.envoy.brokerwake.ses_a, reaches every registered context of ses_a whose scope
// permits project-less mail, with no origin project, from its subject alone: not ses_a's context
// of the none scope, and not ses_b, which follows Envoy's lanes.
func TestTheBrokersWakeReachesOnlyItsSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{SourceCheck: true, PublisherSourceAllowed: envoyLanes})
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3", ctxID(4): "c4"}
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("LEGION")))
		step(t, p, registration(t, 3, "ses_a", ctxID(3), protocol.Scope{Scope: native.ProjectScopeNone}))
		step(t, p, registration(t, 4, "ses_b", ctxID(4), scope("INFRA"), "notifications.envoy.>"))
		subject, err := native.BrokerWakeSubject("ses_a")
		if err != nil {
			t.Fatal(err)
		}
		wake := writtenOnLane(5, subject, at(5), "brokerwake")
		wake.Data = publishedBy(t, "envoy", "")
		result := step(t, p, wake)
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{"ses_a/c1", "ses_a/c2"}) {
			t.Fatalf("the broker's wake of ses_a is copied to %q, want c1 and c2", got)
		}
		for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
			if w.OriginProject != "" {
				t.Errorf("the wake's copy to %s names origin project %q, want none", names[w.Context], w.OriginProject)
			}
		}
	})
}

// laneNonces counts the nonces laneMessageID has handed out.
var laneNonces atomic.Uint64

// laneMessageID is a Nats-Msg-Id of form, a lane writer's (brokerwake, notice.kept or
// notice.catchup), and a nonce no other call took, written as 32 lowercase hexadecimal digits.
// Every lane message a test writes takes a nonce of its own: ENVOY_NOTIFICATIONS keeps a message's
// id for as long as it keeps the message, so a message that reuses an id is dropped as a duplicate.
func laneMessageID(form string) string {
	return fmt.Sprintf("%s.%032x", form, laneNonces.Add(1))
}

// writerForm is the id form of the writer of the lane subject is on, brokerwake on the broker's
// wake lane and the listener's notice.kept on the notice lane, and "" for a subject of no lane.
func writerForm(subject string) string {
	switch {
	case strings.HasPrefix(subject, native.BrokerWakePrefix):
		return "brokerwake"
	case strings.HasPrefix(subject, native.NoticePrefix):
		return "notice.kept"
	}
	return ""
}

// writtenOnLane is a message stored at seq on subject, a lane's, as a writer of the lane of form
// stores it: under that form's Nats-Msg-Id (laneMessageID), with none of the headers of a direct
// get's answer.
func writtenOnLane(seq uint64, subject string, storedAt time.Time, form string) protocol.Source {
	src := source(seq, subject, storedAt)
	src.Header = map[string][]string{native.HeaderNatsMsgID: {laneMessageID(form)}}
	return src
}

// laneMessageIDVector is one vector of packages/contracts/fixtures/envoy-native/lane-message-id.json,
// which native's vector test runs against native.LaneMessageIDAllowed itself.
type laneMessageIDVector struct {
	LaneSubject string `json:"lane_subject"`
	MsgID       string `json:"msg_id"`
	Allowed     bool   `json:"allowed"`
}

func laneMessageIDVectors(t *testing.T) []laneMessageIDVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "envoy-native", "lane-message-id.json"))
	if err != nil {
		t.Fatalf("read the shared lane message id vectors: %v", err)
	}
	var vectors struct {
		Vectors []laneMessageIDVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the shared lane message id vectors: %v", err)
	}
	if len(vectors.Vectors) < 27 {
		t.Fatalf("the shared lane message id vectors hold %d rows, want at least the 27 there when this was written", len(vectors.Vectors))
	}
	return vectors.Vectors
}

// directGetHeaders are the headers nats-server writes on a direct get's answer.
var directGetHeaders = []string{native.HeaderNatsStream, native.HeaderNatsSubject, native.HeaderNatsSequence, native.HeaderNatsTimeStamp}

// What a lane stores in TestALaneCopiesOnlyItsWritersNewMessages, each by the label its stored
// message reads as (laneLabel). A message the test publishes itself carries its label as its body.
const (
	aimedAnswer   = "the direct get's answer aimed there, with its four headers"
	aimedNoHeader = "the direct get's answer aimed there, sent with no_hdr"
	aimedEnvelope = "the STREAM.MSG.GET envelope aimed there"
	idless        = "a message with neither the four headers nor a Nats-Msg-Id"
	crossed       = "a message with the other lane's id form"
	repeated      = "the key published twice within the stream's retention"
	heldBody      = "the held message"
)

// laneLabel is what msg, a message a lane stored, reads as: one of the three answers aimed there
// at the held message, which carries heldBody, or the label its body carries.
func laneLabel(msg *natsgo.RawStreamMsg) string {
	var envelope struct {
		Type string `json:"type"`
	}
	switch {
	case json.Unmarshal(msg.Data, &envelope) == nil && envelope.Type == "io.nats.jetstream.api.v1.stream_msg_get_response":
		return aimedEnvelope
	case string(msg.Data) == heldBody && len(msg.Header) == 0:
		return aimedNoHeader
	case string(msg.Data) == heldBody:
		return aimedAnswer
	}
	return string(msg.Data)
}

// writtenLabel is the label of a message a writer of form stores.
func writtenLabel(form string) string {
	return "a message with its writer's id form " + form
}

// The lane rule over what a nats-server stores on the broker's wake lane,
// notifications.envoy.brokerwake.ses_a, and the notice lane, notifications.envoy.notice._.ses_a:
// in a test stream that carries both lanes, as ENVOY_NOTIFICATIONS does, with its age and its
// duplicate window each the delivery duplicate window (internal/bus/stream.go), beside a stream
// HELD that answers direct gets. On each lane the server stores, through its own client, three
// answers to requests aimed there at a message of HELD that carries the lane's own id form: a
// direct get's answer with its four headers, a direct get's answer sent with no_hdr, and a
// STREAM.MSG.GET envelope. Beside them the test stores a message with neither the four headers nor
// a Nats-Msg-Id, one with the other lane's id form, one with each id form of the lane's writers,
// and one key twice, the second time repeatGap after the first. Stepped through the core in stored
// order, with ses_a's one context c1 registered, each is copied to c1 only where it carries an id
// form of its lane's writer and none of the four headers, and the key published twice is stored
// once and copied once. Every vector of lane-message-id.json, as a message on its lane subject
// carrying its id and none of the four headers, is copied to c1 exactly when the vector allows it.
func TestALaneCopiesOnlyItsWritersNewMessages(t *testing.T) {
	const sid, heldStream = "ses_a", "HELD"
	// repeatGap is how long after the first publish of a key the test publishes it again: well within
	// the stream's age, and long enough that a stream whose duplicate window were shorter, a second,
	// would have forgotten the key.
	const repeatGap = 2 * time.Second
	names := map[string]string{ctxID(1): "c1"}
	brokerWake, err := native.BrokerWakeSubject(sid)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := native.NoticeSubject(contracts.NoProject, sid)
	if err != nil {
		t.Fatal(err)
	}
	lanes := []struct {
		subject, other string
		forms          []string
	}{
		{brokerWake, "notice.kept", []string{"brokerwake"}},
		{notice, "brokerwake", []string{"notice.kept", "notice.catchup"}},
	}

	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	// The stream's first sequence is 2, since the core steps ses_a's registration at 1.
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name:       bus.Stream,
		Subjects:   []string{native.BrokerWakePrefix + ">", native.NoticePrefix + ">"},
		MaxAge:     contracts.DeliveryDuplicateWindow,
		Duplicates: contracts.DeliveryDuplicateWindow,
		Storage:    natsgo.FileStorage,
		FirstSeq:   2,
	}); err != nil {
		t.Fatalf("make the test stream %s: %v", bus.Stream, err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: heldStream, Subjects: []string{"held.>"}, AllowDirect: true, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", heldStream, err)
	}
	publish := func(subject, id, body string) *natsgo.PubAck {
		t.Helper()
		msg := &natsgo.Msg{Subject: subject, Data: []byte(body)}
		if id != "" {
			msg.Header = natsgo.Header{natsgo.MsgIdHdr: {id}}
		}
		ack, err := js.PublishMsg(msg)
		if err != nil {
			t.Fatalf("store %q on %s: %v", body, subject, err)
		}
		return ack
	}
	repeatedIDs := map[string]string{}
	for i, lane := range lanes {
		heldSubject := fmt.Sprintf("held.%d", i)
		publish(heldSubject, laneMessageID(lane.forms[0]), heldBody)
		for _, request := range []struct {
			subject string
			body    []byte
		}{
			{"$JS.API.DIRECT.GET." + heldStream + "." + heldSubject, nil},
			{"$JS.API.DIRECT.GET." + heldStream + "." + heldSubject, []byte(`{"no_hdr":true}`)},
			{"$JS.API.STREAM.MSG.GET." + heldStream, []byte(`{"last_by_subj":"` + heldSubject + `"}`)},
		} {
			if err := conn.PublishRequest(request.subject, lane.subject, request.body); err != nil {
				t.Fatalf("send %s aimed at %s: %v", request.subject, lane.subject, err)
			}
		}
		publish(lane.subject, "", idless)
		publish(lane.subject, laneMessageID(lane.other), crossed)
		for _, form := range lane.forms {
			publish(lane.subject, laneMessageID(form), writtenLabel(form))
		}
		repeatedIDs[lane.subject] = laneMessageID(lane.forms[0])
		publish(lane.subject, repeatedIDs[lane.subject], repeated)
	}
	time.Sleep(repeatGap)
	for _, lane := range lanes {
		if again := publish(lane.subject, repeatedIDs[lane.subject], repeated); !again.Duplicate {
			t.Logf("the stream stored the key repeated on %s again, at %d", lane.subject, again.Sequence)
		}
	}

	messages := testwait.Until(t, "the test stream to hold every message each lane takes", func() ([]*natsgo.RawStreamMsg, bool) {
		held, err := testnats.StoredMessages(js, bus.Stream)
		if err != nil {
			return held, false
		}
		for _, lane := range lanes {
			for _, label := range []string{aimedAnswer, aimedNoHeader, aimedEnvelope} {
				if !slices.ContainsFunc(held, func(msg *natsgo.RawStreamMsg) bool { return msg.Subject == lane.subject && laneLabel(msg) == label }) {
					return held, false
				}
			}
		}
		return held, true
	})

	p := onePartition(t, protocol.Config{})
	step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA")))
	stored, copies := map[string]map[string]int{}, map[string]map[string]int{}
	for _, lane := range lanes {
		stored[lane.subject], copies[lane.subject] = map[string]int{}, map[string]int{}
	}
	for _, msg := range messages {
		label := laneLabel(msg)
		if label == aimedAnswer {
			for _, name := range directGetHeaders {
				if msg.Header.Get(name) == "" {
					t.Fatalf("the direct get's answer stored on %s carries no %s: %v", msg.Subject, name, msg.Header)
				}
			}
			if id := msg.Header.Get(natsgo.MsgIdHdr); !native.LaneMessageIDAllowed(msg.Subject, id) {
				t.Fatalf("the direct get's answer stored on %s carries Nats-Msg-Id %q, want the held message's, its lane's own form", msg.Subject, id)
			}
		}
		result := step(t, p, protocol.Source{StreamID: streamA, ControlStreamID: controlA, Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data})
		stored[msg.Subject][label]++
		copies[msg.Subject][label] += len(copiedTo(result.Writes, names))
	}
	type expected struct {
		label  string
		copies int
	}
	for _, lane := range lanes {
		want := []expected{{aimedAnswer, 0}, {aimedNoHeader, 0}, {aimedEnvelope, 0}, {idless, 0}, {crossed, 0}}
		for _, form := range lane.forms {
			want = append(want, expected{writtenLabel(form), 1})
		}
		for _, w := range want {
			if stored[lane.subject][w.label] == 0 {
				t.Errorf("on %s, the stream holds no %s", lane.subject, w.label)
			}
			if got := copies[lane.subject][w.label]; got != w.copies {
				t.Errorf("on %s, %s is copied %d times, want %d", lane.subject, w.label, got, w.copies)
			}
		}
		if n, got := stored[lane.subject][repeated], copies[lane.subject][repeated]; n != 1 || got != 1 {
			t.Errorf("on %s, %s is stored %d times and copied %d times, want once each", lane.subject, repeated, n, got)
		}
	}

	vectors := laneMessageIDVectors(t)
	p = onePartition(t, protocol.Config{})
	step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA")))
	for i, v := range vectors {
		src := source(uint64(2+i), v.LaneSubject, at(2+i))
		if v.MsgID != "" {
			src.Header = map[string][]string{native.HeaderNatsMsgID: {v.MsgID}}
		}
		var want []string
		if v.Allowed {
			want = []string{sid + "/c1"}
		}
		if got := copiedTo(step(t, p, src).Writes, names); !slices.Equal(got, want) {
			t.Errorf("the vector %q on %s is copied to %q, want %q", v.MsgID, v.LaneSubject, got, want)
		}
	}
}

// Each path of the core that copies a lane message copies it only as its lane's writer stores it:
// the step of a stored source, a moved session's backfill, and a rebuild's decision at an earlier
// position. Of a wake on the broker's lane under its writer's id form, one with the four headers
// of a direct get's answer beside that form, and a notice with no Nats-Msg-Id, each path copies
// the first alone into ses_a's context, which follows notifications.envoy.>. A step and a rebuild
// name why each of the other two is copied nowhere, with no withholding, as they name a sender
// notice they refuse.
func TestEachPathOfTheCoreCopiesALaneMessageOnlyAsItsWriterStoresIt(t *testing.T) {
	const sid = "ses_a"
	brokerWake, err := native.BrokerWakeSubject(sid)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := native.NoticeSubject(contracts.NoProject, sid)
	if err != nil {
		t.Fatal(err)
	}
	messages := func(first uint64) []protocol.Source {
		written := writtenOnLane(first, brokerWake, at(int(first)), "brokerwake")
		answered := writtenOnLane(first+1, brokerWake, at(int(first+1)), "brokerwake")
		for _, name := range directGetHeaders {
			answered.Header[name] = []string{"1"}
		}
		return []protocol.Source{written, answered, source(first+2, notice, at(int(first+2)))}
	}
	refusedNamed := func(t *testing.T, result protocol.Result, src protocol.Source) {
		t.Helper()
		if len(result.Writes) != 0 || len(result.Withheld) != 0 || result.Unreadable == nil {
			t.Errorf("%s with headers %v owes %+v, withholds %+v and names %v, want nothing but why it is copied nowhere", src.Subject, src.Header, result.Writes, result.Withheld, result.Unreadable)
		}
	}
	t.Run("step", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA"), "notifications.envoy.>"))
			for i, src := range messages(2) {
				result := step(t, p, src)
				if i == 0 {
					if got := copiedTo(result.Writes, nil); !slices.Equal(got, []string{sid + "/" + ctxID(1)}) || result.Unreadable != nil {
						t.Errorf("the writer's wake is copied to %q and named %v, want a copy in ses_a's context", got, result.Unreadable)
					}
					continue
				}
				refusedNamed(t, result, src)
			}
		})
	})
	t.Run("backfill", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			step(t, p, source(1, "notifications.team.start", at(1)))
			transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: 10}
			step(t, p, newContext(t, sid, ctxID(1), scope("INFRA")).registerAt(20, at(20), &transfer, "notifications.envoy.>"))
			result, err := p.Resume(protocol.Read{Sources: messages(11), FirstSeq: 1})
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			var copied []uint64
			for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
				copied = append(copied, w.Source.Seq)
			}
			if !slices.Equal(copied, []uint64{11}) {
				t.Errorf("the backfill copies %v, want the writer's wake at 11 alone", copied)
			}
		})
	})
	t.Run("rebuild", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			step(t, p, registration(t, 1, sid, ctxID(1), scope("INFRA"), "notifications.envoy.>"))
			step(t, p, source(9, "notifications.team.later", at(9)))
			for i, src := range messages(5) {
				result, err := p.DecideAt(src, nil)
				if err != nil {
					t.Fatalf("DecideAt(%d): %v", src.Seq, err)
				}
				if i == 0 {
					if got := copiedTo(result.Writes, nil); !slices.Equal(got, []string{sid + "/" + ctxID(1)}) || result.Unreadable != nil {
						t.Errorf("a rebuild of the writer's wake copies it to %q and names %v, want a copy in ses_a's context", got, result.Unreadable)
					}
					continue
				}
				refusedNamed(t, result, src)
			}
		})
	})
}
