//go:build unix

package server

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func TestRPCSendRequestByteLimitRefusesBeforeAdmission(t *testing.T) {
	f := newRPCImportRig(t, rpcImportOptions{
		maxPayload: 2 * native.RoleServiceRequestMaxBytes,
		budget:     senderbudget.Limit{PerMinute: 1, Burst: 4},
	})
	storage := testnats.Connect(t, f.url, nats.UserInfo("storage-admin", "storage-admin"), nats.NoReconnect())
	budgetStream := "KV_" + topology.SenderBudgetBucket
	if _, err := f.js.AddStream(&nats.StreamConfig{
		Name: budgetStream, Subjects: []string{"$KV." + topology.SenderBudgetBucket + ".>"},
		Storage: nats.MemoryStorage, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew,
		AllowDirect: true, AllowMsgTTL: true, MaxBytes: 1 << 20,
	}); err != nil {
		t.Fatal(err)
	}
	executions, err := storage.QueueSubscribeSync(native.RoleExecuteSubject, native.RoleExecuteQueue)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = executions.Unsubscribe() })
	if err := storage.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	request := rpcImportSendRequest(f.authority, "request-byte-boundary")
	request.Envelope = bytes.Replace(request.Envelope, []byte(`"payload":"hello"`), []byte(`"payload":"`+strings.Repeat("x", native.RoleServiceFrameMaxBytes+1)+`"`), 1)
	compact, err := native.EncodeRoleSendRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	atLimit := append(bytes.Clone(compact), bytes.Repeat([]byte(" "), native.RoleServiceRequestMaxBytes-len(compact))...)
	overLimit := append(bytes.Clone(atLimit), ' ')
	if len(atLimit) != native.RoleServiceRequestMaxBytes || len(overLimit) != native.RoleServiceRequestMaxBytes+1 || !json.Valid(overLimit) {
		t.Fatalf("request fixtures: at=%d over=%d valid=%v", len(atLimit), len(overLimit), json.Valid(overLimit))
	}
	if f.direct.MaxPayload() <= int64(len(overLimit)) {
		t.Fatalf("fixture hub would intercept %d request bytes at max_payload %d", len(overLimit), f.direct.MaxPayload())
	}
	streams := []string{"KV_" + rolelease.LeaseBucket, native.MailboxStream, bus.Stream, budgetStream}
	tails := make(map[string]nats.StreamState, len(streams))
	for _, name := range streams {
		info, err := f.js.StreamInfo(name)
		if err != nil {
			t.Fatal(err)
		}
		tails[name] = info.State
	}
	refused, err := f.direct.RequestMsgWithContext(testnats.Context(t), &nats.Msg{Subject: f.send, Data: overLimit})
	if err != nil {
		t.Fatal(err)
	}
	if code := refused.Header.Get(micro.ErrorCodeHeader); code != "400" {
		t.Errorf("%d-byte SEND response = %v %s; want codec refusal 400", len(overLimit), refused.Header, refused.Data)
	}
	if stats := f.waitRequests(t, "send", 1); stats.NumErrors != 1 {
		t.Errorf("oversize request did not reach the actual handler refusal: %+v", stats)
	}
	f.noAdmission(t, request.PublicationID)
	for _, name := range streams {
		info, err := f.js.StreamInfo(name)
		if err != nil {
			t.Fatal(err)
		}
		before := tails[name]
		if info.State.LastSeq != before.LastSeq || info.State.Msgs != before.Msgs || info.State.Bytes != before.Bytes {
			t.Errorf("oversize SEND changed %s: before=%+v after=%+v", name, before, info.State)
		}
	}
	if err := storage.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if pending, _, err := executions.Pending(); err != nil || pending != 0 {
		t.Fatalf("oversize SEND reached executor: pending=%d err=%v", pending, err)
	}
	ceiling := native.CanonicalScope{Scope: "all", Projects: []string{}}
	contextID, err := native.ListenerContextID("listener-boundary", ceiling)
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := native.RoleServiceReplyPrefix("listener", "listener-boundary", contextID)
	if err != nil {
		t.Fatal(err)
	}
	completeSubject, err := native.RoleCompletionSubject("listener-boundary", contextID)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := nats.Connect(f.url, nats.UserInfo("rpc-admin", "rpc-admin"), nats.NoReconnect(), nats.CustomInboxPrefix(prefix))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(listener.Close)
	type sendResult struct {
		message *nats.Msg
		err     error
	}
	sendCtx := testnats.Context(t)
	result := make(chan sendResult, 1)
	go func() {
		message, err := f.direct.RequestMsgWithContext(sendCtx, &nats.Msg{Subject: f.send, Data: atLimit})
		result <- sendResult{message: message, err: err}
	}()
	execution, err := executions.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	action, err := native.DecodeRoleExecuteRequest(execution.Data)
	if err != nil || action.Kind != "keep" || action.PublicationID != request.PublicationID || !bytes.Equal(action.Envelope, request.Envelope) {
		t.Fatalf("exact-limit SEND did not execute its recorded envelope: kind=%s publication=%s envelope_bytes=%d err=%v", action.Kind, action.PublicationID, len(action.Envelope), err)
	}
	ack, err := f.js.PublishMsg(&nats.Msg{Subject: action.Target, Data: action.Envelope, Header: nats.Header{
		nats.MsgIdHdr:                  []string{action.MsgID},
		native.HeaderPublicationDigest: []string{action.PublicationDigest},
		native.HeaderOriginSubject:     []string{action.OriginSubject},
	}})
	if err != nil {
		t.Fatal(err)
	}
	copy, err := f.js.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	completion, err := native.EncodeRoleCompletionRequest(native.RoleCompletionRequest{
		Action:    action,
		Outcome:   "own_copy",
		Copy:      &native.RoleExecutionCopy{StreamID: serverStreamID, Sequence: ack.Sequence, StoredAt: copy.Time},
		Authority: native.RoleRequestAuthority{Ceiling: &ceiling},
	})
	if err != nil {
		t.Fatal(err)
	}
	completed, err := listener.RequestWithContext(testnats.Context(t), completeSubject, completion)
	if err != nil {
		t.Fatal(err)
	}
	completionAnswer, err := native.DecodeRoleCompletionAnswer(completed.Data)
	if err != nil || completionAnswer.Outcome != "accepted" {
		t.Fatalf("exact-limit SEND completion = %+v, %v; headers=%v", completionAnswer, err, completed.Header)
	}
	if err := execution.Respond(nil); err != nil {
		t.Fatal(err)
	}
	sent := testwait.Receive(t, "the exact-limit SEND to return its durable answer", result)
	if sent.err != nil {
		t.Fatal(sent.err)
	}
	answer, err := native.DecodeRoleSendAnswer(sent.message.Data)
	if err != nil || sent.message.Header.Get(micro.ErrorCodeHeader) != "" || answer.PublicationID != request.PublicationID || answer.Outcome != "stored" || answer.Sequence != ack.Sequence || answer.Holder != nil {
		t.Fatalf("exact-limit SEND = %+v, %v; headers=%v", answer, err, sent.message.Header)
	}
	stored, err := f.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+action.AdmissionKey)
	if err != nil {
		t.Fatal(err)
	}
	admission, err := rolelease.DecodeAdmissionRecord(action.AdmissionKey, stored.Data)
	if err != nil || admission.Send == nil || admission.Send.State != rolelease.SendStored || admission.Send.Copy == nil || admission.Send.Copy.Sequence != answer.Sequence || admission.Send.AnsweredAt.IsZero() {
		t.Fatalf("exact-limit SEND durable admission = %+v, %v", admission.Send, err)
	}
	debit, err := f.js.GetLastMsg(budgetStream, "$KV."+topology.SenderBudgetBucket+".ses_server")
	if err != nil {
		t.Fatal(err)
	}
	balance, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](debit.Data)
	if err != nil || balance.Balance != 3 {
		t.Fatalf("exact-limit SEND budget = %+v, %v; want one debit from burst 4", balance, err)
	}
	if !bytes.Equal(copy.Data, request.Envelope) {
		t.Fatal("exact-limit SEND stored another envelope")
	}
}
