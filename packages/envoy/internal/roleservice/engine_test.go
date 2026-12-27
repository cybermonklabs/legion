package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const testStream = "0123456789abcdef0123456789abcdef"
const testRole = "INFRA.reviewer"
const testSession = "ses_02sender"

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

type testGeneration struct {
	state       generation.Result
	ended       bool
	beforeRight func()
}

func (g *testGeneration) State() (generation.Result, bool) { return g.state, !g.ended }
func (g *testGeneration) RightToAnswer(ctx context.Context, started generation.Result, ack uint64) (rolelease.RightToAnswer, error) {
	if g.beforeRight != nil {
		g.beforeRight()
	}
	if err := ctx.Err(); err != nil {
		return rolelease.AnswerEndAttempt, err
	}
	if g.ended || started.Copy.Token != g.state.Copy.Token {
		return rolelease.AnswerEndAttempt, nil
	}
	return rolelease.AnswerPermitted, nil
}

type testMailbox struct{ *leasetest.Mailbox }

func (m testMailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	copies, err := m.Copies(ctx, subject, 0, 1000)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if len(copies) == 0 {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	return copies[len(copies)-1], nil
}

type testStore struct {
	*leasetest.Bucket
	gets        int
	beforeApply func(rolelease.Batch) error
}

func (s *testStore) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	s.gets++
	return s.Bucket.Get(ctx, key)
}
func (s *testStore) Apply(ctx context.Context, b rolelease.Batch) (rolelease.Applied, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Applied{}, err
	}
	if s.beforeApply != nil {
		if err := s.beforeApply(b); err != nil {
			return rolelease.Applied{}, err
		}
	}
	return s.Bucket.Apply(ctx, b)
}

type engineRig struct {
	e        *Engine
	clock    *testClock
	gen      *testGeneration
	store    *testStore
	mail     testMailbox
	notes    testMailbox
	presence *leasetest.Presence
	journal  *leasetest.Journal
	caller   Caller
	request  native.RoleSendRequest
	cancel   context.CancelFunc
	calls    []native.RoleExecuteRequest
	charges  int
}

func newEngineRig(t *testing.T) *engineRig {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r := &engineRig{clock: &testClock{time.Now().UTC().Truncate(time.Millisecond)}, cancel: cancel, journal: leasetest.NewJournal()}
	r.gen = &testGeneration{state: generation.Result{Answer: rolelease.StartServe, Copy: rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 1, State: rolelease.GenerationServing}, Token: "version-one"}, Created: r.clock.now}}
	r.store = &testStore{Bucket: leasetest.NewBucket(rolelease.LeaseBucket, r.journal)}
	r.mail = testMailbox{leasetest.NewMailbox("ENVOY_MAILBOXES", testStream, r.journal)}
	r.notes = testMailbox{leasetest.NewMailbox("ENVOY_NOTIFICATIONS", testStream, r.journal)}
	r.presence = leasetest.NewPresence()
	scope := native.CanonicalScope{Scope: "named", Projects: []string{"INFRA"}}
	r.caller = Caller{Outer: native.RoleServiceCaller{Kind: "session", Identity: testSession, ContextID: strings.Repeat("a", 64)}, Effective: native.VerifiedDelegatedCaller{Kind: "session", Identity: testSession, Session: testSession, Scope: scope}}
	envelope := `{"event_id":"e-1","source":"agent","source_event_id":"se-1","source_session":"ses_02sender","topic":"notifications.role.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`
	r.request = native.RoleSendRequest{PublicationID: "publication-one", Role: "reviewer", Project: "INFRA", Envelope: []byte(envelope), DeliveryMode: "ordinary", Authority: native.RoleRequestAuthority{Scope: &scope}}
	var err error
	r.e, err = New(Config{Attempt: ctx, Generation: r.gen, Store: r.store, Mailbox: r.mail, Notifications: r.notes, Presence: r.presence, Clock: r.clock,
		Legacy: func(context.Context, string) (*rolelease.HolderSnapshot, error) { return nil, nil },
		Budget: func(context.Context, string) (bool, time.Duration, error) { r.charges++; return true, 0, nil },
		Execute: func(ctx context.Context, a native.RoleExecuteRequest) error {
			r.calls = append(r.calls, a)
			return ErrNoExecutor
		},
		Wake: func(context.Context, rolelease.SendRecord) (string, []byte, error) {
			return bus.LegionWakeTopic, []byte(`{"wake":true}`), nil
		}, StoreTimeout: time.Second, LegacyRoleRoute: true})
	if err != nil {
		t.Fatal(err)
	}
	start, err := rolelease.StartForward(1, r.clock.now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.store.Apply(ctx, *start); err != nil {
		t.Fatal(err)
	}
	return r
}
func (r *engineRig) key(t *testing.T) string {
	t.Helper()
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: r.gen.state.Copy.Body.Generation, IDHash: rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}, r.request.PublicationID)})
	if err != nil {
		t.Fatal(err)
	}
	return key
}
func (r *engineRig) record(t *testing.T) (rolelease.Entry, rolelease.SendRecord) {
	t.Helper()
	entry, ok := r.store.Peek(r.key(t))
	if !ok || entry.Deleted {
		t.Fatalf("admission absent: %+v", entry)
	}
	record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	if record.Send == nil {
		t.Fatal("admission is not SEND")
	}
	return entry, *record.Send
}
func putEngineLease(t *testing.T, r *engineRig, lease rolelease.Lease) {
	t.Helper()
	key, err := lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(key, value)
}

// admitEngineSend decides the admission of send as the engine does, from a lookup in bucket that
// follows a read of the role's lease there.
func admitEngineSend(t *testing.T, bucket rolelease.Bucket, send rolelease.CanonicalSend, answer rolelease.SelectedAnswer) (string, rolelease.SendRecord, rolelease.Batch) {
	t.Helper()
	lease, err := rolelease.ReadRoleRecord(t.Context(), bucket, 1, send.Role)
	if err != nil {
		t.Fatal(err)
	}
	caller := rolelease.VerifiedCaller{Kind: send.Caller.Kind, Identity: send.Caller.Identity, Session: send.Caller.Session, Projects: []string{send.Project}}
	lookup, err := rolelease.LookUpSend(t.Context(), bucket, lease, rolelease.SendIdentity{
		Sender: rolelease.VerifiedSender{Caller: caller}, PublicationID: send.PublicationID, StatedSender: send.StatedSender, At: send.CreatedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	record, batch, err := rolelease.AdmitSend(send, lookup, answer)
	if err != nil {
		t.Fatal(err)
	}
	return lookup.Key, record, batch
}

func (r *engineRig) listener() Caller {
	return Caller{Outer: native.RoleServiceCaller{Kind: "listener", Identity: "listener-one"}, Effective: native.VerifiedDelegatedCaller{Kind: "listener", Identity: "listener-one", Scope: native.CanonicalScope{Scope: "all"}}}
}
func completionAuthority() native.RoleRequestAuthority {
	return native.RoleRequestAuthority{Ceiling: &native.CanonicalScope{Scope: "all"}}
}
func (r *engineRig) storeActionCopy(t *testing.T, a native.RoleExecuteRequest) native.RoleExecutionCopy {
	t.Helper()
	r.notes.NextStoredAt(r.clock.now)
	body := a.Envelope
	if a.Kind == "forward" {
		var item contracts.Envelope
		if err := json.Unmarshal(body, &item); err != nil {
			t.Fatal(err)
		}
		item.DedupeKey = contracts.RoleForwardDedupeKey(item, a.Holder.Session)
		var err error
		body, err = json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
	}
	p := rolelease.NewPublish(rolelease.WriteSendCopy, a.Target, a.MsgID, native.Headers{{Name: native.HeaderPublicationDigest, Value: a.PublicationDigest}, {Name: native.HeaderOriginSubject, Value: a.OriginSubject}}, body)
	p.StopAt = a.Deadline
	ack, err := r.notes.Publish(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return native.RoleExecutionCopy{StreamID: ack.StreamID, Sequence: ack.Sequence, StoredAt: ack.StoredAt}
}

func TestReadDistinguishesAbsenceActivatingAndUnreadable(t *testing.T) {
	for _, mode := range []string{"absent", "activating", "malformed", "unreadable", "not-found-once"} {
		t.Run(mode, func(t *testing.T) {
			r := newEngineRig(t)
			key, _ := rolelease.LeaseKey(1, testRole)
			switch mode {
			case "activating":
				putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Activating: &rolelease.Activating{ActivationID: strings.Repeat("a", 32), Deadline: rolelease.RecordTime(r.clock.now.Add(time.Minute)), Mover: rolelease.MoverFirstUse, Phase: rolelease.PhasePrepared}})
			case "malformed":
				r.store.Put(key, []byte(`{"broken":true}`))
			case "unreadable":
				r.store.Unreadable(key, true)
			case "not-found-once":
				putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{}}})
				r.store.NotFoundOnce(key)
			}
			answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
			if mode == "absent" || mode == "activating" {
				if err != nil || answer.Result != native.LeaseResultNoLease {
					t.Fatalf("read=%+v,%v", answer, err)
				}
			} else if err == nil {
				t.Fatalf("unreadable state answered %+v", answer)
			}
			if mode == "activating" {
				sent, err := r.e.HandleSend(t.Context(), r.caller, r.request)
				if err != nil || sent.Outcome != "unavailable" || len(r.calls) != 0 {
					t.Fatalf("activation mutation=%+v,%v calls=%d", sent, err, len(r.calls))
				}
				if _, ok := r.store.Peek(r.key(t)); ok {
					t.Fatal("activation admitted SEND")
				}
			}
		})
	}
}

func TestReadUsesCanonicalHolderPresenceAndReadScope(t *testing.T) {
	r := newEngineRig(t)
	r.caller.Effective.Scope.ReadOnly = true
	putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1, Count: 4}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{}, Holder: &rolelease.Holder{Session: "ses_holder", ClientInstanceID: "process-one", LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(r.clock.now)}}})
	r.presence.Heartbeat("ses_holder", "process-one", r.clock.now)
	answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
	if err != nil || answer.Holder == nil || answer.Holder.Session != "ses_holder" || answer.HolderEpoch != 4 || answer.Holder.HolderState != native.HolderLive {
		t.Fatalf("read=%+v,%v", answer, err)
	}
	if _, err := native.EncodeRoleLeaseRead(answer); err != nil {
		t.Fatal(err)
	}
	r.caller.Effective.Scope.Projects = []string{"OTHER"}
	if _, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"}); err == nil {
		t.Fatal("foreign project read allowed")
	}
}

func TestSendDebitsBeforeLookupIncludingRetryAndUncertainDebit(t *testing.T) {
	r := newEngineRig(t)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || r.charges != 1 || len(r.calls) != 1 {
		t.Fatalf("send=%+v,%v charges=%d calls=%d", answer, err, r.charges, len(r.calls))
	}
	_, open := r.record(t)
	if open.State != rolelease.SendAccepting || !open.AnsweredAt.IsZero() {
		t.Fatalf("no responder closed record: %+v", open)
	}
	_, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || r.charges != 2 || len(r.calls) != 1 {
		t.Fatalf("retry charges=%d calls=%d err=%v", r.charges, len(r.calls), err)
	}
	reads := r.store.gets
	r.e.cfg.Budget = func(context.Context, string) (bool, time.Duration, error) { return false, 2501 * time.Millisecond, nil }
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Reason != "sender_rate_limited" || answer.RetryAfterMS != 2501 || r.store.gets != reads {
		t.Fatalf("limited=%+v,%v reads=%d/%d", answer, err, r.store.gets, reads)
	}
	r.e.cfg.Budget = func(context.Context, string) (bool, time.Duration, error) { return false, 0, rolelease.ErrAnswerLost }
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || answer.Reason != "" || r.store.gets != reads {
		t.Fatalf("uncertain debit=%+v,%v reads=%d/%d", answer, err, r.store.gets, reads)
	}
}

func TestPublisherSourceAndReadOnlyFailBeforeAdmission(t *testing.T) {
	for _, source := range []string{"dispatch", "github", "legion-daemon"} {
		t.Run(source, func(t *testing.T) {
			r := newEngineRig(t)
			r.request.Envelope = []byte(strings.Replace(string(r.request.Envelope), `"source":"agent"`, `"source":"`+source+`"`, 1))
			_, err := r.e.HandleSend(t.Context(), r.caller, r.request)
			var refused *RequestError
			if !errors.As(err, &refused) {
				t.Fatalf("source %s accepted: %v", source, err)
			}
			want := 400
			if source == "dispatch" {
				want = 403
			}
			if refused.Status != want || r.charges != 0 || len(r.calls) != 0 {
				t.Fatalf("refusal=%+v charges=%d calls=%d", refused, r.charges, len(r.calls))
			}
			if _, ok := r.store.Peek(r.key(t)); ok {
				t.Fatal("source refusal admitted")
			}
		})
	}
	r := newEngineRig(t)
	r.caller.Effective.Scope.ReadOnly = true
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Reason != "forbidden_caller" {
		t.Fatalf("readonly=%+v,%v", answer, err)
	}
	if _, ok := r.store.Peek(r.key(t)); ok {
		t.Fatal("readonly SEND admitted")
	}
}

func TestListenerCompletionIsDurableBeforeTerminalReplay(t *testing.T) {
	r := newEngineRig(t)
	r.e.cfg.Execute = func(ctx context.Context, a native.RoleExecuteRequest) error {
		r.calls = append(r.calls, a)
		copy := r.storeActionCopy(t, a)
		answer, err := r.e.HandleCompletion(ctx, r.listener(), native.RoleCompletionRequest{Action: a, Outcome: "own_copy", Copy: &copy, Authority: completionAuthority()})
		if err != nil || answer.Outcome != "accepted" {
			t.Fatalf("completion=%+v,%v", answer, err)
		}
		_, record := r.record(t)
		if record.State != rolelease.SendStored || !record.AnsweredAt.IsZero() {
			t.Fatalf("completion record=%+v", record)
		}
		return nil
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence != 1 {
		t.Fatalf("send=%+v,%v", answer, err)
	}
	_, record := r.record(t)
	anchor := record.AnsweredAt
	if anchor.IsZero() {
		t.Fatal("terminal answer exposed without durable anchor")
	}
	r.clock.now = r.clock.now.Add(time.Minute)
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	_, record = r.record(t)
	if err != nil || answer.Outcome != "stored" || !record.AnsweredAt.Equal(anchor) || len(r.calls) != 1 {
		t.Fatalf("replay=%+v,%v anchor=%v calls=%d", answer, err, record.AnsweredAt, len(r.calls))
	}
	r.caller.Effective.Scope.Projects = []string{"OTHER"}
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Reason != "forbidden_caller" || answer.Holder != nil || answer.Sequence != 0 {
		t.Fatalf("foreign retry exposed %+v,%v", answer, err)
	}
	_, record = r.record(t)
	if !record.AnsweredAt.Equal(anchor) {
		t.Fatal("unauthorized retry changed anchor")
	}
}

func TestTerminalAnswerWaitsForAnchorWriteAndLostAnchorReusesTime(t *testing.T) {
	r := newEngineRig(t)
	r.request.Envelope = []byte(strings.Replace(string(r.request.Envelope), testSession+`"}}`, "ses_other\"}}", 1))
	r.store.beforeApply = func(batch rolelease.Batch) error {
		for _, op := range batch.Ops {
			record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
			if err == nil && record.Send != nil && !record.Send.AnsweredAt.IsZero() {
				return rolelease.ErrStoreFull
			}
		}
		return nil
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" {
		t.Fatalf("failed anchor exposed %+v,%v", answer, err)
	}
	_, record := r.record(t)
	if !record.AnsweredAt.IsZero() {
		t.Fatal("refused anchor stored")
	}
	r.store.beforeApply = func(batch rolelease.Batch) error { r.store.LoseNextAnswer(); r.store.beforeApply = nil; return nil }
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" {
		t.Fatalf("lost anchor answer=%+v,%v", answer, err)
	}
	_, record = r.record(t)
	anchor := record.AnsweredAt
	if anchor.IsZero() {
		t.Fatal("lost anchor write did not land")
	}
	r.clock.now = r.clock.now.Add(time.Minute)
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	_, record = r.record(t)
	if err != nil || answer.Reason != "sender_mismatch" || !record.AnsweredAt.Equal(anchor) {
		t.Fatalf("anchor replay=%+v,%v record=%+v", answer, err, record)
	}
}

func TestCompletionRejectsForgedIdentityEvidenceAndGeneration(t *testing.T) {
	r := newEngineRig(t)
	_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
	a := r.calls[0]
	copy := r.storeActionCopy(t, a)
	request := native.RoleCompletionRequest{Action: a, Outcome: "own_copy", Copy: &copy, Authority: completionAuthority()}
	for _, mutate := range []func(*native.RoleCompletionRequest){func(c *native.RoleCompletionRequest) { c.Action.Target = "notifications.agent.ses_other" }, func(c *native.RoleCompletionRequest) { c.Action.Generation++ }, func(c *native.RoleCompletionRequest) {
		c.Copy = &native.RoleExecutionCopy{StreamID: testStream, Sequence: 99, StoredAt: r.clock.now}
	}} {
		bad := request
		mutate(&bad)
		answer, _ := r.e.HandleCompletion(t.Context(), r.listener(), bad)
		if answer.Outcome == "accepted" {
			t.Fatalf("forged completion accepted: %+v", bad)
		}
	}
	_, record := r.record(t)
	if record.State != rolelease.SendAccepting {
		t.Fatalf("forged completion changed record: %+v", record)
	}
	badCaller := r.listener()
	badCaller.Effective.Scope = native.CanonicalScope{Scope: "named", Projects: []string{"INFRA"}}
	answer, _ := r.e.HandleCompletion(t.Context(), badCaller, request)
	if answer.Outcome == "accepted" {
		t.Fatal("project-only executor accepted")
	}
}

func TestForwardPreemptionAndTerminalCountAreAtomic(t *testing.T) {
	r := newEngineRig(t)
	r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
		return &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderLive}, nil
	}
	first := true
	r.e.cfg.Execute = func(ctx context.Context, a native.RoleExecuteRequest) error {
		r.calls = append(r.calls, a)
		if first {
			first = false
			answer, err := r.e.HandleCompletion(ctx, r.listener(), native.RoleCompletionRequest{Action: a, Outcome: "preempt", Nonce: strings.Repeat("b", 32), Authority: completionAuthority()})
			if err != nil || answer.Outcome != "accepted" {
				t.Fatalf("preempt=%+v,%v", answer, err)
			}
			return nil
		}
		copy := r.storeActionCopy(t, a)
		completion := native.RoleCompletionRequest{Action: a, Outcome: "own_copy", Copy: &copy, DuplicateAt: r.clock.now.Add(time.Second), Authority: completionAuthority()}
		answer, err := r.e.HandleCompletion(ctx, r.listener(), completion)
		if err != nil || answer.Outcome != "accepted" {
			t.Fatalf("settle=%+v,%v", answer, err)
		}
		answer, err = r.e.HandleCompletion(ctx, r.listener(), completion)
		if err != nil || answer.Outcome != "accepted" {
			t.Fatalf("duplicate settle=%+v,%v", answer, err)
		}
		return nil
	}
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "delivered" || answer.Holder == nil || answer.Holder.Session != "ses_holder" || answer.Sequence != 1 || len(r.calls) != 2 {
		t.Fatalf("send=%+v,%v calls=%d", answer, err, len(r.calls))
	}
	if r.calls[1].MessageID != r.calls[0].MessageID || r.calls[1].MsgID != r.calls[0].MessageID+":"+strings.Repeat("b", 32) {
		t.Fatalf("preempt identity=%+v", r.calls)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(r.request.Envelope, &item); err != nil {
		t.Fatal(err)
	}
	want := bus.ForwardMsgID(contracts.RoleForwardDedupeKey(item, "ses_holder"), contracts.LegacyAgentSubject("ses_holder"))
	if r.calls[0].MessageID != want {
		t.Fatalf("forward id=%s want %s", r.calls[0].MessageID, want)
	}
	entry, _ := r.store.Peek("fwd.1")
	fwd, err := rolelease.ReadForward("fwd.1", entry)
	if err != nil || fwd.Record.Outstanding != 0 || !fwd.Record.Barrier.Equal(r.clock.now.Add(time.Second)) {
		t.Fatalf("forward=%+v,%v", fwd, err)
	}
}

func TestForwardPreemptionBySecondHelperKeepsTheFirstSuffix(t *testing.T) {
	r := newEngineRig(t)
	r.e.cfg.Legacy = func(context.Context, string) (*rolelease.HolderSnapshot, error) {
		return &rolelease.HolderSnapshot{Session: "ses_holder", Process: "one", State: rolelease.HolderLive}, nil
	}
	if _, err := r.e.HandleSend(t.Context(), r.caller, r.request); err != nil || len(r.calls) != 1 {
		t.Fatalf("forward admission err=%v calls=%d", err, len(r.calls))
	}
	preempt := func(action native.RoleExecuteRequest, nonce string) string {
		answer, err := r.e.HandleCompletion(t.Context(), r.listener(), native.RoleCompletionRequest{Action: action, Outcome: "preempt", Nonce: nonce, Authority: completionAuthority()})
		if err != nil {
			t.Fatal(err)
		}
		return answer.Outcome
	}
	first, second := strings.Repeat("b", 32), strings.Repeat("c", 32)
	if got := preempt(r.calls[0], first); got != "accepted" {
		t.Fatalf("first pre-emption=%s", got)
	}
	sequence := r.store.LastSequence()
	if got := preempt(r.calls[0], second); got != "accepted" {
		t.Fatalf("second helper's pre-emption=%s, want accepted under the recorded id", got)
	}
	if _, record := r.record(t); record.State != rolelease.SendAccepting || record.Action.NonceSuffix != first || r.store.LastSequence() != sequence {
		t.Fatalf("second helper replaced the recorded suffix: %+v", record.Action)
	}
	forged := r.calls[0]
	forged.StatedSender = "ses_other"
	if got := preempt(forged, second); got != "refused" {
		t.Fatalf("pre-emption of another action=%s", got)
	}
	r.gen.beforeRight = func() { r.gen.ended = true }
	if got := preempt(r.calls[0], second); got != "unavailable" {
		t.Fatalf("pre-emption with no write after its generation ended=%s", got)
	}
}

func TestAttemptInvalidationPreventsActionAndAnswer(t *testing.T) {
	r := newEngineRig(t)
	r.gen.beforeRight = func() { r.gen.ended = true }
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || len(r.calls) != 0 {
		t.Fatalf("old generation acted: %+v,%v calls=%d", answer, err, len(r.calls))
	}
	r = newEngineRig(t)
	r.cancel()
	answer, err = r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "unavailable" || len(r.calls) != 0 {
		t.Fatalf("cancelled attempt acted: %+v,%v", answer, err)
	}
	if _, ok := r.store.Peek(r.key(t)); ok {
		t.Fatal("cancelled attempt admitted")
	}
}

func TestMinutePassReexecutesOnlyAfterTimeoutWithOriginalIdentity(t *testing.T) {
	r := newEngineRig(t)
	_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
	first := r.calls[0]
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 1 {
		t.Fatal("young action reexecuted")
	}
	r.clock.now = r.clock.now.Add(time.Minute)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 || !native.RoleExecuteIdentityEqual(first, r.calls[1]) {
		t.Fatalf("pass identity=%+v", r.calls)
	}
	r.clock.now = first.Deadline
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 {
		t.Fatal("expired action executed")
	}
}

func TestCanonicalSendStoresVerifiedCopyIndexAndWake(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{}}})
	r.mail.NextStoredAt(r.clock.now)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence != 1 || len(r.calls) != 0 {
		t.Fatalf("canonical=%+v,%v calls=%d", answer, err, len(r.calls))
	}
	_, record := r.record(t)
	if record.Copy == nil || record.WakePending || record.AnsweredAt.IsZero() {
		t.Fatalf("record=%+v", record)
	}
	index, err := rolelease.IndexWrite(r.key(t), record, *record.Copy)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := r.store.Peek(index.Ops[0].Key)
	if !ok || entry.Deleted {
		t.Fatal("canonical copy lacks index")
	}
	if len(r.journal.DataStores()) != 1 || len(r.journal.Of(rolelease.WriteRoleWake)) != 1 {
		t.Fatalf("journal=%+v", r.journal.Landed())
	}
}

func TestCleanupRetainsOpenUnanchoredAndControlRecords(t *testing.T) {
	r := newEngineRig(t)
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}
	put := func(id string, anchored bool) string {
		key, _ := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.SendKeyHash(caller, id)})
		record := rolelease.SendRecord{State: rolelease.SendRefused, PublicationID: id, OriginSubject: "envoy.roles.v1.send.session." + testSession + "." + strings.Repeat("a", 64), SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: &caller, Role: testRole, Project: "INFRA", Path: rolelease.PathCanonical, CreatedAt: r.clock.now.Add(-200 * time.Hour), Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}}
		if anchored {
			record.AnsweredAt = r.clock.now.Add(-73 * time.Hour)
		}
		body, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
		if err != nil {
			t.Fatal(err)
		}
		r.store.Put(key, body)
		return key
	}
	eligible, unanchored := put("eligible", true), put("unanchored", false)
	controlKey, _ := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.ControlKeyHash("ctl-1")})
	controlBody, err := rolelease.EncodeAdmissionRecord(controlKey, rolelease.AdmissionRecord{Control: &rolelease.ControlRecord{ID: "ctl-1", State: rolelease.ControlAdmitted, Command: "release", Digest: strings.Repeat("d", 64), Owner: caller, Scope: []string{"INFRA"}, Role: testRole, AttemptID: "attempt-1"}})
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(controlKey, controlBody)
	_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
	before := len(r.calls)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if entry, _ := r.store.Peek(eligible); !entry.Deleted {
		t.Fatal("eligible settled refusal not deleted")
	}
	if entry, _ := r.store.Peek(unanchored); entry.Deleted {
		t.Fatal("unanchored record deleted")
	}
	if entry, _ := r.store.Peek(r.key(t)); entry.Deleted {
		t.Fatal("open action deleted")
	}
	if entry, _ := r.store.Peek("fwd.1"); entry.Deleted {
		t.Fatal("forward safety barrier deleted")
	}
	if entry, _ := r.store.Peek(controlKey); entry.Deleted {
		t.Fatal("control record deleted")
	}
	if len(r.calls) != before {
		t.Fatal("young open action executed in cleanup")
	}
}

func TestScopeVisibilityRequiresPositivePublicAuthority(t *testing.T) {
	for _, kind := range []string{native.RoleScopePerson, native.RoleScopePublic} {
		t.Run(kind, func(t *testing.T) {
			for _, tc := range []struct {
				name        string
				public      bool
				err         error
				configured  bool
				wantAllowed bool
				wantUnknown bool
			}{
				{name: "missing authority", wantUnknown: true},
				{name: "unavailable authority", configured: true, err: errors.New("authority unavailable"), wantUnknown: true},
				{name: "unknown visibility", configured: true, err: errors.New("unknown visibility"), wantUnknown: true},
				{name: "unlisted private", configured: true},
				{name: "explicit public", configured: true, public: true, wantAllowed: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := newEngineRig(t)
					scope := native.CanonicalScope{Scope: kind, Projects: []string{"SECRET"}}
					r.caller.Effective.Scope = scope
					r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
					if tc.configured {
						r.e.cfg.IsPublicProject = func(context.Context, string) (bool, error) { return tc.public, tc.err }
					}
					answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
					if tc.wantUnknown {
						if !errors.Is(err, ErrUnavailable) {
							t.Fatalf("read = %+v, %v; want unavailable", answer, err)
						}
					} else if tc.wantAllowed {
						if err != nil || answer.Result != native.LeaseResultNoLease {
							t.Fatalf("read = %+v, %v; want no lease", answer, err)
						}
					} else {
						var refusal *RequestError
						if !errors.As(err, &refusal) || refusal.Status != 403 {
							t.Fatalf("read = %+v, %v; want forbidden", answer, err)
						}
					}
					if tc.wantAllowed {
						_, err := r.e.HandleSend(t.Context(), r.caller, r.request)
						if err != nil {
							t.Fatal(err)
						}
						_, record := r.record(t)
						if record.Project != "INFRA" || len(r.calls) != 1 {
							t.Fatalf("public send record = %+v; executions = %d", record, len(r.calls))
						}
						return
					}
					send, err := r.e.HandleSend(t.Context(), r.caller, r.request)
					want := "refused"
					if tc.wantUnknown {
						want = "unavailable"
					}
					if err != nil || send.Outcome != want || !tc.wantUnknown && send.Reason != "forbidden_caller" {
						t.Fatalf("send = %+v, %v; want %s", send, err, want)
					}
					if len(r.calls) != 0 {
						t.Fatal("unverified project reached execution")
					}
					if tc.wantUnknown {
						if _, found := r.store.Peek(r.key(t)); found {
							t.Fatal("unknown project authority reached admission")
						}
					} else {
						_, record := r.record(t)
						if record.State != rolelease.SendRefused || record.Answer == nil || record.Answer.Reason != rolelease.ReasonForbiddenCaller || record.Copy != nil || record.Action != nil {
							t.Fatalf("unlisted private admission = %+v; want durable forbidden refusal", record)
						}
					}
				})
			}
		})
	}
}

func TestScopeVisibilityKeepsVerifiedPrivateProjectsWithoutAuthority(t *testing.T) {
	for _, kind := range []string{native.RoleScopeNamed, native.RoleScopeConsented, native.RoleScopePerson, native.RoleScopePublic} {
		for _, unavailable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/unavailable=%t", kind, unavailable), func(t *testing.T) {
				r := newEngineRig(t)
				scope := native.CanonicalScope{Scope: kind, Projects: []string{"INFRA"}}
				r.caller.Effective.Scope = scope
				r.request.Authority = native.RoleRequestAuthority{Scope: &scope}
				if unavailable {
					r.e.cfg.IsPublicProject = func(context.Context, string) (bool, error) {
						t.Error("verified named reach consulted public authority")
						return false, errors.New("authority unavailable")
					}
				}
				answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
				if err != nil || answer.Result != native.LeaseResultNoLease {
					t.Fatalf("named private read = %+v, %v", answer, err)
				}
				if _, err := r.e.HandleSend(t.Context(), r.caller, r.request); err != nil {
					t.Fatal(err)
				}
				_, record := r.record(t)
				if record.Project != "INFRA" || len(r.calls) != 1 {
					t.Fatalf("named private record = %+v; executions = %d", record, len(r.calls))
				}
			})
		}
	}
}

func TestScopeVisibilityPreservesNoProjectRules(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		allowed bool
	}{
		{kind: native.RoleScopeAll, allowed: true},
		{kind: native.RoleScopePerson, allowed: true},
		{kind: native.RoleScopePublic, allowed: true},
		{kind: native.RoleScopeNamed},
		{kind: native.RoleScopeConsented},
		{kind: native.RoleScopeNone},
		{kind: native.RoleScopeResults},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			r := newEngineRig(t)
			r.caller.Effective.Scope = native.CanonicalScope{Scope: tc.kind, Projects: []string{"INFRA"}}
			r.e.cfg.IsPublicProject = func(context.Context, string) (bool, error) {
				t.Error("project-less reach consulted project authority")
				return false, errors.New("authority unavailable")
			}
			answer, err := r.e.HandleRead(t.Context(), r.caller, native.RoleLeaseReadRequest{Role: "reviewer", Project: contracts.NoProject})
			if tc.allowed {
				if err != nil || answer.Result != native.LeaseResultNoLease {
					t.Fatalf("read = %+v, %v; want no lease", answer, err)
				}
			} else {
				var refusal *RequestError
				if !errors.As(err, &refusal) || refusal.Status != 403 {
					t.Fatalf("read = %+v, %v; want forbidden", answer, err)
				}
			}
		})
	}
}

func TestBindingCompletionSettlesRefusedOutcomeDurably(t *testing.T) {
	r := newEngineRig(t)
	r.e.cfg.Execute = func(ctx context.Context, a native.RoleExecuteRequest) error {
		r.calls = append(r.calls, a)
		binding := rolelease.FenceBinding{Digest: a.PublicationDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}}
		body, err := rolelease.EncodeFenceBinding(binding)
		if err != nil {
			t.Fatal(err)
		}
		r.notes.NextStoredAt(r.clock.now)
		if _, err := r.notes.Publish(ctx, rolelease.NewPublish(rolelease.WriteRoleWake, "notifications.envoy.kept.binding."+a.PublicationDigest, "role-binding:"+a.PublicationDigest, nil, body)); err != nil {
			t.Fatal(err)
		}
		ans, err := r.e.HandleCompletion(ctx, r.listener(), native.RoleCompletionRequest{Action: a, Outcome: "binding", Binding: body, Authority: completionAuthority()})
		if err != nil || ans.Outcome != "accepted" {
			t.Fatalf("binding completion=%+v,%v", ans, err)
		}
		return nil
	}
	ans, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || ans.Outcome != "refused" || ans.Reason != "unclaimed" {
		t.Fatalf("binding send=%+v,%v", ans, err)
	}
	_, rec := r.record(t)
	if rec.State != rolelease.SendRefused || rec.AnsweredAt.IsZero() {
		t.Fatalf("binding record=%+v", rec)
	}
}
