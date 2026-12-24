//go:build natslive

package fanouttest

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// AuthorityKind is how a context's authority parts read to the mark path once its first head, a
// loss mark, is live in the heads view.
type AuthorityKind int

const (
	// Unanswered holds parts that name the authority, stored after the view applied the head, whose
	// read on the mark path at the leader gets no answer until released (H2).
	Unanswered AuthorityKind = iota
	// Undecodable holds parts whose bytes fail the decode against the context id (H4).
	Undecodable
	// FencedAbsent holds no part: the read finds each absent under the leader's fence (H3).
	FencedAbsent
)

func (k AuthorityKind) String() string {
	return [...]string{"unanswered", "undecodable", "fenced absent"}[k]
}

// undecodablePart is the bytes of an Undecodable part, which no authority part decodes from.
const undecodablePart = "not an authority part"

// UndecodedAuthorityHead writes, as the operator of envoy_context_records' account, the context of
// session sid that auth names a live loss-mark head that is the first head the heads view applies
// for it: a head that copies nothing and needs no part (store.HeadRecords.Record), which the view
// holds unknown with no decode (protocol.ApplyHead's lost branch over an unknown context) while its
// head key stays readable. The test has made the bucket and its source (ContextHeads), and runs the
// view behind proxy, fan-out's proxy. Before the head it writes, for Undecodable, every part as
// bytes that fail listenerwire.DecodeCatchupAuthorityParts against the context id, and for
// FencedAbsent and Unanswered no part. For Unanswered, once the view has read the head's first part
// through proxy, it stores the parts auth encodes (listenerwire.EncodeCatchupAuthorityParts), each
// key's first write and no commit head, as a re-registration's first step does, then withholds the
// mark path's read of the first part at the leader (the first request of store.LeaderBucket.Value),
// never a head get, until release; for the two void kinds release does nothing. It returns the
// context's key once the head has landed in ENVOY_NOTIFICATIONS.
func UndecodedAuthorityHead(t testing.TB, ops Operators, proxy *testnats.Proxy, sid string, kind AuthorityKind, auth native.ContextAuthority) (protocol.ContextKey, func()) {
	t.Helper()
	ctx, err := native.ContextID(sid, auth)
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, auth)
	if err != nil {
		t.Fatalf("the authority parts of %s/%s: %v", sid, ctx, err)
	}
	h := openHeads(t, ops)
	c := &HeadContext{h: h, SID: sid, Ctx: ctx, parts: uint64(len(parts))}
	first, err := native.ContextAuthorityKey(sid, ctx, 0)
	if err != nil {
		t.Fatalf("the first authority key of %s/%s: %v", sid, ctx, err)
	}
	read := authorityPartRead(first + `"`)
	var viewRead *testnats.RecordedAnswers
	switch kind {
	case Undecodable:
		for n := range parts {
			key, err := native.ContextAuthorityKey(sid, ctx, uint64(n))
			if err != nil {
				t.Fatalf("the authority key %d of %s/%s: %v", n, sid, ctx, err)
			}
			h.put(key, []byte(undecodablePart))
		}
	case Unanswered:
		viewRead = proxy.RecordAnswers(read.subject, read.contains)
	}
	change := changeID(t)
	identity := listenerwire.CatchupHeadIdentity{Origin: h.origin}
	c.Write(listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: change, Identity: identity, Accepted: []string{},
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: h.mailboxes, ContextWatermark: native.ContextWatermark{At: time.Now().UTC()}},
		},
		Follows: []string{},
		Change:  listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}},
		Parts:   uint64(len(parts)),
		Lost:    listenerwire.CatchupLostKept,
	})
	key := protocol.ContextKey{Session: sid, Context: ctx}
	if kind != Unanswered {
		return key, func() {}
	}
	testwait.Until(t, "the view behind the proxy to read "+first+" for the head", func() (int, bool) {
		n := len(viewRead.Answers())
		return n, n > 0
	})
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, ctx, uint64(n))
		if err != nil {
			t.Fatalf("the authority key %d of %s/%s: %v", n, sid, ctx, err)
		}
		if _, err := h.kv.Create(testnats.Context(t), key, part); err != nil {
			t.Fatalf("store %s as its key's first write: %v", key, err)
		}
	}
	held := proxy.Withhold(read.subject, read.contains)
	return key, held.Release
}

// BlockAuthorityPart has proxy withhold each read of the authority parts of the context key at
// envoy_context_records' leader, as NoMessageForKey matches a key's read, never its head get, until
// release.
func BlockAuthorityPart(t testing.TB, proxy *testnats.Proxy, key protocol.ContextKey) func() {
	t.Helper()
	first, err := native.ContextAuthorityKey(key.Session, key.Context, 0)
	if err != nil {
		t.Fatalf("the first authority key of %s/%s: %v", key.Session, key.Context, err)
	}
	read := authorityPartRead(first[:len(first)-len("0")])
	return proxy.Withhold(read.subject, read.contains).Release
}

// partRead is the request of a key's read at the leader of envoy_context_records' stream, the
// stream message get of its subject: its subject, and what its body holds.
type partRead struct {
	subject, contains string
}

// authorityPartRead is the read of each key whose subject's JSON text begins with prefix: a key
// with its closing quote, or the keys a dot-ended prefix begins.
func authorityPartRead(prefix string) partRead {
	return partRead{subject: "$JS.API.STREAM.MSG.GET." + store.ContextRecordsStream, contains: `"last_by_subj":"$KV.` + native.ContextRecordsBucket + `.` + prefix}
}

// openHeads is a writer of heads into the envoy_context_records the test made with its source
// (ContextHeads), as the operator of the bucket's account, attaching no source of its own.
func openHeads(t testing.TB, ops Operators) *Heads {
	t.Helper()
	ctx := testnats.Context(t)
	account := ops.placement.Of(store.ContextRecordsStream)
	records := ops.AccountJetStream(account)
	kv, err := records.KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s in %s: %v", native.ContextRecordsBucket, account, err)
	}
	identity := func(stream string, read func() (string, error)) string {
		id, err := read()
		if err != nil || id == "" {
			t.Fatalf("read %s's identity: %q, %v", stream, id, err)
		}
		return id
	}
	origin := identity(store.ContextRecordsStream, func() (string, error) {
		s, err := records.Stream(ctx, store.ContextRecordsStream)
		if err != nil {
			return "", err
		}
		return s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey], nil
	})
	notifications := identity(bus.Stream, func() (string, error) {
		s, err := ops.JetStream(bus.Stream).Stream(ctx, bus.Stream)
		if err != nil {
			return "", err
		}
		return s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey], nil
	})
	mailboxes := identity(native.MailboxStream, func() (string, error) {
		s, err := ops.JetStream(native.MailboxStream).Stream(ctx, native.MailboxStream)
		if err != nil {
			return "", err
		}
		return s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey], nil
	})
	sum := sha256.Sum256([]byte(notifications))
	return &Heads{t: t, kv: kv, records: &bus.Client{Conn: ops.AccountConn(account)}, notifications: &bus.Client{Conn: ops.Conn(bus.Stream)},
		stream: hex.EncodeToString(sum[:]), origin: origin, mailboxes: mailboxes}
}
