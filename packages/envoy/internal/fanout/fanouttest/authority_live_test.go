//go:build natslive

package fanouttest_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// viewed is what the heads view decided of a context's first head: the record its head-record
// adapter read, the state the head put in force over an unknown context, and whether it applied.
type viewed struct {
	src     protocol.Source
	rec     *protocol.ContextRecord
	state   protocol.ContextState
	applied bool
	err     error
}

// authorityWorld is a rig with envoy_context_records and its source, fan-out's proxied connection,
// and the heads view on it: the head-record adapter of epoch 1 over the leader reads.
type authorityWorld struct {
	ops     fanouttest.Operators
	proxy   *testnats.Proxy
	client  *bus.Client
	adapter *store.HeadRecords
}

func startAuthorityWorld(t *testing.T) *authorityWorld {
	t.Helper()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	fanouttest.ContextHeads(t, ops)
	conn, proxy := rig.ConnectFanout(t, 1)
	client := &bus.Client{Conn: conn}
	return &authorityWorld{ops: ops, proxy: proxy, client: client, adapter: store.NewHeadRecords(store.LeaderBucket{Client: client}, 1)}
}

// view applies the first head of sid's context ctx that lands in ENVOY_NOTIFICATIONS, as the heads
// view does for a context it has no state of, and sends what it decided.
func (w *authorityWorld) view(ctx context.Context, sid, cid string) <-chan viewed {
	out := make(chan viewed, 1)
	go func() {
		subject, err := native.ContextSubject(sid, cid)
		if err != nil {
			out <- viewed{err: err}
			return
		}
		for {
			msg, err := w.ops.Leader(bus.Stream).NextBySubject(ctx, bus.Stream, subject, 0)
			switch {
			case errors.Is(err, bus.ErrNoMessage):
				select {
				case <-ctx.Done():
					out <- viewed{err: ctx.Err()}
					return
				case <-time.After(50 * time.Millisecond):
				}
				continue
			case err != nil:
				out <- viewed{err: err}
				return
			}
			src := protocol.Source{Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data}
			rec, err := w.adapter.Record(ctx, src, nil)
			if err != nil || rec == nil {
				out <- viewed{src: src, err: errors.Join(err, errors.New("the adapter read no record"))}
				return
			}
			state, applied := protocol.ApplyHead(protocol.ContextState{}, false, *rec, src.Seq)
			out <- viewed{src: src, rec: rec, state: state, applied: applied}
			return
		}
	}()
	return out
}

// undecoded is UndecodedAuthorityHead of kind for sid under auth, with the view applying its head,
// and what the view decided.
func (w *authorityWorld) undecoded(t *testing.T, sid string, kind fanouttest.AuthorityKind, auth native.ContextAuthority) (protocol.ContextKey, func(), viewed) {
	t.Helper()
	cid, err := native.ContextID(sid, auth)
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	decided := w.view(testnats.Context(t), sid, cid)
	key, release := fanouttest.UndecodedAuthorityHead(t, w.ops, w.proxy, sid, kind, auth)
	var v viewed
	select {
	case v = <-decided:
	case <-testnats.Context(t).Done():
		t.Fatalf("the view applied no head of %s", sid)
	}
	if v.err != nil {
		t.Fatalf("the view of the %s head of %s: %v", kind, sid, v.err)
	}
	if key != (protocol.ContextKey{Session: sid, Context: cid}) {
		t.Fatalf("the fixture named %+v, want %s/%s", key, sid, cid)
	}
	return key, release, v
}

// parts reads every authority part of key, n of them, through LeaderBucket.Value at revision.
func (w *authorityWorld) parts(t *testing.T, key protocol.ContextKey, n, revision uint64) [][]byte {
	t.Helper()
	var values [][]byte
	for i := range n {
		part, err := native.ContextAuthorityKey(key.Session, key.Context, i)
		if err != nil {
			t.Fatalf("the authority key %d: %v", i, err)
		}
		value, ok, err := store.LeaderBucket{Client: w.client}.Value(testnats.Context(t), part, revision)
		if err != nil || !ok {
			t.Fatalf("read %s: %v, %v", part, ok, err)
		}
		values = append(values, value)
	}
	return values
}

// The heads view holds each authority kind's first head, a loss mark, unknown with no scope; and
// each reads through store.LeaderBucket.Value as its state: Unanswered gets no answer until its
// release and then the parts that name auth's owner and binding, Undecodable a value that fails the
// decode, and FencedAbsent no value and no error.
func TestEachAuthorityKindReadsAsItsState(t *testing.T) {
	t.Parallel()
	w := startAuthorityWorld(t)
	auth := native.NewContextAuthority(native.ProjectScopePerson, false, []string{"INFRA"}, "theorem-session", 4)
	for _, kind := range []fanouttest.AuthorityKind{fanouttest.FencedAbsent, fanouttest.Undecodable, fanouttest.Unanswered} {
		sid := "ses_authority_" + map[fanouttest.AuthorityKind]string{fanouttest.FencedAbsent: "absent", fanouttest.Undecodable: "undecodable", fanouttest.Unanswered: "unanswered"}[kind]
		key, release, v := w.undecoded(t, sid, kind, auth)
		if !v.applied || v.state.Status != protocol.StatusLost || v.rec.Scope != nil || v.state.Scope.Scope != "" || v.state.Parts == 0 {
			t.Fatalf("the view holds the %s head as %+v, applied %t, read scope %v; want it lost and in force with no scope", kind, v.state, v.applied, v.rec.Scope)
		}
		first, err := native.ContextAuthorityKey(key.Session, key.Context, 0)
		if err != nil {
			t.Fatalf("the first authority key: %v", err)
		}
		bucket := store.LeaderBucket{Client: w.client}
		switch kind {
		case fanouttest.FencedAbsent:
			if value, ok, err := bucket.Value(testnats.Context(t), first, v.rec.Revision); ok || err != nil {
				t.Fatalf("the %s part reads %q, %t, %v; want absent with no error", kind, value, ok, err)
			}
		case fanouttest.Undecodable:
			values := w.parts(t, key, v.state.Parts, v.rec.Revision)
			if _, err := listenerwire.DecodeCatchupAuthorityParts(key.Session, key.Context, values); err == nil {
				t.Fatalf("the %s parts decode", kind)
			}
		case fanouttest.Unanswered:
			type read struct {
				value []byte
				ok    bool
				err   error
			}
			answered := make(chan read, 1)
			go func() {
				value, ok, err := bucket.Value(testnats.Context(t), first, v.rec.Revision)
				answered <- read{value, ok, err}
			}()
			select {
			case got := <-answered:
				t.Fatalf("the %s part answered %q, %t, %v before its release", kind, got.value, got.ok, got.err)
			case <-time.After(time.Second):
			}
			release()
			got := <-answered
			want, err := listenerwire.EncodeCatchupAuthorityParts(key.Session, auth)
			if err != nil {
				t.Fatalf("encode auth's parts: %v", err)
			}
			if got.err != nil || !got.ok || !bytes.Equal(got.value, want[0]) {
				t.Fatalf("the %s part answered %q, %t, %v once released; want auth's first part", kind, got.value, got.ok, got.err)
			}
			values := w.parts(t, key, uint64(len(want)), v.rec.Revision)
			decoded, err := listenerwire.DecodeCatchupAuthorityParts(key.Session, key.Context, values)
			if err != nil || decoded.Owner() != auth.Owner() || decoded.BindingGeneration() != auth.BindingGeneration() {
				t.Fatalf("the %s parts decode to %+v, %v; want auth's owner and binding", kind, decoded, err)
			}
		}
		release()
	}
}

// An undecoded authority head is live in the heads view, which applied it with no decode, and its
// head key reads at envoy_context_records' leader; BlockAuthorityPart then holds the context's part
// reads, never its head get, until its release.
func TestUndecodedAuthorityHeadIsHeldWithoutADecode(t *testing.T) {
	t.Parallel()
	w := startAuthorityWorld(t)
	const sid = "ses_held_undecoded"
	auth := native.NewContextAuthority(native.ProjectScopePerson, false, []string{"INFRA"}, "theorem-session", 2)
	key, release, v := w.undecoded(t, sid, fanouttest.Undecodable, auth)
	defer release()
	if !v.applied || v.state.Status != protocol.StatusLost || v.state.Scope.Scope != "" {
		t.Fatalf("the view holds the undecoded head as %+v, applied %t; want it live, lost, with no scope", v.state, v.applied)
	}
	head, err := native.ContextHeadKeySubject(key.Session, key.Context)
	if err != nil {
		t.Fatalf("the head key: %v", err)
	}
	if msg, err := w.client.LastBySubject(testnats.Context(t), store.ContextRecordsStream, head); err != nil || msg.Sequence != v.rec.Revision {
		t.Fatalf("the head key reads at %d, %v; want the head at revision %d", msg.Sequence, err, v.rec.Revision)
	}
	unblock := fanouttest.BlockAuthorityPart(t, w.proxy, key)
	first, err := native.ContextAuthorityKey(key.Session, key.Context, 0)
	if err != nil {
		t.Fatalf("the first authority key: %v", err)
	}
	answered := make(chan error, 1)
	go func() {
		_, _, err := store.LeaderBucket{Client: w.client}.Value(testnats.Context(t), first, v.rec.Revision)
		answered <- err
	}()
	if msg, err := w.client.LastBySubject(testnats.Context(t), store.ContextRecordsStream, head); err != nil || msg.Sequence != v.rec.Revision {
		t.Fatalf("the head key reads at %d, %v while the parts are blocked; want the head at revision %d", msg.Sequence, err, v.rec.Revision)
	}
	select {
	case err := <-answered:
		t.Fatalf("a blocked part read answered %v", err)
	case <-time.After(time.Second):
	}
	unblock()
	if err := <-answered; err != nil {
		t.Fatalf("the part read once unblocked: %v", err)
	}
}
