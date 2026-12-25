//go:build natslive

package nativeaccounts_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

// layout is a layout whose users are fresh nkeys and whose fan-out's users sit in fanout.
func layout(t *testing.T, fanout string) nativeaccounts.Layout {
	t.Helper()
	key := func() string {
		_, public := testnats.User(t)
		return public
	}
	operators := map[string]string{}
	for _, account := range nativeaccounts.StoreAccounts {
		operators[account] = key()
	}
	return nativeaccounts.Layout{
		FanoutAccount: fanout, Fanout: []string{key()}, RoleService: key(), Writer: key(), Operators: operators, Ready: key(),
	}
}

// A layout that puts fan-out's users in any store account, each of which has JetStream, renders no
// configuration: Accounts refuses it (nativeaccounts.ErrFanoutWithJetStream), so a rig or harness
// built on it refuses to start. One that puts them beside another identity, the writer's, is
// refused as well; the layout of fan-out's own account renders it with JetStream disabled.
func TestALayoutThatPutsFanoutInAJetStreamAccountIsRefused(t *testing.T) {
	for _, account := range nativeaccounts.StoreAccounts {
		if accounts, err := nativeaccounts.Accounts(layout(t, account)); !errors.Is(err, nativeaccounts.ErrFanoutWithJetStream) {
			t.Errorf("fan-out's users in %s rendered %q, %v; want the refusal of an account with JetStream", account, accounts, err)
		}
	}
	if accounts, err := nativeaccounts.Accounts(layout(t, nativeaccounts.ServingAccount)); err == nil || !strings.Contains(err.Error(), "holds another identity") {
		t.Errorf("fan-out's users beside the writer in %s rendered %q, %v; want the refusal of an account that holds another identity", nativeaccounts.ServingAccount, accounts, err)
	}
	accounts, err := nativeaccounts.Accounts(layout(t, nativeaccounts.FanoutAccount))
	if err != nil {
		t.Fatalf("the layout with fan-out's users in %s: %v", nativeaccounts.FanoutAccount, err)
	}
	if want := `"` + nativeaccounts.FanoutAccount + "\" {\n    jetstream: disabled\n"; !strings.Contains(accounts, want) {
		t.Fatalf("the layout renders %s without JetStream disabled: %s", nativeaccounts.FanoutAccount, accounts)
	}
}

// A Placement that puts envoy_context_records in a serving account asks for a crossing from that
// serving account into the store account of ENVOY_NOTIFICATIONS, the bucket's source into the
// stream (contextSource): Accounts renders no configuration, and its refusal names that crossing,
// JetStream's API from ServingAccount into NotificationsAccount, among every crossing it refuses.
func TestCrossRefusesACrossingFromAServingAccountIntoAStoreAccount(t *testing.T) {
	t.Parallel()
	l := layout(t, nativeaccounts.FanoutAccount)
	l.Placement = nativeaccounts.Placement{store.ContextRecordsStream: nativeaccounts.ServingAccount}
	accounts, err := nativeaccounts.Accounts(l)
	want := "$JS.API.> crosses from " + nativeaccounts.ServingAccount + " into " + nativeaccounts.NotificationsAccount
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("envoy_context_records placed in %s: Accounts answered %v and a configuration of %d bytes; want a refusal naming the crossing %q", nativeaccounts.ServingAccount, err, len(accounts), want)
	}
}

// The rig's rows of catch-up are INFRA-7057 spec v24's, with v43's response threshold, and no more,
// the Addition rows left out: catch-up's answering identity sits in the Serving account, where v24
// line 230 puts catch-up's RPC, and its storage identity, for now, in the store account, as
// catch-up's own rig keeps it; the Session account imports catch-up's session verbs from the Serving
// account (v24 lines 230 and 398) with catch-up's response threshold R, 30 minutes (v43 line 441),
// and the live frames that identity sends (v24 line 231); and each session user publishes its own
// session verbs and no other subject of catch-up's (v24 line 230).
func TestTheCatchupAccountsImportsAreExactlyTheLayoutsRows(t *testing.T) {
	t.Parallel()
	for user, want := range map[string]string{natscred.CatchupAnswerUser: nativeaccounts.ServingAccount, natscred.CatchupStoreUser: nativeaccounts.StoreAccount} {
		if got, ok := nativeaccounts.CatchupAccount(user); !ok || got != want {
			t.Errorf("catch-up's %s is placed in %q, %t; want %s", user, got, ok, want)
		}
	}
	if got, ok := nativeaccounts.CatchupAccount("catchup-other"); ok {
		t.Errorf("a user that is no kind of catch-up's is placed in %s", got)
	}

	rows := []nativeaccounts.Crossing{
		{Into: nativeaccounts.SessionAccount, From: nativeaccounts.ServingAccount, Subject: "envoy.catchup.v1.*.session.>", Served: true, ResponseThreshold: 30 * time.Minute},
		{Into: nativeaccounts.SessionAccount, From: nativeaccounts.ServingAccount, Subject: "envoy.live.session.>", Delivered: true, Served: true},
	}
	var got []nativeaccounts.Crossing
	for _, c := range nativeaccounts.Crossings(nativeaccounts.FanoutAccount, nil, 0, nil) {
		if !c.Addition && (c.From == nativeaccounts.ServingAccount || strings.HasPrefix(c.Subject, "envoy.catchup.")) {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, rows) {
		t.Errorf("the rig's catch-up crossings are %+v, want exactly %+v", got, rows)
	}

	const sid = "ses_catchup_rows"
	publish, _ := nativeaccounts.SessionGrant(sid)
	var verbs []string
	for _, subject := range publish {
		if strings.HasPrefix(subject, "envoy.catchup.") {
			verbs = append(verbs, subject)
		}
	}
	if want := []string{"envoy.catchup.v1.*.session." + sid + ".>"}; !slices.Equal(verbs, want) {
		t.Errorf("session %s's grant publishes %v of catch-up's subjects, want exactly %v", sid, verbs, want)
	}

	l := layout(t, nativeaccounts.FanoutAccount)
	_, key := testnats.User(t)
	l.Sessions = []nativeaccounts.Session{{ID: sid, NKey: key}}
	accounts, err := nativeaccounts.Accounts(l)
	if err != nil {
		t.Fatalf("render the rig's layout: %v", err)
	}
	for _, line := range []string{
		`{ service: "envoy.catchup.v1.*.session.>", accounts: ["` + nativeaccounts.SessionAccount + `"], response_threshold: "30m0s" }`,
		`{ service: { account: "` + nativeaccounts.ServingAccount + `", subject: "envoy.catchup.v1.*.session.>" }, to: "envoy.catchup.v1.*.session.>" }`,
		`{ stream: "envoy.live.session.>", accounts: ["` + nativeaccounts.SessionAccount + `"] }`,
		`{ stream: { account: "` + nativeaccounts.ServingAccount + `", subject: "envoy.live.session.>" } }`,
		`"envoy.catchup.v1.*.session.` + sid + `.>"`,
	} {
		if !strings.Contains(accounts, line) {
			t.Errorf("the rendered layout holds no %s:\n%s", line, accounts)
		}
	}
}

// Fan-out's storage user confirms a registration as store.Owner.ConfirmRegistration does, across
// its account's imports: it reads envoy_context_records' stream information, from which the
// head-record adapter reads the bucket source's recovery records, reads the head key at the
// stream's leader, and writes the confirmed head on the head key, conditional on the registration's
// revision. The grant holds no other key of the bucket: a write of the context's topic key is
// refused.
func TestTheFanoutUserMayWriteTheRegistrationConfirmation(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	heads := fanouttest.ContextHeads(t, ops)
	context := heads.Context("ses_confirm", "infra", false, "INFRA")
	const topic = "notifications.team.alpha"
	cut := context.Register(topic)

	conn, _ := rig.ConnectFanout(t, 1)
	client := &bus.Client{Conn: conn}
	ctx := testnats.Context(t)
	if _, err := client.StreamStatus(ctx, store.ContextRecordsStream, ""); err != nil {
		t.Fatalf("read %s's information as fan-out's storage user: %v", store.ContextRecordsStream, err)
	}
	subject, err := native.ContextHeadKeySubject(context.SID, context.Ctx)
	if err != nil {
		t.Fatalf("the head key subject: %v", err)
	}
	stored, err := client.LastBySubject(ctx, store.ContextRecordsStream, subject)
	if err != nil {
		t.Fatalf("read the head key at the leader as fan-out's storage user: %v", err)
	}
	head := context.Head()
	stream, err := native.RegistrationStream("confirming-stream")
	if err != nil {
		t.Fatalf("the registration stream: %v", err)
	}
	head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: stream}
	value, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("encode the confirmed head: %v", err)
	}
	if _, err := client.PublishIfLastSubjectSequence(ctx, store.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: value}, "", stored.Sequence); err != nil {
		t.Fatalf("write the confirmation on the head key's revision %d as fan-out's storage user: %v", stored.Sequence, err)
	}

	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatalf("the topic digest: %v", err)
	}
	topicKey, err := native.ContextTopicKeySubject(context.SID, context.Ctx, digest)
	if err != nil {
		t.Fatalf("the topic key subject: %v", err)
	}
	if err := conn.Publish(topicKey, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", topicKey, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush after the publish on %s: %v", topicKey, err)
	}
	// The server refuses a publish outside the grant before it answers the flush after it, and
	// nats.go keeps that refusal as the connection's last error.
	if last := conn.LastError(); last == nil || !strings.Contains(last.Error(), "Publish to \""+topicKey+"\"") {
		t.Fatalf("the publish on %s as fan-out's storage user: last error %v, want the server's permissions refusal", topicKey, last)
	}
}

// The test writer stores a writer's message on the broker's wake lane and on the notice lane in
// the rig's ENVOY_NOTIFICATIONS, which captures both lanes (NotificationsSubjects) and lets the
// serving account cross into each.
func TestAWritersPublishOnEachLaneIsStoredInTheRig(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	fanouttest.Stores(t, rig.ConnectOperators(t, 0), fanouttest.Options{})
	js, err := rig.Connect(t, 0, rig.Writer).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	const sid = "ses_lane_writer"
	wake, err := native.BrokerWakeSubject(sid)
	if err != nil {
		t.Fatalf("the broker's wake lane: %v", err)
	}
	notice, err := native.NoticeSubject("INFRA", sid)
	if err != nil {
		t.Fatalf("the notice lane: %v", err)
	}
	for _, lane := range []string{wake, notice} {
		// A publish the server refuses gets no answer, so the wait for the store's is bounded well
		// above the milliseconds a stored publish takes on the rig.
		ack, err := js.Publish(lane, []byte("{}"), natsgo.MsgId("writer-"+lane), natsgo.AckWait(10*time.Second))
		if err != nil || ack.Stream != bus.Stream {
			t.Fatalf("store the writer's publish on %s: %+v, %v; want it stored in %s", lane, ack, err, bus.Stream)
		}
	}
}

func TestOnlyFanoutMayReadTheLivenessMessageAtItsLeader(t *testing.T) {
	const request = "$JS.API.STREAM.MSG.GET.KV_envoy_fanout_liveness"
	bucketName := "envoy_fanout_liveness"

	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	ctx := testnats.Context(t)
	bucket, err := ops.JetStream(fanouttest.LivenessStream).KeyValue(ctx, bucketName)
	if err != nil {
		t.Fatalf("open the liveness bucket: %v", err)
	}
	conn, proxy := rig.ConnectFanout(t, 1)
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			key := "marker_" + operation
			if _, err := bucket.Put(ctx, key, []byte("live")); err != nil {
				t.Fatalf("store the liveness key: %v", err)
			}
			var err error
			if operation == "DEL" {
				err = bucket.Delete(ctx, key)
			} else {
				err = bucket.Purge(ctx, key)
			}
			if err != nil {
				t.Fatalf("store the %s marker: %v", operation, err)
			}
			subject := fanouttest.LivenessSubject(key)
			recorded := proxy.RecordAnswers(request, fanouttest.LastRead(subject))
			msg, err := (&bus.Client{Conn: conn}).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, subject)
			if err != nil {
				t.Fatalf("fan-out's leader read of the %s marker: %v", operation, err)
			}
			if got := natsgo.Header(msg.Header).Get("KV-Operation"); got != operation {
				t.Fatalf("fan-out's leader read returned operation %q, want %s", got, operation)
			}
			if len(recorded.Answers()) != 1 {
				t.Fatalf("the proxy recorded %d leader answers, want one", len(recorded.Answers()))
			}
		})
	}

	for _, row := range []struct {
		name    string
		user    testnats.CatchupUser
		subject string
	}{
		{"wrong stream", rig.Fanout, "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"},
		{"consumer API", rig.Fanout, "$JS.API.CONSUMER.INFO.KV_envoy_fanout_liveness.any"},
		{"writer identity", rig.Writer, request},
		{"role-service identity", rig.RoleService, request},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := rig.Connect(t, 1, row.user)
			if err := conn.Publish(row.subject, []byte("{}")); err != nil {
				t.Fatalf("send the disallowed request: %v", err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the disallowed request: %v", err)
			}
			if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) ||
				!strings.Contains(err.Error(), `Publish to "`+row.subject+`"`) {
				t.Fatalf("the request on %s answered %v, want its permissions refusal", row.subject, err)
			}
		})
	}
}

// ENVOY_CONTROL sits in the Notifications account beside ENVOY_NOTIFICATIONS, not in the Store
// account where nativeaccounts would put a stream it does not list, and fan-out's storage user
// reaches it across its account's imports: it installs a control-fence version on
// notifications.envoy.control.fanout.fence.0 expecting the subject empty, stores a pass copy on
// notifications.envoy.control.fanout.pass under that version, and reads the stream's information
// and each subject's last message at the stream's leader. Its publish of catch-up's witness,
// notifications.envoy.control.catchup.witness, is refused.
func TestEnvoyControlSitsWithNotificationsAndFanoutReachesItsSubjects(t *testing.T) {
	const fence, pass, witness = "notifications.envoy.control.fanout.fence.0", "notifications.envoy.control.fanout.pass", "notifications.envoy.control.catchup.witness"
	if got := nativeaccounts.AccountOf(topology.ControlStream); got != nativeaccounts.NotificationsAccount {
		t.Fatalf("nativeaccounts places %s in %s, want %s beside %s", topology.ControlStream, got, nativeaccounts.NotificationsAccount, bus.Stream)
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	ctx := testnats.Context(t)
	if _, err := (&bus.Client{Conn: ops.AccountConn(nativeaccounts.NotificationsAccount)}).StreamStatus(ctx, topology.ControlStream, ""); err != nil {
		t.Fatalf("read %s in %s as its operator: %v", topology.ControlStream, nativeaccounts.NotificationsAccount, err)
	}

	conn, _ := rig.ConnectFanout(t, 1)
	client := &bus.Client{Conn: conn}
	body, err := listenerwire.EncodeFanout(listenerwire.FanoutFence{Term: 1, Holder: "replica-a", Phase: listenerwire.FanoutPhaseAcquiring})
	if err != nil {
		t.Fatalf("encode the control fence: %v", err)
	}
	fenceSeq, err := client.PublishIfLastSubjectSequence(ctx, topology.ControlStream, bus.SubjectWrite{Subject: fence, Data: body}, "", 0)
	if err != nil {
		t.Fatalf("install the control fence on %s as fan-out's storage user: %v", fence, err)
	}
	passSeq, err := client.PublishIfLastSubjectSequence(ctx, topology.ControlStream, bus.SubjectWrite{Subject: pass, Data: []byte(`{"test":"copy"}`)}, fence, fenceSeq)
	if err != nil {
		t.Fatalf("store a pass copy on %s under the control fence at %d as fan-out's storage user: %v", pass, fenceSeq, err)
	}
	status, err := client.StreamStatus(ctx, topology.ControlStream, "")
	if err != nil || status.ID == "" || status.LastSequence != passSeq {
		t.Fatalf("read %s's information as fan-out's storage user: %+v, %v; want an identity and the pass copy's sequence %d last", topology.ControlStream, status, err, passSeq)
	}
	for subject, seq := range map[string]uint64{fence: fenceSeq, pass: passSeq} {
		if msg, err := client.LastBySubject(ctx, topology.ControlStream, subject); err != nil || msg.Sequence != seq {
			t.Fatalf("read %s's last message at %s's leader as fan-out's storage user: %d, %v; want %d", subject, topology.ControlStream, msg.Sequence, err, seq)
		}
	}

	if err := conn.Publish(witness, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", witness, err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush after the publish on %s: %v", witness, err)
	}
	if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), `Publish to "`+witness+`"`) {
		t.Fatalf("the publish on %s as fan-out's storage user answered %v, want its permissions refusal", witness, err)
	}
}
