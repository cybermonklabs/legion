//go:build natslive

package envoyload

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// nativeTestProject is the project of the test's contexts and of the sender's direct mail.
const nativeTestProject = "INFRA"

// On a three-server cluster of the native path's two accounts (fanouttest.StartRig), the run's own
// setup (ApplyNativeSetup) makes fan-out's stores, envoy_context_records with its source and the
// scan arm's durable, and cmd/fanoutproto runs the scan arm as a process. The native driver starts
// a sender and a recipient that follows a team topic: each registers its context through the head
// key of envoy_context_records and reads its live subject through the session account's import.
// The sender's direct message to the recipient and its publish on the followed topic each reach
// the recipient as a frame of its own context's mailbox, in mailbox order, answered done; the
// recipient's position in envoy_session_positions names the last frame it handled, and its
// presence is stored.
func TestTheNativeDriverDeliversAFollowedTopicAndADirectMessageWithReceipts(t *testing.T) {
	const sender, recipient = "ses_native_sender", "ses_native_recipient"
	const topic = "notifications.team.native-driver"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: []string{scan.Durable(0)}, SessionIDs: []string{sender, recipient}})
	operator := rig.Connect(t, 0, rig.Operator)
	if _, err := ApplyNativeSetup(testwait.Context(t), operator, NativeSetup{Layout: NativeLayoutScan, Partitions: 1}, NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 32 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	startFanoutProto(t, rig)

	writer := rig.Connect(t, 1, rig.Writer)
	ops, err := NewNATSNativeOps(NATSNativeOpsConfig{
		Live: func(sid, ctx string) (*nats.Conn, error) {
			return rig.Connect(t, 2, rig.Session(t, sid, ctx)), nil
		},
		Store:   writer,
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
	js, err := jetstream.New(operator)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for name, want := range map[string]int64{native.MailboxStream: 64 << 20, "ENVOY_NOTIFICATIONS": 32 << 20} {
		stream, err := js.Stream(testwait.Context(t), name)
		if err != nil {
			t.Fatalf("read the setup's stream %s: %v", name, err)
		}
		if got := stream.CachedInfo().Config.MaxBytes; got != want {
			t.Errorf("%s's hard limit is %d, want the setup's M %d", name, got, want)
		}
	}
	positions, err := js.KeyValue(testwait.Context(t), native.PositionsBucket)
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
	presence, err := js.KeyValue(testwait.Context(t), native.PresenceBucket)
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
}

// startFanoutProto runs cmd/fanoutproto's scan arm with one partition as fan-out's storage user of
// rig, beside a stand-in of Cipher that answers every project with no repository, until the test
// ends.
func startFanoutProto(t *testing.T, rig *fanouttest.Rig) {
	t.Helper()
	cipher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"project": r.URL.Query().Get("project"), "repositories": []string{}})
	}))
	t.Cleanup(cipher.Close)
	dir := t.TempDir()
	seed, token := filepath.Join(dir, "seed"), filepath.Join(dir, "token")
	for name, value := range map[string]string{seed: rig.Fanout.Seed, token: "fanout"} {
		if err := os.WriteFile(name, []byte(value), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-fanoutproto", Dir: filepath.Join("..", ".."), Target: "./cmd/fanoutproto"})
	cmd := exec.Command(binary)
	unbounded := strconv.FormatUint(1<<50, 10)
	cmd.Env = []string{
		"ENVOY_FANOUT_LAYOUT=scan",
		"ENVOY_FANOUT_NATS_URLS=" + strings.Join(rig.URLs(), ","),
		"ENVOY_FANOUT_CREDENTIALS_FILE=" + seed,
		"ENVOY_FANOUT_HOLDER=native-driver-test",
		"ENVOY_FANOUT_PARTITIONS=1",
		"ENVOY_FANOUT_CONTEXT_CAP=8",
		"ENVOY_FANOUT_PROJECTS=" + nativeTestProject,
		"ENVOY_FANOUT_CIPHER_URL=" + cipher.URL,
		"ENVOY_FANOUT_CIPHER_TOKEN_FILE=" + token,
		"ENVOY_FANOUT_MAILBOXES_SOFT_LIMIT=" + unbounded,
		"ENVOY_FANOUT_NOTIFICATIONS_SOFT_LIMIT=" + unbounded,
		"ENVOY_FANOUT_READING_AGE=1h",
		"ENVOY_FANOUT_MAILBOXES_WRITER_BYTES=" + unbounded,
		"ENVOY_FANOUT_NOTIFICATIONS_WRITER_BYTES=" + unbounded,
	}
	cmdtest.Start(t, "fanoutproto", cmd)
}
