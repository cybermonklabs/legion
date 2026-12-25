//go:build natslive

package markcheck

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// heldSubjects are the subjects of nativeaccounts.ClientsHeldStream, a case's own stream in STORE
// whose direct gets the case's layout gives CLIENTS (RigOptions.ClientsDirectGet).
const heldSubjects = "clients.held.>"

// makeClientsHeld makes nativeaccounts.ClientsHeldStream as STORE's operator, with a replica on
// every member: nats-server carries an answer that came over a route into no further service
// import, so each direct get is answered on the CLIENTS client's own member.
func makeClientsHeld(t *testing.T, r *Rig) {
	t.Helper()
	if _, err := r.Ops.AccountJetStream(nativeaccounts.StoreAccount).CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: nativeaccounts.ClientsHeldStream, Subjects: []string{heldSubjects}, AllowDirect: true, Storage: jetstream.MemoryStorage, Replicas: 3,
	}); err != nil {
		t.Fatalf("make %s in %s: %v", nativeaccounts.ClientsHeldStream, nativeaccounts.StoreAccount, err)
	}
}

// sendUntil sends, then waits until read holds, sending again each half second meanwhile: a
// publish right after a stream's creation can reach a member that does not route its subjects or
// its direct gets yet, which drops it.
func sendUntil[T any](t *testing.T, what string, send func(), read func() (T, bool)) T {
	t.Helper()
	var sent time.Time
	return testwait.Until(t, what, func() (T, bool) {
		if got, ok := read(); ok {
			return got, true
		}
		if time.Since(sent) >= 500*time.Millisecond {
			send()
			sent = time.Now()
		}
		return read()
	})
}

// storeHeld stores, on subject of nativeaccounts.ClientsHeldStream, a message whose header block
// is block byte for byte and whose payload is body, by a raw HPUB as STORE's operator, and
// answers its sequence.
func storeHeld(t *testing.T, r *Rig, subject, block string, body []byte) uint64 {
	t.Helper()
	return sendUntil(t, nativeaccounts.ClientsHeldStream+" to store the message planted on "+subject, func() {
		testnats.PublishHeaderBlock(t, r.Servers[0].URL(), r.Rig.OperatorSeed(nativeaccounts.ClientsHeldStream), subject, []byte(block), body)
	}, func() (uint64, bool) {
		msg, err := r.Ops.Leader(nativeaccounts.ClientsHeldStream).LastBySubject(testnats.Context(t), nativeaccounts.ClientsHeldStream, subject)
		return msg.Sequence, err == nil && bytes.Equal(msg.Data, body)
	})
}

// clientsRawPublish publishes on subject, as the CLIENTS entry entry through the rig's auth
// callout, a message whose header block is block byte for byte and whose payload is data, on a
// connection of its own to member 0 that speaks the client protocol itself, as
// testnats.PublishHeaderBlock does for an nkey user, and closes it once the server answers its PING
// after the HPUB. A refusal fails t.
func clientsRawPublish(t *testing.T, r *Rig, entry, subject, block string, data []byte) {
	t.Helper()
	parsed, err := url.Parse(r.Servers[0].URL())
	if err != nil {
		t.Fatalf("read the server URL: %v", err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, 10*time.Second)
	if err != nil {
		t.Fatalf("dial %s for a raw publish as %s: %v", parsed.Host, entry, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatalf("bound the raw publish's connection: %v", err)
	}
	lines := bufio.NewReader(conn)
	if info, err := lines.ReadString('\n'); err != nil || !strings.HasPrefix(info, "INFO ") {
		t.Fatalf("read the server's INFO for a raw publish: %q, %v", info, err)
	}
	connect, err := json.Marshal(map[string]any{
		"verbose": false, "pedantic": false, "protocol": 1, "headers": true, "no_responders": true,
		"name": entry, "user": fanouttest.ClientsUser, "pass": entry,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s\r\nHPUB %s %d %d\r\n%s%s\r\nPING\r\n", connect, subject, len(block), len(block)+len(data), block, data); err != nil {
		t.Fatalf("send the raw publish on %s as %s: %v", subject, entry, err)
	}
	for {
		line, err := lines.ReadString('\n')
		switch {
		case err != nil:
			t.Fatalf("read the server's answer to the raw publish on %s as %s: %v", subject, entry, err)
		case strings.HasPrefix(line, "PONG"):
			return
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("the server refused the raw publish on %s as %s: %s", subject, entry, strings.TrimSpace(line))
		}
	}
}

// awaitRefusalOf waits up to settleWithin until fan-out has logged one more move-back refusal
// than before, sending again each half second meanwhile, and fails the test unless it names sid.
func awaitRefusalOf(t *testing.T, logs *logtest.Recorder, what, sid string, send func()) {
	t.Helper()
	before := len(moveBackRefusals(logs))
	var sent time.Time
	got := within(t, what+": fan-out's refusal", settleWithin, func() ([]string, bool) {
		if time.Since(sent) >= 500*time.Millisecond {
			send()
			sent = time.Now()
		}
		got := moveBackRefusals(logs)
		return got, len(got) > before
	})
	if got[before] != sid {
		t.Fatalf("%s: fan-out's refusal names the session %q, want %s", what, got[before], sid)
	}
}

// moveBackSenderVectors are CheckMoveBackSender's shared vectors, listenerwire's
// testdata/headerblocks/MoveBackSender.json.
func moveBackSenderVectors(t *testing.T) []struct {
	Name    string `json:"name"`
	Block   string `json:"block"`
	Refused bool   `json:"refused"`
} {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "listenerwire", "testdata", "headerblocks", "MoveBackSender.json"))
	if err != nil {
		t.Fatalf("read CheckMoveBackSender's vectors: %v", err)
	}
	var v struct {
		Sender []struct {
			Name    string `json:"name"`
			Block   string `json:"block"`
			Refused bool   `json:"refused"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode CheckMoveBackSender's vectors: %v", err)
	}
	return v.Sender
}

// marks-v-owner (8): store a message whose headers hold an empty-key line whose value holds
// Nats-Request-Info twice and then a forged Nats-Request-Info naming CLIENTS and operator/… as
// both its user and its name tag, so that JetStream's removal of Nats-Request-Info before it
// stores stops short of the forged line, with a retire for a third marked session, and let a
// CLIENTS client fetch it by a direct get whose reply is envoy.fanout.v1.moveback; then the same
// with a planted empty line after the forged header; then let a CLIENTS client send retire
// straight to envoy.fanout.v1.moveback with such an empty-key line, a forged Nats-Request-Info
// naming the operator entry, a planted empty line and one more line; and run CheckMoveBackSender's
// vectors. Pass: both direct-get answers and the planted retire are refused and change nothing,
// the operator entry's own request vector and the hold census's vector are accepted, and every
// other vector is refused.
func TestMarksVOwner8(t *testing.T) {
	t.Parallel()
	const third, forger = "ses_owner_forged_header", "daemon/host-b"
	var logs logtest.Recorder
	r, _ := startLoggedOwnerRig(t, RigOptions{ClientsDirectGet: true}, &logs)
	c := r.Context(third, 1, 1)
	registerContexts(t, r, c)
	ownerMarkApplied(t, r, third)
	makeClientsHeld(t, r)
	retire, err := native.EncodeMoveBackRequest(native.MoveBackRequest{Session: third, RunID: "run-forged-header"})
	if err != nil {
		t.Fatalf("encode retire of %s: %v", third, err)
	}
	const twice = ": Nats-Request-InfoNats-Request-Info\r\n"
	forged := `Nats-Request-Info: {"acc":"CLIENTS","user":"` + fanouttest.MoveToolEntry + `","name_tag":"` + fanouttest.MoveToolEntry + `"}` + "\r\n"
	client := r.Rig.ConnectClients(t, 0, forger)
	for i, held := range []struct{ what, block string }{
		{"a direct get's answer of a forged Nats-Request-Info behind an empty-key line", "NATS/1.0\r\n" + twice + forged + "\r\n"},
		{"the same with a planted empty line after the forged header", "NATS/1.0\r\n" + twice + forged + "\r\nX-Planted: 1\r\n\r\n"},
	} {
		subject := fmt.Sprintf("clients.held.%d", i+1)
		storeHeld(t, r, subject, held.block, retire)
		awaitRefusalOf(t, &logs, held.what, third, func() {
			if err := client.PublishRequest("$JS.API.DIRECT.GET."+nativeaccounts.ClientsHeldStream+"."+subject, listenerwire.MoveBackSubject, nil); err != nil {
				t.Fatalf("%s: aim a direct get of %s at %s: %v", held.what, subject, listenerwire.MoveBackSubject, err)
			}
		})
	}
	planted := "NATS/1.0\r\n" + twice + forged + "\r\nX-More: 1\r\n\r\n"
	awaitRefusalOf(t, &logs, "a retire sent straight with a planted empty line", third, func() {
		clientsRawPublish(t, r, forger, listenerwire.MoveBackSubject, planted, retire)
	})
	requireUnchanged(t, r, "the forged headers", c)

	accepted := map[string]bool{}
	for _, row := range moveBackSenderVectors(t) {
		var h natsgo.Header
		if row.Block != "" {
			if h, err = natsgo.DecodeHeadersMsg([]byte(row.Block)); err != nil {
				t.Fatalf("%s: nats.go refuses the block %q: %v", row.Name, row.Block, err)
			}
		}
		err := listenerwire.CheckMoveBackSender(h, len(row.Block))
		if (err != nil) != row.Refused {
			t.Errorf("CheckMoveBackSender's vector %q answered %v, want refused %t", row.Name, err, row.Refused)
		}
		accepted[row.Name] = err == nil
	}
	for _, name := range []string{"the server's Nats-Request-Info alone, written canonically", "the hold census's request, another connection of the operator entry, whose user equals its own operator/ name_tag"} {
		if !accepted[name] {
			t.Errorf("CheckMoveBackSender's vector %q is not accepted, want the operator entry's own requests accepted", name)
		}
	}
}

// ownerPublish stores msg from the owner stand-in's connection, through its account's import, and
// answers its sequence in ENVOY_NOTIFICATIONS, failing the test where the stream takes it as a
// duplicate.
func ownerPublish(t *testing.T, r *Rig, msg *natsgo.Msg) uint64 {
	t.Helper()
	js, err := jetstream.New(r.Owner.Conn())
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), msg)
	if err != nil || ack.Duplicate {
		t.Fatalf("store the owner's message on %s: %+v, %v", msg.Subject, ack, err)
	}
	return ack.Sequence
}

// markAsOwner publishes the rig owner's mark of sid at n of binding and, while no answer comes,
// asks again with the same N under a fresh publication id after a second, then twice as long each
// time up to a minute, as the contract's owner does: fan-out sets a mark back with no answer where a
// read it needs answers nothing, and the owner's retry decides it. It answers the first answer to
// any of the marks and the first mark's sequence, false where no answer comes within d.
func markAsOwner(t *testing.T, r *Rig, sid string, binding, n uint64, d time.Duration) (LaneAnswer, uint64, bool) {
	t.Helper()
	id, p := r.Mark(t, sid, binding, n)
	ids, wait := []string{id}, time.Second
	for until, again := time.Now().Add(d), time.Now().Add(wait); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		for _, a := range r.AnswersOf(t, nativeaccounts.RigOwner, sid) {
			if slices.Contains(ids, a.Echo.PublicationID) {
				return a, p, true
			}
		}
		if time.Now().After(again) {
			retry, _ := r.Mark(t, sid, binding, n)
			ids, wait = append(ids, retry), min(2*wait, time.Minute)
			again = time.Now().Add(wait)
		}
	}
	return LaneAnswer{}, p, false
}

// marks-v-owner (9): store a message that holds a mark body for a fourth session's owner and
// binding, with a Nats-Msg-Id equal to the body's publication_id, in a rig layout in which CLIENTS
// imports that session's mark subject, and let a CLIENTS client fetch it by a direct get whose
// reply is that subject; then the same with a planted empty line right after the Nats-Msg-Id line;
// then with that empty line and lines that pad the block, bare line feeds that nats.go reads as
// an empty line; then the same fetched with no_hdr, each from a stored message of its own with its
// own publication_id and Nats-Msg-Id; and let the owner's stand-in publish, through its import, a
// mark whose Nats-Msg-Id is not its body's publication_id, a mark whose body and Nats-Msg-Id carry
// the same malformed publication_id, and a mark with Nats-Expected-Stream added. Pass: each source
// is stored at a new sequence; all but the malformed-but-matching one are settled with no answer,
// that one is answered refused: bad_publication_id, and no record and no copy is written.
func TestMarksVOwner9(t *testing.T) {
	t.Parallel()
	const sid, other, forger = "ses_owner_forged_mark", "ses_owner_real_mark", "daemon/host-c"
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	var logs logtest.Recorder
	r, f := startLoggedOwnerRig(t, RigOptions{ClientsDirectGet: true, ClientsLiteral: []string{subject}}, &logs)
	c := r.Context(sid, 1, 1)
	registerContexts(t, r, c, r.Context(other, 1, 1))
	makeClientsHeld(t, r)
	client := r.Rig.ConnectClients(t, 0, forger)
	body := func(id string) []byte {
		b, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: 1, BindingGeneration: 1})
		if err != nil {
			t.Fatalf("encode the mark of %s under %s: %v", sid, id, err)
		}
		return b
	}
	id := func(n int) string { return fmt.Sprintf("%032x", 0xb000+n) }
	stored := map[string]uint64{}
	aimed := func(what string, n int, block string, noHeaders bool) {
		held := fmt.Sprintf("clients.held.%d", n)
		storeHeld(t, r, held, block, body(id(n)))
		get, request := "$JS.API.DIRECT.GET."+nativeaccounts.ClientsHeldStream+"."+held, []byte(nil)
		if noHeaders {
			get, request = "$JS.API.DIRECT.GET."+nativeaccounts.ClientsHeldStream, []byte(`{"last_by_subj":"`+held+`","no_hdr":true}`)
		}
		stored[what] = sendUntil(t, bus.Stream+" to store "+what, func() {
			if err := client.PublishRequest(get, subject, request); err != nil {
				t.Fatalf("%s: aim a direct get of %s at %s: %v", what, held, subject, err)
			}
		}, func() (uint64, bool) {
			for _, msg := range r.Messages(t, bus.Stream, subject) {
				if bytes.Equal(msg.Data, body(id(n))) {
					return msg.Sequence, true
				}
			}
			return 0, false
		})
	}
	msgID := func(n int) string { return "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id(n) + "\r\n" }
	aimed("a direct get's answer", 1, msgID(1)+"\r\n", false)
	aimed("an answer with a planted empty line right after its Nats-Msg-Id", 2, msgID(2)+"\r\nX-Planted: 1\r\n\r\n", false)
	aimed("an answer padded with bare-LF lines after that empty line", 3, msgID(3)+"\n\n\n\r\n", false)
	aimed("a no_hdr direct get's answer", 4, msgID(4)+"\r\n", true)
	stored["a Nats-Msg-Id that is not the publication_id"] = ownerPublish(t, r, &natsgo.Msg{Subject: subject, Data: body(id(5)), Header: natsgo.Header{jetstream.MsgIDHeader: []string{id(50)}}})
	stored["a Nats-Expected-Stream beside the Nats-Msg-Id"] = ownerPublish(t, r, &natsgo.Msg{Subject: subject, Data: body(id(6)), Header: natsgo.Header{
		jetstream.MsgIDHeader: []string{id(6)}, jetstream.ExpectedStreamHeader: []string{bus.Stream},
	}})
	bad := strings.Repeat("A", 32)
	stored["a malformed publication_id that its Nats-Msg-Id matches"] = ownerPublish(t, r, &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{bad}},
		Data: []byte(`{"v":1,"kind":"mark","publication_id":"` + bad + `","actor":"` + fanouttest.OwnerActor + `","n":1,"binding_generation":1}`)})
	seen := map[uint64]string{}
	for what, seq := range stored {
		if prior, ok := seen[seq]; ok || seq == 0 {
			t.Errorf("%s is stored at %d, which %q holds too: want a new sequence for each", what, seq, prior)
		}
		seen[seq] = what
	}

	real, realP, answered := markAsOwner(t, r, other, 1, 1, settleWithin)
	if !answered {
		var lines []string
		for _, record := range logs.Records() {
			line := record.Level.String() + " " + record.Message
			record.Attrs(func(attr slog.Attr) bool {
				line += " " + attr.String()
				return true
			})
			lines = append(lines, line)
		}
		p := f.Owner(0)
		rec, recorded := r.Record(t, other)
		t.Fatalf("the owner's mark of %s at %d, asked again as the owner does, got no answer within %v; partition 0's checkpoint is %d, the forged sources are stored at %v; the gate answers %+v; the mark stats read %+v; %s's view is %+v, pending %+v; %s's view is %+v, pending %+v; %s's record reads %+v, %t; the owner's lane holds %+v; fan-out logged:\n%s",
			other, realP, settleWithin, r.Checkpoint(t, 0), stored, p.MarksGate().MarksOn(testnats.Context(t)), p.MarkStats(), other, p.MarkView(other), p.MarkPending(other), sid, p.MarkView(sid), p.MarkPending(sid), other, rec, recorded, r.Lane(t, nativeaccounts.RigOwner), strings.Join(lines, "\n"))
	}
	if real.Applied == nil {
		t.Fatalf("the owner's mark of %s is answered %+v, want applied", other, real.MarkAnswer)
	}
	refused := within(t, "the answer to the malformed-but-matching publication_id", settleWithin, func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, sid, "")
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
	if refused.Refused == nil || refused.Refused.Reason != native.MarkRefusalBadPublicationID {
		t.Errorf("the malformed-but-matching publication_id is answered %+v, want refused: %s", refused.MarkAnswer, native.MarkRefusalBadPublicationID)
	}
	time.Sleep(unanswered)
	if answers := r.AnswersOf(t, nativeaccounts.RigOwner, sid); len(answers) != 1 {
		t.Errorf("fan-out answered %s's forged mark sources %d times (%+v), want the malformed publication_id's refusal alone", sid, len(answers), answers)
	}
	requireNoMarkState(t, r, "after the forged mark sources", sid)
	if got := r.Items(t, c); len(got) != 1 {
		t.Errorf("%s's mailbox holds %v, want its registration alone: fan-out copies no mark source", sid, got)
	}
}
