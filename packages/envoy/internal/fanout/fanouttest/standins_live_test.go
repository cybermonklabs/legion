//go:build natslive

package fanouttest_test

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantRecord puts sid's record mark.<sid> of binding at n into envoy_session_marks as the
// operator, ended by an end (a) where ended.
func plantRecord(t *testing.T, ops fanouttest.Operators, sid string, binding, n uint64, ended bool) {
	t.Helper()
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	record := native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: n, PublicationID: strings.Repeat("a", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: "NOTIFY1", Seq: 10}, MarkedAt: at,
		StoredVisibility: &native.Visibility{Known: true, Projects: []string{"INFRA"}}, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
	if ended {
		record.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: n, Applied: native.MarkPosition{StreamID: "ENDS1", Seq: 1}, At: at, Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
	}
	value, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatalf("encode %s's record: %v", sid, err)
	}
	if _, err := ops.JetStream("KV_"+native.MarksBucket).Publish(testnats.Context(t), "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, value); err != nil {
		t.Fatalf("plant %s's record: %v", sid, err)
	}
}

// The operator stand-in puts the operator's end key from ENDTOOL by a compare-and-set that carries
// the key's last sequence, 0 where none stands and the earlier put's after it, its end (b) naming
// the --mark, --actor and --binding it was given; it refuses an end whose binding the record names
// at that N or a higher one, and takes one of another binding or a higher N.
func TestTheOperatorStandInPutsTheOpKeyByCompareAndSet(t *testing.T) {
	t.Parallel()
	const sid, actor = "ses_operator_end", "operator-uid"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true})
	op := fanouttest.NewOperator(t, rig, 1, ops)
	ctx := testnats.Context(t)
	ends := "KV_" + native.EndsBucket
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, true)
	if err != nil {
		t.Fatalf("the .op key: %v", err)
	}
	read := func(seq uint64, expected string, want native.MarkEnd) {
		t.Helper()
		msg, err := ops.Leader(ends).LastBySubject(ctx, ends, "$KV."+native.EndsBucket+"."+key)
		if err != nil || msg.Sequence != seq {
			t.Fatalf("the .op key reads at %d, %v; want the put at %d", msg.Sequence, err, seq)
		}
		header := natsgo.Header(msg.Header)
		if len(header) != 1 || header.Get(jetstream.ExpectedLastSubjSeqHeader) != expected {
			t.Fatalf("the put at %d carries the headers %v, want %s %s alone", seq, msg.Header, jetstream.ExpectedLastSubjSeqHeader, expected)
		}
		if end, err := native.DecodeMarkEnd(msg.Data); err != nil || end != want {
			t.Fatalf("the put at %d holds %+v, %v; want %+v", seq, end, err, want)
		}
	}
	first, err := op.End(ctx, nativeaccounts.RigOwner, sid, 3, actor, 2)
	if err != nil {
		t.Fatalf("the operator's end at revision 0: %v", err)
	}
	read(first, "0", native.MarkEnd{Kind: native.MarkEndCaseB, N: 3, Actor: actor, BindingGeneration: 2})
	second, err := op.End(ctx, nativeaccounts.RigOwner, sid, 4, actor, 2)
	if err != nil {
		t.Fatalf("the operator's end at revision %d: %v", first, err)
	}
	read(second, strconv.FormatUint(first, 10), native.MarkEnd{Kind: native.MarkEndCaseB, N: 4, Actor: actor, BindingGeneration: 2})

	plantRecord(t, ops, sid, 2, 5, false)
	for _, mark := range []uint64{5, 4} {
		if _, err := op.End(ctx, nativeaccounts.RigOwner, sid, mark, actor, 2); !errors.Is(err, fanouttest.ErrOperatorEndRefused) {
			t.Fatalf("the operator's end at N %d of the record's binding at N 5 answered %v, want its refusal", mark, err)
		}
	}
	for _, row := range []struct{ mark, binding uint64 }{{6, 2}, {5, 3}} {
		if _, err := op.End(ctx, nativeaccounts.RigOwner, sid, row.mark, actor, row.binding); err != nil {
			t.Fatalf("the operator's end at N %d of binding %d over the record of binding 2 at N 5: %v", row.mark, row.binding, err)
		}
	}
}

// The marks-on object stand-in answers each read of the object, its metadata and its media, as its
// state says: found, 404, or a failure.
func TestTheMarksObjectStandInAnswersAsItsStateSays(t *testing.T) {
	t.Parallel()
	object := fanouttest.NewMarksObject(t)
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(object.URL() + path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s's body: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}
	const metadata, media = "/storage/v1/b/marks-on/o/envoy-fanout", "/storage/v1/b/marks-on/o/envoy-fanout?alt=media"
	if code, body := get(metadata); code != http.StatusOK || !strings.Contains(body, `"name":"envoy-fanout"`) || !strings.Contains(body, `"bucket":"marks-on"`) {
		t.Fatalf("the found object's metadata answered %d %s", code, body)
	}
	if code, body := get(media); code != http.StatusOK || body != "on" {
		t.Fatalf("the found object's media answered %d %s", code, body)
	}
	object.Set(fanouttest.MarksObjectAbsent)
	if code, _ := get(metadata); code != http.StatusNotFound {
		t.Fatalf("the absent object answered %d, want 404", code)
	}
	object.Set(fanouttest.MarksObjectFailing)
	if code, _ := get(media); code != http.StatusServiceUnavailable {
		t.Fatalf("the failing object answered %d, want 503", code)
	}
	if reads := object.Reads(); reads != 4 {
		t.Fatalf("the stand-in counted %d reads, want 4", reads)
	}
}

// The role service stand-in exports its readiness for marks once its read of envoy_session_marks at
// the leader answers, and 0 on a stack with no such bucket; it reads a session's mark at the leader
// as absent, standing or ended, keeping a session's role claim only while its mark stands; and it
// stores a role message in the role's mailbox.
func TestTheRoleServiceStandInReadsTheMarkAtTheLeaderAndExportsItsReadiness(t *testing.T) {
	t.Parallel()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	if text := string(fanouttest.NewRoleService(t, rig, 1, ops).Registry().Text(fanouttest.RolesMarksReaderReady)); !strings.Contains(text, fanouttest.RolesMarksReaderReady+" 0") {
		t.Fatalf("a replica on a stack with no %s exports %s, want %s 0", native.MarksBucket, text, fanouttest.RolesMarksReaderReady)
	}
	marked := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops = marked.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true})
	role := fanouttest.NewRoleService(t, marked, 1, ops)
	text := string(role.Registry().Text(fanouttest.RolesMarksReaderReady, fanouttest.RolesLegacyPathRoles))
	if !strings.Contains(text, fanouttest.RolesMarksReaderReady+" 1") || !strings.Contains(text, fanouttest.RolesLegacyPathRoles+" 0") {
		t.Fatalf("the replica exports %s, want %s 1 and %s 0", text, fanouttest.RolesMarksReaderReady, fanouttest.RolesLegacyPathRoles)
	}
	ctx := testnats.Context(t)
	check := func(sid string, want fanouttest.MarkState) {
		t.Helper()
		state, err := role.Mark(ctx, sid)
		keeps, claimErr := role.KeepsClaim(ctx, sid)
		if err != nil || claimErr != nil || state != want || keeps != (want == fanouttest.MarkStanding) {
			t.Fatalf("%s's mark reads %v, %v, and the claim is kept %t, %v; want %v", sid, state, err, keeps, claimErr, want)
		}
	}
	check("ses_role_absent", fanouttest.MarkAbsent)
	plantRecord(t, ops, "ses_role_standing", 1, 1, false)
	check("ses_role_standing", fanouttest.MarkStanding)
	plantRecord(t, ops, "ses_role_ended", 1, 1, true)
	check("ses_role_ended", fanouttest.MarkEnded)
	seq, err := role.StoreRoleMessage(ctx, "INFRA", "implementer", "notifications.team.alpha", "ses_role_sender", native.FanoutMsgIDPrefix+"role-message-1", []byte(`{"test":"role message"}`))
	if err != nil {
		t.Fatalf("store a role message: %v", err)
	}
	mailbox, err := native.RoleMailboxSubject("INFRA", "implementer")
	if err != nil {
		t.Fatalf("the role mailbox: %v", err)
	}
	if msg, err := ops.Leader(native.MailboxStream).LastBySubject(ctx, native.MailboxStream, mailbox); err != nil || msg.Sequence != seq {
		t.Fatalf("the role mailbox's last message is at %d, %v; want the role message at %d", msg.Sequence, err, seq)
	}
}

// The host session publishes on its own direct subject under the Nats-Msg-Id it chooses, which the
// stream keeps as its duplicate key; the senders each store a message as their grants allow; and
// the session client registers a context of its token answer's authority, its owner and binding
// among it, keeps its presence, reads its mailbox on its live subject and writes its handled
// position.
func TestTheSessionStandInsPublishAsTheirGrantsAllow(t *testing.T) {
	t.Parallel()
	const host, sender, client = "ses_host", "ses_sender", "ses_client"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Sessions: []string{host, sender, client}})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	heads := fanouttest.ContextHeads(t, ops)
	ctx := testnats.Context(t)

	chosen := native.FanoutMsgIDPrefix + native.LaneKindMarkAnswer + ":" + strings.Repeat("c", 64)
	seq, err := rig.HostSession(t, 1, host).Publish(ctx, "INFRA", chosen, []byte(`{"test":"host"}`))
	if err != nil {
		t.Fatalf("the host session's publish: %v", err)
	}
	if msg, err := ops.Leader("ENVOY_NOTIFICATIONS").MessageAt(ctx, "ENVOY_NOTIFICATIONS", seq); err != nil || natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader) != chosen {
		t.Fatalf("the host session's message at %d reads %v, %v; want it under %s", seq, msg.Header, err, chosen)
	}
	if _, err := rig.HostSession(t, 2, host).Publish(ctx, "INFRA", chosen, []byte(`{"test":"again"}`)); err == nil {
		t.Fatalf("a second publish under %s was stored, want the stream's duplicate", chosen)
	}

	senders := rig.Senders(t, 0, "INFRA", sender)
	for name, send := range map[string]func() (uint64, error){
		"Dispatch": func() (uint64, error) { return senders.Dispatch(ctx, "INFRA-1", []byte(`{}`)) },
		"daemon":   func() (uint64, error) { return senders.Daemon(ctx, client, []byte(`{}`)) },
		"topic":    func() (uint64, error) { return senders.Topic(ctx, "notifications.team.alpha", []byte(`{}`)) },
		"session":  func() (uint64, error) { return senders.Session(ctx, []byte(`{}`)) },
	} {
		if seq, err := send(); err != nil || seq == 0 {
			t.Fatalf("the %s sender's message: %d, %v", name, seq, err)
		}
	}

	answer := native.TokenAnswer{AdmissionProfile: "test-profile", AdmissionProfileVersion: "1", Scope: native.ProjectScopePerson, Projects: []string{"INFRA"}, Owner: nativeaccounts.RigOwner, BindingGeneration: 3}
	session := fanouttest.NewSessionClient(t, rig, 2, ops, heads, client, answer)
	cid, cut := session.Register("notifications.team.alpha")
	if want, err := answer.ContextID(client); err != nil || cid != want || cut == 0 {
		t.Fatalf("the client registered %s at %d, want its token answer's context %s: %v", cid, cut, want, err)
	}
	var parts [][]byte
	for n := uint64(0); ; n++ {
		key, err := native.ContextAuthorityKey(client, cid, n)
		if err != nil {
			t.Fatalf("the authority key %d: %v", n, err)
		}
		msg, err := ops.Leader("KV_"+native.ContextRecordsBucket).LastBySubject(ctx, "KV_"+native.ContextRecordsBucket, "$KV."+native.ContextRecordsBucket+"."+key)
		if err != nil {
			break
		}
		parts = append(parts, msg.Data)
	}
	if auth, err := listenerwire.DecodeCatchupAuthorityParts(client, cid, parts); err != nil || auth.Owner() != nativeaccounts.RigOwner || auth.BindingGeneration() != 3 {
		t.Fatalf("the registered context's authority reads %+v, %v; want owner %s and binding 3", auth, err, nativeaccounts.RigOwner)
	}
	if revision := session.KeepPresence("instance-a"); revision == 0 {
		t.Fatalf("the client's presence was stored at revision 0")
	}
	mailbox, err := native.SessionMailboxSubject(client, cid)
	if err != nil {
		t.Fatalf("the client's mailbox: %v", err)
	}
	copied, err := jetstream.New(rig.Connect(t, 0, rig.Writer))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	ack, err := copied.Publish(ctx, mailbox, []byte(`{"test":"copy"}`))
	if err != nil {
		t.Fatalf("store a copy in the client's mailbox: %v", err)
	}
	live, err := session.Next(ctx)
	if err != nil || string(live.Data) != `{"test":"copy"}` {
		t.Fatalf("the client's live subject delivered %v, %v; want the copy", live, err)
	}
	if revision := session.Handle(cid, ack.Sequence, cut); revision == 0 {
		t.Fatalf("the client's handled position was stored at revision 0")
	}
}
