//go:build natslive

package fanouttest_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// errAtomicPublishDisabled is nats-server's error code for an atomic batch publish on a stream
// that does not allow one (JSAtomicPublishDisabledErr, server/errors.json in v2.15.1).
const errAtomicPublishDisabled = 10174

// On the cluster Cluster starts, three HubImage containers in CI's natslive step, Stores makes
// through the applier every store a fan-out test reads, each in its store account, and each store
// account then holds exactly its own: ENVOY_NOTIFICATIONS, with the options' age and byte limit,
// the native control families and the private wake lane, refusing deletes, purges and per-message
// TTLs, and ENVOY_CONTROL beside it, capturing notifications.envoy.control.>, with its 48-hour age
// and the options' byte limit, refusing the same, both in the Notifications account;
// ENVOY_MAILBOXES, with the options' byte limit, its republish of the session copies to their live
// subjects and per-message TTLs, in the Mailboxes account; envoy_presence in the Presence account;
// and envoy_fanout, its liveness bucket, envoy_session_positions and envoy_transfers in the Store
// account; each with three copies. The two stores whose rows declare atomic batch publishes,
// envoy_fanout and ENVOY_MAILBOXES, hold allow_atomic, which only the applier's create sends, and
// the others do not: an atomic batch commits on envoy_fanout, and the liveness bucket refuses one
// as disabled.
func TestStoresMakesEveryFanoutStoreThroughTheApplier(t *testing.T) {
	hub := fanouttest.Cluster(t, fanouttest.RigConfig{})
	ops := hub.ConnectOperators(t)
	options := fanouttest.Options{NotificationsAge: time.Hour, NotificationsMaxBytes: 64 << 20, MailboxesMaxBytes: 32 << 20, ControlMaxBytes: 16 << 20}
	fanouttest.Stores(t, ops, options)

	state, liveness := "KV_"+topology.FanoutStateBucket, "KV_"+topology.FanoutLivenessBucket
	want := map[string][]string{
		nativeaccounts.MailboxesAccount:     {native.MailboxStream},
		nativeaccounts.NotificationsAccount: {bus.Stream, topology.ControlStream},
		nativeaccounts.PresenceAccount:      {"KV_" + native.PresenceBucket},
		nativeaccounts.StoreAccount:         {state, liveness, "KV_" + native.PositionsBucket, "KV_" + native.TransfersBucket},
	}
	configs := map[string]map[string]json.RawMessage{}
	for account, streams := range want {
		js, err := ops.AccountConn(account).JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open %s's JetStream: %v", account, err)
		}
		var held []string
		for name := range js.StreamNames(natsgo.Context(testnats.Context(t))) {
			held = append(held, name)
		}
		if !slices.Equal(slices.Sorted(slices.Values(held)), slices.Sorted(slices.Values(streams))) {
			t.Fatalf("%s holds %v, want exactly its fan-out stores %v", account, held, streams)
		}
		for _, name := range streams {
			configs[name] = streamConfig(t, ops.AccountConn(account), name)
		}
	}

	for name, config := range configs {
		atomic := name == state || name == native.MailboxStream
		if replicas := string(config["num_replicas"]); replicas != "3" {
			t.Errorf("%s holds %s copies, want 3", name, replicas)
		}
		if held := string(config["allow_atomic"]) == "true"; held != atomic {
			t.Errorf("%s allows atomic batch publishes: %t, want %t", name, held, atomic)
		}
	}

	var subjects []string
	if err := json.Unmarshal(configs[bus.Stream]["subjects"], &subjects); err != nil {
		t.Fatalf("decode %s's subjects: %v", bus.Stream, err)
	}
	for _, family := range []string{contracts.LegionNoticeTopicPrefix + ">", native.CopyFencePrefix + ">", native.ContextPrefix + ">", native.AuthorityRecordPrefix + ">", native.AuthorityPassSubject, native.DeadLetterPrefix + ">", native.AgentInputCutSubject, "private.*.notifications.legion.*.wake"} {
		if !slices.Contains(subjects, family) {
			t.Errorf("%s does not capture %s: its subjects are %v", bus.Stream, family, subjects)
		}
	}
	for _, setting := range []struct {
		stream, key, want string
	}{
		{bus.Stream, "max_age", strconv.FormatInt(int64(time.Hour), 10)},
		{bus.Stream, "max_bytes", strconv.Itoa(64 << 20)},
		{bus.Stream, "deny_delete", "true"},
		{bus.Stream, "deny_purge", "true"},
		{bus.Stream, "allow_msg_ttl", "false"},
		{native.MailboxStream, "max_bytes", strconv.Itoa(32 << 20)},
		{native.MailboxStream, "allow_msg_ttl", "true"},
		{native.MailboxStream, "republish", `{"src":"notifications.envoy.mailbox.session.\u003e","dest":"envoy.live.session.\u003e"}`},
		{topology.ControlStream, "subjects", `["notifications.envoy.control.\u003e"]`},
		{topology.ControlStream, "max_age", strconv.FormatInt(int64(48*time.Hour), 10)},
		{topology.ControlStream, "max_bytes", strconv.Itoa(16 << 20)},
		{topology.ControlStream, "discard", `"new"`},
		{topology.ControlStream, "deny_delete", "true"},
		{topology.ControlStream, "deny_purge", "true"},
		{topology.ControlStream, "allow_msg_ttl", "false"},
	} {
		if !sameJSON(t, configs[setting.stream][setting.key], setting.want) {
			t.Errorf("%s holds %s %s, want %s", setting.stream, setting.key, configs[setting.stream][setting.key], setting.want)
		}
	}

	store := ops.AccountConn(nativeaccounts.StoreAccount)
	if answer := commitBatch(t, store, "$KV."+topology.FanoutStateBucket+".owner.0"); answer.Error != nil || answer.Stream != state {
		t.Errorf("an atomic batch on %s was answered %+v, want it stored", state, answer)
	}
	if answer := commitBatch(t, store, "$KV."+topology.FanoutLivenessBucket+".0"); answer.Error == nil || answer.Error.ErrCode != errAtomicPublishDisabled {
		t.Errorf("an atomic batch on %s was answered %+v, want it refused as disabled (%d)", liveness, answer, errAtomicPublishDisabled)
	}
}

// streamConfig is the config object of stream's information, as nats-server returns it.
func streamConfig(t *testing.T, conn *natsgo.Conn, stream string) map[string]json.RawMessage {
	t.Helper()
	msg, err := conn.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		t.Fatalf("read %s's information: %v", stream, err)
	}
	var answer struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Config == nil {
		t.Fatalf("%s's information is %s (%v), want its config", stream, msg.Data, err)
	}
	return answer.Config
}

// sameJSON reports whether held and want are the same JSON value.
func sameJSON(t *testing.T, held json.RawMessage, want string) bool {
	t.Helper()
	var heldValue, wantValue any
	if json.Unmarshal(held, &heldValue) != nil {
		return false
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("decode the wanted %s: %v", want, err)
	}
	heldJSON, _ := json.Marshal(heldValue)
	wantJSON, _ := json.Marshal(wantValue)
	return string(heldJSON) == string(wantJSON)
}

// batchAnswer is JetStream's answer to an atomic batch's commit: its publish acknowledgement, or
// its error.
type batchAnswer struct {
	Stream string `json:"stream"`
	Error  *struct {
		ErrCode int    `json:"err_code"`
		Text    string `json:"description"`
	} `json:"error"`
}

// String is the answer as a failure names it: the stream that stored the batch, or the error.
func (a batchAnswer) String() string {
	if a.Error != nil {
		return fmt.Sprintf("error %d %q", a.Error.ErrCode, a.Error.Text)
	}
	return "stored in " + a.Stream
}

// commitBatch sends an atomic batch of one message on subject, which commits it (Nats-Batch-Id,
// Nats-Batch-Sequence 1 and Nats-Batch-Commit), and returns JetStream's answer.
func commitBatch(t *testing.T, conn *natsgo.Conn, subject string) batchAnswer {
	t.Helper()
	msg := natsgo.NewMsg(subject)
	msg.Header.Set("Nats-Batch-Id", "fanouttest-batch")
	msg.Header.Set("Nats-Batch-Sequence", "1")
	msg.Header.Set("Nats-Batch-Commit", "1")
	msg.Data = []byte("{}")
	reply, err := conn.RequestMsgWithContext(testnats.Context(t), msg)
	if err != nil {
		t.Fatalf("send an atomic batch on %s: %v", subject, err)
	}
	var answer batchAnswer
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("decode the answer to the batch on %s, %s: %v", subject, reply.Data, err)
	}
	return answer
}
