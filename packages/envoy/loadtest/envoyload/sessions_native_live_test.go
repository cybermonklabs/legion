//go:build natslive

package envoyload

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// nativeTestProject is the project of the test's contexts and of the sender's direct mail.
const nativeTestProject = "INFRA"

func TestTheNativeDriverDeliversAFollowedTopicAndADirectMessageWithReceipts(t *testing.T) {
	for _, layout := range []string{NativeLayoutScan, NativeLayoutRouter} {
		t.Run(layout, func(t *testing.T) { nativeDriverDelivers(t, NativeSetup{Layout: layout, Partitions: 2}) })
	}
}

func nativeDriverDelivers(t *testing.T, setup NativeSetup) {
	t.Helper()
	const sender, recipient = "ses_native_sender", "ses_native_recipient"
	const topic = "notifications.team.native-driver"
	sessions := map[string]testnats.CatchupUser{}
	var users []nativeaccounts.Session
	for _, sid := range []string{sender, recipient} {
		seed, public := testnats.User(t)
		sessions[sid] = testnats.CatchupUser{Seed: seed, Public: public}
		users = append(users, nativeaccounts.Session{ID: sid, NKey: public})
	}
	durables := []string{router.Durable()}
	if setup.Layout == NativeLayoutScan {
		durables = nil
		for p := range setup.Partitions {
			durables = append(durables, scan.Durable(p))
		}
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: setup.Partitions, Sessions: users})
	operators := rig.ConnectOperators(t, 0)
	if _, err := ApplyNativeSetup(testwait.Context(t), operators.Conn, setup, NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 32 << 20, Control: 16 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	control, err := operators.JetStream(topology.ControlStream).Stream(testwait.Context(t), topology.ControlStream)
	if err != nil {
		t.Fatalf("the setup's control stream before fan-out starts: %v", err)
	}
	if identity := control.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]; !native.ValidStreamID(identity) {
		t.Fatalf("the setup's control stream has no valid identity: %q", identity)
	}
	notifications, err := operators.JetStream(bus.Stream).Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("the setup's notifications stream before fan-out starts: %v", err)
	}
	config := notifications.CachedInfo().Config
	if !config.DenyDelete || !config.DenyPurge || config.AllowMsgTTL {
		t.Fatalf("the setup must retain notifications until their age: deny_delete=%t, deny_purge=%t, allow_msg_ttl=%t",
			config.DenyDelete, config.DenyPurge, config.AllowMsgTTL)
	}
	for _, bucket := range nativeaccounts.ReaderBuckets {
		stream := "KV_" + bucket
		for p := range setup.Partitions {
			if _, err := operators.JetStream(stream).Consumer(testwait.Context(t), stream, scan.ReaderDurable(bucket, p)); err != nil {
				t.Fatalf("reader %s partition %d before fan-out starts: %v", bucket, p, err)
			}
		}
	}
	fanout, _ := rig.ConnectFanout(t, 1)
	refusal, cancel := context.WithTimeout(testwait.Context(t), 250*time.Millisecond)
	defer cancel()
	if err := nativeAPI(refusal, fanout, "$JS.API.STREAM.CREATE.benchmark_forbidden", map[string]any{
		"name": "benchmark_forbidden", "subjects": []string{"benchmark.forbidden"},
	}, nil); err == nil {
		t.Fatal("fan-out created a stream from its JetStream-disabled serving account")
	}
	startFanoutProto(t, rig, setup, rig.URLs())

	ops, err := NewNATSNativeOps(NATSNativeOpsConfig{
		Live: func(sid, ctx string) (*nats.Conn, error) {
			prefix, err := native.SessionReplyPrefix(sid, ctx)
			if err != nil {
				return nil, err
			}
			return rig.Connect(t, 2, sessions[sid], nats.CustomInboxPrefix(prefix)), nil
		},
		Stores:  operators.Conn,
		Project: nativeTestProject,
	})
	if err != nil {
		t.Fatalf("the native operations: %v", err)
	}
	driver, err := NewNativeSessions(NativeSessionsConfig{Ops: ops, Seed: 20903})
	if err != nil {
		t.Fatalf("the native driver: %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	done := AnswerPolicy{DoneShare: 1}
	for _, spec := range []SessionSpec{{ID: sender, Policy: done}, {ID: recipient, Topics: []string{topic}, Policy: done}} {
		if err := driver.StartSession(testwait.Context(t), spec); err != nil {
			t.Fatalf("start %s: %v", spec.ID, err)
		}
	}
	if err := driver.SendDirect(testwait.Context(t), sender, recipient, "a direct message over the native path"); err != nil {
		t.Fatalf("send the direct message: %v", err)
	}
	if err := driver.PublishTopic(testwait.Context(t), sender, topic, "a followed topic over the native path"); err != nil {
		t.Fatalf("publish on the followed topic: %v", err)
	}

	want := []string{contracts.AgentSubject(nativeTestProject, recipient), topic}
	frames := testwait.Until(t, "the recipient's frames of the direct message and the topic", func() ([]FrameTranscript, bool) {
		var got []FrameTranscript
		for _, frame := range driver.Transcripts() {
			if frame.SessionID == recipient {
				got = append(got, frame)
			}
		}
		return got, len(got) >= len(want)
	})
	if len(frames) != len(want) {
		t.Fatalf("the recipient read %d frames, want %d: %+v", len(frames), len(want), frames)
	}
	for i, frame := range frames {
		if frame.Subject != want[i] || frame.AnswerWord != "done" || frame.AnswerErr != "" || frame.StreamSeq == 0 || frame.StoredAt.IsZero() {
			t.Errorf("frame %d is %+v; want the copy of %s, answered done with its source's sequence and stored time", i, frame, want[i])
		}
	}
	if !slices.IsSortedFunc(frames, func(a, b FrameTranscript) int { return int(a.StreamSeq) - int(b.StreamSeq) }) {
		t.Errorf("the recipient read its frames out of source order: %+v", frames)
	}

	ctx, err := native.ContextID(recipient, native.ProjectScopePerson, false, []string{nativeTestProject})
	if err != nil {
		t.Fatalf("the recipient's context: %v", err)
	}
	for name, want := range map[string]int64{native.MailboxStream: 64 << 20, bus.Stream: 32 << 20, topology.ControlStream: 16 << 20} {
		stream, err := operators.JetStream(name).Stream(testwait.Context(t), name)
		if err != nil {
			t.Fatalf("read the setup's stream %s: %v", name, err)
		}
		if got := stream.CachedInfo().Config.MaxBytes; got != want {
			t.Errorf("%s's hard limit is %d, want the setup's M %d", name, got, want)
		}
	}
	positions, err := operators.JetStream("KV_"+native.PositionsBucket).KeyValue(testwait.Context(t), native.PositionsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.PositionsBucket, err)
	}
	key, err := native.NativePositionKey(recipient, ctx)
	if err != nil {
		t.Fatalf("the recipient's position key: %v", err)
	}
	last := frames[len(frames)-1]
	position := testwait.Until(t, "the recipient's receipt of its last frame", func() (native.NativePosition, bool) {
		entry, err := positions.Get(testwait.Context(t), key)
		if err != nil {
			return native.NativePosition{}, false
		}
		p, err := native.DecodeNativePosition(entry.Value())
		if err != nil {
			t.Fatalf("decode the recipient's position: %v", err)
		}
		return p, p.SourceSeq == last.StreamSeq
	})
	if position.Outcome != native.OutcomeHandled || position.SourceStreamID != last.StreamID || position.MailboxSeq == 0 {
		t.Errorf("the recipient's position is %+v; want the handled copy of source %d", position, last.StreamSeq)
	}
	presence, err := operators.JetStream("KV_"+native.PresenceBucket).KeyValue(testwait.Context(t), native.PresenceBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.PresenceBucket, err)
	}
	keys, err := presence.ListKeys(testwait.Context(t))
	if err != nil {
		t.Fatalf("list %s: %v", native.PresenceBucket, err)
	}
	present := false
	for k := range keys.Keys() {
		present = present || strings.HasPrefix(k, recipient+".")
	}
	if !present {
		t.Errorf("%s holds no presence of %s", native.PresenceBucket, recipient)
	}

	// A restarted recipient resumes each context after the last copy its previous run handled, as
	// a client resumes: it reads the copy stored after its restart and no copy its previous run
	// read, and its receipt writes its position at the revision that run left.
	if err := driver.StopSession(testwait.Context(t), recipient); err != nil {
		t.Fatalf("stop %s: %v", recipient, err)
	}
	// A native session has no listener, so its stop names none, in the form the record's schema
	// takes.
	for _, stop := range driver.Stops() {
		if stop.ListenerInstance != nil {
			t.Errorf("the native stop of %s names listener %q, want none", stop.SessionID, *stop.ListenerInstance)
		}
		validatesAs(t, "#/$defs/session_stop", stop)
	}
	if err := driver.StartSession(testwait.Context(t), SessionSpec{ID: recipient, Topics: []string{topic}, Policy: done}); err != nil {
		t.Fatalf("restart %s: %v", recipient, err)
	}
	if err := driver.PublishTopic(testwait.Context(t), sender, topic, "a followed topic after the recipient's restart"); err != nil {
		t.Fatalf("publish after the restart: %v", err)
	}
	all := testwait.Until(t, "the restarted recipient's frame of the topic published after its restart", func() ([]FrameTranscript, bool) {
		var got []FrameTranscript
		for _, frame := range driver.Transcripts() {
			if frame.SessionID == recipient {
				got = append(got, frame)
			}
		}
		return got, len(got) > 0 && got[len(got)-1].StreamSeq > last.StreamSeq
	})
	var stored []StoredMessage
	read := map[uint64]int{}
	for _, frame := range all {
		read[frame.MailboxSeq]++
		if !slices.ContainsFunc(stored, func(m StoredMessage) bool { return m.StreamSeq == frame.StreamSeq }) {
			stored = append(stored, StoredMessage{StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt})
		}
	}
	counts := DeliveryAccounting{MailboxCopies: true}.CountStorageToReceipt(stored, staticEligibility{recipient + "/" + ctx}, all, nil)
	if len(all) != len(want)+1 || read[0] != 0 || counts.Reread == nil || *counts.Reread != 0 {
		t.Errorf("the recipient read %d frames over its restart, of mailbox copies %v, a reread of %s; want %d frames of distinct copies, none read again",
			len(all), read, workloadRaw(counts.Reread), len(want)+1)
	}
	if after := all[len(all)-1]; after.AnswerWord != "done" || after.AnswerErr != "" {
		t.Errorf("the restarted recipient's frame is %+v, want it answered done with its position written", after)
	}
}

// startFanoutProto starts fanoutproto on rig's cluster at urls, its servers' or proxies of them,
// with settings, each NAME=value, added to the ones the driver sets as a run's fanoutproto build
// adds its own, and answers the process, whose output holds its log lines.
func startFanoutProto(t *testing.T, rig *fanouttest.Rig, setup NativeSetup, urls []string, settings ...string) *cmdtest.Process {
	t.Helper()
	standIn, err := NewBrokerStandIn(BrokerStandInConfig{
		BearerToken:    "fanout",
		ProjectRepos:   map[string][]string{nativeTestProject: {}},
		PublicProjects: []string{nativeTestProject},
	})
	if err != nil {
		t.Fatal(err)
	}
	broker := httptest.NewServer(standIn)
	t.Cleanup(broker.Close)
	dir := t.TempDir()
	seed, token := filepath.Join(dir, "seed"), filepath.Join(dir, "token")
	for name, value := range map[string]string{seed: rig.Fanout.Seed, token: "fanout"} {
		if err := os.WriteFile(name, []byte(value), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-fanoutproto", Dir: filepath.Join("..", ".."), Target: "./cmd/fanoutproto"})
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"ENVOY_FANOUT_LAYOUT=" + setup.Layout,
		"ENVOY_FANOUT_NATS_URLS=" + strings.Join(urls, ","),
		"ENVOY_FANOUT_CREDENTIALS_FILE=" + seed,
		"ENVOY_FANOUT_HOLDER=native-driver-test",
		"ENVOY_FANOUT_PARTITIONS=" + strconv.FormatUint(uint64(setup.Partitions), 10),
		"ENVOY_FANOUT_CONTEXT_CAP=8",
		"ENVOY_FANOUT_PROJECTS=" + nativeTestProject,
		"ENVOY_FANOUT_CIPHER_URL=" + broker.URL,
		"ENVOY_FANOUT_CIPHER_TOKEN_FILE=" + token,
		"ENVOY_FANOUT_DISPATCH_URL=" + broker.URL,
		"ENVOY_FANOUT_DISPATCH_TOKEN_FILE=" + token,
	}, settings...)
	process := cmdtest.Start(t, "fanoutproto", cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("fanoutproto output:\n%s", process.Output.String())
		}
	})
	return process
}

// On a three-server cluster, another writer updates a context's head between the harness's
// registration and its confirmation, so the server refuses the confirmation's update: with 10071
// where the other update is stored before it arrives, and with 10164 where the other update is
// still being applied, as the replicated bucket of a run refused it. The harness reads the head
// back once the other update lands: where it is the same confirmation, the registration stands at
// the other writer's revision; where it holds another registration, the registration fails, naming
// the head it found.
func TestARefusedConfirmationStandsOnlyWhereAnotherWriterStoredTheSameRegistration(t *testing.T) {
	ctx := testwait.Context(t)
	setup := NativeSetup{Layout: NativeLayoutScan, Partitions: 1}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: []string{scan.Durable(0)}, Partitions: setup.Partitions})
	operators := rig.ConnectOperators(t, 0)
	if _, err := ApplyNativeSetup(ctx, operators.Conn, setup, NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 32 << 20, Control: 16 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	ops, err := NewNATSNativeOps(NATSNativeOpsConfig{
		Live:    func(string, string) (*nats.Conn, error) { return nil, errors.New("the test opens no live subject") },
		Stores:  operators.Conn,
		Project: nativeTestProject,
	})
	if err != nil {
		t.Fatalf("the native operations: %v", err)
	}
	writer, err := jetstream.New(operators.Conn("KV_" + native.ContextRecordsBucket))
	if err != nil {
		t.Fatal(err)
	}
	heads := &interposedHeads{KeyValue: ops.heads, writer: writer}
	ops.heads = heads
	another, err := nativeChangeID()
	if err != nil {
		t.Fatal(err)
	}
	sameRegistration := func(confirmation []byte) []byte { return confirmation }
	anotherRegistration := func(confirmation []byte) []byte {
		head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](confirmation)
		if err != nil {
			t.Fatal(err)
		}
		head.Registration.ID, head.Change.ID = another, another
		other, err := listenerwire.EncodeCatchup(head)
		if err != nil {
			t.Fatal(err)
		}
		return other
	}
	projects := []string{nativeTestProject}
	for _, row := range []struct {
		name, sid string
		inFlight  bool
		refusal   jetstream.ErrorCode
		other     func(confirmation []byte) []byte
		refused   string
	}{
		{name: "same registration stored first", sid: "ses_confirm_same_stored", refusal: jetstream.JSErrCodeStreamWrongLastSequence, other: sameRegistration},
		{name: "same registration in flight", sid: "ses_confirm_same_inflight", inFlight: true, refusal: jetstream.JSErrCodeStreamWrongLastSequenceConstant, other: sameRegistration},
		{name: "another registration stored first", sid: "ses_confirm_other_stored", refusal: jetstream.JSErrCodeStreamWrongLastSequence, other: anotherRegistration, refused: "holds registration " + another},
		{name: "another registration in flight", sid: "ses_confirm_other_inflight", inFlight: true, refusal: jetstream.JSErrCodeStreamWrongLastSequenceConstant, other: anotherRegistration, refused: "holds registration " + another},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctxID, err := native.ContextID(row.sid, native.ProjectScopePerson, false, projects)
			if err != nil {
				t.Fatal(err)
			}
			key, err := native.ContextHeadKey(row.sid, ctxID)
			if err != nil {
				t.Fatal(err)
			}
			heads.other, heads.inFlight, heads.refusal, heads.pending = row.other, row.inFlight, nil, nil
			reg, err := ops.Register(ctx, row.sid, ctxID, projects, []string{"notifications.team.confirm-race"})
			var apiErr *jetstream.APIError
			if !errors.As(heads.refusal, &apiErr) || apiErr.ErrorCode != row.refusal {
				t.Fatalf("the harness's confirmation was answered %v, want the server's refusal %d", heads.refusal, row.refusal)
			}
			if heads.pending != nil {
				select {
				case <-heads.pending.Ok():
				case err := <-heads.pending.Err():
					t.Fatalf("the other writer's update in flight: %v", err)
				case <-ctx.Done():
					t.Fatal(context.Cause(ctx))
				}
			}
			if row.refused != "" {
				if err == nil || !errors.Is(err, jetstream.ErrKeyRevisionMismatch) || !strings.Contains(err.Error(), row.refused) || !strings.Contains(err.Error(), key) {
					t.Fatalf("the registration answered %v, want the refused confirmation of %s naming the head that %s", err, key, row.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("the registration answered %v, want the other writer's same confirmation to stand", err)
			}
			entry, err := ops.heads.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](entry.Value())
			if err != nil {
				t.Fatal(err)
			}
			if position := head.Registration.ContextRetirementPair; position == nil || *position != (native.ContextRetirementPair{Seq: reg.Seq, Stream: reg.Stream}) ||
				ops.head(row.sid, ctxID).revision != entry.Revision() {
				t.Errorf("the head at revision %d confirms %+v and the harness holds revision %d, want registration %+v at the other writer's revision",
					entry.Revision(), head.Registration, ops.head(row.sid, ctxID).revision, reg)
			}
		})
	}
}

// interposedHeads is a context-records bucket in which, once, another writer updates a key with
// other's value of a confirmation, a head that names its cut, at the revision the confirmation's
// update expects. It stores that update before the confirmation's, or, inFlight, publishes it on
// the same connection just ahead of the confirmation's and answers the confirmation's refusal
// without waiting for it, as a replicated bucket refuses an update while another of its key is
// being applied. It keeps the confirmation's own error as refusal, and the in-flight update's
// acknowledgement as pending.
type interposedHeads struct {
	jetstream.KeyValue
	writer   jetstream.JetStream
	other    func(confirmation []byte) []byte
	inFlight bool
	refusal  error
	pending  jetstream.PubAckFuture
}

func (h *interposedHeads) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](value)
	if err != nil || head.Registration.ContextRetirementPair == nil || h.other == nil {
		return h.KeyValue.Update(ctx, key, value, revision)
	}
	other := h.other(value)
	h.other = nil
	if h.inFlight {
		msg := nats.NewMsg("$KV." + native.ContextRecordsBucket + "." + key)
		msg.Data = other
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
		if h.pending, err = h.writer.PublishMsgAsync(msg); err != nil {
			return 0, fmt.Errorf("the other writer's update: %w", err)
		}
	} else if _, err := h.KeyValue.Update(ctx, key, other, revision); err != nil {
		return 0, fmt.Errorf("the other writer's update: %w", err)
	}
	stored, err := h.KeyValue.Update(ctx, key, value, revision)
	h.refusal = err
	return stored, err
}
