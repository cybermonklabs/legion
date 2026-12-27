package generation_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	streamID = "0123456789abcdef0123456789abcdef"
	nonce    = "0123456789abcdef0123456789abcdef"
	role     = "INFRA.reviewer"
	project  = "INFRA"
	session  = "ses_02sender"
	envelope = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`
)

var (
	now     = time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	streams = rolelease.StreamIdentities{Lease: "1ea5e1ea5e1ea5e1ea5e1ea5e1ea5e1e", Mailbox: streamID}
)

type fixedClock struct{}

func (fixedClock) Now() time.Time { return now }

type object struct {
	*leasetest.GenerationObject
	anchorErr   error
	anchorCalls int
	trace       *[]string
}

func (o *object) Read(ctx context.Context) (rolelease.GenerationCopy, error) {
	if o.trace != nil {
		*o.trace = append(*o.trace, "object")
	}
	return o.GenerationObject.Read(ctx)
}

func (o *object) Anchor(ctx context.Context, copy rolelease.GenerationCopy) (time.Time, error) {
	o.anchorCalls++
	if o.anchorErr != nil {
		return time.Time{}, o.anchorErr
	}
	return now.Add(-time.Hour), nil
}

type store struct {
	*leasetest.Bucket
	identity    string
	trace       *[]string
	beforeApply func(rolelease.Batch)
	beforeList  func()
}

func (s *store) Leader(ctx context.Context) (rolelease.LeaderRead, error) {
	if s.trace != nil {
		*s.trace = append(*s.trace, "leader")
	}
	listing, err := s.Bucket.List(ctx, rolelease.StampKey)
	if err != nil {
		return rolelease.LeaderRead{}, err
	}
	absent, err := s.Bucket.Absent(ctx, rolelease.StampKey)
	return rolelease.LeaderRead{LastSequence: listing.LastSequence, StampAbsent: absent}, err
}

func (s *store) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	if s.trace != nil && key == rolelease.StampKey {
		*s.trace = append(*s.trace, "stamp")
	}
	return s.Bucket.Get(ctx, key)
}

func (s *store) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	if s.beforeList != nil {
		s.beforeList()
	}
	return s.Bucket.List(ctx, filters...)
}

func (s *store) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	if s.beforeApply != nil {
		s.beforeApply(batch)
	}
	if err := ctx.Err(); err != nil {
		return rolelease.Applied{}, err
	}
	return s.Bucket.Apply(ctx, batch)
}

func (s *store) Info(context.Context) (jsstore.BucketInfo, error) {
	if s.trace != nil {
		*s.trace = append(*s.trace, "lease identity")
	}
	if s.identity == "" {
		return jsstore.BucketInfo{}, errors.New("the bucket's stream has no identity")
	}
	return jsstore.BucketInfo{StreamID: s.identity, LastSequence: s.LastSequence()}, nil
}

type mailStream struct {
	*leasetest.Mailbox
	trace     *[]string
	recovered string
}

func (m *mailStream) Info(ctx context.Context) (rolelease.MailboxInfo, error) {
	if m.trace != nil {
		*m.trace = append(*m.trace, "mailbox identity")
	}
	return m.Mailbox.Info(ctx)
}

func (m *mailStream) RecoveryRecord(ctx context.Context) (string, error) {
	info, err := m.Mailbox.Info(ctx)
	if err != nil || info.StreamID != m.recovered {
		return "", err
	}
	return m.recovered, nil
}

func (m *mailStream) Delete(ctx context.Context, copy rolelease.MailboxCopy) error {
	held, err := m.Get(ctx, copy.Sequence)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(held, copy) {
		return fmt.Errorf("the delete names another copy than %+v", held)
	}
	return m.Mailbox.Delete(copy.Sequence)
}

type noteStream struct {
	*leasetest.Mailbox
	ranges int
}

func (n *noteStream) Range(ctx context.Context, through uint64, filters ...string) (jsstore.MailboxRange, error) {
	n.ranges++
	info, err := n.Info(ctx)
	if err != nil {
		return jsstore.MailboxRange{}, err
	}
	if through > info.LastSequence {
		return jsstore.MailboxRange{}, fmt.Errorf("the stream ends at %d, below %d", info.LastSequence, through)
	}
	read := jsstore.MailboxRange{StreamID: info.StreamID, Created: now.Add(-time.Hour), FirstSequence: info.FirstSequence, ThroughSequence: through}
	for _, copy := range n.Stored() {
		if copy.Sequence <= through && slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, copy.Subject) }) {
			read.Copies = append(read.Copies, copy)
		}
	}
	return read, nil
}

func (n *noteStream) Subjects(_ context.Context, filter string) ([]string, error) {
	held := map[string]bool{}
	for _, copy := range n.Stored() {
		if bus.SubjectContains(filter, copy.Subject) {
			held[copy.Subject] = true
		}
	}
	return slices.Sorted(maps.Keys(held)), nil
}

type rig struct {
	o             *object
	s             *store
	mail          *leasetest.Mailbox
	mailbox       *mailStream
	notes         *leasetest.Mailbox
	notifications *noteStream
	succession    *leasetest.Bucket
	claims        *leasetest.Bucket
	sources       generation.Sources
	journal       *leasetest.Journal
	d             *generation.Driver
}

func newRig() *rig {
	journal := leasetest.NewJournal()
	r := &rig{
		o:          &object{GenerationObject: leasetest.NewGenerationObject()},
		s:          &store{Bucket: leasetest.NewBucket(rolelease.LeaseBucket, journal), identity: streams.Lease},
		mail:       leasetest.NewMailbox("ENVOY_MAILBOXES", streams.Mailbox, journal),
		notes:      leasetest.NewMailbox("ENVOY_NOTIFICATIONS", streamID, journal),
		succession: leasetest.NewBucket(rolelease.SuccessionBucket, nil),
		claims:     leasetest.NewBucket(bus.RoleClaimBucket, nil),
		journal:    journal,
	}
	r.claims.Skip(1)
	r.mailbox, r.notifications = &mailStream{Mailbox: r.mail}, &noteStream{Mailbox: r.notes}
	r.sources = sourcesOf(r.succession, r.claims)
	r.d = r.driver(r.o, r.s, r.mailbox, r.notifications)
	return r
}

func sourcesOf(succession, claims generation.Lister) generation.Sources {
	return generation.Sources{
		Succession: succession, Claims: claims, Presence: leasetest.NewPresence(),
		Action: func(_ context.Context, key string, _ rolelease.SendRecord, _ time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
			return rolelease.ActionRead{}, rolelease.StreamPosition{}, fmt.Errorf("the test holds no evidence of the action at %s", key)
		},
		Unattributed: func(context.Context, string, uint64) {},
	}
}

func (r *rig) driver(o generation.Object, s generation.Store, mail generation.Mailbox, notes generation.Notifications) *generation.Driver {
	return generation.New(o, s, mail, notes, r.sources, fixedClock{})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func admissionKey(t *testing.T, generation uint64, idHash string) string {
	t.Helper()
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: idHash})
	must(t, err)
	return key
}

func indexKey(t *testing.T, generation uint64, sequence uint64) string {
	t.Helper()
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: generation, Role: role, Project: project, Sequence: sequence})
	must(t, err)
	return key
}

func (r *rig) serving(t *testing.T) rolelease.GenerationCopy {
	t.Helper()
	from := uint64(0)
	text := rolelease.ServingStamp(4, "move", nonce, streams).String()
	copy, err := r.o.Create(rolelease.GenerationBody{Generation: 4, RecoveryID: "recovery", State: rolelease.GenerationServing, From: &from, Stamp: &text})
	must(t, err)
	value, err := rolelease.EncodeStamp(rolelease.ServingStamp(4, "move", nonce, streams))
	must(t, err)
	r.s.Put(rolelease.StampKey, value)
	return copy
}

func (r *rig) moving(t *testing.T, generation uint64) {
	t.Helper()
	_, err := r.o.Create(rolelease.GenerationBody{Generation: generation, RecoveryID: "restore", State: rolelease.GenerationMoving})
	must(t, err)
}

func (r *rig) complete(t *testing.T, generation, from uint64) {
	t.Helper()
	r.completeOver(t, generation, from, streams)
}

func (r *rig) completeOver(t *testing.T, generation, from uint64, over rolelease.StreamIdentities) {
	t.Helper()
	key, err := rolelease.CompleteKey(generation)
	must(t, err)
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: from, StreamID: over.Lease, MailboxStreamID: over.Mailbox})
	must(t, err)
	r.s.Put(key, value)
}

func (r *rig) completed(t *testing.T, generation uint64) rolelease.Complete {
	t.Helper()
	key, err := rolelease.CompleteKey(generation)
	must(t, err)
	entry, ok := r.s.Peek(key)
	if !ok {
		t.Fatalf("generation %d has no complete key", generation)
	}
	complete, err := rolelease.DecodeComplete(key, entry.Value)
	must(t, err)
	return complete
}

func (r *rig) putRecord(t *testing.T, generation uint64, record rolelease.AdmissionRecord) string {
	t.Helper()
	hash := ""
	if record.Send != nil {
		hash = rolelease.SendKeyHash(*record.Send.Caller, record.Send.PublicationID)
	} else {
		hash = rolelease.ControlKeyHash(record.Control.ID)
	}
	key := admissionKey(t, generation, hash)
	value, err := rolelease.EncodeAdmissionRecord(key, record)
	must(t, err)
	r.s.Put(key, value)
	return hash
}

func (r *rig) record(t *testing.T, generation uint64, hash string) rolelease.AdmissionRecord {
	t.Helper()
	key := admissionKey(t, generation, hash)
	entry, ok := r.s.Peek(key)
	if !ok || entry.Deleted {
		t.Fatalf("%s holds no record", key)
	}
	record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	must(t, err)
	return record
}

func sendCaller() *rolelease.SendingCaller {
	return &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: session}
}

func (r *rig) putLease(t *testing.T, generation uint64, state rolelease.ProjectState) {
	t.Helper()
	lease := rolelease.Lease{Generation: generation, Role: role, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: generation, Count: 9}, Side: rolelease.SideRoleService,
		Projects: map[string]rolelease.ProjectState{project: state},
	}}
	key, err := lease.Key()
	must(t, err)
	value, err := rolelease.EncodeLease(lease)
	must(t, err)
	r.s.Put(key, value)
}

func noticeSource(t *testing.T) *rolelease.NoticeSource {
	t.Helper()
	source, err := rolelease.SendRecord{Message: envelope}.NoticeInputs()
	must(t, err)
	return &source
}

func storedSend(t *testing.T, publicationID, copyStream string, sequence uint64) rolelease.SendRecord {
	t.Helper()
	return rolelease.SendRecord{
		State: rolelease.SendStored, PublicationID: publicationID, OriginSubject: "envoy.roles.v1.send.session." + session,
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: sendCaller(), Role: role, Project: project,
		Path: rolelease.PathCanonical, CreatedAt: now.Add(-time.Hour), Source: noticeSource(t),
		Copy: &rolelease.StoredCopy{StreamID: copyStream, Sequence: sequence, StoredAt: now.Add(-time.Hour)},
	}
}

func TestStartOrdersReadsAndPinsTheServingAnchor(t *testing.T) {
	r := newRig()
	copy := r.serving(t)
	var trace []string
	r.o.trace, r.s.trace, r.mailbox.trace = &trace, &trace, &trace
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || result.Copy.Token != copy.Token || !result.Created.Equal(now.Add(-time.Hour)) {
		t.Fatalf("serving result = %+v", result)
	}
	if want := []string{"object", "leader", "stamp", "lease identity", "mailbox identity", "object"}; len(trace) < len(want) || !reflect.DeepEqual(trace[:len(want)], want) {
		t.Fatalf("start read order = %v, want %v", trace, want)
	}
	r.o.anchorErr = errors.New("metadata unavailable")
	again, err := r.d.Start(context.Background())
	must(t, err)
	if !again.Serving() || !again.Created.Equal(result.Created) || r.o.anchorCalls != 1 {
		t.Fatalf("the exact-token anchor was not reused: %+v after %d anchor reads", again, r.o.anchorCalls)
	}
	r.o.Rollback(copy.Body)
	rolled, err := r.d.Start(context.Background())
	if err == nil || rolled.Serving() {
		t.Fatalf("a new token reused another version's anchor: %+v, %v", rolled, err)
	}
}

func TestMissingUnreadableAndUnknownAnchorWriteNothing(t *testing.T) {
	for _, fault := range []string{"missing", "unreadable", "anchor"} {
		t.Run(fault, func(t *testing.T) {
			r := newRig()
			if fault != "missing" {
				r.serving(t)
			}
			if fault == "unreadable" {
				r.o.SetUnreadable(true)
			}
			if fault == "anchor" {
				r.o.anchorErr = errors.New("metadata unavailable")
			}
			result, err := r.d.Start(context.Background())
			if err == nil || result.Serving() {
				t.Fatalf("%s served: %+v, %v", fault, result, err)
			}
			if landed := r.journal.Landed(); len(landed) != 0 {
				t.Fatalf("%s wrote %+v", fault, landed)
			}
			if _, ready := r.d.State(); ready {
				t.Fatalf("%s left the driver ready", fault)
			}
		})
	}
}

func TestRollbackRaisesAboveEveryGenerationInTheBucketKeys(t *testing.T) {
	r := newRig()
	r.moving(t, 3)
	r.complete(t, 7, 6)
	r.putRecord(t, 19, rolelease.AdmissionRecord{Control: &rolelease.ControlRecord{
		ID: "control-of-the-lost-generation", State: rolelease.ControlAdmitted, Command: `{"op":"release","role":"INFRA.reviewer"}`,
		Digest: strings.Repeat("d1", 32), Owner: *sendCaller(), Scope: []string{project}, Role: role, AttemptID: "attempt-1",
	}})
	result, err := r.d.Start(context.Background())
	must(t, err)
	body := result.Copy.Body
	if !result.Serving() || body.Generation != 20 || body.From == nil || *body.From != 7 {
		t.Fatalf("the restored authority recovered to %+v, want generation 20 from 7", result.Copy)
	}
}

func TestMoveKeepsImmutableIdentityTimesAndControlRecords(t *testing.T) {
	r := newRig()
	r.moving(t, 5)
	r.complete(t, 4, 0)
	action := rolelease.SendRecord{
		State: rolelease.SendUncertain, PublicationID: "pub-action", OriginSubject: "envoy.roles.v1.send.listener.listener-1",
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteListener, Caller: sendCaller(), Role: role, Project: project,
		Path: rolelease.PathAction, CreatedAt: now.Add(-3 * time.Hour),
		Action: &rolelease.LegacyAction{
			Kind: rolelease.ActionKeep, Target: "notifications.envoy.kept.role.INFRA.reviewer", Envelope: envelope,
			MessageID: "dk-1:notifications.envoy.kept.role.INFRA.reviewer", Mode: rolelease.ModeOrdinary,
		},
	}
	actionHash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &action})
	control := rolelease.ControlRecord{
		ID: "control-carried-whole", State: rolelease.ControlEffectUnknown, Command: `{"op":"release","role":"INFRA.reviewer"}`,
		Digest: strings.Repeat("d1", 32), Owner: *sendCaller(), Scope: []string{project}, Role: role, AttemptID: "attempt-of-the-old-generation",
		DispatchedAt: now.Add(-2 * time.Hour), StartedAt: now.Add(-90 * time.Minute),
		StartedBy: &rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: "listener-17", Process: "proc-17"},
	}
	controlHash := r.putRecord(t, 4, rolelease.AdmissionRecord{Control: &control})

	stored := rolelease.SendRecord{
		State: rolelease.SendStored, PublicationID: "pub-stored", OriginSubject: "envoy.roles.v1.send.session." + session, StatedSender: session,
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: sendCaller(), Role: role, Project: project,
		Path: rolelease.PathCanonical, CreatedAt: now.Add(-4 * time.Hour), AnsweredAt: now.Add(-time.Hour),
		Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
	}
	accepting := stored
	accepting.State, accepting.Message, accepting.AnsweredAt, accepting.Answer = rolelease.SendAccepting, envelope, time.Time{}, nil
	publication, err := rolelease.SendCopy(accepting, streamID, 0)
	must(t, err)
	r.mail.NextStoredAt(now.Add(-2 * time.Hour))
	ack, err := r.mail.Publish(context.Background(), publication)
	must(t, err)
	stored.Copy = &rolelease.StoredCopy{StreamID: streamID, Sequence: ack.Sequence, StoredAt: ack.StoredAt}
	stored.Source = noticeSource(t)
	storedHash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &stored})

	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || result.Copy.Body.Generation != 5 {
		t.Fatalf("the move served %+v, want generation 5", result.Copy)
	}
	carried := r.record(t, 5, actionHash).Send
	if !reflect.DeepEqual(carried.Action, action.Action) || carried.PublicationID != action.PublicationID || !carried.CreatedAt.Equal(action.CreatedAt) {
		t.Fatalf("the move changed the immutable action or its creation time: %+v", carried)
	}
	if carried := r.record(t, 5, controlHash).Control; !reflect.DeepEqual(carried, &control) {
		t.Fatalf("the move changed the retained control record: %+v", carried)
	}
	answered := r.record(t, 5, storedHash).Send
	if !answered.AnsweredAt.Equal(stored.AnsweredAt) || !answered.CreatedAt.Equal(stored.CreatedAt) || !reflect.DeepEqual(answered.Answer, stored.Answer) {
		t.Fatalf("the move changed the recorded answer or its times: %+v", answered)
	}
	if !answered.Copy.StoredAt.Equal(stored.Copy.StoredAt) || answered.Copy.Sequence != stored.Copy.Sequence {
		t.Fatalf("the move changed the stored copy's coordinates: %+v", answered.Copy)
	}
	entry, ok := r.s.Peek(indexKey(t, 5, stored.Copy.Sequence))
	if !ok {
		t.Fatal("the carried stored record has no index key in the new generation")
	}
	index, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value)
	if err != nil || index.Admission != admissionKey(t, 5, storedHash) {
		t.Fatalf("the index names %+v, %v", index, err)
	}
}

func TestRecoveryEndsALostRecordBeforeTheMoveCompletes(t *testing.T) {
	r := newRig()
	r.moving(t, 5)
	r.complete(t, 4, 0)
	r.putLease(t, 4, rolelease.ProjectState{Handled: 88, Floor: 80, StreamID: streamID, ExposedThrough: 88})
	lost := storedSend(t, "pub-lost", streamID, 99)
	hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &lost})
	var completedEarly error
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind != rolelease.WriteGenerationComplete {
				continue
			}
			entry, ok := r.s.Peek(admissionKey(t, 5, hash))
			if !ok {
				completedEarly = errors.New("the move completed before the lost record was carried")
				return
			}
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			switch {
			case err != nil:
				completedEarly = err
			case record.Send.State != rolelease.SendEnded || record.Send.Answer.Reason != rolelease.ReasonLost:
				completedEarly = errors.New("the move completed before the lost record ended refused lost")
			case len(r.mail.Stored()) == 0:
				completedEarly = errors.New("the move completed before the lost marker was stored")
			}
		}
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	must(t, completedEarly)
	if !result.Serving() {
		t.Fatalf("the recovery did not serve: %+v", result)
	}
	recovered := r.record(t, 5, hash).Send
	if recovered.State != rolelease.SendEnded || recovered.Copy != nil {
		t.Fatalf("the lost record is %+v", recovered)
	}
	key, err := rolelease.LeaseKey(5, role)
	must(t, err)
	entry, _ := r.s.Peek(key)
	carried, err := rolelease.DecodeLease(key, entry.Value)
	must(t, err)
	state := carried.Active.Projects[project]
	if state.Handled != 0 || state.Floor != 0 || carried.Active.Pair.Count != 9 {
		t.Fatalf("the recovery clamped to %+v at pair %+v", state, carried.Active.Pair)
	}
}

func TestACancelledAttemptNeverCompletesOrServes(t *testing.T) {
	r := newRig()
	r.moving(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lists := 0
	r.s.beforeList = func() {
		if lists++; lists == 2 {
			cancel()
		}
	}
	result, err := r.d.Start(ctx)
	if !errors.Is(err, context.Canceled) || result.Serving() {
		t.Fatalf("the cancelled move answered %+v, %v", result, err)
	}
	key, err := rolelease.CompleteKey(1)
	must(t, err)
	if _, ok := r.s.Peek(key); ok {
		t.Fatal("the cancelled move committed its complete key")
	}
	if _, ready := r.d.State(); ready {
		t.Fatal("the cancelled move became ready")
	}
}

func TestEveryChangedAuthorityFieldEndsServing(t *testing.T) {
	for _, field := range []string{"generation", "recovery_id", "state", "from", "stamp", "missing", "unreadable"} {
		t.Run(field, func(t *testing.T) {
			r := newRig()
			copy := r.serving(t)
			started, err := r.d.Start(context.Background())
			must(t, err)
			body := copy.Body
			switch field {
			case "generation":
				body.Generation = 5
			case "recovery_id":
				body.RecoveryID = "another-recovery"
			case "state":
				body.State = rolelease.GenerationMoving
			case "from":
				from := uint64(2)
				body.From = &from
			case "stamp":
				stamp := rolelease.ServingStamp(4, "move", strings.Repeat("ab", 16), streams).String()
				body.Stamp = &stamp
			case "missing":
				r.o.Delete()
			case "unreadable":
				r.o.SetUnreadable(true)
			}
			if field != "missing" && field != "unreadable" {
				r.o.Rollback(body)
			}
			if serving, _ := r.d.Recheck(context.Background()); serving {
				t.Fatalf("the minute recheck kept serving over a changed %s", field)
			}
			if _, ready := r.d.State(); ready {
				t.Fatalf("a changed %s left the driver ready", field)
			}
			answer, err := r.d.RightToAnswer(context.Background(), started, r.s.LastSequence())
			must(t, err)
			if answer != rolelease.AnswerEndAttempt {
				t.Fatalf("an ended attempt answered %s", answer)
			}
		})
	}
}

func TestTheRightToAnswerNeedsTheAttemptsOwnStampAtTheWritesSequence(t *testing.T) {
	r := newRig()
	r.serving(t)
	started, err := r.d.Start(context.Background())
	must(t, err)
	stale := r.s.Cut()
	ack := r.s.Put(rolelease.ProbeKey, []byte("{}"))
	r.s.Lag(stale, 1)
	answer, err := r.d.RightToAnswer(context.Background(), started, ack)
	must(t, err)
	if answer != rolelease.AnswerReadAgain {
		t.Fatalf("a read below the write's sequence answered %s", answer)
	}
	answer, err = r.d.RightToAnswer(context.Background(), started, ack)
	must(t, err)
	if answer != rolelease.AnswerPermitted {
		t.Fatalf("the attempt's own stamp at the write's sequence answered %s", answer)
	}
	value, err := rolelease.EncodeStamp(rolelease.MovingStamp(5, "later-move", streams))
	must(t, err)
	r.s.Put(rolelease.StampKey, value)
	answer, err = r.d.RightToAnswer(context.Background(), started, ack)
	must(t, err)
	if answer != rolelease.AnswerEndAttempt {
		t.Fatalf("a newer generation's stamp answered %s", answer)
	}
	if _, ready := r.d.State(); ready {
		t.Fatal("the replaced attempt stayed ready")
	}
}
