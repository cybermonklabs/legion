package kvpublish_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/serverheader"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

const (
	mailStream = "MAIL"
	nuidLength = 22
)

func connect(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	return conn
}

func createMail(t *testing.T, conn *natsgo.Conn, replicas int) jetstream.Stream {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name: mailStream, Subjects: []string{"mail.>"}, Replicas: replicas, AllowAtomicPublish: true,
	})
	if err != nil {
		t.Fatalf("create the stream of mail: %v", err)
	}
	return stream
}

func lastSequence(t *testing.T, stream jetstream.Stream) uint64 {
	t.Helper()
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	return info.State.LastSeq
}

func mail(session, right string, condition *kvpublish.Condition) kvpublish.Message {
	return kvpublish.Message{Subject: "mail." + session + "." + right, Data: []byte("a copy"), Condition: condition}
}

func anyOf(session string, last uint64) *kvpublish.Condition {
	return &kvpublish.Condition{Subject: "mail." + session + ".*", Last: last}
}

func requireStored(t *testing.T, what string, last uint64, err error, want uint64) {
	t.Helper()
	if err != nil || last != want {
		t.Fatalf("%s = %d, %v; want it stored up to %d", what, last, err, want)
	}
}

func requireWrongLast(t *testing.T, what string, err error, want uint64) {
	t.Helper()
	var wrong *kvpublish.WrongLast
	if !errors.As(err, &wrong) || wrong.Last != want {
		t.Fatalf("%s = %v, want the refusal that names %d", what, err, want)
	}
	if !errors.Is(err, jetstream.ErrKeyRevisionMismatch) || errors.Is(err, kvpublish.ErrWriteUnderWay) || kvpublish.IsOutage(err) {
		t.Fatalf("%s = %v, want a revision mismatch, no write under way and no outage", what, err)
	}
}

func TestAConditionMayNameEverySubjectOfASession(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	stream := createMail(t, conn, 1)
	ctx := testwait.Context(t)
	last, err := kvpublish.Batch(ctx, conn, mail("a", "left", anyOf("a", 0)))
	requireStored(t, "a session's first copy", last, err, 1)
	last, err = kvpublish.Batch(ctx, conn, mail("b", "left", anyOf("b", 0)))
	requireStored(t, "another session's first copy", last, err, 2)
	last, err = kvpublish.Batch(ctx, conn, mail("a", "right", anyOf("a", 1)))
	requireStored(t, "a copy behind one on another subject of the session", last, err, 3)

	_, err = kvpublish.Batch(ctx, conn, mail("a", "left", anyOf("a", 1)))
	requireWrongLast(t, "a copy behind one that is not the session's last", err, 3)
	_, err = kvpublish.Batch(ctx, conn, mail("c", "left", anyOf("c", 2)))
	requireWrongLast(t, "a copy behind one that the session does not have", err, 0)
	if got := lastSequence(t, stream); got != 3 {
		t.Fatalf("the stream ends at %d, want 3: a refused copy is stored", got)
	}
}

func TestABatchIsStoredWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	stream := createMail(t, conn, 1)
	ctx := testwait.Context(t)
	owner := func(last uint64) *kvpublish.Condition { return &kvpublish.Condition{Subject: "mail.owner", Last: last} }
	last, err := kvpublish.Batch(ctx, conn, kvpublish.Message{Subject: "mail.owner", Data: []byte("first"), Condition: owner(0)})
	requireStored(t, "the owner's key", last, err, 1)

	kept := kvpublish.Message{Subject: "mail.a.left", Header: natsgo.Header{"Test-From": {"7"}}, Data: []byte("kept"), Condition: anyOf("a", 0)}
	last, err = kvpublish.Batch(ctx, conn, kept, mail("a", "right", nil), mail("a", "left", anyOf("a", 0)))
	requireStored(t, "a batch with its condition on both ends", last, err, 4)
	if len(kept.Header) != 1 {
		t.Errorf("the caller's header is %v after the batch, want it as it was", kept.Header)
	}
	stored, err := stream.GetMsg(ctx, 2)
	if err != nil || stored.Subject != kept.Subject || string(stored.Data) != "kept" || stored.Header.Get("Test-From") != "7" {
		t.Fatalf("the stream's message 2 is %+v (%v), want the batch's first with its own header", stored, err)
	}
	last, err = kvpublish.Batch(ctx, conn, mail("a", "left", owner(1)), mail("b", "left", owner(1)))
	requireStored(t, "a batch under the owner's key", last, err, 6)

	last, err = kvpublish.Batch(ctx, conn, kvpublish.Message{Subject: "mail.owner", Data: []byte("second"), Condition: owner(1)})
	requireStored(t, "the next owner's key", last, err, 7)
	_, err = kvpublish.Batch(ctx, conn, mail("a", "left", nil), mail("b", "left", nil), mail("c", "left", owner(1)))
	requireWrongLast(t, "a batch whose last message names the former owner", err, 7)
	_, err = kvpublish.Batch(ctx, conn, mail("a", "left", anyOf("a", 2)), mail("a", "right", nil))
	requireWrongLast(t, "a batch whose first message names a copy that is not the last", err, 5)
	if got := lastSequence(t, stream); got != 7 {
		t.Fatalf("the stream ends at %d, want 7: part of a refused batch is stored", got)
	}
}

// hearing tells what conn has sent on subject since it was last asked: how many messages, and the
// bytes of their subjects, headers and data.
func hearing(t *testing.T, conn *natsgo.Conn, subject string) (heard func() (messages, bytes int)) {
	t.Helper()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	return func() (messages, bytes int) {
		t.Helper()
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		messages, _, err := sub.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for range messages {
			msg, err := sub.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			bytes += msg.Size() - len(msg.Reply)
		}
		return messages, bytes
	}
}

// answering has subject answer each message that asks for it with the next of answers, and nothing
// past them, and tells how many messages it heard.
func answering(t *testing.T, conn *natsgo.Conn, subject string, answers ...string) (heard func() int) {
	t.Helper()
	if _, err := conn.Subscribe(subject, func(msg *natsgo.Msg) {
		if msg.Reply != "" && len(answers) > 0 {
			_ = msg.Respond([]byte(answers[0]))
			answers = answers[1:]
		}
	}); err != nil {
		t.Fatal(err)
	}
	messages := hearing(t, conn, subject)
	return func() int {
		t.Helper()
		count, _ := messages()
		return count
	}
}

func TestAHeaderThatNamesAServersHeaderIsRefusedBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	const subject, text = "answers.a", "a-Nats-Msg-Id-b"
	heard := answering(t, conn, subject)
	named := natsgo.Header{"Test-From": {text}}
	plain := kvpublish.Message{Subject: subject}
	for _, row := range []struct {
		name     string
		messages []kvpublish.Message
	}{
		{"one conditional message", []kvpublish.Message{{Subject: subject, Header: named, Condition: &kvpublish.Condition{Subject: subject}}}},
		{"one whose condition's subject holds it", []kvpublish.Message{{Subject: subject, Condition: &kvpublish.Condition{Subject: "answers." + text + ".*"}}}},
		{"the first of a batch", []kvpublish.Message{{Subject: subject, Header: named}, plain}},
		{"the last of a batch", []kvpublish.Message{plain, plain, {Subject: subject, Header: named}}},
	} {
		if _, err := kvpublish.Batch(testwait.Context(t), conn, row.messages...); !errors.Is(err, serverheader.ErrNamed) || kvpublish.IsOutage(err) {
			t.Errorf("%s = %v, want serverheader.ErrNamed and no outage", row.name, err)
		}
	}
	if got := heard(); got != 0 {
		t.Errorf("%s heard %d messages of the refused writes, want none", subject, got)
	}

	stored := answering(t, conn, "answers.b", `{"stream":"MAIL","seq":9}`)
	last, err := kvpublish.Batch(testwait.Context(t), conn, kvpublish.Message{Subject: "answers.b", Header: named})
	requireStored(t, "control: a message that carries none of the server's headers", last, err, 9)
	if got := stored(); got != 1 {
		t.Errorf("answers.b heard %d messages, want the one", got)
	}
}

func TestABatchThatCanNeverBeStoredIsRefusedBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	heard := answering(t, conn, "mail.a.*")
	written := &kvpublish.Condition{Subject: "mail.a.left"}
	for name, messages := range map[string][]kvpublish.Message{
		"no message": nil,
		"a header's key that the client does not take":                {{Subject: "mail.a.left", Header: natsgo.Header{"Test From": {"7"}}}, mail("a", "right", nil)},
		"a condition on a subject that the batch has already written": {mail("a", "left", written), mail("a", "right", nil), mail("a", "left", written)},
	} {
		if _, err := kvpublish.Batch(testwait.Context(t), conn, messages...); err == nil || kvpublish.IsOutage(err) || errors.Is(err, kvpublish.ErrWriteUnderWay) {
			t.Errorf("%s = %v, want a refusal", name, err)
		}
	}
	if got := heard(); got != 0 {
		t.Errorf("the subjects heard %d messages, want none", got)
	}
}

// sized is a batch for one session with its condition on both ends, whose data is of dataBytes in all.
func sized(session string, messages, dataBytes int) []kvpublish.Message {
	batch := make([]kvpublish.Message, messages)
	for i := range batch {
		size := dataBytes / messages
		if i < dataBytes%messages {
			size++
		}
		batch[i] = kvpublish.Message{Subject: "mail." + session + ".left", Header: natsgo.Header{"Test-From": {"7"}}, Data: make([]byte, size)}
	}
	batch[0].Condition, batch[messages-1].Condition = anyOf(session, 0), anyOf(session, 0)
	return batch
}

func requireTooLarge(t *testing.T, what string, err error, limit, given int) {
	t.Helper()
	if !errors.Is(err, kvpublish.ErrBatchTooLarge) || kvpublish.IsOutage(err) {
		t.Fatalf("%s = %v, want kvpublish.ErrBatchTooLarge and no outage", what, err)
	}
	for _, number := range []int{limit, given} {
		if !strings.Contains(err.Error(), strconv.Itoa(number)) {
			t.Errorf("%s = %q, want it to name the limit %d and the %d given", what, err, limit, given)
		}
	}
}

func TestABatchTakesItsMostAndRefusesOneMoreBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	stream := createMail(t, conn, 1)
	ctx := testwait.Context(t)
	heard := hearing(t, conn, "mail.>")

	last, err := kvpublish.Batch(ctx, conn, sized("a", kvpublish.MaxBatchMessages, 0)...)
	requireStored(t, "a batch of the most messages", last, err, 1000)
	_, err = kvpublish.Batch(ctx, conn, sized("b", kvpublish.MaxBatchMessages+1, 0)...)
	requireTooLarge(t, "a batch of one message more", err, 1000, 1001)
	if messages, _ := heard(); messages != 1000 {
		t.Errorf("%d messages were sent, want the 1000 of the batch that is stored", messages)
	}

	const copies = 8
	last, err = kvpublish.Batch(ctx, conn, sized("c", copies, 0)...)
	requireStored(t, "a batch without data", last, err, 1008)
	_, around := heard()
	last, err = kvpublish.Batch(ctx, conn, sized("d", copies, kvpublish.MaxBatchBytes-around)...)
	requireStored(t, "a batch of the most bytes", last, err, 1016)
	if messages, bytes := heard(); messages != copies || bytes != 4*1024*1024 {
		t.Errorf("%d messages of %d bytes were sent, want %d of 4 MiB", messages, bytes, copies)
	}
	_, err = kvpublish.Batch(ctx, conn, sized("e", copies, kvpublish.MaxBatchBytes-around+1)...)
	requireTooLarge(t, "a batch of one byte more", err, 4194304, 4194305)
	if messages, _ := heard(); messages != 0 {
		t.Errorf("%d messages of the refused batch were sent, want none", messages)
	}
	if got := lastSequence(t, stream); got != 1016 {
		t.Errorf("the stream ends at %d, want 1016: part of a refused batch is stored", got)
	}
}

func TestAMessageThatTheClientRefusesIsRefusedBeforeTheFirstOfItsBatchIsSent(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	stream := createMail(t, conn, 1)
	ctx := testwait.Context(t)
	heard := hearing(t, conn, "mail.*.*")
	const second = "mail.second.right"
	around := len("NATS/1.0\r\nNats-Batch-Id: \r\nNats-Batch-Sequence: 2\r\n\r\n") + nuidLength
	most := int(conn.MaxPayload())
	of := func(session string, middle ...kvpublish.Message) []kvpublish.Message {
		batch := append([]kvpublish.Message{mail(session, "left", anyOf(session, 0))}, middle...)
		return append(batch, mail(session, "left", anyOf(session, 0)))
	}

	for i, row := range []struct {
		name    string
		message kvpublish.Message
		want    error
		names   []string
	}{
		{"one byte past the server's payload", kvpublish.Message{Subject: second, Data: make([]byte, most+1-around)}, natsgo.ErrMaxPayload, []string{second, strconv.Itoa(most + 1), strconv.Itoa(most)}},
		{"a space in a header's key", kvpublish.Message{Subject: second, Header: natsgo.Header{"Test From": {"7"}}}, natsgo.ErrBadHeaderMsg, []string{second}},
		{"no subject", kvpublish.Message{}, natsgo.ErrBadSubject, []string{`""`}},
		{"a space in the subject", kvpublish.Message{Subject: second + " "}, natsgo.ErrBadSubject, []string{`"mail.second.right "`}},
		{"a tab in the subject", kvpublish.Message{Subject: second + "\t"}, natsgo.ErrBadSubject, []string{`"mail.second.right\t"`}},
		{"a carriage return in the subject", kvpublish.Message{Subject: second + "\r"}, natsgo.ErrBadSubject, []string{`"mail.second.right\r"`}},
		{"a line feed in the subject", kvpublish.Message{Subject: second + "\n"}, natsgo.ErrBadSubject, []string{`"mail.second.right\n"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := strconv.Itoa(i)
			_, err := kvpublish.Batch(ctx, conn, of(session, row.message)...)
			if !errors.Is(err, row.want) || kvpublish.IsOutage(err) {
				t.Fatalf("a batch with such a second message = %v, want %v and no outage", err, row.want)
			}
			for _, part := range row.names {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("the refusal is %q, want it to name %s", err, part)
				}
			}
			if messages, _ := heard(); messages != 0 {
				t.Errorf("%d messages of the refused batch were sent, want none", messages)
			}
			before := lastSequence(t, stream)
			last, err := kvpublish.Batch(ctx, conn, of(session)...)
			requireStored(t, "the same batch without that message", last, err, before+2)
			if messages, _ := heard(); messages != 2 {
				t.Errorf("%d messages of the stored batch were heard, want its 2", messages)
			}
		})
	}

	before := lastSequence(t, stream)
	last, err := kvpublish.Batch(ctx, conn, of("most", kvpublish.Message{Subject: second, Data: make([]byte, most-around)})...)
	requireStored(t, "a batch whose second message is of the most bytes", last, err, before+3)
}

func TestAWriteBeforeTheFirstConnectIsAnOutage(t *testing.T) {
	t.Parallel()
	conn, err := natsgo.Connect("nats://127.0.0.1:1", natsgo.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer cancel()
	if _, err := kvpublish.Batch(ctx, conn, mail("a", "left", nil)); !kvpublish.IsOutage(err) {
		t.Errorf("a write on a connection that has reached no server = %v, want an outage", err)
	}
}

func TestTheLimitsOfABatchBeginAtTwoMessages(t *testing.T) {
	t.Parallel()
	past := kvpublish.Message{Subject: "mail.a.left", Data: make([]byte, kvpublish.MaxBatchBytes+1), Condition: anyOf("a", 0)}
	_, err := kvpublish.Batch(testwait.Context(t), connect(t, testnats.URL(t)), past)
	if !errors.Is(err, natsgo.ErrMaxPayload) || errors.Is(err, kvpublish.ErrBatchTooLarge) || kvpublish.IsOutage(err) {
		t.Errorf("one message past the server's payload = %v, want nats.ErrMaxPayload and no outage", err)
	}

	_, url := testnats.StartConfig(t, "max_payload: 8388608\njetstream {}\n", []string{"-js"}, true)
	conn := connect(t, url)
	stream := createMail(t, conn, 1)
	last, err := kvpublish.Batch(testwait.Context(t), conn, past)
	requireStored(t, "one message past the bytes of a batch, on a server that takes it", last, err, 1)
	next := past
	next.Condition = anyOf("a", 1)
	if _, err := kvpublish.Batch(testwait.Context(t), conn, next, mail("a", "right", nil)); !errors.Is(err, kvpublish.ErrBatchTooLarge) {
		t.Errorf("the same message in a batch of two = %v, want kvpublish.ErrBatchTooLarge", err)
	}
	if got := lastSequence(t, stream); got != 1 {
		t.Errorf("the stream ends at %d, want 1: part of the refused batch is stored", got)
	}
}

func TestWhatTheServerAnswersAConditionalWrite(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	refusal := func(code int, description string) string {
		return fmt.Sprintf(`{"error":{"code":400,"err_code":%d,"description":%q}}`, code, description)
	}
	underWay := func(err error) bool {
		var wrong *kvpublish.WrongLast
		return errors.Is(err, kvpublish.ErrWriteUnderWay) && errors.Is(err, jetstream.ErrKeyRevisionMismatch) && !errors.As(err, &wrong) && !kvpublish.IsOutage(err)
	}
	for i, row := range []struct {
		name     string
		answers  []string
		messages int
		want     func(error) bool
	}{
		{"a refusal that names a number", []string{refusal(10071, "wrong last sequence: 12")}, 1, func(err error) bool {
			var wrong *kvpublish.WrongLast
			return errors.As(err, &wrong) && wrong.Last == 12
		}},
		{"a refusal that names none", []string{refusal(10164, "wrong last sequence")}, 1, underWay},
		{"a refusal of a number that cannot be read", []string{refusal(10071, "wrong last sequence")}, 1, underWay},
		{"a batch's refusal that names none", []string{"", refusal(10164, "wrong last sequence")}, 3, underWay},
		{"a store with too many open batches", []string{refusal(10210, "atomic publish too many inflight")}, 3, func(err error) bool {
			var api *jetstream.APIError
			return errors.As(err, &api) && api.ErrorCode == 10210 && !kvpublish.IsOutage(err)
		}},
		{"an acknowledgement of another batch", []string{"", `{"stream":"MAIL","seq":9,"batch":"another","count":3}`}, 3, func(err error) bool {
			return errors.Is(err, jetstream.ErrInvalidJSAck)
		}},
		{"an answer to a batch's first message that opens none", []string{`{"stream":"MAIL","seq":9}`}, 3, func(err error) bool {
			return errors.Is(err, jetstream.ErrInvalidJSAck)
		}},
	} {
		subject := "answers.row" + strconv.Itoa(i)
		answering(t, conn, subject, row.answers...)
		messages := make([]kvpublish.Message, row.messages)
		for i := range messages {
			messages[i].Subject = subject
		}
		if last, err := kvpublish.Batch(testwait.Context(t), conn, messages...); err == nil || !row.want(err) {
			t.Errorf("%s = %d, %v", row.name, last, err)
		}
	}
}

func TestAWriteThatMayHaveLeftTheProcessIsAnOutage(t *testing.T) {
	t.Parallel()
	conn := connect(t, testnats.URL(t))
	for name, answers := range map[string][]string{"at the first message": nil, "at the last message": {""}} {
		sent := 1 + len(answers)
		subject := "unanswered." + strconv.Itoa(sent)
		heard := answering(t, conn, subject, answers...)
		ctx, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
		_, err := kvpublish.Batch(ctx, conn, kvpublish.Message{Subject: subject}, kvpublish.Message{Subject: subject})
		cancel()
		if !kvpublish.IsOutage(err) {
			t.Errorf("%s = %v, want an outage", name, err)
		}
		if got := heard(); got != sent {
			t.Errorf("%s: %d messages were sent, want %d", name, got, sent)
		}
	}
}

func startMailCluster(t *testing.T) (*testnats.Cluster, jetstream.Stream) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	stream := createMail(t, connect(t, cluster.URL()), 3)
	cluster.AwaitStream(t, mailStream, "mail.a.left")
	return cluster, stream
}

func TestThreeServersStoreABatchNearBothOfItsLimits(t *testing.T) {
	t.Parallel()
	cluster, stream := startMailCluster(t)
	conn := connect(t, cluster.URL())
	heard := hearing(t, conn, "mail.a.*")
	last, err := kvpublish.Batch(testwait.Context(t), conn, sized("a", kvpublish.MaxBatchMessages, 4_060_000)...)
	requireStored(t, "a batch near both limits", last, err, 1000)
	messages, bytes := heard()
	if messages != 1000 || bytes < kvpublish.MaxBatchBytes*99/100 {
		t.Errorf("the batch was %d messages of %d bytes, want 1000 within a hundredth of %d", messages, bytes, kvpublish.MaxBatchBytes)
	}
	t.Logf("%d messages, %d bytes", messages, bytes)
	if state := testnats.AwaitSettledStream(t, cluster.JetStream(t), mailStream).State; state.Msgs != 1000 || state.FirstSeq != 1 {
		t.Errorf("the stream of three copies is at %+v, want the 1000 messages", state)
	}
	stored, err := stream.GetMsg(testwait.Context(t), 1000)
	if err != nil || len(stored.Data) != 4060 {
		t.Errorf("the last message of the batch reads %+v (%v), want its 4060 bytes", stored, err)
	}
}

func TestAConditionOnASubjectWithAWriteUnderWayIsRefusedWithNoNumber(t *testing.T) {
	t.Parallel()
	cluster, _ := startMailCluster(t)
	conn := connect(t, cluster.URL())
	const subject = "mail.a.left"
	own := func(last uint64) *kvpublish.Condition { return &kvpublish.Condition{Subject: subject, Last: last} }
	last, err := kvpublish.Batch(testwait.Context(t), conn, mail("a", "left", own(0)))
	requireStored(t, "the first copy", last, err, 1)
	leader := testnats.AwaitSettledStream(t, cluster.JetStream(t), mailStream).Cluster.Leader
	atLeader := connect(t, cluster.Servers[cluster.Member(leader)].URL())

	release := cluster.HoldReplicatingWrite(t, mailStream, subject)
	_, err = kvpublish.Batch(testwait.Context(t), atLeader, mail("a", "left", own(1)))
	var wrong *kvpublish.WrongLast
	if !errors.Is(err, kvpublish.ErrWriteUnderWay) || errors.As(err, &wrong) || kvpublish.IsOutage(err) {
		t.Errorf("a write beside one that is under way = %v, want ErrWriteUnderWay alone", err)
	}
	release()
	_, err = kvpublish.Batch(testwait.Context(t), atLeader, mail("a", "left", own(1)))
	requireWrongLast(t, "the same write once the other is stored", err, 2)
}

// A rival takes the number that a refusal names and tries again with it, without a read, which waits
// at the leader until the whole batch is stored. A batch of a few large messages gives it the most
// time: with a thousand small ones it seldom gets in, whatever the condition.
func TestNoWriterGetsBetweenTheMessagesOfABatchThatNamesItsConditionOnBothEnds(t *testing.T) {
	t.Parallel()
	const rounds, copies, rivals, copyBytes, behindHeader = 8, 8, 4, 500_000, "Test-Behind"
	cluster, stream := startMailCluster(t)
	writer := connect(t, cluster.URL())
	conns := make([]*natsgo.Conn, rivals)
	for i := range conns {
		conns[i] = connect(t, cluster.Servers[i%len(cluster.Servers)].URL())
	}
	ctx := testwait.Context(t)
	body := make([]byte, copyBytes)
	var before uint64
	underWay := 0
	for round := range rounds {
		racing, stop := context.WithCancel(ctx)
		var writing sync.WaitGroup
		var mu sync.Mutex
		for i, conn := range conns {
			writing.Go(func() {
				for guess := before + 1; racing.Err() == nil; {
					message := mail("a", "rival"+strconv.Itoa(i), anyOf("a", guess))
					message.Header = natsgo.Header{behindHeader: {strconv.FormatUint(guess, 10)}}
					_, err := kvpublish.Batch(ctx, conn, message)
					var wrong *kvpublish.WrongLast
					switch {
					case err == nil:
						return
					case errors.As(err, &wrong):
						if wrong.Last > before {
							guess = wrong.Last
						}
					case errors.Is(err, kvpublish.ErrWriteUnderWay):
						mu.Lock()
						underWay++
						mu.Unlock()
					default:
						t.Errorf("round %d: a rival's write = %v", round, err)
						return
					}
				}
			})
		}
		batch := make([]kvpublish.Message, copies)
		for i := range batch {
			batch[i] = kvpublish.Message{Subject: "mail.a.left", Data: body}
		}
		batch[0].Condition, batch[copies-1].Condition = anyOf("a", before), anyOf("a", before)
		stored, err := kvpublish.Batch(ctx, writer, batch...)
		if err != nil {
			stop()
			writing.Wait()
			t.Fatalf("round %d: the batch = %v, want it stored", round, err)
		}
		writing.Wait()
		stop()
		end := lastSequence(t, stream)
		if end != stored+rivals {
			t.Fatalf("round %d: the stream ends at %d, want the batch up to %d and a message of each of %d rivals", round, end, stored, rivals)
		}
		for number := stored + 1; number <= end; number++ {
			rival, err := stream.GetMsg(ctx, number)
			if err != nil {
				t.Fatalf("round %d: read the rival's message %d: %v", round, number, err)
			}
			if behind := rival.Header.Get(behindHeader); behind != strconv.FormatUint(number-1, 10) {
				t.Errorf("round %d: the batch lies at %d to %d, and the message at %d was stored on the condition that the session's last is %s",
					round, stored-copies+1, stored, number, behind)
			}
		}
		if err := stream.Purge(ctx, jetstream.WithPurgeSequence(end)); err != nil {
			t.Fatalf("round %d: drop the round's messages: %v", round, err)
		}
		before = end
	}
	t.Logf("%d rounds; %d writes of a rival met one under way", rounds, underWay)
}
