package topology_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func (s *sentRequests) updates() []string {
	return slices.DeleteFunc(slices.Clone(s.subjects), func(subject string) bool { return !strings.HasPrefix(subject, "$JS.API.STREAM.UPDATE.") })
}

func (s *single) requireLimit(t *testing.T, stream string, want int64) {
	t.Helper()
	if config, _ := s.streamConfig(t, stream); config.MaxBytes != want {
		t.Fatalf("stream %s holds a byte limit of %d, want %d", stream, config.MaxBytes, want)
	}
}

// Under LowerEmpty a stream that holds no message takes its row's smaller byte limit where the row allows
// it. One message keeps the larger limit, and so does a row that does not allow the smaller one, however
// empty its stream is. Check returns as owed what Apply leaves, and no more.
func TestApplyLowersTheByteLimitOfAnEmptyStreamWhoseRowAllowsIt(t *testing.T) {
	t.Parallel()
	const held, declared = 8 << 20, 4 << 20
	for _, hub := range []struct{ name, config string }{
		{"a hub without accounts", ""},
		{"a hub with accounts", "accounts { ENVOY { jetstream: enabled, users: [ { user: envoy, password: envoy } ] } }\nno_auth_user: envoy\n"},
	} {
		for _, row := range []struct {
			name       string
			messages   int
			lowerEmpty bool
			limit      int64
		}{
			{"no message", 0, true, declared},
			{"one message", 1, true, held},
			{"no message, and a caller that lowers none", 0, false, held},
		} {
			t.Run(hub.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				s := startConfigured(t, 64<<20, hub.config)
				allowed, other := plainRow("ALLOWED", declared), plainRow("OTHER", declared)
				allowed.LowersWhenEmpty = true
				stores := []topology.Store{allowed, other}
				for _, store := range stores {
					made := store.Config()
					made.MaxBytes = held
					s.make(t, made)
				}
				s.fill(t, "ALLOWED", row.messages)
				options := reconcile.Options{MakeMissing: true, LowerEmpty: row.lowerEmpty}
				wantOwed := map[changeKey]reconcile.Owing{{"OTHER", "", "max_bytes"}: reconcile.OwedSmaller}
				var wantUpdates []string
				if row.limit == held {
					wantOwed[changeKey{"ALLOWED", "", "max_bytes"}] = reconcile.OwedSmaller
				} else {
					wantUpdates = []string{"$JS.API.STREAM.UPDATE.ALLOWED"}
				}

				differences, err := reconcile.Check(testwait.Context(t), s.api, stores, options)
				checked := map[changeKey]reconcile.Owing{}
				for _, difference := range differences {
					if difference.Owing != 0 {
						checked[changeKey{difference.Stream, difference.Consumer, difference.Field}] = difference.Owing
					}
				}
				if err != nil || len(differences) != 2 || !maps.Equal(checked, wantOwed) {
					t.Fatalf("check returned %v (%v), want both limits and %v owed", differences, err, wantOwed)
				}

				sent := &sentRequests{Requester: s.api}
				changes, err := reconcile.Apply(testwait.Context(t), sent, stores, options)
				if err != nil || !slices.Equal(changeKeys(changes), []changeKey{{"ALLOWED", "", "max_bytes"}, {"OTHER", "", "max_bytes"}}) || !maps.Equal(owings(changes), wantOwed) {
					t.Fatalf("apply returned %v (%v), want both limits and %v owed", changes, err, wantOwed)
				}
				for _, change := range changes {
					if change.From != fmt.Sprint(held) || change.To != fmt.Sprint(declared) {
						t.Fatalf("apply names %s from %s to %s, want %d to %d", change.Stream, change.From, change.To, held, declared)
					}
				}
				if updates := sent.updates(); !slices.Equal(updates, wantUpdates) {
					t.Fatalf("apply sent the updates %v, want %v", updates, wantUpdates)
				}
				s.requireLimit(t, "ALLOWED", row.limit)
				s.requireLimit(t, "OTHER", held)
				if state := s.state(t, "ALLOWED"); state.Msgs != uint64(row.messages) {
					t.Fatalf("after the apply ALLOWED holds %d messages, want %d", state.Msgs, row.messages)
				}
			})
		}
	}
}

// A member that is behind answers that the stream is empty while the stream's leader holds a message.
func TestApplyLowersNoLimitOnTheWordOfAnotherMemberThanTheLeader(t *testing.T) {
	t.Parallel()
	s := startServer(t, 64<<20)
	row := plainRow("ALLOWED", 4<<20)
	row.LowersWhenEmpty = true
	made := row.Config()
	made.MaxBytes = 8 << 20
	s.make(t, made)
	s.fill(t, "ALLOWED", 1)
	behind := true
	sent := &sentRequests{Requester: requestFunc(func(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
		reply, err := s.api.RequestWithContext(ctx, subject, data)
		if err != nil || !behind || subject != "$JS.API.STREAM.INFO.ALLOWED" {
			return reply, err
		}
		behind = false
		return changedAnswer(t, subject, reply, func(_ *testing.T, answer map[string]any) {
			answer["cluster"] = map[string]any{"leader": "other", "replicas": []any{map[string]any{"name": "other"}}}
			state := answer["state"].(map[string]any)
			state["messages"], state["bytes"] = 0, 0
		})
	})}
	options := reconcile.Options{LowerEmpty: true}
	changes, err := reconcile.Apply(testwait.Context(t), sent, []topology.Store{row}, options)
	if !reconcile.IsMomentary(err) || len(changes) > 0 {
		t.Fatalf("on the word of a member that is behind, apply returned %v (%v), want no change and an error that asks for another run", changes, err)
	}
	changes, err = reconcile.Apply(testwait.Context(t), sent, []topology.Store{row}, options)
	if want := map[changeKey]reconcile.Owing{{"ALLOWED", "", "max_bytes"}: reconcile.OwedSmaller}; err != nil || !maps.Equal(owings(changes), want) {
		t.Fatalf("on the leader's word, apply returned %v (%v), want %v owed", changes, err, want)
	}
	if updates := sent.updates(); len(updates) > 0 {
		t.Fatalf("apply sent the updates %v, want none", updates)
	}
	s.requireLimit(t, "ALLOWED", made.MaxBytes)
}

// LowerEmpty is for two finite limits. A stream without a limit keeps the rule of a first one, and a row
// without a limit leaves the stream's.
func TestApplyLowersNoEmptyStreamWithoutTwoFiniteLimits(t *testing.T) {
	t.Parallel()
	const limit = 4 << 20
	for _, row := range []struct {
		name           string
		held, declared int64
		refused        []changeKey
	}{
		{"the stream has no limit", -1, limit, []changeKey{{"ALLOWED", "", "max_bytes"}}},
		{"the row has no limit", limit, 0, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 64<<20)
			store := plainRow("ALLOWED", row.declared)
			store.LowersWhenEmpty = true
			store.Stream.Discard = nats.DiscardOld
			made := store.Config()
			made.MaxBytes = row.held
			s.make(t, made)
			sent := &sentRequests{Requester: s.api}
			changes, err := reconcile.Apply(testwait.Context(t), sent, []topology.Store{store}, reconcile.Options{MakeMissing: true, LowerEmpty: true})
			got := findingsOf(err)
			if len(changes) > 0 || !slices.Equal(differenceKeys(got.refused), row.refused) || len(got.rooms)+len(got.missing)+len(got.other) > 0 {
				t.Fatalf("apply returned %v (%v), want no change and %v refused", changes, err, row.refused)
			}
			if updates := sent.updates(); len(updates) > 0 {
				t.Fatalf("apply sent the updates %v, want none", updates)
			}
			s.requireLimit(t, "ALLOWED", row.held)
		})
	}
}

// raiseRoom is a file-store limit that holds both streams as raiseBesideLowering has them held and as its
// rows declare them, and not the raised one beside the other before its limit is lower.
const raiseRoom = 64 << 20

// raiseBesideLowering is the table, the raise first, and the two streams as the hub holds them.
func raiseBesideLowering(replicas int) (stores []topology.Store, held []nats.StreamConfig) {
	raised, lowered := plainRow("RAISED", 40<<20), plainRow("LOWERED", 8<<20)
	lowered.LowersWhenEmpty = true
	stores = []topology.Store{raised, lowered}
	for i, limit := range []int64{24 << 20, 32 << 20} {
		stores[i].Stream.Replicas = replicas
		config := stores[i].Config()
		config.MaxBytes = limit
		held = append(held, config)
	}
	return stores, held
}

func raiseAndLowering() []reconcile.Change {
	return []reconcile.Change{
		{Stream: "RAISED", Field: "max_bytes", From: fmt.Sprint(24 << 20), To: fmt.Sprint(40 << 20)},
		{Stream: "LOWERED", Field: "max_bytes", From: fmt.Sprint(32 << 20), To: fmt.Sprint(8 << 20)},
	}
}

// requireRaiseAloneRefused applies the raise without the lowering, which the hub refuses. No limit was
// lowered, so Apply sends it once.
func requireRaiseAloneRefused(t *testing.T, conn reconcile.Requester, stores []topology.Store) {
	t.Helper()
	sent := &sentRequests{Requester: conn}
	_, err := reconcile.Apply(testwait.Context(t), sent, stores[:1], reconcile.Options{MakeMissing: true, LowerEmpty: true})
	if got := findingsOf(err); !slices.Equal(got.rooms, []string{"RAISED"}) || len(got.refused)+len(got.missing)+len(got.other) > 0 {
		t.Fatalf("an apply of the raise alone returned %v, want it refused for want of room", err)
	}
	if updates := sent.updates(); !slices.Equal(updates, []string{"$JS.API.STREAM.UPDATE.RAISED"}) {
		t.Fatalf("an apply of the raise alone sent the updates %v, want the raise once", updates)
	}
}

func requireLoweredAndRaised(t *testing.T, conn reconcile.Requester, stores []topology.Store) {
	t.Helper()
	options := reconcile.Options{MakeMissing: true, LowerEmpty: true}
	changes, err := reconcile.Apply(testwait.Context(t), conn, stores, options)
	if want := raiseAndLowering(); err != nil || !slices.Equal(changes, want) {
		t.Fatalf("apply returned %v (%v), want %v", changes, err, want)
	}
	if differences, err := reconcile.Check(testwait.Context(t), conn, stores, options); err != nil || len(differences) > 0 {
		t.Fatalf("after the apply check returned %v (%v), want both limits at their rows", differences, err)
	}
}

// Apply lowers an empty stream before it raises another, wherever the table has the two, and returns the
// changes in the table's order. An apply that goes by the table's order leaves the raise refused.
func TestApplyLowersAnEmptyStreamBeforeItRaisesAnother(t *testing.T) {
	t.Parallel()
	s := startServer(t, raiseRoom)
	stores, held := raiseBesideLowering(1)
	for _, config := range held {
		s.make(t, config)
	}
	requireRaiseAloneRefused(t, s.api, stores)
	requireLoweredAndRaised(t, s.api, stores)
}

// startRaiseHub is a hub of three that holds the two streams at three copies, the lowered one led by
// another member than the metadata leader: that member can answer the lowering first.
func startRaiseHub(t *testing.T) (h *hub, stores []topology.Store, metaLeader int) {
	t.Helper()
	h = hubOn(t, testnats.FileStoreLimit(raiseRoom).StartCluster(t, 3))
	stores, held := raiseBesideLowering(3)
	for _, config := range held {
		h.cluster.CreateStream(t, config)
	}
	metaLeader = h.cluster.MetaLeader()
	if metaLeader < 0 {
		t.Fatal("no member of the ready cluster leads its metadata group")
	}
	h.cluster.MoveStreamLeader(t, "LOWERED", (metaLeader+1)%len(h.cluster.Servers))
	h.cluster.AwaitMetaApplied(t)
	return h, stores, metaLeader
}

func TestApplyLowersAnEmptyStreamBeforeItRaisesAnotherOnAHubOfThree(t *testing.T) {
	t.Parallel()
	h, stores, _ := startRaiseHub(t)
	const rounds = 10
	for range rounds {
		requireRaiseAloneRefused(t, h.api, stores)
		requireLoweredAndRaised(t, h.api, stores)
		_, held := raiseBesideLowering(3)
		for _, config := range held {
			h.updateStream(t, config.Name, func(c *nats.StreamConfig) { c.MaxBytes = config.MaxBytes })
			h.cluster.AwaitMetaApplied(t)
		}
	}
}

// Where the hub has no room for the raise even after the lowering, Apply returns the refusal once RoomWait
// has passed.
func TestApplyEndsItsWaitForTheRoomOfALoweredLimit(t *testing.T) {
	t.Parallel()
	s := startServer(t, raiseRoom)
	stores, held := raiseBesideLowering(1)
	for _, config := range held {
		s.make(t, config)
	}
	info := func(stream string) *nats.Msg {
		t.Helper()
		reply, err := s.api.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
		if err != nil {
			t.Fatalf("read stream %s: %v", stream, err)
		}
		return reply
	}
	answers := map[string]*nats.Msg{"$JS.API.STREAM.INFO.RAISED": info("RAISED"), "$JS.API.STREAM.INFO.LOWERED": info("LOWERED")}
	config := held[1]
	config.MaxBytes = stores[1].Config().MaxBytes
	if _, err := s.admin.UpdateStream(&config, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("lower the limit of LOWERED: %v", err)
	}
	lowered := info("LOWERED")

	synctest.Test(t, func(t *testing.T) {
		raises := 0
		conn := requestFunc(func(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
			switch subject {
			case "$JS.API.STREAM.UPDATE.LOWERED":
				answers["$JS.API.STREAM.INFO.LOWERED"] = lowered
				return lowered, nil
			case "$JS.API.STREAM.UPDATE.RAISED":
				raises++
				return &nats.Msg{Data: []byte(`{"error":{"code":500,"err_code":10047,"description":"insufficient storage resources available"}}`)}, nil
			}
			return answers[subject], nil
		})
		start := time.Now()
		changes, err := reconcile.Apply(t.Context(), conn, stores, reconcile.Options{MakeMissing: true, LowerEmpty: true})
		got := findingsOf(err)
		if !slices.Equal(got.rooms, []string{"RAISED"}) || len(got.refused)+len(got.missing)+len(got.other) > 0 || !slices.Equal(changes, raiseAndLowering()[1:]) {
			t.Fatalf("apply returned %v (%v), want the limit lowered and the raise refused for want of room", changes, err)
		}
		if waited := time.Since(start); waited != reconcile.RoomWait || raises < 2 {
			t.Fatalf("apply sent the raise %d times in %s, want it sent again for %s", raises, waited, reconcile.RoomWait)
		}
	})
}

// The hub applies the lowering and answers that it is unavailable. The next run finds the limit lower, sends no
// update of that stream, and still sends the raise again.
func TestApplySendsARaiseAgainAfterARunWhoseLoweringWasUnanswered(t *testing.T) {
	t.Parallel()
	s := startServer(t, raiseRoom)
	stores, held := raiseBesideLowering(1)
	for _, config := range held {
		s.make(t, config)
	}
	const lowering, raise = "$JS.API.STREAM.UPDATE.LOWERED", "$JS.API.STREAM.UPDATE.RAISED"
	answered := map[string]bool{}
	sent := &sentRequests{Requester: requestFunc(func(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
		first := !answered[subject]
		answered[subject] = true
		if first && subject == raise {
			return &nats.Msg{Data: []byte(`{"error":{"code":500,"err_code":10047,"description":"insufficient storage resources available"}}`)}, nil
		}
		reply, err := s.api.RequestWithContext(ctx, subject, data)
		if first && subject == lowering && err == nil {
			return &nats.Msg{Data: []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)}, nil
		}
		return reply, err
	})}
	options := reconcile.Options{MakeMissing: true, LowerEmpty: true, Lowered: new(bool)}
	changes, err := reconcile.Apply(testwait.Context(t), sent, stores, options)
	if !reconcile.IsMomentary(err) || len(changes) > 0 {
		t.Fatalf("the run whose lowering was unanswered returned %v (%v), want no change and that answer", changes, err)
	}
	s.requireLimit(t, "LOWERED", stores[1].Config().MaxBytes)
	changes, err = reconcile.Apply(testwait.Context(t), sent, stores, options)
	if want := raiseAndLowering()[:1]; err != nil || !slices.Equal(changes, want) {
		t.Fatalf("the next run returned %v (%v), want %v", changes, err, want)
	}
	if updates, want := sent.updates(), []string{lowering, raise, raise}; !slices.Equal(updates, want) {
		t.Fatalf("the two runs sent the updates %v, want %v", updates, want)
	}
}
