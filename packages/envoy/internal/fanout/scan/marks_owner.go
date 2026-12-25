package scan

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The mark's owner read. It only reads: every rule over what it reads is marks.ApplyMark's, through
// marks.Heads. The heads view, the core's context states as the mark step took them, names the
// candidate contexts and their accepted revisions; the read checks each candidate's raw stored head
// at envoy_context_records' leader (readStoredContextHead): wire-retired is no live head, even with
// a loss mark, and wire-registered is one whatever forwarding says. Where no candidate is live it
// confirms that at the leader by a listing of the session's head keys, fenced by its sequence, and
// a read of each key it lists. A read that fails is HeadsUnknown, never a confirmed absence.

// headCandidate is a context of the mark's session that the heads view holds: its key, the status
// of its head in force, the revision of the newest head read, and its verified decode where the
// view holds one.
type headCandidate struct {
	key       protocol.ContextKey
	status    listenerwire.FanoutContextStatus
	revision  uint64
	authority *native.ContextAuthority
}

// candidates are sid's contexts that state holds, each with its head in force registered or lost.
func candidates(state protocol.State, sid string) []headCandidate {
	var out []headCandidate
	for key, st := range state.Contexts {
		if key.Session != sid || st.Status != listenerwire.FanoutContextStatusRegistered && st.Status != protocol.StatusLost {
			continue
		}
		out = append(out, headCandidate{key: key, status: st.Status, revision: st.Revision, authority: st.Scope.Authority})
	}
	return out
}

// readHeads reads sid's live heads among cs at the leader, with HeadsAt the identity and last
// sequence of envoy_context_records it read them under. With readParts it reads the authority parts
// of each live head with no verified decode; otherwise such a head is Unanswered, so a decision
// that needs no authority makes no part read.
func (l *marksLoop) readHeads(ctx context.Context, sid string, cs []headCandidate, readParts bool) (marks.Heads, native.MarkPosition) {
	status, err := l.p.client.StreamStatus(ctx, store.ContextRecordsStream, "")
	if err != nil || status.ID == "" {
		return marks.HeadsUnknown{}, native.MarkPosition{}
	}
	at := native.MarkPosition{StreamID: status.ID, Seq: status.LastSequence}
	var live []marks.Authority
	for _, c := range cs {
		head, ok, err := l.readStoredContextHead(ctx, c.key, c.revision)
		switch {
		case err != nil:
			return marks.HeadsUnknown{}, at
		case !ok || marks.HeadLifeOf(head) != marks.Live:
			continue
		}
		live = append(live, l.authority(ctx, c, head.Parts, readParts))
	}
	if len(live) > 0 {
		return marks.Authorities{Live: live}, at
	}
	return l.confirmNoLiveHead(ctx, sid, status.ID, at)
}

// confirmNoLiveHead lists sid's head keys at the leader of envoy_context_records under identity and
// reads each it lists: NoLiveHeadConfirmed where none is live, HeadsUnknown where a read does not
// answer or one is live, which the heads view lacks. The listing is fenced: under the identity of
// the last listing, one below that listing's sequence answers HeadsUnknown, and a new identity drops
// the fence.
func (l *marksLoop) confirmNoLiveHead(ctx context.Context, sid, identity string, at native.MarkPosition) (marks.Heads, native.MarkPosition) {
	l.mu.Lock()
	if l.fence.StreamID != identity {
		l.fence = native.MarkPosition{StreamID: identity}
	}
	fence := l.fence.Seq
	l.mu.Unlock()
	if at.Seq < fence {
		return marks.HeadsUnknown{}, at
	}
	prefix := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "." + sid + "."
	listing, err := l.p.client.ListSubjects(ctx, store.ContextRecordsStream, prefix+"*")
	if err != nil || listing.LastSeq < fence {
		return marks.HeadsUnknown{}, at
	}
	for subject, count := range listing.Subjects {
		if count == 0 {
			continue
		}
		head, ok, err := l.readStoredContextHead(ctx, protocol.ContextKey{Session: sid, Context: strings.TrimPrefix(subject, prefix)}, 0)
		if err != nil || ok && marks.HeadLifeOf(head) == marks.Live {
			return marks.HeadsUnknown{}, at
		}
	}
	l.mu.Lock()
	if l.fence.StreamID == identity {
		l.fence.Seq = max(l.fence.Seq, listing.LastSeq)
	}
	l.mu.Unlock()
	return marks.NoLiveHeadConfirmed{}, native.MarkPosition{StreamID: identity, Seq: max(at.Seq, listing.LastSeq)}
}

// authority is c's authority, a live head of parts authority parts: Decoded where the heads view
// or an earlier read holds a verified decode of its session and context id, which holds at every
// head revision; otherwise, with read, what a leader read of its parts gives: Decoded, kept for
// every later decision, where they decode against its context id, Void where they do not decode or
// the leader confirms them absent, and Unanswered where the read does not answer. Without read it
// is Unanswered.
func (l *marksLoop) authority(ctx context.Context, c headCandidate, parts uint64, read bool) marks.Authority {
	if c.authority != nil {
		return marks.Decoded{ContextAuthority: *c.authority}
	}
	l.mu.Lock()
	decoded, ok := l.decoded[c.key]
	l.mu.Unlock()
	if ok {
		return marks.Decoded{ContextAuthority: decoded}
	}
	if !read {
		return marks.Unanswered{Context: c.key.Context}
	}
	return l.leaderAuthority(ctx, c.key, parts, c.revision)
}

// leaderAuthority is what a leader read of the authority parts of key, parts of them, at revision
// gives: Decoded, kept for every later decision, where they decode against its context id, Void
// where they do not decode or the leader confirms them absent, and Unanswered where the read does
// not answer.
func (l *marksLoop) leaderAuthority(ctx context.Context, key protocol.ContextKey, parts, revision uint64) marks.Authority {
	values := make([][]byte, 0, parts)
	for n := range parts {
		partKey, err := native.ContextAuthorityKey(key.Session, key.Context, n)
		if err != nil {
			return marks.Void{Context: key.Context}
		}
		value, ok, err := l.contextRecords().Value(ctx, partKey, revision)
		switch {
		case err != nil:
			return marks.Unanswered{Context: key.Context}
		case !ok:
			return marks.Void{Context: key.Context}
		}
		values = append(values, value)
	}
	auth, err := listenerwire.DecodeCatchupAuthorityParts(key.Session, key.Context, values)
	if err != nil {
		return marks.Void{Context: key.Context}
	}
	l.mu.Lock()
	l.decoded[key] = auth
	l.mu.Unlock()
	return marks.Decoded{ContextAuthority: auth}
}
