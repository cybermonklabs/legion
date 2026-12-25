//go:build natslive

package markcheck

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// endsStream is envoy_session_ends' stream.
const endsStream = "KV_" + native.EndsBucket

// ownerKeyOf is sid's end key of the rig's owner, its operator's .op key where op.
func ownerKeyOf(t *testing.T, sid string, op bool) string {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, op)
	if err != nil {
		t.Fatalf("the end key of %s: %v", sid, err)
	}
	return key
}

// endKeySubject is the subject of end key key in envoy_session_ends.
func endKeySubject(key string) string { return "$KV." + native.EndsBucket + "." + key }

// aimEndAnswer stores, on nativeaccounts.ClientsHeldStream's subject held, a message whose header
// block is block and whose body is end, and lets client aim a direct get of it at end key key,
// with no_hdr where noHeaders; it answers the answer's sequence in envoy_session_ends.
func aimEndAnswer(t *testing.T, r *Rig, client *natsgo.Conn, held, key, block string, end native.MarkEnd, noHeaders bool) uint64 {
	t.Helper()
	body, err := native.EncodeMarkEnd(end)
	if err != nil {
		t.Fatalf("encode the end: %v", err)
	}
	storeHeld(t, r, held, block, body)
	get, request := "$JS.API.DIRECT.GET."+nativeaccounts.ClientsHeldStream+"."+held, []byte(nil)
	if noHeaders {
		get, request = "$JS.API.DIRECT.GET."+nativeaccounts.ClientsHeldStream, []byte(`{"last_by_subj":"`+held+`","no_hdr":true}`)
	}
	subject := endKeySubject(key)
	return sendUntil(t, endsStream+" to store the answer aimed at "+subject, func() {
		if err := client.PublishRequest(get, subject, request); err != nil {
			t.Fatalf("aim a direct get of %s at %s: %v", held, subject, err)
		}
	}, func() (uint64, bool) {
		msg, err := r.Ops.Leader(endsStream).LastBySubject(testnats.Context(t), endsStream, subject)
		return msg.Sequence, err == nil && bytes.Equal(msg.Data, body)
	})
}

// endKeyStands reports whether envoy_session_ends holds a message at seq, read at its leader.
func endKeyStands(t *testing.T, r *Rig, seq uint64) bool {
	t.Helper()
	_, err := r.Ops.Leader(endsStream).MessageAt(testnats.Context(t), endsStream, seq)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("read %s at %d: %v", endsStream, seq, err)
	}
	return err == nil
}

// storedAt is the stored time of envoy_session_ends' message at seq.
func storedAt(t *testing.T, r *Rig, seq uint64) time.Time {
	t.Helper()
	msg, err := r.Ops.Leader(endsStream).MessageAt(testnats.Context(t), endsStream, seq)
	if err != nil {
		t.Fatalf("read %s at %d: %v", endsStream, seq, err)
	}
	return msg.Time
}

// endAnswersTo are the end answers on the rig owner's lane to sid's end key key.
func endAnswersTo(t *testing.T, r *Rig, sid, key string) []LaneMessage {
	t.Helper()
	var out []LaneMessage
	for _, m := range r.Lane(t, nativeaccounts.RigOwner) {
		if a := m.EndAnswer; a != nil && a.Session == sid && a.Echo.Key == key {
			out = append(out, m)
		}
	}
	return out
}

// awaitEndedBy waits until sid's record reads ended by endCase at n.
func awaitEndedBy(t *testing.T, r *Rig, sid, endCase string, n uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s's record to read ended (%s) at N %d", sid, endCase, n), func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, ok && rec.Ended != nil && rec.Ended.Case == endCase && rec.Ended.N == n
	})
}

// withheldKey is a forged end key: its session, key, sequence in envoy_session_ends and stored
// time.
type withheldKey struct {
	sid, key string
	seq      uint64
	at       time.Time
}

// requireWithheld fails the test where fan-out answered w's key or ended w's mark, or the key is gone.
func requireWithheld(t *testing.T, r *Rig, what string, w withheldKey) {
	t.Helper()
	if got := endAnswersTo(t, r, w.sid, w.key); len(got) != 0 {
		t.Errorf("%s: fan-out answered the forged key %s at %d with %+v, want no answer", what, w.key, w.seq, got[0].EndAnswer)
	}
	if rec, ok := r.Record(t, w.sid); !ok || rec.Ended != nil || rec.N != 1 {
		t.Errorf("%s: %s's record reads %+v, %t; want its mark standing at N 1", what, w.sid, rec, ok)
	}
}

// awaitKeptUntil waits until w's key is gone from envoy_session_ends, failing the test where it
// goes before keep has passed since w's stored time, and requires its mark still standing.
func awaitKeptUntil(t *testing.T, r *Rig, what string, w withheldKey, keep time.Duration) {
	t.Helper()
	testwait.Until(t, what+": the withheld key "+w.key+"'s delete at its keep", func() (bool, bool) {
		stands := endKeyStands(t, r, w.seq)
		if !stands && time.Since(w.at) < keep {
			t.Fatalf("%s: the withheld key %s at %d went %v after its stored time, before EndKeyKeep %v", what, w.key, w.seq, time.Since(w.at), keep)
		}
		return stands, !stands
	})
	requireWithheld(t, r, what+", after its delete", w)
}

// marks-v-owner (10): in a rig layout in which CLIENTS imports the .op subjects and the owner
// end-key subjects, let a CLIENTS client aim at a marked session's .op key a direct-get answer
// that holds an end (b), fetched from a stored message whose header holds
// Nats-Expected-Last-Subject-Sequence: 0 alone: with headers, with a planted empty line right after
// that header, and with no_hdr, each at the .op key of a marked session of its own, beside the
// operator entry's own compare-and-set put at revision 0 and at a later revision; restart fan-out
// between the withhold and the keep; with another withheld key, restore envoy_session_ends from a
// backup in which the remembered sequence names another key, one not yet answered; and aim at a
// marked session's owner key a direct-get answer that holds an end (a), fetched from a stored
// message whose header holds a random-form Nats-Msg-Id alone: with headers, with a planted empty
// line, and with no_hdr; and an owner put whose only header is a Nats-Msg-Id not in the random
// form, beside the owner stand-in's own put. Pass: each forged .op key is stored at a new
// sequence, changes nothing and is deleted EndKeyKeep after its stored time, also when found again
// from sequence 1 under a new identity of envoy_session_ends, while the key the remembered
// sequence names after the restore is answered and stands until EndKeyKeep has passed since that
// answer; each forged owner key is stored at a new sequence and changes nothing while the owner
// stand-in's own key ends its mark with case a, and the operator entry's own key ends its mark
// with case b.
func TestMarksVOwner10(t *testing.T) {
	t.Parallel()
	rows := []string{"op_zero", "op_later", "op_headers", "op_empty", "op_nohdr", "own", "own_form", "own_headers", "own_empty", "own_nohdr", "restore_first", "restore_second", "restore_answered"}
	sids := map[string]string{}
	var literal []string
	for _, row := range rows {
		sids[row] = "ses_owner_key_" + row
		literal = append(literal, endKeySubject(ownerKeyOf(t, sids[row], false)), endKeySubject(ownerKeyOf(t, sids[row], true)))
	}
	r, f := startOwnerRig(t, RigOptions{ClientsDirectGet: true, ClientsLiteral: literal})
	keep := r.Settings.EndKeyKeep
	for _, row := range rows {
		registerContexts(t, r, r.Context(sids[row], 1, 1))
		ownerMarkApplied(t, r, sids[row])
	}
	makeClientsHeld(t, r)
	client := r.Rig.ConnectClients(t, 0, "daemon/host-d")
	ctx := testnats.Context(t)

	operator := fanouttest.NewOperator(t, r.Rig, 1, r.Ops)
	if _, err := operator.End(ctx, nativeaccounts.RigOwner, sids["op_zero"], 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s at revision 0: %v", sids["op_zero"], err)
	}
	awaitEndedBy(t, r, sids["op_zero"], native.MarkEndCaseB, 2)
	later := sids["op_later"]
	if _, err := operator.End(ctx, nativeaccounts.RigOwner, later, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's first end of %s: %v", later, err)
	}
	awaitEndedBy(t, r, later, native.MarkEndCaseB, 2)
	id3, _ := r.Mark(t, later, 1, 3)
	if a := answerOf(t, r, "the re-mark at N 3", later, id3); a.Applied == nil {
		t.Fatalf("the re-mark of %s at N 3 is answered %+v, want applied", later, a.MarkAnswer)
	}
	if _, err := operator.End(ctx, nativeaccounts.RigOwner, later, 4, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of %s at a later revision: %v", later, err)
	}
	awaitEndedBy(t, r, later, native.MarkEndCaseB, 4)

	endB := native.MarkEnd{Kind: native.MarkEndCaseB, N: 2, Actor: fanouttest.OwnerActor, BindingGeneration: 1}
	// Each planted empty line is bare, the answer's own four headers past it: envoy_session_ends holds
	// a message to 286 bytes, header and body, and a clustered stream counts the Nats-Request-Info
	// that CLIENTS' literal import adds before it strips it, so the owner key's answer with that line
	// already comes to the limit and one more planted header would be refused.
	expected := "NATS/1.0\r\n" + jetstream.ExpectedLastSubjSeqHeader + ": 0\r\n"
	forged := func(row string, n int, block string, noHeaders bool, op bool, end native.MarkEnd) withheldKey {
		w := withheldKey{sid: sids[row], key: ownerKeyOf(t, sids[row], op)}
		w.seq = aimEndAnswer(t, r, client, fmt.Sprintf("clients.held.%d", n), w.key, block, end, noHeaders)
		w.at = storedAt(t, r, w.seq)
		return w
	}
	ops := map[string]withheldKey{
		"op_headers": forged("op_headers", 1, expected+"\r\n", false, true, endB),
		"op_empty":   forged("op_empty", 2, expected+"\r\n\r\n", false, true, endB),
		"op_nohdr":   forged("op_nohdr", 3, expected+"\r\n", true, true, endB),
	}
	endA := native.MarkEnd{Kind: native.MarkEndCaseA, N: 1, Actor: fanouttest.OwnerActor, BindingGeneration: 1}
	// Each row's Nats-Msg-Id is its own, since CLIENTS_HELD drops a repeated id within its duplicate
	// window.
	randomID := func(n int) string {
		return "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + fmt.Sprintf("%032x", 0xd000+n) + "\r\n"
	}
	owners := map[string]withheldKey{
		"own_headers": forged("own_headers", 4, randomID(4)+"\r\n", false, false, endA),
		"own_empty":   forged("own_empty", 5, randomID(5)+"\r\n\r\n", false, false, endA),
		"own_nohdr":   forged("own_nohdr", 6, randomID(6)+"\r\n", true, false, endA),
	}
	value, err := native.EncodeMarkEnd(endA)
	if err != nil {
		t.Fatalf("encode the end (a): %v", err)
	}
	formKey := ownerKeyOf(t, sids["own_form"], false)
	formSeq := ownerPublish(t, r, &natsgo.Msg{Subject: endKeySubject(formKey), Data: value, Header: natsgo.Header{jetstream.MsgIDHeader: []string{"ABCDEF0123456789ABCDEF0123456789"}}})
	owners["own_form"] = withheldKey{sid: sids["own_form"], key: formKey, seq: formSeq, at: storedAt(t, r, formSeq)}
	seen := map[uint64]string{}
	for row, w := range mergeKeys(ops, owners) {
		if prior, ok := seen[w.seq]; ok {
			t.Errorf("%s's forged key is stored at %d, which %s's holds too: want a new sequence for each", row, w.seq, prior)
		}
		seen[w.seq] = row
	}
	if _, err := r.Owner.End(ctx, sids["own"], native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's own end of %s: %v", sids["own"], err)
	}
	awaitEndedBy(t, r, sids["own"], native.MarkEndCaseA, 1)
	for row, w := range mergeKeys(ops, owners) {
		requireWithheld(t, r, row, w)
		if !endKeyStands(t, r, w.seq) {
			t.Fatalf("%s: the forged key at %d is gone before its keep", row, w.seq)
		}
	}

	f.Stop(t)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, f)
	for row, w := range mergeKeys(ops, owners) {
		awaitKeptUntil(t, r, row+", found again after the restart", w, keep)
	}

	first := forged("restore_first", 7, expected+"\r\n", false, true, endB)
	snap := fanouttest.SnapshotBucket(t, r.Ops, native.EndsBucket)
	second := forged("restore_second", 8, expected+"\r\n", false, true, endB)
	time.Sleep(unanswered)
	requireWithheld(t, r, "the second withheld key before the restore", second)
	// The owner stand-in stops first: at the restore wake it puts the end key of each session it
	// ended again, and that put of restore_answered's key would replace the one at the remembered
	// sequence. The owner's user puts that key instead.
	r.Owner.Stop()
	identity := id.New()
	fanouttest.RestoreBucket(t, r.Ops, native.EndsBucket, snap, 1, identity, "restore-ends-"+identity)
	answeredKey := ownerKeyOf(t, sids["restore_answered"], false)
	owner, err := jetstream.New(r.Rig.Connect(t, 0, r.Rig.Owner))
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	put, err := owner.PublishMsg(ctx, &natsgo.Msg{Subject: endKeySubject(answeredKey), Data: value, Header: natsgo.Header{jetstream.MsgIDHeader: []string{fmt.Sprintf("%032x", 0xe1a)}}})
	if err != nil {
		t.Fatalf("the owner's end of %s after the restore: %v", sids["restore_answered"], err)
	}
	if put.Sequence != second.seq {
		t.Fatalf("the owner's end key put after the restore is at %d, want %d, the second withheld key's remembered sequence", put.Sequence, second.seq)
	}
	answer := testwait.Until(t, "the answer to the key at the remembered sequence", func() (LaneMessage, bool) {
		got := endAnswersTo(t, r, sids["restore_answered"], answeredKey)
		if len(got) == 0 {
			return LaneMessage{}, false
		}
		return got[0], true
	})
	if !endKeyStands(t, r, second.seq) {
		t.Errorf("the key at the remembered sequence %d is gone when its answer comes", second.seq)
	}
	if a := answer.EndAnswer; a.Ended == nil || a.Ended.Case != native.MarkEndCaseA {
		t.Errorf("the key at the remembered sequence is answered %+v, want ended (a)", a)
	}
	awaitKeptUntil(t, r, "the first withheld key, found again from 1 under the new identity", first, keep)
	testwait.Until(t, "the answered key's delete EndKeyKeep after its answer", func() (bool, bool) {
		stands := endKeyStands(t, r, second.seq)
		if !stands && time.Since(answer.Time) < keep {
			t.Fatalf("the answered key at %d went %v after its answer, before EndKeyKeep %v", second.seq, time.Since(answer.Time), keep)
		}
		return stands, !stands
	})
}

// mergeKeys is every row of a and b.
func mergeKeys(a, b map[string]withheldKey) map[string]withheldKey {
	out := map[string]withheldKey{}
	for row, w := range a {
		out[row] = w
	}
	for row, w := range b {
		out[row] = w
	}
	return out
}
