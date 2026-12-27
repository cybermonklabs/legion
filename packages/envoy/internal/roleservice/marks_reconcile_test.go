package roleservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	ownerMarkTestSession = "ses_holder"
	ownerMarkTestOwner   = "theorem-session"
	ownerMarkTestLane    = native.OwnerWakePrefix + ownerMarkTestOwner
	ownerMarkLeaseStream = "0123456789abcdef0123456789abcdef"
	ownerMarkMarksStream = "fedcba9876543210fedcba9876543210"
)

type failingNotifications struct {
	Mailbox
	mu      sync.Mutex
	failErr error
}

func (f *failingNotifications) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	f.mu.Lock()
	err := f.failErr
	f.mu.Unlock()
	if err != nil {
		return rolelease.Published{}, err
	}
	return f.Mailbox.Publish(ctx, p)
}

func (f *failingNotifications) setFail(err error) {
	f.mu.Lock()
	f.failErr = err
	f.mu.Unlock()
}

type laggingListStore struct {
	*testStore
	mu       sync.Mutex
	override func(filters ...string) (rolelease.Listing, bool, error)
}

func (s *laggingListStore) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	s.mu.Lock()
	fn := s.override
	s.mu.Unlock()
	if fn != nil {
		if listing, ok, err := fn(filters...); ok || err != nil {
			return listing, err
		}
	}
	return s.testStore.List(ctx, filters...)
}

func (s *laggingListStore) setListOverride(fn func(filters ...string) (rolelease.Listing, bool, error)) {
	s.mu.Lock()
	s.override = fn
	s.mu.Unlock()
}

type ownerMarksRig struct {
	*engineRig
	listStore        *laggingListStore
	notesGate        *failingNotifications
	mu               sync.Mutex
	marks            map[string]jsstore.MarkEvidence
	readMarkErr      error
	recoveryErr      error
	readMarkCalls    int
	recoveryCalls    int
	lastReadOpts     jsstore.MarkReadOptions
	recoverySessions []string
	sessions         map[string][]presence.PresenceEntry
	presenceErr      error
	fenceCalls       int
	fenceErr         error
	leaseStreamID    string
	leaseStreamErr   error
	wakeKey          []byte
	wakeKeyErr       error
	applies          map[string]map[string]rolelease.ApplicabilityState
	appliesErr       error
	nilApplies       bool
	restoreInterval  time.Duration
}

func newOwnerMarksRig(t *testing.T) *ownerMarksRig {
	t.Helper()
	base := newEngineRig(t)
	base.notes.NextStoredAt(base.clock.now)
	listStore := &laggingListStore{testStore: base.store}
	notesGate := &failingNotifications{Mailbox: base.notes}
	rig := &ownerMarksRig{
		engineRig:       base,
		listStore:       listStore,
		notesGate:       notesGate,
		marks:           map[string]jsstore.MarkEvidence{},
		sessions:        map[string][]presence.PresenceEntry{},
		leaseStreamID:   ownerMarkLeaseStream,
		wakeKey:         bytes.Repeat([]byte{0x42}, native.WakeKeyBytes),
		applies:         map[string]map[string]rolelease.ApplicabilityState{},
		restoreInterval: time.Hour,
	}
	cfg := base.e.cfg
	cfg.Store = listStore
	cfg.Notifications = notesGate
	cfg.MarkApplies = func(_ context.Context, session, project string) (rolelease.MarkApplicability, error) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		if rig.nilApplies {
			return rolelease.MarkApplicability{}, nil
		}
		if rig.appliesErr != nil {
			return rolelease.MarkApplicability{}, rig.appliesErr
		}
		if byProject, ok := rig.applies[session]; ok {
			if state, ok := byProject[project]; ok {
				return rolelease.MarkApplicability{Session: session, Project: project, State: state}, nil
			}
		}
		return rolelease.MarkApplicability{Session: session, Project: project, State: rolelease.ApplicabilityUnknown}, nil
	}
	cfg.OwnerMarks = &OwnerMarksConfig{
		ReadMark: func(_ context.Context, sid string, opts jsstore.MarkReadOptions) (jsstore.MarkEvidence, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.readMarkCalls++
			rig.lastReadOpts = opts
			if rig.readMarkErr != nil {
				return jsstore.MarkEvidence{}, rig.readMarkErr
			}
			ev := rig.marks[sid]
			if ev.Origin.Fence == 0 {
				ev.Origin.Fence = 1
			}
			return ev, nil
		},
		ReadMarkForRecovery: func(_ context.Context, sid string, _ native.MarkPosition) (jsstore.MarkEvidence, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.recoveryCalls++
			if rig.recoveryErr != nil {
				return jsstore.MarkEvidence{}, rig.recoveryErr
			}
			return rig.marks[sid], nil
		},
		ListRecoverySessions: func(_ context.Context) ([]string, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			return append([]string(nil), rig.recoverySessions...), nil
		},
		ReadPresence: func(_ context.Context, sid string) (presence.SessionPresence, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if rig.presenceErr != nil {
				return presence.SessionPresence{}, rig.presenceErr
			}
			entries := append([]presence.PresenceEntry(nil), rig.sessions[sid]...)
			return presence.SessionPresence{Present: len(entries) > 0, Entries: entries}, nil
		},
		PutRolesFence: func(_ context.Context) (uint64, error) {
			rig.mu.Lock()
			err := rig.fenceErr
			rig.fenceCalls++
			rig.mu.Unlock()
			if err != nil {
				return 0, err
			}
			return rig.store.Put(rolelease.RolesFenceKey, nil), nil
		},
		LeaseStreamID: func(_ context.Context) (string, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if rig.leaseStreamErr != nil {
				return "", rig.leaseStreamErr
			}
			return rig.leaseStreamID, nil
		},
		WakeKey: func(_ context.Context) ([]byte, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if rig.wakeKeyErr != nil {
				return nil, rig.wakeKeyErr
			}
			return append([]byte(nil), rig.wakeKey...), nil
		},
		RestoreInterval: rig.restoreInterval,
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rig.e = e
	return rig
}

func (r *ownerMarksRig) setStandingMark(sid string, binding, n uint64, vis *native.Visibility) native.MarkRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := native.MarkRecord{
		Owner:             ownerMarkTestOwner,
		Actor:             "actor-1",
		BindingGeneration: binding,
		N:                 n,
		PublicationID:     "0123456789abcdef0123456789abcdef",
		Lane:              ownerMarkTestLane,
		Source:            native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: n},
		MarkedAt:          r.clock.now,
		StoredVisibility:  vis,
		Version:           1,
		Term:              native.MarkTerm{Counter: 1, StreamID: ownerMarkMarksStream},
	}
	r.marks[sid] = jsstore.MarkEvidence{
		Record: &rec,
		Origin: jsstore.MarkOrigin{MarksStreamID: ownerMarkMarksStream, MarkSequence: n, UpTo: n},
	}
	return rec
}

func (r *ownerMarksRig) setEndedMark(sid string, binding, n uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := native.MarkRecord{
		Owner:             ownerMarkTestOwner,
		Actor:             "actor-1",
		BindingGeneration: binding,
		N:                 n,
		PublicationID:     "0123456789abcdef0123456789abcdef",
		Lane:              ownerMarkTestLane,
		Source:            native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: n},
		MarkedAt:          r.clock.now,
		Ended: &native.MarkEnded{
			Case:     native.MarkEndCaseA,
			N:        n,
			Applied:  native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: n + 1},
			At:       r.clock.now,
			Snapshot: native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: n + 1},
		},
		Version: 2,
		Term:    native.MarkTerm{Counter: 1, StreamID: ownerMarkMarksStream},
	}
	r.marks[sid] = jsstore.MarkEvidence{Record: &rec}
}

func (r *ownerMarksRig) setAbsentMark(sid string, confirmed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marks[sid] = jsstore.MarkEvidence{Absent: confirmed}
}

func (r *ownerMarksRig) setApplicability(sid, project string, state rolelease.ApplicabilityState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.applies[sid] == nil {
		r.applies[sid] = map[string]rolelease.ApplicabilityState{}
	}
	r.applies[sid][project] = state
}

func (r *ownerMarksRig) putHeldLease(t *testing.T, role, holder string, projects map[string]rolelease.ProjectState) {
	t.Helper()
	if projects == nil {
		projects = map[string]rolelease.ProjectState{}
	}
	for project, state := range projects {
		if state.StreamID == "" {
			state.StreamID = testStream
			projects[project] = state
		}
	}
	putEngineLease(t, r.engineRig, rolelease.Lease{
		Generation: 1,
		Role:       role,
		Active: &rolelease.Active{
			Pair:     rolelease.Pair{Generation: 1, Count: 1},
			Side:     rolelease.SideListener,
			Projects: projects,
			Holder: &rolelease.Holder{
				Session:          holder,
				ClientInstanceID: "proc-1",
				LivePushContext:  strings.Repeat("c", 64),
				ClaimedAt:        rolelease.RecordTime(r.clock.now),
			},
		},
	})
}

func (r *ownerMarksRig) putStoredSend(t *testing.T, role, project, pubID string, seq uint64, storedAt time.Time) rolelease.SendRecord {
	t.Helper()
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{
		Kind:       rolelease.KindAdmission,
		Generation: 1,
		IDHash:     rolelease.SendKeyHash(caller, pubID),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := rolelease.SendRecord{
		State:         rolelease.SendStored,
		PublicationID: pubID,
		OriginSubject: "envoy.roles.v1.send.session." + testSession + "." + strings.Repeat("a", 64),
		StatedSender:  testSession,
		SenderKind:    rolelease.CallerSession,
		Route:         rolelease.RouteDirect,
		Caller:        &caller,
		Role:          role,
		Project:       project,
		Path:          rolelease.PathCanonical,
		Copy:          &rolelease.StoredCopy{StreamID: testStream, Sequence: seq, StoredAt: storedAt},
		Answer:        &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
		AnsweredAt:    storedAt,
		CreatedAt:     storedAt,
		Source: &rolelease.NoticeSource{
			EventID:       "ev-" + pubID,
			SourceEventID: "sev-" + pubID,
			Source:        "agent",
			SourceSession: testSession,
			DedupeKey:     "dk-" + pubID,
			Naming:        contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "secret payload summary"},
		},
	}
	encoded, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &rec})
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(key, encoded)
	idxBatch, err := rolelease.IndexWrite(key, rec, *rec.Copy)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(idxBatch.Ops[0].Key, idxBatch.Ops[0].Value)
	return rec
}

func (r *ownerMarksRig) ownerLaneCopies() []rolelease.MailboxCopy {
	var out []rolelease.MailboxCopy
	for _, c := range r.notes.Stored() {
		if strings.HasPrefix(c.Subject, native.OwnerWakePrefix) {
			out = append(out, c)
		}
	}
	return out
}

func decodeOwnerLane(t *testing.T, c rolelease.MailboxCopy) native.LaneMessage {
	t.Helper()
	msg, err := native.DecodeLaneMessage(c.Body)
	if err != nil {
		t.Fatalf("DecodeLaneMessage(%q): %v", string(c.Body), err)
	}
	return msg
}

func assertWakeDisclosesNothing(t *testing.T, body []byte, forbidden ...string) {
	t.Helper()
	text := string(body)
	for _, secret := range forbidden {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("owner lane wake %q disclosed forbidden detail %q", text, secret)
		}
	}
}

func TestOwnerMarkReconcilePreMarkWaitingBlocksNoneWaitsThenAnswersAfterHandlingAndExpiry(t *testing.T) {
	for _, resolution := range []string{"handled", "expired"} {
		t.Run(resolution, func(t *testing.T) {
			r := newOwnerMarksRig(t)
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{
				"INFRA": {Handled: 0, Floor: 0},
			})
			storedAt := r.clock.now.Add(-time.Minute)
			rec := r.putStoredSend(t, testRole, "INFRA", "pub-pre-mark", 5, storedAt)
			r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
			r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

			obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
			if err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
				t.Fatalf("ReconcileNoneWaits with waiting mail: %v", err)
			}

			copies := r.ownerLaneCopies()
			if len(copies) != 1 {
				t.Fatalf("owner lane publications = %d, want 1 wake and no nonewaits", len(copies))
			}
			msg := decodeOwnerLane(t, copies[0])
			if msg.NoneWaits != nil {
				t.Fatalf("emitted forbidden nonewaits while mail waited: %+v", msg.NoneWaits)
			}
			if msg.Wake == nil || msg.Wake.Session != ownerMarkTestSession || !msg.Wake.OldestWaitingAt.Equal(storedAt) {
				t.Fatalf("wake = %+v, want session %s oldest %s", msg.Wake, ownerMarkTestSession, storedAt)
			}
			digest, err := rolelease.RecordDigest(rec)
			if err != nil {
				t.Fatal(err)
			}
			wantWakeID, err := native.RoleWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 7, digest.String())
			if err != nil {
				t.Fatal(err)
			}
			if copies[0].Subject != ownerMarkTestLane || copies[0].MsgID != wantWakeID {
				t.Fatalf("wake subject=%q id=%q, want %q %q", copies[0].Subject, copies[0].MsgID, ownerMarkTestLane, wantWakeID)
			}
			assertWakeDisclosesNothing(t, copies[0].Body, testRole, "reviewer", "INFRA", "secret payload", "pub-pre-mark")

			ps := rolelease.ProjectState{}
			if resolution == "handled" {
				ps.Handled = 5
			} else {
				ps.Floor = 5
			}
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": ps})

			if err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
				t.Fatalf("ReconcileNoneWaits after %s: %v", resolution, err)
			}

			copies = r.ownerLaneCopies()
			if len(copies) != 2 {
				t.Fatalf("owner lane publications = %d, want 2 (wake + nonewaits)", len(copies))
			}
			ans := decodeOwnerLane(t, copies[1])
			if ans.NoneWaits == nil || ans.NoneWaits.Session != ownerMarkTestSession || ans.NoneWaits.N != 7 || ans.NoneWaits.Order == 0 {
				t.Fatalf("nonewaits = %+v", ans.NoneWaits)
			}
			wantNoneID, err := native.RoleNoneWaitsMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 7, ans.NoneWaits.Order, ownerMarkLeaseStream)
			if err != nil {
				t.Fatal(err)
			}
			if copies[1].Subject != ownerMarkTestLane || copies[1].MsgID != wantNoneID {
				t.Fatalf("nonewaits subject=%q id=%q, want %q %q", copies[1].Subject, copies[1].MsgID, ownerMarkTestLane, wantNoneID)
			}
			if r.e.MarkDecisionsOwed() != 0 {
				t.Fatalf("MarkDecisionsOwed = %d, want 0", r.e.MarkDecisionsOwed())
			}
		})
	}
}

func TestOwnerMarkReconcileLaggingLeaseOrEntryWithholdsNoneWaits(t *testing.T) {
	for _, mode := range []string{"lagging-listing-seq", "lagging-entry-upto", "lagging-adm-listing", "right-to-answer-denied"} {
		t.Run(mode, func(t *testing.T) {
			r := newOwnerMarksRig(t)
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{
				"INFRA": {Handled: 0, Floor: 0},
			})
			r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
			r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

			switch mode {
			case "lagging-listing-seq":
				r.listStore.setListOverride(func(filters ...string) (rolelease.Listing, bool, error) {
					listing, err := r.store.List(t.Context(), filters...)
					if err != nil {
						return rolelease.Listing{}, true, err
					}
					if listing.LastSequence > 0 {
						listing.LastSequence--
					}
					return listing, true, nil
				})
			case "lagging-entry-upto":
				r.listStore.setListOverride(func(filters ...string) (rolelease.Listing, bool, error) {
					listing, err := r.store.List(t.Context(), filters...)
					if err != nil {
						return rolelease.Listing{}, true, err
					}
					for i := range listing.Entries {
						if listing.Entries[i].UpTo > 0 {
							listing.Entries[i].UpTo--
						}
					}
					return listing, true, nil
				})
			case "lagging-adm-listing":
				r.listStore.setListOverride(func(filters ...string) (rolelease.Listing, bool, error) {
					if len(filters) > 0 && strings.HasPrefix(filters[0], "adm.") {
						listing, err := r.store.List(t.Context(), filters...)
						if err != nil {
							return rolelease.Listing{}, true, err
						}
						if listing.LastSequence > 0 {
							listing.LastSequence--
						}
						return listing, true, nil
					}
					return rolelease.Listing{}, false, nil
				})
			case "right-to-answer-denied":
				r.gen.beforeRight = func() { r.gen.ended = true }
			}

			obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
			_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs)
			if got := r.ownerLaneCopies(); len(got) != 0 {
				t.Fatalf("%s emitted %d publications, want 0", mode, len(got))
			}
			if r.e.MarkDecisionsOwed() == 0 {
				t.Fatalf("%s failed to record owed nonewaits decision", mode)
			}

			if mode == "right-to-answer-denied" {
				return
			}
			r.listStore.setListOverride(nil)
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatalf("Pass after catch-up: %v", err)
			}
			copies := r.ownerLaneCopies()
			if len(copies) != 1 {
				t.Fatalf("owner lane copies after catch-up = %d, want 1", len(copies))
			}
			ans := decodeOwnerLane(t, copies[0])
			if ans.NoneWaits == nil || ans.NoneWaits.Order == 0 {
				t.Fatalf("nonewaits after catch-up = %+v", ans.NoneWaits)
			}
			if r.e.MarkDecisionsOwed() != 0 {
				t.Fatalf("MarkDecisionsOwed after catch-up = %d, want 0", r.e.MarkDecisionsOwed())
			}
		})
	}
}

func TestOwnerMarkReconcileFreshAnswerAfterClaimRaisesOrderAndChangesID(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

	obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
	if err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
		t.Fatalf("first ReconcileNoneWaits: %v", err)
	}
	copies := r.ownerLaneCopies()
	if len(copies) != 1 {
		t.Fatalf("first copies = %d, want 1", len(copies))
	}
	first := decodeOwnerLane(t, copies[0])
	if first.NoneWaits == nil {
		t.Fatalf("first message is not nonewaits: %+v", first)
	}
	firstOrder := first.NoneWaits.Order
	firstID := copies[0].MsgID

	r.putHeldLease(t, "INFRA.implementer", ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})

	if err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
		t.Fatalf("second ReconcileNoneWaits: %v", err)
	}
	copies = r.ownerLaneCopies()
	if len(copies) != 2 {
		t.Fatalf("second copies = %d, want 2", len(copies))
	}
	second := decodeOwnerLane(t, copies[1])
	if second.NoneWaits == nil {
		t.Fatalf("second message is not nonewaits: %+v", second)
	}
	if second.NoneWaits.Order <= firstOrder {
		t.Fatalf("second order = %d, want > first order %d", second.NoneWaits.Order, firstOrder)
	}
	if copies[1].MsgID == firstID {
		t.Fatalf("second MsgID %q repeated first %q", copies[1].MsgID, firstID)
	}
	wantSecondID, err := native.RoleNoneWaitsMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 7, second.NoneWaits.Order, ownerMarkLeaseStream)
	if err != nil {
		t.Fatal(err)
	}
	if copies[1].MsgID != wantSecondID {
		t.Fatalf("second MsgID = %q, want %q", copies[1].MsgID, wantSecondID)
	}
}

func TestOwnerMarkReconcileStoreTimeWakeAfterUnmarkedAdmission(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{})
	r.presence.Heartbeat(ownerMarkTestSession, "proc-1", r.clock.now)
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

	r.setAbsentMark(ownerMarkTestSession, false)
	appliedMark := false
	r.store.beforeApply = func(b rolelease.Batch) error {
		for _, k := range b.Kinds {
			if k == rolelease.WriteAdmissionTransition && !appliedMark {
				appliedMark = true
				r.setStandingMark(ownerMarkTestSession, 1, 9, nil)
			}
		}
		return nil
	}

	r.mail.NextStoredAt(r.clock.now)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence != 1 {
		t.Fatalf("HandleSend = %+v, %v; want stored seq 1", answer, err)
	}
	if r.readMarkCalls == 0 || r.lastReadOpts.Mode != jsstore.MarkReadWithhold {
		t.Fatalf("store-time ReadMark calls=%d mode=%v, want >=1 MarkReadWithhold", r.readMarkCalls, r.lastReadOpts.Mode)
	}

	var legionWakes, ownerWakes []rolelease.MailboxCopy
	for _, c := range r.notes.Stored() {
		switch {
		case c.Subject == bus.LegionWakeTopic:
			legionWakes = append(legionWakes, c)
		case strings.HasPrefix(c.Subject, native.OwnerWakePrefix):
			ownerWakes = append(ownerWakes, c)
		}
	}
	if len(legionWakes) != 1 {
		t.Fatalf("ordinary legion wakes = %d, want 1", len(legionWakes))
	}
	if len(ownerWakes) != 1 {
		t.Fatalf("owner lane wakes = %d, want 1", len(ownerWakes))
	}
	msg := decodeOwnerLane(t, ownerWakes[0])
	if msg.Wake == nil || msg.Wake.Session != ownerMarkTestSession || !msg.Wake.OldestWaitingAt.Equal(r.clock.now) {
		t.Fatalf("store-time owner wake = %+v", msg.Wake)
	}
	_, rec := r.record(t)
	digest, err := rolelease.RecordDigest(rec)
	if err != nil {
		t.Fatal(err)
	}
	wantID, err := native.RoleWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 9, digest.String())
	if err != nil {
		t.Fatal(err)
	}
	if ownerWakes[0].Subject != ownerMarkTestLane || ownerWakes[0].MsgID != wantID {
		t.Fatalf("owner wake subject=%q id=%q, want %q %q", ownerWakes[0].Subject, ownerWakes[0].MsgID, ownerMarkTestLane, wantID)
	}
}

func TestOwnerMarkReconcileSameNRewriteKeepsIDWhileNewNGetsDistinctID(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	storedAt := r.clock.now.Add(-2 * time.Minute)
	rec := r.putStoredSend(t, testRole, "INFRA", "pub-rewrite", 3, storedAt)
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

	r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
	if err := r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}); err != nil {
		t.Fatalf("first ReconcileMarkLearned: %v", err)
	}
	if err := r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 12}); err != nil {
		t.Fatalf("same-N rewrite ReconcileMarkLearned: %v", err)
	}
	copies := r.ownerLaneCopies()
	if len(copies) != 1 {
		t.Fatalf("same-N rewrite emitted %d owner lane messages, want 1 (identical Nats-Msg-Id deduped)", len(copies))
	}
	digest, err := rolelease.RecordDigest(rec)
	if err != nil {
		t.Fatal(err)
	}
	wantID7, err := native.RoleWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 7, digest.String())
	if err != nil {
		t.Fatal(err)
	}
	if copies[0].MsgID != wantID7 {
		t.Fatalf("first wake MsgID = %q, want %q", copies[0].MsgID, wantID7)
	}

	r.setStandingMark(ownerMarkTestSession, 1, 8, nil)
	if err := r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 15}); err != nil {
		t.Fatalf("new-N ReconcileMarkLearned: %v", err)
	}
	copies = r.ownerLaneCopies()
	if len(copies) != 2 {
		t.Fatalf("after new N=8, owner lane messages = %d, want 2", len(copies))
	}
	wantID8, err := native.RoleWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 8, digest.String())
	if err != nil {
		t.Fatal(err)
	}
	if copies[1].MsgID != wantID8 || copies[1].MsgID == copies[0].MsgID {
		t.Fatalf("new-N MsgID = %q, want distinct %q", copies[1].MsgID, wantID8)
	}
}

func TestOwnerMarkReconcileProjectScopeIsolationAndUnknownAuthority(t *testing.T) {
	t.Run("included-vs-excluded", func(t *testing.T) {
		r := newOwnerMarksRig(t)
		r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{
			"INFRA": {},
			"OTHER": {},
		})
		r.putStoredSend(t, testRole, "OTHER", "pub-excluded", 2, r.clock.now.Add(-time.Minute))
		r.setStandingMark(ownerMarkTestSession, 1, 7, &native.Visibility{Known: true, Projects: []string{"INFRA", "OTHER"}})
		r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
		r.setApplicability(ownerMarkTestSession, "OTHER", rolelease.ApplicabilityExcluded)

		obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
		if err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
			t.Fatalf("ReconcileNoneWaits with only excluded mail waiting: %v", err)
		}
		copies := r.ownerLaneCopies()
		if len(copies) != 1 {
			t.Fatalf("owner lane messages = %d, want 1 nonewaits", len(copies))
		}
		msg := decodeOwnerLane(t, copies[0])
		if msg.NoneWaits == nil || msg.Wake != nil {
			t.Fatalf("expected nonewaits only, got %+v", msg)
		}
	})

	for _, mode := range []string{"unknown-state", "applies-error", "nil-applies-callback", "included-mail-and-unknown-project"} {
		t.Run(mode, func(t *testing.T) {
			r := newOwnerMarksRig(t)
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
			r.setStandingMark(ownerMarkTestSession, 1, 7, &native.Visibility{Known: true, Projects: []string{"INFRA"}})
			switch mode {
			case "unknown-state":
				r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityUnknown)
			case "applies-error":
				r.appliesErr = errors.New("authority unavailable")
			case "nil-applies-callback":
				r.e.cfg.MarkApplies = nil
			case "included-mail-and-unknown-project":
				r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}, "OTHER": {}})
				r.putStoredSend(t, testRole, "INFRA", "included-mail-unknown-scope", 12, r.clock.now)
				r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
				r.setApplicability(ownerMarkTestSession, "OTHER", rolelease.ApplicabilityUnknown)
			}

			obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
			_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs)
			if len(r.ownerLaneCopies()) != 0 {
				t.Fatalf("%s emitted %d publications despite unknown authority", mode, len(r.ownerLaneCopies()))
			}
			if r.e.MarkDecisionsOwed() == 0 {
				t.Fatalf("%s did not hold owed nonewaits work", mode)
			}
		})
	}
}

func TestOwnerMarkReconcileFullStoreRecoveryWithoutMarksFence(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

	r.readMarkErr = fmt.Errorf("%w: %w", jsstore.ErrMarksUnavailable, rolelease.ErrStoreFull)
	r.setStandingMark(ownerMarkTestSession, 1, 11, nil)
	r.mail.NextStoredAt(r.clock.now)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" {
		t.Fatalf("HandleSend under full marks store = %+v, %v; want committed stored answer preserved", answer, err)
	}
	if len(r.ownerLaneCopies()) != 0 {
		t.Fatalf("unexpected wake emitted while ReadMark failed: %d", len(r.ownerLaneCopies()))
	}
	if r.e.MarkDecisionsOwed() == 0 {
		t.Fatal("expected withheld wake debt while ReadMark failed")
	}

	readCallsBeforePass := r.readMarkCalls
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatalf("Pass under full marks store: %v", err)
	}
	if r.readMarkCalls != readCallsBeforePass {
		t.Fatalf("Pass called ReadMark %d times for wake recovery; want 0 (must use ReadMarkForRecovery without marks fence)", r.readMarkCalls-readCallsBeforePass)
	}
	if r.recoveryCalls == 0 {
		t.Fatal("Pass did not call ReadMarkForRecovery")
	}
	copies := r.ownerLaneCopies()
	if len(copies) != 1 {
		t.Fatalf("recovered wakes = %d, want 1", len(copies))
	}
	msg := decodeOwnerLane(t, copies[0])
	if msg.Wake == nil || msg.Wake.Session != ownerMarkTestSession {
		t.Fatalf("recovered message = %+v", msg)
	}
	if r.e.MarkDecisionsOwed() != 0 {
		t.Fatalf("MarkDecisionsOwed after recovery = %d, want 0", r.e.MarkDecisionsOwed())
	}

	otherSid := "ses_other"
	r.putHeldLease(t, "INFRA.implementer", otherSid, map[string]rolelease.ProjectState{"INFRA": {}})
	r.putStoredSend(t, "INFRA.implementer", "INFRA", "pub-other-replica", 4, r.clock.now)
	r.setStandingMark(otherSid, 1, 3, nil)
	r.setApplicability(otherSid, "INFRA", rolelease.ApplicabilityIncluded)
	r.recoverySessions = []string{otherSid}

	readCallsBeforePass = r.readMarkCalls
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatalf("Pass for ListRecoverySessions: %v", err)
	}
	if r.readMarkCalls != readCallsBeforePass {
		t.Fatalf("Pass called ReadMark for cross-replica wake recovery")
	}
	copies = r.ownerLaneCopies()
	if len(copies) != 2 {
		t.Fatalf("owner lane wakes after cross-replica recovery = %d, want 2", len(copies))
	}
	msg2 := decodeOwnerLane(t, copies[1])
	if msg2.Wake == nil || msg2.Wake.Session != otherSid {
		t.Fatalf("cross-replica wake = %+v, want session %s", msg2.Wake, otherSid)
	}
}

func TestOwnerMarkReconcileUnreadableWakeKeyAndFailedNotificationHoldDebtUntilRetry(t *testing.T) {
	for _, fault := range []string{"wake-key-error", "wake-key-short", "notifications-publish-error"} {
		t.Run(fault, func(t *testing.T) {
			r := newOwnerMarksRig(t)
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
			r.putStoredSend(t, testRole, "INFRA", "pub-fault-"+fault, 6, r.clock.now)
			r.setStandingMark(ownerMarkTestSession, 1, 5, nil)
			r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

			switch fault {
			case "wake-key-error":
				r.wakeKeyErr = errors.New("wake-key unreadable")
			case "wake-key-short":
				r.wakeKey = []byte("short")
			case "notifications-publish-error":
				r.notesGate.setFail(errors.New("notifications publish failed"))
			}

			obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 5}
			_ = r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, obs)
			if len(r.ownerLaneCopies()) != 0 {
				t.Fatalf("%s emitted publications despite fault", fault)
			}
			if r.e.MarkDecisionsOwed() == 0 {
				t.Fatalf("%s dropped owed wake debt", fault)
			}

			r.wakeKeyErr = nil
			r.wakeKey = bytes.Repeat([]byte{0x42}, native.WakeKeyBytes)
			r.notesGate.setFail(nil)

			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatalf("Pass after clearing %s: %v", fault, err)
			}
			copies := r.ownerLaneCopies()
			if len(copies) != 1 {
				t.Fatalf("owner lane publications after recovery = %d, want 1", len(copies))
			}
			if msg := decodeOwnerLane(t, copies[0]); msg.Wake == nil || msg.Wake.Session != ownerMarkTestSession {
				t.Fatalf("recovered message = %+v", msg)
			}
			if r.e.MarkDecisionsOwed() != 0 {
				t.Fatalf("MarkDecisionsOwed after recovery = %d, want 0", r.e.MarkDecisionsOwed())
			}
		})
	}
}

func TestOwnerMarkReconcileEndedMarkAndTakenOverRoleSettleWithoutStaleEmission(t *testing.T) {
	t.Run("ended-mark-settles-withheld-work", func(t *testing.T) {
		r := newOwnerMarksRig(t)
		r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
		r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
		r.readMarkErr = jsstore.ErrMarksUnavailable

		obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
		_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs)
		_ = r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, obs)
		if r.e.MarkDecisionsOwed() == 0 {
			t.Fatal("expected owed decisions while marks unreadable")
		}

		r.readMarkErr = nil
		r.setEndedMark(ownerMarkTestSession, 1, 7)
		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatalf("Pass after mark ended: %v", err)
		}
		if len(r.ownerLaneCopies()) != 0 {
			t.Fatalf("ended mark emitted %d stale owner lane messages, want 0", len(r.ownerLaneCopies()))
		}
		if r.e.MarkDecisionsOwed() != 0 {
			t.Fatalf("MarkDecisionsOwed after mark ended = %d, want 0", r.e.MarkDecisionsOwed())
		}
	})

	t.Run("taken-over-role-settles-without-stale-wake", func(t *testing.T) {
		r := newOwnerMarksRig(t)
		r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
		r.putStoredSend(t, testRole, "INFRA", "pub-takeover", 8, r.clock.now)
		r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
		r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
		r.wakeKeyErr = errors.New("temporarily unreadable")

		obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
		_ = r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, obs)
		if r.e.MarkDecisionsOwed() == 0 {
			t.Fatal("expected owed wake while wake-key unreadable")
		}

		r.putHeldLease(t, testRole, "ses_other", map[string]rolelease.ProjectState{"INFRA": {}})
		r.wakeKeyErr = nil

		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatalf("Pass after role takeover: %v", err)
		}
		if len(r.ownerLaneCopies()) != 0 {
			t.Fatalf("former holder received %d stale wakes after takeover, want 0", len(r.ownerLaneCopies()))
		}
		if r.e.MarkDecisionsOwed() != 0 {
			t.Fatalf("MarkDecisionsOwed after takeover = %d, want 0", r.e.MarkDecisionsOwed())
		}
	})

	t.Run("withheld-nonewaits-does-not-answer-when-mail-now-waits", func(t *testing.T) {
		r := newOwnerMarksRig(t)
		r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
		r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
		r.readMarkErr = jsstore.ErrMarksUnavailable

		obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
		_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs)
		if r.e.MarkDecisionsOwed() == 0 {
			t.Fatal("expected owed nonewaits while marks unreadable")
		}

		r.readMarkErr = nil
		r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
		r.putStoredSend(t, testRole, "INFRA", "pub-arrived-before-pass", 9, r.clock.now)

		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatalf("Pass after mail arrived: %v", err)
		}
		copies := r.ownerLaneCopies()
		if len(copies) != 1 {
			t.Fatalf("owner lane messages = %d, want 1 wake only", len(copies))
		}
		msg := decodeOwnerLane(t, copies[0])
		if msg.NoneWaits != nil {
			t.Fatalf("emitted forbidden nonewaits when mail waited: %+v", msg.NoneWaits)
		}
		if msg.Wake == nil || msg.Wake.Session != ownerMarkTestSession {
			t.Fatalf("expected wake, got %+v", msg)
		}
		if r.e.MarkDecisionsOwed() != 0 {
			t.Fatalf("MarkDecisionsOwed = %d, want 0", r.e.MarkDecisionsOwed())
		}
	})
}

func TestOwnerMarkReconcileRestoreWakeUsesRestoreMsgIDAndOldestWaitingSelection(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	r.setStandingMark(ownerMarkTestSession, 1, 13, nil)
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)

	tOlder := r.clock.now.Add(-10 * time.Minute)
	tNewer := r.clock.now.Add(-5 * time.Minute)
	r.putStoredSend(t, testRole, "INFRA", "pub-newer-seq1", 1, tNewer)
	oldestTieLowSeq := r.putStoredSend(t, testRole, "INFRA", "pub-oldest-seq2", 2, tOlder)
	r.putStoredSend(t, testRole, "INFRA", "pub-oldest-seq3", 3, tOlder)

	obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 13}
	if err := r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
		t.Fatalf("ReconcileMarkLearned: %v", err)
	}
	copies := r.ownerLaneCopies()
	if len(copies) != 1 {
		t.Fatalf("first wake count = %d, want 1", len(copies))
	}
	firstMsg := decodeOwnerLane(t, copies[0])
	if firstMsg.Wake == nil || !firstMsg.Wake.OldestWaitingAt.Equal(tOlder) {
		t.Fatalf("first wake = %+v, want oldest %s", firstMsg.Wake, tOlder)
	}
	digest, err := rolelease.RecordDigest(oldestTieLowSeq)
	if err != nil {
		t.Fatal(err)
	}
	wantFirstID, err := native.RoleWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 13, digest.String())
	if err != nil {
		t.Fatal(err)
	}
	if copies[0].MsgID != wantFirstID {
		t.Fatalf("first wake MsgID = %q, want %q (min StoredAt then min Sequence)", copies[0].MsgID, wantFirstID)
	}

	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatalf("Pass in same interval: %v", err)
	}
	if len(r.ownerLaneCopies()) != 1 {
		t.Fatalf("same-interval Pass emitted extra wake: %d", len(r.ownerLaneCopies()))
	}

	r.clock.now = r.clock.now.Add(r.restoreInterval + time.Second)
	r.notes.NextStoredAt(r.clock.now)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatalf("Pass after RestoreInterval: %v", err)
	}
	copies = r.ownerLaneCopies()
	if len(copies) != 2 {
		t.Fatalf("owner lane messages after restore interval = %d, want 2", len(copies))
	}
	restoreMsg := decodeOwnerLane(t, copies[1])
	if restoreMsg.Wake == nil || restoreMsg.Wake.Session != ownerMarkTestSession || !restoreMsg.Wake.OldestWaitingAt.Equal(tOlder) {
		t.Fatalf("restore wake = %+v, want oldest %s", restoreMsg.Wake, tOlder)
	}
	intervalIdx := uint64(r.clock.now.Unix() / int64(r.restoreInterval/time.Second))
	wantRestoreID, err := native.RoleRestoreWakeMsgID(r.wakeKey, ownerMarkTestSession, ownerMarkTestLane, 13, intervalIdx)
	if err != nil {
		t.Fatal(err)
	}
	if copies[1].MsgID != wantRestoreID {
		t.Fatalf("restore wake MsgID = %q, want %q", copies[1].MsgID, wantRestoreID)
	}
}

func TestOwnerMarkReconcileNilOwnerMarksEmitsNothing(t *testing.T) {
	r := newEngineRig(t)
	if r.e.cfg.OwnerMarks != nil {
		t.Fatal("default rig unexpectedly configured OwnerMarks")
	}
	putEngineLease(t, r, rolelease.Lease{
		Generation: 1,
		Role:       testRole,
		Active: &rolelease.Active{
			Pair:     rolelease.Pair{Generation: 1, Count: 1},
			Side:     rolelease.SideListener,
			Projects: map[string]rolelease.ProjectState{},
			Holder: &rolelease.Holder{
				Session:          ownerMarkTestSession,
				ClientInstanceID: "proc-1",
				LivePushContext:  strings.Repeat("c", 64),
				ClaimedAt:        rolelease.RecordTime(r.clock.now),
			},
		},
	})
	r.mail.NextStoredAt(r.clock.now)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome != "stored" {
		t.Fatalf("HandleSend with nil OwnerMarks = %+v, %v", answer, err)
	}
	obs := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 1}
	if err := r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
		t.Fatalf("ReconcileMarkLearned with nil OwnerMarks: %v", err)
	}
	if err := r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, obs); err != nil {
		t.Fatalf("ReconcileNoneWaits with nil OwnerMarks: %v", err)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatalf("Pass with nil OwnerMarks: %v", err)
	}
	if r.e.MarkDecisionsOwed() != 0 {
		t.Fatalf("MarkDecisionsOwed with nil OwnerMarks = %d, want 0", r.e.MarkDecisionsOwed())
	}
	for _, c := range r.notes.Stored() {
		if strings.HasPrefix(c.Subject, native.OwnerWakePrefix) {
			t.Fatalf("nil OwnerMarks unexpectedly published owner-lane message on %q", c.Subject)
		}
	}
}

func TestOwnerMarkReconcileAbsentAndReplacedMarkSettleOwedAnswer(t *testing.T) {
	for _, change := range []string{"absent", "new-n", "new-binding"} {
		t.Run(change, func(t *testing.T) {
			r := newOwnerMarksRig(t)
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
			r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
			r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
			r.wakeKeyErr = errors.New("wake-key unavailable")
			_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7})
			if r.e.MarkDecisionsOwed() != 1 {
				t.Fatalf("owed answers = %d, want 1", r.e.MarkDecisionsOwed())
			}
			r.wakeKeyErr = nil
			switch change {
			case "absent":
				r.setAbsentMark(ownerMarkTestSession, true)
			case "new-n":
				r.setStandingMark(ownerMarkTestSession, 1, 8, nil)
			case "new-binding":
				r.setStandingMark(ownerMarkTestSession, 2, 7, nil)
			}
			_ = r.e.Pass(t.Context())
			if copies := r.ownerLaneCopies(); len(copies) != 0 {
				t.Fatalf("%s published %d stale answers", change, len(copies))
			}
			if got := r.e.MarkDecisionsOwed(); got != 0 {
				t.Fatalf("%s left %d obsolete decisions owed", change, got)
			}
		})
	}
}

func TestOwnerMarkReconcileNoneWaitsFenceAndIdentityFailuresHoldDebt(t *testing.T) {
	for _, fault := range []string{"roles-fence", "lease-stream-id", "wake-key", "notification"} {
		t.Run(fault, func(t *testing.T) {
			r := newOwnerMarksRig(t)
			r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
			r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
			r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
			switch fault {
			case "roles-fence":
				r.fenceErr = rolelease.ErrStoreFull
			case "lease-stream-id":
				r.leaseStreamErr = errors.New("lease stream identity unreadable")
			case "wake-key":
				r.wakeKeyErr = errors.New("wake-key unreadable")
			case "notification":
				r.notesGate.setFail(rolelease.ErrStoreFull)
			}
			_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7})
			if len(r.ownerLaneCopies()) != 0 || r.e.MarkDecisionsOwed() != 1 {
				t.Fatalf("fault=%s publications=%d owed=%d", fault, len(r.ownerLaneCopies()), r.e.MarkDecisionsOwed())
			}
			r.fenceErr = nil
			r.leaseStreamErr = nil
			r.wakeKeyErr = nil
			r.notesGate.setFail(nil)
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			copies := r.ownerLaneCopies()
			if len(copies) != 1 || decodeOwnerLane(t, copies[0]).NoneWaits == nil || r.e.MarkDecisionsOwed() != 0 {
				t.Fatalf("retry fault=%s publications=%d owed=%d", fault, len(copies), r.e.MarkDecisionsOwed())
			}
		})
	}
}

func TestOwnerMarkReconcileStoreMarkTimeoutPreservesCommittedSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newOwnerMarksRig(t)
		r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
		r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
		r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
		read := r.e.cfg.OwnerMarks.ReadMark
		r.e.cfg.OwnerMarks.ReadMark = func(ctx context.Context, _ string, _ jsstore.MarkReadOptions) (jsstore.MarkEvidence, error) {
			<-ctx.Done()
			return jsstore.MarkEvidence{}, ctx.Err()
		}
		r.mail.NextStoredAt(r.clock.now)
		answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
		if err != nil || answer.Outcome != "stored" || answer.Sequence != 1 {
			t.Fatalf("mark read timeout changed committed SEND answer: %+v %v", answer, err)
		}
		if len(r.ownerLaneCopies()) != 0 || r.e.MarkDecisionsOwed() == 0 {
			t.Fatalf("timeout publications=%d owed=%d", len(r.ownerLaneCopies()), r.e.MarkDecisionsOwed())
		}
		r.e.cfg.OwnerMarks.ReadMark = read
		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(r.ownerLaneCopies()) != 1 || r.e.MarkDecisionsOwed() != 0 {
			t.Fatalf("timeout recovery publications=%d owed=%d", len(r.ownerLaneCopies()), r.e.MarkDecisionsOwed())
		}
	})
}

func TestOwnerMarkReconcileLostWakeAckRetriesIdenticalID(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	r.putStoredSend(t, testRole, "INFRA", "lost-wake-ack", 5, r.clock.now)
	r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
	r.notes.LoseNextAnswer()
	_ = r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7})
	if len(r.ownerLaneCopies()) != 1 || r.e.MarkDecisionsOwed() != 1 {
		t.Fatalf("lost ack publications=%d owed=%d", len(r.ownerLaneCopies()), r.e.MarkDecisionsOwed())
	}
	firstID := r.ownerLaneCopies()[0].MsgID
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.ownerLaneCopies()) != 1 || r.ownerLaneCopies()[0].MsgID != firstID || r.e.MarkDecisionsOwed() != 0 {
		t.Fatalf("lost ack retry publications=%d owed=%d", len(r.ownerLaneCopies()), r.e.MarkDecisionsOwed())
	}
}

func TestOwnerMarkReconcileInvalidInputCannotPublishOrCreateDebt(t *testing.T) {
	r := newOwnerMarksRig(t)
	for _, request := range []struct {
		session  string
		observed native.MarkPosition
	}{
		{session: "ses.invalid"},
		{session: ownerMarkTestSession, observed: native.MarkPosition{StreamID: ownerMarkMarksStream}},
		{session: ownerMarkTestSession, observed: native.MarkPosition{Seq: 7}},
	} {
		if err := r.e.ReconcileMarkLearned(t.Context(), request.session, 0, request.observed); err == nil {
			t.Fatalf("invalid learned mark accepted: %+v", request)
		}
		if err := r.e.ReconcileNoneWaits(t.Context(), request.session, 0, request.observed); err == nil {
			t.Fatalf("invalid nonewaits request accepted: %+v", request)
		}
	}
	if len(r.ownerLaneCopies()) != 0 || r.e.MarkDecisionsOwed() != 0 {
		t.Fatalf("invalid input publications=%d owed=%d", len(r.ownerLaneCopies()), r.e.MarkDecisionsOwed())
	}
}

func TestOwnerMarkReconcileUnmarkedHolderSettlesOnlyOnConfirmedAbsence(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
	r.mail.NextStoredAt(r.clock.now)
	if answer, err := r.e.HandleSend(t.Context(), r.caller, r.request); err != nil || answer.Outcome != "stored" {
		t.Fatalf("send to an unmarked holder = %+v, %v", answer, err)
	}
	if err := r.e.Pass(t.Context()); err == nil || r.e.MarkDecisionsOwed() != 1 {
		t.Fatalf("unconfirmed absence: pass error %v, owed %d; want an error and 1", err, r.e.MarkDecisionsOwed())
	}
	r.setAbsentMark(ownerMarkTestSession, true)
	if err := r.e.Pass(t.Context()); err != nil || r.e.MarkDecisionsOwed() != 0 {
		t.Fatalf("confirmed absence: pass error %v, owed %d; want none and 0", err, r.e.MarkDecisionsOwed())
	}
	if copies := r.ownerLaneCopies(); len(copies) != 0 {
		t.Fatalf("an unmarked holder got %d owner messages", len(copies))
	}
}

func TestOwnerMarkReconcileUnconfirmedRecoveryOmissionPreservesDebt(t *testing.T) {
	r := newOwnerMarksRig(t)
	r.putHeldLease(t, testRole, ownerMarkTestSession, map[string]rolelease.ProjectState{"INFRA": {}})
	r.putStoredSend(t, testRole, "INFRA", "unconfirmed-recovery", 5, r.clock.now)
	r.setStandingMark(ownerMarkTestSession, 1, 7, nil)
	r.setApplicability(ownerMarkTestSession, "INFRA", rolelease.ApplicabilityIncluded)
	r.wakeKeyErr = errors.New("wake-key unavailable")
	observed := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: 7}
	_ = r.e.ReconcileMarkLearned(t.Context(), ownerMarkTestSession, 0, observed)
	_ = r.e.ReconcileNoneWaits(t.Context(), ownerMarkTestSession, 0, observed)
	if got := r.e.MarkDecisionsOwed(); got != 2 {
		t.Fatalf("initial wake and answer debt = %d, want 2", got)
	}
	r.wakeKeyErr = nil
	r.setAbsentMark(ownerMarkTestSession, false)
	r.readMarkErr = jsstore.ErrMarksUnavailable
	recoveryCalls := r.recoveryCalls
	if err := r.e.Pass(t.Context()); err == nil {
		t.Fatal("unconfirmed recovery omission reported no unavailable evidence")
	}
	if r.recoveryCalls <= recoveryCalls {
		t.Fatal("minute pass did not read recovery evidence")
	}
	if got := r.e.MarkDecisionsOwed(); got != 2 {
		t.Fatalf("unconfirmed recovery omission left %d decisions owed, want 2", got)
	}
	if copies := r.ownerLaneCopies(); len(copies) != 0 {
		t.Fatalf("unconfirmed recovery omission published %d owner messages", len(copies))
	}
	r.readMarkErr = nil
	r.setAbsentMark(ownerMarkTestSession, true)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := r.e.MarkDecisionsOwed(); got != 0 {
		t.Fatalf("confirmed absence left %d decisions owed, want 0", got)
	}
	if copies := r.ownerLaneCopies(); len(copies) != 0 {
		t.Fatalf("confirmed absence published %d stale owner messages", len(copies))
	}
}
