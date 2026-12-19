package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// captureInbox is the reply subject of every request spike/raw-request.py sent as
// capture-accepted, and the subject each answer to it came on.
const captureInbox = "_INBOX.capture.capture_accepted"

// capturePrefix is the raw requester's inbox prefix, the one the spike's observer of
// inbox-copies.wire subscribed under (`_INBOX.capture.>`): the Via of each message it took.
const capturePrefix = "_INBOX.capture"

// captureLifetimes maps the spike's raw requester, the user capture-accepted, as one generation
// whose inbox prefix holds its inbox.
func captureLifetimes(t *testing.T) *ProgramLifetimes {
	t.Helper()
	lifetimes, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: "capture"}, InstanceID: "capture-accepted", NATSUser: "capture-accepted", InboxPrefixes: []string{capturePrefix}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lifetimes
}

// capturedMessages is every MSG and HMSG frame of a capture of testdata/captured/taps/<dir>.
func capturedMessages(t *testing.T, dir, file string) []WireFrame {
	t.Helper()
	frames, err := ReadWire(bytes.NewReader(tapCapture(t, dir, file)))
	if err != nil {
		t.Fatal(err)
	}
	var out []WireFrame
	for _, f := range frames {
		if f.Op == WireMsg || f.Op == WireHMsg {
			out = append(out, f)
		}
	}
	return out
}

// recordThroughTheCore publishes frames, captured copies of messages, on a server of its own
// with no JetStream, so nothing answers them, with the request tap (the one jsapitap core)
// recording, and returns the tap's observation of them.
func recordThroughTheCore(t *testing.T, lifetimes *ProgramLifetimes, frames []WireFrame) RequestTapObservation {
	t.Helper()
	server := testnats.StartWithoutJetStream(t)
	harness, err := nats.Connect(server.URL(), nats.Name("harness"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.Close)
	tap, err := StartRequestTap(harness, lifetimes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tap.Close(); err != nil {
			t.Error(err)
		}
	})
	replay, err := nats.Connect(server.URL(), nats.Name("capture replay"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(replay.Close)
	for _, f := range frames {
		msg := &nats.Msg{Subject: f.Subject, Reply: f.Reply, Data: f.Payload}
		if f.Header != nil {
			msg.Header = nats.Header{}
			for _, field := range f.Header.Fields {
				msg.Header[field.Name] = append(msg.Header[field.Name], field.Value)
			}
		}
		if err := replay.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
	}
	ctx := testwait.Context(t)
	if err := replay.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tap.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	obs, err := tap.Observe(nil)
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

// coreRecord is the observation of a core that recorded requests under the raw requester's
// prefix.
func coreRecord(t *testing.T, lifetimes *ProgramLifetimes, requests ...jsapitap.Request) RequestTapObservation {
	t.Helper()
	obs, err := ObserveRequests(lifetimes, map[string][]jsapitap.Request{"_INBOX.capture": requests, jsapitap.Unattributed: {}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

// rawReply is the one answer a raw request capture holds, read through ObserveRawRequest.
func rawReply(t *testing.T, dir, file, subject string) ReplyObservation {
	t.Helper()
	source := filepath.Join("testdata", "captured", "taps", dir, file)
	obs, err := ObserveRawRequest(source, subject, captureInbox, tapCapture(t, dir, file))
	if err != nil {
		t.Fatal(err)
	}
	if obs.Reply == nil {
		t.Fatalf("%s holds no answer to %s", source, subject)
	}
	reply, err := ReplyFromFrame(source, capturePrefix, *obs.Reply)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

// TestALiveTapFlushesOnAConnectionThatMayPublishNothing starts the reply tap on a connection
// whose user may publish nothing, as a load run's observer may publish nothing under the inboxes
// it taps, and requires Flush to return with every message the server delivered to the tap before
// it in the record, in the order the program sent them. The connection's one publish, which the
// server refuses, is the control that its user may publish nothing.
func TestALiveTapFlushesOnAConnectionThatMayPublishNothing(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, user, ">")
	const prefix = "_INBOX.l0g0"
	lifetimes, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener}, InstanceID: "l0.g0", NATSUser: "listener-l0", InboxPrefixes: []string{prefix}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	observer := tapClient(t, uri, seed, "observer", "_OBSERVER")
	tap, err := StartReplyTap(observer, lifetimes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tap.Close(); err != nil {
			t.Error(err)
		}
	})
	program, err := nats.Connect(uri, nats.Name("envoy-listener l0.g0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.Close)

	ctx := testnats.Context(t)
	var want []string
	for i := range 100 {
		subject := fmt.Sprintf("%s.answer.%d", prefix, i)
		want = append(want, subject)
		if err := program.Publish(subject, []byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := program.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tap.Flush(ctx); err != nil {
		t.Fatalf("the tap's flush on a connection that may publish nothing: %v", err)
	}
	replies, err := tap.Replies()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range replies {
		got = append(got, r.Subject)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("once the flush returned the tap held %d messages %v, want the program's %d in order", len(got), got, len(want))
	}

	if err := observer.Publish(prefix+".control", nil); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := observer.LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Errorf("the observer's own publish left %v, want the server's refusal", err)
	}
}

// TestAPIRepliesJoinOnlyTheirRecordedRequests replays each server's $JS.API copies
// (api-copies.wire) through the one jsapitap core and joins to its record every message a
// subscriber to the raw requester's prefix took (inbox-copies.wire), as the reply view takes
// them. On nats-0 and nats-1 each recorded request joins its answer: the JSON error of a missing
// stream with its err_code, the DIRECT.GET answer whose stored body is JSON holding an error object
// with code none from its header, the DIRECT.GET of no message with its Status, the NAMES page; the
// pulls, which the core never records, add no request, and their deliveries and status, the
// publish acknowledgements of every publish capture and stored-one.wire stay out of P. Each joined
// or excluded answer is the one its requester's own capture holds. On nats-2 the cluster answered
// the CAPTURE_DIRECT stream create twice (direct-setup.wire holds both): the second answer joins
// no recorded request and is rejected, alone. Answers joined to a record with no request are
// rejected.
func TestAPIRepliesJoinOnlyTheirRecordedRequests(t *testing.T) {
	t.Parallel()
	type joined struct {
		family, code string
		provenance   ReplyProvenance
	}
	none := func(family string) joined { return joined{family, "none", ReplyJSONBody} }
	want := []joined{
		none("STREAM.INFO"), none("STREAM.INFO"), {"STREAM.INFO", "10059", ReplyJSONBody},
		none("STREAM.CREATE"), none("STREAM.PURGE"), none("STREAM.CREATE"),
		{"DIRECT.GET", "none", ReplyDirectGetHeader}, {"DIRECT.GET", "404", ReplyDirectGetHeader},
		none("CONSUMER.NAMES"),
		none("CONSUMER.CREATE"), none("CONSUMER.CREATE"), none("CONSUMER.CREATE"),
		none("CONSUMER.DELETE"), none("CONSUMER.DELETE"), none("CONSUMER.DELETE"),
	}
	lifetimes := captureLifetimes(t)
	for n := range tapServers {
		dir := fmt.Sprintf("server-%d", n)
		var copies []WireFrame
		for _, f := range capturedMessages(t, dir, "api-copies.wire") {
			if strings.HasPrefix(f.Subject, apiSubjectPrefix) {
				copies = append(copies, f)
			}
		}
		obs := recordThroughTheCore(t, lifetimes, copies)
		if q := obs.Q()["capture-accepted"]; q != len(want) {
			t.Fatalf("%s: the core recorded %d of the %d copies, want %d: every one but the pulls", dir, q, len(copies), len(want))
		}
		var replies []ReplyObservation
		source := filepath.Join("testdata", "captured", "taps", dir, "inbox-copies.wire")
		for _, f := range capturedMessages(t, dir, "inbox-copies.wire") {
			reply, err := ReplyFromFrame(source, capturePrefix, f)
			if err != nil {
				t.Fatal(err)
			}
			replies = append(replies, reply)
		}
		view, err := JoinReplies(obs, replies)
		if n == 2 {
			// The requester's own capture of the stream create holds the doubled answer.
			if _, rawErr := ObserveRawRequest("direct-setup.wire", "$JS.API.STREAM.CREATE.CAPTURE_DIRECT", captureInbox, tapCapture(t, dir, "direct-setup.wire")); rawErr == nil || !strings.Contains(rawErr.Error(), "a second reply") {
				t.Fatalf("%s/direct-setup.wire read as %v, want its second answer", dir, rawErr)
			}
			var creates []ReplyObservation
			for _, r := range replies {
				if bytes.Contains(r.Payload, []byte(`stream_create_response","config":{"name":"CAPTURE_DIRECT"`)) {
					creates = append(creates, r)
				}
			}
			if len(creates) != 2 {
				t.Fatalf("%s: inbox-copies.wire holds %d CAPTURE_DIRECT create answers, want the two the cluster sent", dir, len(creates))
			}
			// The two answers are of one stream create: the same config and creation time. Each
			// names the replicas its sender saw then, so their bytes differ (nats-2 in one, nats-1
			// in the other, in the capture).
			var answers [2]struct {
				Config  json.RawMessage `json:"config"`
				Created string          `json:"created"`
			}
			for i, c := range creates {
				if err := json.Unmarshal(c.Payload, &answers[i]); err != nil {
					t.Fatalf("%s: a CAPTURE_DIRECT create answer at offset %d does not read: %v", dir, c.Offset, err)
				}
			}
			if !bytes.Equal(answers[0].Config, answers[1].Config) || answers[0].Created != answers[1].Created || answers[0].Created == "" {
				t.Fatalf("%s: the two CAPTURE_DIRECT create answers are of different creates: %+v", dir, answers)
			}
			doubled := fmt.Sprintf("at %s offset %d:", source, creates[1].Offset)
			if !errors.Is(err, ErrReplyWithoutRequest) || !strings.Contains(err.Error(), doubled) || strings.Count(err.Error(), ErrReplyWithoutRequest.Error()) != 1 {
				t.Errorf("%s: the join read as %v, want the doubled answer %s rejected alone", dir, err, doubled)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		var got []joined
		for _, j := range view.Joined {
			got = append(got, joined{j.Request.Family, j.Code, j.Provenance})
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: the joined answers are\n%v\nwant\n%v", dir, got, want)
		}
		wantP := map[ReplyCodeKey]int{}
		for _, w := range want {
			wantP[ReplyCodeKey{InstanceID: "capture-accepted", Family: w.family, Code: w.code, Provenance: w.provenance}]++
		}
		if !reflect.DeepEqual(view.P, wantP) {
			t.Errorf("%s: P = %v, want %v", dir, view.P, wantP)
		}
		excluded := map[ReplyExclusion]int{}
		for _, e := range view.Excluded {
			excluded[e.Why]++
		}
		if w := map[ReplyExclusion]int{ExcludedPublishAck: 6, ExcludedNextDelivery: 4}; !reflect.DeepEqual(excluded, w) {
			t.Errorf("%s: the view kept apart %v, want %v: the six publish acknowledgements and the three pulled deliveries with the last pull's answer", dir, excluded, w)
		}
		for _, r := range obs.Requests {
			if r.Family == "CONSUMER.MSG.NEXT" {
				t.Errorf("%s: the core recorded the pull %s", dir, r.Subject)
			}
		}
		// Each requester's own capture holds the answer the view joined to its request.
		for _, row := range []struct {
			file, subject string
			index         int
		}{
			{"api-success.wire", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", 1},
			{"api-json-error.wire", "$JS.API.STREAM.INFO.CAPTURE_MISSING", 2},
			{"api-direct-get-json-body.wire", "$JS.API.DIRECT.GET.CAPTURE_DIRECT", 6},
			{"api-direct-get-missing.wire", "$JS.API.DIRECT.GET.CAPTURE_DIRECT", 7},
			{"api-consumer-names.wire", "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS", 8},
		} {
			raw := rawReply(t, dir, row.file, row.subject)
			j := view.Joined[row.index]
			if j.Request.Subject != row.subject || !bytes.Equal(j.Reply.Payload, raw.Payload) || !reflect.DeepEqual(j.Reply.Header, raw.Header) {
				t.Errorf("%s/%s: the view joined %q to %s, want the requester's own answer to %s", dir, row.file, j.Reply.Payload, j.Request.Subject, row.subject)
			}
		}
		acks := map[string]bool{}
		for _, e := range view.Excluded {
			if e.Why == ExcludedPublishAck {
				acks[string(e.Reply.Payload)] = true
			}
		}
		for _, row := range []struct{ file, subject string }{
			{"publish-success.wire", "capture.stream"},
			{"publish-json-error.wire", "capture.stream"},
			{"stored-one.wire", "notifications.capture.one"},
			{"publish-msgid-first.wire", "notifications.capture.dup"},
			{"publish-msgid-duplicate.wire", "notifications.capture.dup"},
		} {
			if raw := rawReply(t, dir, row.file, row.subject); !acks[string(raw.Payload)] {
				t.Errorf("%s/%s: its acknowledgement %q is not among the publish acknowledgements kept out of P", dir, row.file, raw.Payload)
			}
		}
		// The accepted pull got no answer and the denied one a refusal: neither adds to P.
		for _, file := range []string{"next-accepted.wire", "next-denied.wire"} {
			raw, err := ObserveRawRequest(file, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING", captureInbox, tapCapture(t, dir, file))
			if err != nil || raw.Class != RequestNext || raw.Reply != nil {
				t.Errorf("%s/%s read as %+v, %v, want a pull with no answer", dir, file, raw, err)
			}
		}

		if _, err := JoinReplies(coreRecord(t, lifetimes), replies); !errors.Is(err, ErrReplyWithoutRequest) || !strings.Contains(err.Error(), fmt.Sprintf("at %s offset %d:", source, view.Joined[1].Reply.Offset)) {
			t.Errorf("%s: the answers joined to a record with no request read as %v, want each answer rejected, the stream info's at offset %d among them", dir, err, view.Joined[1].Reply.Offset)
		}
	}
}

// TestADirectGetErrorIsTakenFromItsStatusHeader joins each server's two direct get captures to
// a recorded DIRECT.GET: the get of no message (api-direct-get-missing.wire) has the code of its
// Status line, read here from the capture's bytes, and the get of the stored message
// (api-direct-get-json-body.wire) has code none from its header although its body is JSON holding
// an error object with err_code 10039, which the same body read as a JSON API reply gives.
func TestADirectGetErrorIsTakenFromItsStatusHeader(t *testing.T) {
	t.Parallel()
	const direct = "$JS.API.DIRECT.GET.CAPTURE_DIRECT"
	lifetimes := captureLifetimes(t)
	gets := coreRecord(t, lifetimes, jsapitap.Request{Subject: direct, Reply: captureInbox})
	for n := range tapServers {
		dir := fmt.Sprintf("server-%d", n)
		capture := tapCapture(t, dir, "api-direct-get-missing.wire")
		line := []byte("\r\nNATS/1.0 ")
		at := bytes.Index(capture, line)
		if at < 0 || len(capture) < at+len(line)+3 {
			t.Fatalf("%s/api-direct-get-missing.wire has no status line", dir)
		}
		status := string(capture[at+len(line) : at+len(line)+3])
		if _, err := strconv.Atoi(status); err != nil {
			t.Fatalf("%s/api-direct-get-missing.wire: its status line holds %q, no code", dir, status)
		}
		view, err := JoinReplies(gets, []ReplyObservation{rawReply(t, dir, "api-direct-get-missing.wire", direct)})
		if err != nil {
			t.Fatal(err)
		}
		wantP := map[ReplyCodeKey]int{{InstanceID: "capture-accepted", Family: "DIRECT.GET", Code: status, Provenance: ReplyDirectGetHeader}: 1}
		if !reflect.DeepEqual(view.P, wantP) {
			t.Errorf("%s: the get of no message gives P = %v, want %v", dir, view.P, wantP)
		}

		stored := rawReply(t, dir, "api-direct-get-json-body.wire", direct)
		var body struct {
			Error *JSONErrorReply `json:"error"`
		}
		if err := json.Unmarshal(stored.Payload, &body); err != nil || body.Error == nil || body.Error.ErrCode != 10039 || stored.Header == nil || stored.Header.Status != 0 {
			t.Fatalf("%s/api-direct-get-json-body.wire: the stored body %q (%v) and header %+v are not a JSON error object with err_code 10039 under a header with no status", dir, stored.Payload, err, stored.Header)
		}
		view, err = JoinReplies(gets, []ReplyObservation{stored})
		if err != nil {
			t.Fatal(err)
		}
		wantP = map[ReplyCodeKey]int{{InstanceID: "capture-accepted", Family: "DIRECT.GET", Code: "none", Provenance: ReplyDirectGetHeader}: 1}
		if !reflect.DeepEqual(view.P, wantP) {
			t.Errorf("%s: the get of the stored message gives P = %v, want %v", dir, view.P, wantP)
		}
		info := coreRecord(t, lifetimes, jsapitap.Request{Subject: "$JS.API.STREAM.INFO.CAPTURE_DIRECT", Reply: captureInbox})
		view, err = JoinReplies(info, []ReplyObservation{{Source: stored.Source, Offset: stored.Offset, Subject: stored.Subject, Payload: stored.Payload}})
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Joined) != 1 || view.Joined[0].Code != "10039" || view.Joined[0].Provenance != ReplyJSONBody {
			t.Errorf("%s: the stored body read as a JSON API reply joined as %+v, want err_code 10039 from the body", dir, view.Joined)
		}
	}
}

// TestAPublishRetryIsSeenWithItsMessageId reads each server's two publishes with one
// Nats-Msg-Id: the stream subscriber saw both (publish-copies.wire), the first's acknowledgement
// stores the message and the second's names that same message a duplicate (publish-msgid-first.wire,
// publish-msgid-duplicate.wire), while the publish before them (stored-one.wire) stored its own;
// so two publishes stored one message. The publishes add no API request to the core's record, and
// the view keeps every acknowledgement out of P.
func TestAPublishRetryIsSeenWithItsMessageId(t *testing.T) {
	t.Parallel()
	lifetimes := captureLifetimes(t)
	for n := range tapServers {
		dir := fmt.Sprintf("server-%d", n)
		copies := capturedMessages(t, dir, "publish-copies.wire")
		var retried []WireFrame
		for _, f := range copies {
			class, err := ClassifyRequestSubject(f.Subject)
			if err != nil || class != RequestStreamPublish {
				t.Errorf("%s: the copy of %s is %q (%v), want a stream publish", dir, f.Subject, class, err)
			}
			if f.Subject == "notifications.capture.dup" {
				retried = append(retried, f)
			}
		}
		if len(retried) != 2 {
			t.Fatalf("%s/publish-copies.wire holds %d copies of the retried publish, want 2", dir, len(retried))
		}
		first, _ := retried[0].Header.Value("Nats-Msg-Id")
		second, _ := retried[1].Header.Value("Nats-Msg-Id")
		if first == "" || first != second || retried[0].Reply != captureInbox || retried[1].Reply != captureInbox || !bytes.Equal(retried[0].Payload, retried[1].Payload) {
			t.Errorf("%s: the two copies carry Nats-Msg-Id %q and %q, replies %q and %q, want one id on two sends of one message", dir, first, second, retried[0].Reply, retried[1].Reply)
		}
		obs := recordThroughTheCore(t, lifetimes, copies)
		if len(obs.Requests) != 0 || obs.Q()["capture-accepted"] != 0 {
			t.Errorf("%s: the publishes added requests %+v to the core's record, want none", dir, obs.Requests)
		}
		replies := []ReplyObservation{
			rawReply(t, dir, "stored-one.wire", "notifications.capture.one"),
			rawReply(t, dir, "publish-msgid-first.wire", "notifications.capture.dup"),
			rawReply(t, dir, "publish-msgid-duplicate.wire", "notifications.capture.dup"),
		}
		view, err := JoinReplies(obs, replies)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Joined) != 0 || len(view.P) != 0 || len(view.Excluded) != 3 {
			t.Fatalf("%s: the acknowledgements joined %d answers, P %v, kept %d apart, want all three kept apart", dir, len(view.Joined), view.P, len(view.Excluded))
		}
		var acks []PublishAck
		for _, e := range view.Excluded {
			if e.Why != ExcludedPublishAck || e.Ack == nil {
				t.Fatalf("%s: %q was kept apart as %s, want a publish acknowledgement", dir, e.Reply.Payload, e.Why)
			}
			acks = append(acks, *e.Ack)
		}
		one, stored, duplicate := acks[0], acks[1], acks[2]
		if stored.Stream != "ENVOY_NOTIFICATIONS" || stored.Duplicate || stored.Error != nil || stored.Sequence == 0 {
			t.Errorf("%s: the first publish's acknowledgement is %+v, want a new message stored in ENVOY_NOTIFICATIONS", dir, stored)
		}
		if duplicate.Stream != stored.Stream || !duplicate.Duplicate || duplicate.Sequence != stored.Sequence {
			t.Errorf("%s: the retry's acknowledgement is %+v, want message %d named a duplicate", dir, duplicate, stored.Sequence)
		}
		if one.Stream != stored.Stream || one.Duplicate || one.Sequence == stored.Sequence {
			t.Errorf("%s: stored-one's acknowledgement is %+v, want a message of its own before %d", dir, one, stored.Sequence)
		}
	}
}
