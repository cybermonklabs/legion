package importscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

const testMailboxStreamID = "abcdef0123456789abcdef0123456789"

func (n notifications) storeMsg(t *testing.T, subject string, body []byte, headers nats.Header) (uint64, time.Time) {
	t.Helper()
	ack, err := n.js.PublishMsg(t.Context(), &nats.Msg{
		Subject: subject,
		Data:    body,
		Header:  headers,
	})
	if err != nil {
		t.Fatalf("store %s: %v", subject, err)
	}
	raw, err := n.stream.GetMsg(t.Context(), ack.Sequence)
	if err != nil {
		t.Fatalf("read stored %s at %d: %v", subject, ack.Sequence, err)
	}
	return ack.Sequence, raw.Time
}

func (n notifications) storeEnvelope(t *testing.T, subject string, item contracts.Envelope, msgID string, extra nats.Header) (uint64, time.Time) {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal envelope %s: %v", item.EventID, err)
	}
	headers := nats.Header{}
	for k, vals := range extra {
		headers[k] = slices.Clone(vals)
	}
	if msgID != "" {
		headers.Set(nats.MsgIdHdr, msgID)
	}
	return n.storeMsg(t, subject, data, headers)
}

func (n notifications) assemble(t *testing.T, role string, holders ...string) (Census, []rolelease.ImportCandidate) {
	t.Helper()
	mailbox := openMailbox(t, n.uri)
	census, err := Collect(testwait.Context(t), mailbox, role, at(n.tail(t)), holders...)
	if err != nil {
		t.Fatalf("collect %s: %v", role, err)
	}
	candidates, err := Assemble(testwait.Context(t), mailbox, role, census, refuseUnattributed(t))
	if err != nil {
		t.Fatalf("assemble %s: %v", role, err)
	}
	return census, candidates
}

func refuseUnattributed(t *testing.T) func(context.Context, string, uint64) {
	t.Helper()
	return func(_ context.Context, subject string, sequence uint64) {
		t.Errorf("Assemble observed %s at %d as a copy that names no role", subject, sequence)
	}
}

func requireImportable(t *testing.T, plan rolelease.PlannedImport) {
	t.Helper()
	decision, err := rolelease.DecideImport(1, plan.Candidate.Evidence, testTargetCopy(50))
	if err != nil {
		t.Fatalf("DecideImport: %v", err)
	}
	if _, err := decision.ImportedRecord(plan.Candidate.Send); err != nil {
		t.Fatalf("ImportedRecord: %v", err)
	}
	if _, err := plan.Copy(testMailboxStreamID, 0); err != nil {
		t.Fatalf("PlannedImport.Copy: %v", err)
	}
}

func testEnvelope(role, eventID, source, sourceEventID, dedupeKey, sourceSession string) contracts.Envelope {
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         source,
		SourceEventID:  sourceEventID,
		SourceSession:  sourceSession,
		Topic:          contracts.RoleTopicPrefix + role,
		DedupeKey:      dedupeKey,
		IssuedAt:       1795191371979,
		PayloadSummary: "summary-" + eventID,
		Payload:        "payload-" + eventID,
		TraceID:        "trace-" + eventID,
	}
	if sourceSession != "" && !contracts.IsLegionDaemonSession(sourceSession) {
		item.Sender = &contracts.EnvelopeSender{SessionID: sourceSession}
	}
	return item
}

func testTargetCopy(sequence uint64) rolelease.StoredCopy {
	return rolelease.StoredCopy{
		StreamID: testMailboxStreamID,
		Sequence: sequence,
		StoredAt: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
	}
}

func TestAssembleValidationAndAbsence(t *testing.T) {
	t.Parallel()
	validBoundary := at(1)
	absent := Census{Sources: SourcesAbsent, Boundary: validBoundary}
	if got, err := Assemble(testwait.Context(t), nil, testRole, absent, refuseUnattributed(t)); err != nil || got != nil {
		t.Fatalf("SourcesAbsent = (%+v, %v), want (nil, nil)", got, err)
	}
	if got, err := Assemble(testwait.Context(t), nil, testRole, absent, nil); err == nil || got != nil {
		t.Fatalf("Assemble with no observer = (%+v, %v), want error", got, err)
	}
	for _, tc := range []struct {
		name   string
		role   string
		census Census
	}{
		{
			name:   "invalid role",
			role:   "EXAMPLE.*",
			census: Census{Sources: SourcesAbsent, Boundary: validBoundary},
		},
		{
			name:   "missing boundary stream id",
			role:   testRole,
			census: Census{Sources: SourcesAbsent},
		},
		{
			name:   "zero sources state",
			role:   testRole,
			census: Census{Boundary: validBoundary},
		},
		{
			name:   "unknown sources state",
			role:   testRole,
			census: Census{Sources: Sources("bogus"), Boundary: validBoundary},
		},
		{
			name: "absent census carrying kept copy",
			role: testRole,
			census: Census{
				Sources:  SourcesAbsent,
				Boundary: validBoundary,
				Kept:     []rolelease.MailboxCopy{{Sequence: 1, Subject: keptSubject, Body: []byte(`{}`)}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := Assemble(testwait.Context(t), nil, tc.role, tc.census, refuseUnattributed(t)); err == nil || got != nil {
				t.Fatalf("Assemble(%s) = (%+v, %v), want error", tc.name, got, err)
			}
		})
	}
}

func TestAssembleKeptCopyPastOldWindowWithDispatchExpiryNoticeEnds(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	item := testEnvelope(testRole, "evt-dispatch-ended", "dispatch", "outbox-ended", "outbox-ended", "")
	pastSince := time.Now().UTC().Add(-4 * time.Hour)
	keepHeaders := nats.Header{
		bus.KeptKeepForHeader: {"5m0s"},
		bus.KeptKeepKeyHeader: {"outbox-ended"},
		bus.KeptSinceHeader:   {strconv.FormatInt(pastSince.UnixMilli(), 10)},
	}
	keptSeq, keptAt := n.storeEnvelope(t, bus.KeptRoleForSubject(5*time.Minute, testRole), item, bus.KeptMsgID(item.DedupeKey, testRole), keepHeaders)

	noticeBody, err := json.Marshal(bus.KeptCopyExpiry{
		EventID:       item.EventID,
		SourceEventID: item.SourceEventID,
		Role:          testRole,
		Attempt:       1,
		DedupeKey:     "outbox-ended",
		Sequence:      keptSeq,
		KeptAt:        keptAt.UnixMilli(),
		DroppedAt:     keptAt.Add(5 * time.Minute).UnixMilli(),
		KeepFor:       "5m0s",
	})
	if err != nil {
		t.Fatal(err)
	}
	expirySeq, _ := n.storeMsg(t, bus.KeptExpiredSubject(testRole), noticeBody, nats.Header{
		nats.MsgIdHdr: {bus.KeptExpiryMsgID(testRole, keptSeq)},
	})

	_, candidates := n.assemble(t, testRole)
	if len(candidates) != 1 {
		t.Fatalf("len(candidates) = %d, want 1", len(candidates))
	}
	occ := candidates[0].Evidence.Occurrences[0]
	if occ.Kind != rolelease.OccurrenceOriginal || !occ.EndRead || occ.Left != rolelease.ImportEnded || occ.EndSequence != expirySeq {
		t.Fatalf("occurrence = %+v, want ended original at %d", occ, expirySeq)
	}
	if candidates[0].Send.SenderKind != rolelease.CallerDispatch {
		t.Fatalf("SenderKind = %q, want %q", candidates[0].Send.SenderKind, rolelease.CallerDispatch)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 0 {
		t.Fatalf("len(plans) = %d, want 0", len(plans))
	}
}

func TestAssembleKeptCopyPastOldWindowWithoutNoticeStaysEligible(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	item := testEnvelope(testRole, "evt-dispatch-live", "dispatch", "outbox-live", "outbox-live", "")
	pastSince := time.Now().UTC().Add(-4 * time.Hour)
	keepHeaders := nats.Header{
		bus.KeptKeepForHeader: {"5m0s"},
		bus.KeptKeepKeyHeader: {"outbox-live"},
		bus.KeptSinceHeader:   {strconv.FormatInt(pastSince.UnixMilli(), 10)},
	}
	keptSeq, keptAt := n.storeEnvelope(t, bus.KeptRoleForSubject(5*time.Minute, testRole), item, bus.KeptMsgID(item.DedupeKey, testRole), keepHeaders)
	n.store(t, bus.KeptRoleForPrefix+"5.cursor."+testRole, `{"kept":99}`)

	census, candidates := n.assemble(t, testRole)
	if len(candidates) != 1 {
		t.Fatalf("len(candidates) = %d, want 1", len(candidates))
	}
	occ := candidates[0].Evidence.Occurrences[0]
	if occ.Sequence != keptSeq || occ.Kind != rolelease.OccurrenceOriginal || !occ.EndRead || occ.Left != "" || occ.EndSequence != 0 {
		t.Fatalf("occurrence = %+v, want live original at %d", occ, keptSeq)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 1 || plans[0].PublicationID != "outbox-live" {
		t.Fatalf("plans = %+v, want one plan for outbox-live", plans)
	}
	decision, err := rolelease.DecideImport(1, plans[0].Candidate.Evidence, testTargetCopy(10))
	if err != nil {
		t.Fatalf("DecideImport: %v", err)
	}
	if !decision.Group.Deadline.Equal(keptAt.Add(rolelease.CopyWindow)) {
		t.Fatalf("deadline = %s, want %s", decision.Group.Deadline, keptAt.Add(rolelease.CopyWindow))
	}
	if _, err := decision.ImportedRecord(plans[0].Candidate.Send); err != nil {
		t.Fatalf("ImportedRecord: %v", err)
	}
	if _, err := plans[0].Copy(testMailboxStreamID, 0); err != nil {
		t.Fatalf("PlannedImport.Copy: %v", err)
	}

	keep := bus.KeepOf(nats.Header(census.Kept[0].Headers.Map()))
	if keep.For <= 0 || time.Since(keep.Since) <= keep.For {
		t.Fatalf("fixture keep = %+v, want copy past old keep window", keep)
	}
	windowExcluded := slices.Clone(candidates)
	windowExcluded[0].Evidence.Occurrences = slices.Clone(candidates[0].Evidence.Occurrences)
	windowExcluded[0].Evidence.Occurrences[0].Left = rolelease.ImportEnded
	windowExcluded[0].Evidence.Occurrences[0].EndSequence = 1
	dropped, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: windowExcluded})
	if err != nil {
		t.Fatalf("negative control PlanImports: %v", err)
	}
	if len(dropped) != 0 {
		t.Fatalf("negative control planned %d imports, want 0", len(dropped))
	}
}

func TestAssembleKeptCopyWithSessionDeadLetterEnds(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	item := testEnvelope(testRole, "evt-session-ended", "agent", "src-session-1", "agent.ses_sender.key-1", "ses_sender")
	keptSeq, keptAt := n.storeEnvelope(t, keptSubject, item, bus.KeptMsgID(item.DedupeKey, testRole), nil)

	letter, msgID, err := rolenotice.ListenerDeadLetter(rolenotice.Notice{
		Role:      testRole,
		Copy:      item,
		Key:       item.DedupeKey,
		KeptAt:    &keptAt,
		DroppedAt: keptAt.Add(time.Hour),
		Drop:      rolenotice.Drop{Reason: rolenotice.Expired},
	}, keptSeq)
	if err != nil {
		t.Fatal(err)
	}
	deadLetterSeq, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_sender"), letter, msgID, nil)

	_, candidates := n.assemble(t, testRole)
	if len(candidates) != 1 {
		t.Fatalf("len(candidates) = %d, want 1", len(candidates))
	}
	occ := candidates[0].Evidence.Occurrences[0]
	if !occ.EndRead || occ.Left != rolelease.ImportEnded || occ.EndSequence != deadLetterSeq {
		t.Fatalf("occurrence = %+v, want ended at %d", occ, deadLetterSeq)
	}
	if candidates[0].Send.SenderKind != rolelease.CallerSession || candidates[0].Send.StatedSender != "ses_sender" {
		t.Fatalf("send = %+v, want session sender ses_sender", candidates[0].Send)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 0 {
		t.Fatalf("len(plans) = %d, want 0", len(plans))
	}
}

func TestAssembleKeptCopyWithDaemonReportDeadLetterEnds(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	daemonSession := contracts.LegionDaemonSessionPrefix + "EXAMPLE"
	endedItem := testEnvelope(testRole, "evt-daemon-ended", "legion", "src-daemon-1", "legion-outbox:17", daemonSession)
	keptSeq, keptAt := n.storeEnvelope(t, keptSubject, endedItem, bus.KeptMsgID(endedItem.DedupeKey, testRole), nats.Header{
		bus.KeptReceiptsHeader: {"true"},
	})
	liveItem := testEnvelope(testRole, "evt-daemon-live", "legion", "src-daemon-2", "legion-outbox:18", daemonSession)
	liveSeq, _ := n.storeEnvelope(t, keptSubject, liveItem, bus.KeptMsgID(liveItem.DedupeKey, testRole), nats.Header{
		bus.KeptReceiptsHeader: {"true"},
	})

	reportSubject := bus.LegionReportSubject("EXAMPLE")
	letter, msgID, err := rolenotice.ListenerDeadLetter(rolenotice.Notice{
		Role:      testRole,
		Copy:      endedItem,
		Key:       endedItem.DedupeKey,
		KeptAt:    &keptAt,
		DroppedAt: keptAt.Add(time.Hour),
		Drop:      rolenotice.Drop{Reason: rolenotice.Expired},
		ReportTo:  reportSubject,
	}, keptSeq)
	if err != nil {
		t.Fatal(err)
	}
	reportSeq, _ := n.storeEnvelope(t, reportSubject, letter, msgID, nil)

	_, candidates := n.assemble(t, testRole)
	if len(candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(candidates))
	}
	endedOcc := candidates[0].Evidence.Occurrences[0]
	if !endedOcc.EndRead || endedOcc.Left != rolelease.ImportEnded || endedOcc.EndSequence != reportSeq {
		t.Fatalf("ended occurrence = %+v, want ended at %d", endedOcc, reportSeq)
	}
	liveOcc := candidates[1].Evidence.Occurrences[0]
	if liveOcc.Sequence != liveSeq || !liveOcc.EndRead || liveOcc.Left != "" || liveOcc.EndSequence != 0 {
		t.Fatalf("live occurrence = %+v, want live at %d", liveOcc, liveSeq)
	}
	if candidates[1].Send.SenderKind != rolelease.CallerDaemon || candidates[1].Send.Notice == nil ||
		candidates[1].Send.Notice.Topic != liveItem.Topic || candidates[1].Send.Notice.DedupeKey != liveItem.DedupeKey ||
		candidates[1].Send.Notice.Summary != liveItem.PayloadSummary || candidates[1].Send.Notice.Payload != liveItem.Payload {
		t.Fatalf("daemon send = %+v, want CallerDaemon with populated Notice", candidates[1].Send)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 1 || plans[0].Candidate.Evidence.EventID != "evt-daemon-live" {
		t.Fatalf("plans = %+v, want only evt-daemon-live", plans)
	}
	if _, err := plans[0].Copy(testMailboxStreamID, 0); err != nil {
		t.Fatalf("daemon PlannedImport.Copy: %v", err)
	}
}

func TestAssembleFailsWhenRequiredDaemonReportReadFails(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	item := testEnvelope(testRole, "evt-daemon-unreadable", "legion", "src-daemon-err", "legion-outbox:99", contracts.LegionDaemonSessionPrefix+"EXAMPLE")
	n.storeEnvelope(t, keptSubject, item, bus.KeptMsgID(item.DedupeKey, testRole), nil)

	census := n.collect(t, testRole)

	if got, err := Assemble(testwait.Context(t), nil, testRole, census, refuseUnattributed(t)); err == nil || got != nil || errors.Is(err, roleframe.ErrUnreadable) {
		t.Fatalf("Assemble with nil mailbox = (%+v, %v), want an error apart from an unreadable copy's", got, err)
	}

	conn := testnats.Connect(t, n.uri, nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	closedMailbox, err := jsstore.NewMailbox(t.Context(), conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()

	if got, err := Assemble(testwait.Context(t), closedMailbox, testRole, census, refuseUnattributed(t)); err == nil || got != nil || errors.Is(err, roleframe.ErrUnreadable) {
		t.Fatalf("Assemble with closed mailbox = (%+v, %v), want an error apart from an unreadable copy's", got, err)
	}
}

func TestAssembleEndedEarliestOccurrenceAnchorsDeadline(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	item := testEnvelope(testRole, "evt-anchor", "agent", "src-anchor", "agent.ses_sender.anchor", "ses_sender")
	keptSeq, keptAt := n.storeEnvelope(t, keptSubject, item, bus.KeptMsgID(item.DedupeKey, testRole), nats.Header{
		native.HeaderOriginSubject: {"notifications.role.EXAMPLE.reviewer"},
	})
	letter, msgID, err := rolenotice.ListenerDeadLetter(rolenotice.Notice{
		Role:      testRole,
		Copy:      item,
		Key:       item.DedupeKey,
		KeptAt:    &keptAt,
		DroppedAt: keptAt.Add(time.Hour),
		Drop:      rolenotice.Drop{Reason: rolenotice.Expired},
	}, keptSeq)
	if err != nil {
		t.Fatal(err)
	}
	deadLetterSeq, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_sender"), letter, msgID, nil)

	time.Sleep(2 * time.Millisecond)

	forwarded := item
	forwarded.DedupeKey = contracts.RoleForwardDedupePrefix + item.DedupeKey
	fwdSeq, fwdAt := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), forwarded, "fwd-anchor:notifications.agent.ses_current", nil)

	_, candidates := n.assemble(t, testRole, "ses_current")
	if len(candidates) != 1 {
		t.Fatalf("len(candidates) = %d, want 1", len(candidates))
	}
	if got := candidates[0].Evidence.Occurrences; len(got) != 2 ||
		got[0].Sequence != keptSeq || got[0].Left != rolelease.ImportEnded || got[0].EndSequence != deadLetterSeq ||
		got[1].Sequence != fwdSeq || got[1].Kind != rolelease.OccurrenceForward || got[1].Left != "" {
		t.Fatalf("occurrences = %+v, want ended kept %d and live forward %d", got, keptSeq, fwdSeq)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("len(plans) = %d, want 1", len(plans))
	}
	decision, err := rolelease.DecideImport(1, plans[0].Candidate.Evidence, testTargetCopy(20))
	if err != nil {
		t.Fatalf("DecideImport: %v", err)
	}
	if decision.Anchor.Sequence != keptSeq || !decision.Anchor.StoredAt.Equal(keptAt) {
		t.Fatalf("anchor = %+v, want sequence %d at %s", decision.Anchor, keptSeq, keptAt)
	}
	if !decision.Group.Deadline.Equal(keptAt.Add(rolelease.CopyWindow)) {
		t.Fatalf("deadline = %s, want earliest ended %s", decision.Group.Deadline, keptAt.Add(rolelease.CopyWindow))
	}
	if fwdAt.After(keptAt) && decision.Group.Deadline.Equal(fwdAt.Add(rolelease.CopyWindow)) {
		t.Fatalf("deadline anchored to later live occurrence %s instead of earliest %s", fwdAt, keptAt)
	}
	if decision.OriginSubject != "notifications.role.EXAMPLE.reviewer" {
		t.Fatalf("OriginSubject = %q, want header origin subject", decision.OriginSubject)
	}
}

func TestAssembleVerifiedWithdrawalExcludesNamedForwardOnly(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	baseKey := bus.PublishDedupePrefix + "withdraw-k1"
	fwd1 := testEnvelope(testRole, "evt-withdraw", "agent", "src-w1", contracts.RoleForwardDedupePrefix+baseKey, "ses_sender")
	seq1, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_former"), fwd1, "fwd-1", nil)

	fwd2 := testEnvelope(testRole, "evt-withdraw", "agent", "src-w1", contracts.RoleForwardDedupePrefix+baseKey, "ses_sender")
	seq2, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd2, "fwd-2", nil)

	mark := fwd1
	mark.DedupeKey = "withdrawn." + roleturn.TakeoverDedupeKey(baseKey, "", seq1)
	mark.Payload = ""
	markMsgID := bus.KeptMsgID(baseKey, testRole) + ":frame:" + strconv.FormatUint(seq1, 10)
	n.storeEnvelope(t, keptSubject, mark, markMsgID, nil)

	onlyWithdrawnKey := bus.PublishDedupePrefix + "withdraw-only"
	onlyFwd := testEnvelope(testRole, "evt-only-withdrawn", "agent", "src-w2", contracts.RoleForwardDedupePrefix+onlyWithdrawnKey, "ses_sender")
	onlySeq, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_former"), onlyFwd, "fwd-only", nil)
	onlyMark := onlyFwd
	onlyMark.DedupeKey = "withdrawn." + roleturn.TakeoverDedupeKey(onlyWithdrawnKey, "dispatch", onlySeq)
	onlyMark.Payload = ""
	n.storeEnvelope(t, keptSubject, onlyMark, bus.KeptMsgID(onlyWithdrawnKey, testRole)+":frame:"+strconv.FormatUint(onlySeq, 10), nil)

	_, candidates := n.assemble(t, testRole, "ses_current", "ses_former")
	if len(candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(candidates))
	}
	occs := candidates[0].Evidence.Occurrences
	if len(occs) != 2 {
		t.Fatalf("len(occurrences) = %d, want 2 (withdrawal frame excluded)", len(occs))
	}
	if occs[0].Sequence != seq1 || occs[0].Left != rolelease.ImportWithdrawn {
		t.Fatalf("occurrence 0 = %+v, want withdrawn seq %d", occs[0], seq1)
	}
	if occs[1].Sequence != seq2 || occs[1].Left != "" {
		t.Fatalf("occurrence 1 = %+v, want eligible seq %d", occs[1], seq2)
	}
	if got := candidates[1].Evidence.Occurrences; len(got) != 1 || got[0].Sequence != onlySeq || got[0].Left != rolelease.ImportWithdrawn {
		t.Fatalf("only-withdrawn occurrences = %+v, want single withdrawn seq %d", got, onlySeq)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 1 || plans[0].Candidate.Evidence.EventID != "evt-withdraw" {
		t.Fatalf("plans = %+v, want only evt-withdraw", plans)
	}
}

func TestAssembleUnverifiedWithdrawnPrefixIsNotAWithdrawal(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	fwd := testEnvelope(testRole, "evt-target-fwd", "agent", "src-bad-1", contracts.RoleForwardDedupePrefix+"publish.k-bad", "ses_sender")
	fwdSeq, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_former"), fwd, "fwd-bad", nil)

	fake := testEnvelope(testRole, "evt-fake-mark", "agent", "src-bad-2", "withdrawn.publish.takeover.00000000000000000000000000000000", "ses_sender")
	fakeSeq, _ := n.storeEnvelope(t, keptSubject, fake, bus.KeptMsgID("publish.k-bad", testRole)+":frame:"+strconv.FormatUint(fwdSeq, 10), nil)

	_, candidates := n.assemble(t, testRole, "ses_former")
	if len(candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(candidates))
	}
	if got := candidates[0].Evidence.Occurrences[0]; got.Sequence != fwdSeq || got.Left != "" {
		t.Fatalf("forward occurrence = %+v, want live seq %d", got, fwdSeq)
	}
	if got := candidates[1].Evidence.Occurrences[0]; got.Sequence != fakeSeq || got.Kind != rolelease.OccurrenceOriginal || got.Left != "" {
		t.Fatalf("unverified withdrawn copy = %+v, want live original seq %d", got, fakeSeq)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("len(plans) = %d, want 2", len(plans))
	}
}

func TestAssembleRecoversSenderKeysAndPlansCollisions(t *testing.T) {
	t.Parallel()
	t.Run("kept forward-only and takeover-only histories", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)

		kept := testEnvelope(testRole, "evt-kept", "agent", "src-kept", bus.PublishDedupePrefix+"sender-kept", "ses_a")
		n.storeEnvelope(t, keptSubject, kept, bus.KeptMsgID(kept.DedupeKey, testRole), nil)

		fwd := testEnvelope(testRole, "evt-fwd", "agent", "src-fwd", contracts.RoleForwardDedupePrefix+bus.PublishDedupePrefix+"sender-fwd", "ses_b")
		n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd, "fwd-only-id", nil)

		const origSeq = uint64(99)
		origKey := bus.PublishDedupePrefix + "sender-takeover"
		takeover := testEnvelope(testRole, "evt-takeover", "dispatch", "outbox-takeover", roleturn.TakeoverDedupeKey(origKey, "dispatch", origSeq), "")
		n.storeEnvelope(t, keptSubject, takeover, bus.KeptMsgID(origKey, testRole)+":frame:"+strconv.FormatUint(origSeq, 10), nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 3 {
			t.Fatalf("len(candidates) = %d, want 3", len(candidates))
		}
		if occ := candidates[2].Evidence.Occurrences[0]; occ.Kind != rolelease.OccurrenceTakeover || !slices.Contains(occ.Identities, origKey) {
			t.Fatalf("takeover occurrence = %+v, want OccurrenceTakeover with recovered identity %q", occ, origKey)
		}

		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
		if err != nil {
			t.Fatalf("PlanImports: %v", err)
		}
		gotIDs := map[string]string{}
		for _, p := range plans {
			gotIDs[p.Candidate.Evidence.EventID] = p.PublicationID
		}
		wantIDs := map[string]string{
			"evt-kept":     "sender-kept",
			"evt-fwd":      "sender-fwd",
			"evt-takeover": "sender-takeover",
		}
		for eventID, want := range wantIDs {
			if gotIDs[eventID] != want {
				t.Errorf("PublicationID[%s] = %q, want %q", eventID, gotIDs[eventID], want)
			}
		}
	})

	t.Run("same sender key from two sessions keeps earlier and assigns position id to later", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		first := testEnvelope(testRole, "evt-first", "agent", "src-1", bus.PublishDedupePrefix+"shared-key", "ses_alpha")
		n.storeEnvelope(t, keptSubject, first, bus.KeptMsgID("first-msg", testRole), nil)

		time.Sleep(2 * time.Millisecond)

		second := testEnvelope(testRole, "evt-second", "agent", "src-2", bus.PublishDedupePrefix+"shared-key", "ses_beta")
		secondSeq, secondAt := n.storeEnvelope(t, keptSubject, second, bus.KeptMsgID("second-msg", testRole), nil)

		_, candidates := n.assemble(t, testRole)
		if len(candidates) != 2 {
			t.Fatalf("len(candidates) = %d, want 2", len(candidates))
		}
		if candidates[0].SenderKey != "shared-key" || candidates[1].SenderKey != "shared-key" {
			t.Fatalf("sender keys = (%q, %q), want both shared-key", candidates[0].SenderKey, candidates[1].SenderKey)
		}

		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
		if err != nil {
			t.Fatalf("PlanImports: %v", err)
		}
		gotIDs := map[string]string{}
		for _, p := range plans {
			gotIDs[p.Candidate.Evidence.EventID] = p.PublicationID
		}
		wantLater := rolelease.ImportPositionID(rolelease.ImportAnchor{StreamID: testStreamID, Sequence: secondSeq, StoredAt: secondAt})
		if gotIDs["evt-first"] != "shared-key" || gotIDs["evt-second"] != wantLater {
			t.Fatalf("planned ids = %v, want evt-first=shared-key and evt-second=%s", gotIDs, wantLater)
		}
	})
}

func TestAssembleAttributesUnassignedCopiesViaRoleframe(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)

	byTopic := testEnvelope(testRole, "evt-unassigned-topic", "agent", "src-u1", "agent.ses_s.u1", "ses_s")
	seqTopic, _ := n.storeEnvelope(t, "notifications.agent.ses_reaped", byTopic, "u-topic", nil)

	byRoleMark := testEnvelope(testRole, "evt-unassigned-mark", "agent", "src-u2", "agent.ses_s.u2", "ses_s")
	byRoleMark.Topic = "notifications.agent.OTHER.ses_released"
	byRoleMark.Role = testRole
	seqMark, _ := n.storeEnvelope(t, "notifications.agent.OTHER.ses_released", byRoleMark, "u-mark", nil)

	directMsg := testEnvelope(testRole, "evt-direct", "agent", "src-u3", "agent.ses_s.u3", "ses_s")
	directMsg.Topic = "notifications.agent.ses_stranger"
	n.storeEnvelope(t, "notifications.agent.ses_stranger", directMsg, "u-direct", nil)

	otherRole := testEnvelope("OTHER.reviewer", "evt-other-role", "agent", "src-u4", "agent.ses_s.u4", "ses_s")
	n.storeEnvelope(t, "notifications.agent.ses_stranger", otherRole, "u-other", nil)

	census, candidates := n.assemble(t, testRole)
	if len(census.Unassigned) != 4 {
		t.Fatalf("len(census.Unassigned) = %d, want 4", len(census.Unassigned))
	}
	if len(candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(candidates))
	}
	if candidates[0].Evidence.Occurrences[0].Sequence != seqTopic || candidates[0].Evidence.Occurrences[0].Kind != rolelease.OccurrenceForward {
		t.Fatalf("candidate 0 = %+v, want forward seq %d", candidates[0], seqTopic)
	}
	if candidates[1].Evidence.Occurrences[0].Sequence != seqMark || candidates[1].Evidence.Occurrences[0].Kind != rolelease.OccurrenceForward {
		t.Fatalf("candidate 1 = %+v, want forward seq %d", candidates[1], seqMark)
	}

	plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
	if err != nil {
		t.Fatalf("PlanImports: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("len(plans) = %d, want 2", len(plans))
	}
}

func TestAssembleRefusesTheRoleOfACopyItCannotReadWhole(t *testing.T) {
	t.Parallel()
	const (
		holderSubject  = "notifications.agent.ses_current"
		unknownSubject = "notifications.agent.OTHER.ses_unknown"
		names          = `{"topic":"notifications.role.EXAMPLE.reviewer","payload":"secret-body"`
		marks          = `{"topic":"notifications.agent.ses_current","role":"EXAMPLE.reviewer","payload":"secret-body"`
	)
	for _, tc := range []struct{ name, subject, body string }{
		{"kept copy that is no JSON object", keptSubject, `{"secret-body" 1}`},
		{"kept copy whose original copy is null", keptSubject, names + `,"original_copy":null}`},
		{"kept copy whose event id is a number", keptSubject, names + `,"event_id":4626}`},
		{"agent copy whose original copy is null", holderSubject, names + `,"original_copy":null}`},
		{"agent copy whose event id is a number", holderSubject, names + `,"event_id":4626}`},
		{"role-marked agent copy whose original copy is null", holderSubject, marks + `,"original_copy":null}`},
		{"unassigned copy whose original copy is null", unknownSubject, names + `,"original_copy":null}`},
		{"unassigned copy whose event id is a number", unknownSubject, names + `,"event_id":4626}`},
		{"unassigned copy whose unknown field is no JSON", unknownSubject, names + `,"meta":{secret-body}}`},
		{"agent copy cut off after its role topic", holderSubject, names + `,"trace_id":"secret-body`},
		{"role-marked agent copy cut off after its mark", holderSubject, marks + `,"trace_id":"secret-body`},
		{"unassigned copy cut off after its role topic", unknownSubject, names + `,"trace_id":"secret-body`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := openNotifications(t)
			seq := n.store(t, tc.subject, tc.body)
			live := testEnvelope(testRole, "evt-survives", "agent", "src-survives", "agent.ses_s.ok", "ses_s")
			n.storeEnvelope(t, keptSubject, live, bus.KeptMsgID(live.DedupeKey, testRole), nil)
			got, err := Assemble(testwait.Context(t), openMailbox(t, n.uri), testRole, n.collect(t, testRole, "ses_current"), refuseUnattributed(t))
			if !errors.Is(err, roleframe.ErrUnreadable) || got != nil {
				t.Fatalf("Assemble = (%+v, %v), want ErrUnreadable", got, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.subject) || !strings.Contains(msg, strconv.FormatUint(seq, 10)) {
				t.Fatalf("error %q does not name subject %q and sequence %d", msg, tc.subject, seq)
			}
			if strings.Contains(msg, "secret-body") || strings.Contains(msg, "4626") {
				t.Fatalf("error %q holds text of the body", msg)
			}
		})
	}
}

func TestAssembleSkipsACopyOfAnotherRoleWhateverElseIsWrongWithIt(t *testing.T) {
	t.Parallel()
	const other = "OTHER.reviewer"
	for _, tc := range []struct{ name, subject, body string }{
		{"agent copy whose original copy is null", "notifications.agent.ses_current", `{"topic":"notifications.role.OTHER.reviewer","original_copy":null}`},
		{"role-marked agent copy whose original copy is null", "notifications.agent.ses_current", `{"topic":"notifications.agent.ses_current","role":"OTHER.reviewer","original_copy":null}`},
		{"unassigned copy whose original copy is null", "notifications.agent.ses_unknown", `{"topic":"notifications.role.OTHER.reviewer","original_copy":null}`},
		{"unassigned copy whose event id is a number", "notifications.agent.ses_unknown", `{"topic":"notifications.role.OTHER.reviewer","event_id":4626}`},
		{"agent copy cut off after its role topic", "notifications.agent.ses_current", `{"topic":"notifications.role.OTHER.reviewer","payload":"cut`},
		{"role-marked agent copy cut off after its mark", "notifications.agent.ses_current", `{"topic":"notifications.agent.ses_current","role":"OTHER.reviewer","payload":"cut`},
		{"unassigned copy cut off after its role topic", "notifications.agent.ses_unknown", `{"topic":"notifications.role.OTHER.reviewer","payload":"cut`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := openNotifications(t)
			n.store(t, tc.subject, tc.body)
			live := testEnvelope(testRole, "evt-survives", "agent", "src-survives", "agent.ses_s.ok", "ses_s")
			n.storeEnvelope(t, keptSubject, live, bus.KeptMsgID(live.DedupeKey, testRole), nil)
			_, candidates := n.assemble(t, testRole, "ses_current")
			if len(candidates) != 1 || candidates[0].Evidence.EventID != "evt-survives" {
				t.Fatalf("candidates = %+v, want only evt-survives", candidates)
			}
			got, err := Assemble(testwait.Context(t), openMailbox(t, n.uri), other, n.collect(t, other, "ses_current"), refuseUnattributed(t))
			if !errors.Is(err, roleframe.ErrUnreadable) || got != nil {
				t.Fatalf("Assemble of the role the copy names = (%+v, %v), want ErrUnreadable", got, err)
			}
		})
	}
}

func TestAssemblePassesOverCopiesThatNameNoRole(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	type position struct {
		subject  string
		sequence uint64
	}
	var want []position
	bodies := map[uint64]string{}
	for _, stored := range []struct{ subject, body string }{
		{"notifications.agent.ses_current", `{"role":42,"event_id":"secret-body"}`},
		{"notifications.agent.EXAMPLE.ses_current", `{"topic":"notifications.agent.ses_current","payload":"secret-body","original_copy":null}`},
		{"notifications.agent.ses_current", `{"topic":"notifications.agent.ses_current","payload":"secret-body","event_id":4626}`},
		{"notifications.agent.ses_current", `{"topic":"notifications.agent.ses_current","payload":"secret-body`},
		{"notifications.agent.ses_unknown", "\xff\x00 secret-body"},
		{"notifications.agent.ses_unknown", `{"topic":"notifications.agent.ses_unknown","meta":{secret-body}}`},
		{"notifications.agent.OTHER.ses_unknown", `{"payload":"secret-body,"topic":"notifications.role.EXAMPLE.reviewer"}`},
	} {
		seq := n.store(t, stored.subject, stored.body)
		want = append(want, position{stored.subject, seq})
		bodies[seq] = stored.body
	}
	direct := testEnvelope(testRole, "evt-direct", "agent", "src-direct", "agent.ses_s.direct", "ses_s")
	direct.Topic = "notifications.agent.ses_current"
	n.storeEnvelope(t, "notifications.agent.ses_current", direct, "direct-1", nil)
	n.storeEnvelope(t, "notifications.agent.ses_unknown", direct, "direct-2", nil)
	live := testEnvelope(testRole, "evt-survives", "agent", "src-survives", "agent.ses_s.ok", "ses_s")
	n.storeEnvelope(t, keptSubject, live, bus.KeptMsgID(live.DedupeKey, testRole), nil)

	var logged bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))
	count := 0
	candidates, err := Assemble(testwait.Context(t), openMailbox(t, n.uri), testRole, n.collect(t, testRole, "ses_current"), func(ctx context.Context, subject string, sequence uint64) {
		count++
		logger.WarnContext(ctx, "unattributed", "subject", subject, "sequence", sequence)
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if len(candidates) != 1 || candidates[0].Evidence.EventID != "evt-survives" {
		t.Fatalf("candidates = %+v, want only evt-survives", candidates)
	}
	if count != len(want) {
		t.Errorf("observed %d copies, want %d", count, len(want))
	}
	if strings.Contains(logged.String(), "secret-body") {
		t.Errorf("the log holds text of a body:\n%s", logged.String())
	}
	var observed []position
	for line := range strings.Lines(logged.String()) {
		var record struct {
			Subject  string `json:"subject"`
			Sequence uint64 `json:"sequence"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		observed = append(observed, position{record.Subject, record.Sequence})
	}
	if !slices.Equal(observed, want) {
		t.Errorf("observed %+v, want %+v", observed, want)
	}
	for seq, body := range bodies {
		stored, err := n.stream.GetMsg(t.Context(), seq)
		if err != nil {
			t.Fatalf("read the copy at %d again: %v", seq, err)
		}
		if string(stored.Data) != body {
			t.Errorf("the copy at %d reads %q, want its stored body %q", seq, stored.Data, body)
		}
	}
}

func TestAssembleRefusesAnIncompleteCensusApartFromAnUnreadableCopy(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	last := n.store(t, "notifications.agent.ses_unknown", `{"role":42}`)
	mailbox := openMailbox(t, n.uri)
	census, err := Collect(testwait.Context(t), mailbox, testRole, at(last+1))
	if err == nil || errors.Is(err, roleframe.ErrUnreadable) {
		t.Fatalf("Collect past the tail = %v, want an error apart from an unreadable copy's", err)
	}
	got, err := Assemble(testwait.Context(t), mailbox, testRole, census, refuseUnattributed(t))
	if err == nil || got != nil || errors.Is(err, roleframe.ErrUnreadable) {
		t.Fatalf("Assemble of a failed census = (%+v, %v), want an error apart from an unreadable copy's", got, err)
	}
}

func TestAssembleImportsAMessageWhoseSenderKeyIsNoRecordText(t *testing.T) {
	t.Parallel()
	t.Run("a stored key with a newline takes its position id beside a usable key", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		odd := testEnvelope(testRole, "evt-odd", "agent", "src-odd", bus.PublishDedupePrefix+"a\nb", "ses_a")
		oddSeq, oddAt := n.storeEnvelope(t, keptSubject, odd, "odd-message", nil)
		usable := testEnvelope(testRole, "evt-usable", "agent", "src-usable", bus.PublishDedupePrefix+"usable", "ses_b")
		n.storeEnvelope(t, keptSubject, usable, bus.KeptMsgID(usable.DedupeKey, testRole), nil)

		census, candidates := n.assemble(t, testRole)
		if len(candidates) != 2 {
			t.Fatalf("len(candidates) = %d, want 2", len(candidates))
		}
		if got := candidates[0]; got.SenderKey != "a\nb" || got.Send.Message != string(census.Kept[0].Body) {
			t.Fatalf("candidate = %+v, want sender key %q and the stored body", got, "a\nb")
		}
		if got := candidates[0].Evidence.Occurrences[0].Identities; !slices.Equal(got, []string{"odd-message"}) {
			t.Fatalf("identities = %q, want the usable message id alone", got)
		}
		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
		if err != nil {
			t.Fatalf("PlanImports: %v", err)
		}
		wantOdd := rolelease.ImportPositionID(rolelease.ImportAnchor{StreamID: testStreamID, Sequence: oddSeq, StoredAt: oddAt})
		if len(plans) != 2 || plans[0].PublicationID != wantOdd || plans[1].PublicationID != "usable" {
			t.Fatalf("plans = %+v, want %s and usable", plans, wantOdd)
		}
		for _, plan := range plans {
			requireImportable(t, plan)
		}
	})

	const position = testStreamID + ":7"
	for _, tc := range []struct {
		name, msgID, key, publication string
		identities                    []string
	}{
		{"a tab and no message id", "", "publish.a\tb", "role-import:" + position, []string{position}},
		{"a delete character and a message id with a C1 control", "message\u0085", "publish.a\u007fb", "role-import:" + position, []string{position}},
		{"a newline and a message id that is not UTF-8", "message\xff", "publish.a\nb", "role-import:" + position, []string{position}},
		{"a usable key and a message id that is not UTF-8", "message\xff", "publish.usable", "usable", []string{"publish.usable", "usable"}},
		{"a usable key and a usable message id", "message", "publish.usable", "usable", []string{"message", "publish.usable", "usable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := json.Marshal(testEnvelope(testRole, "evt-odd", "agent", "src-odd", tc.key, "ses_a"))
			if err != nil {
				t.Fatal(err)
			}
			candidates, err := Assemble(testwait.Context(t), nil, testRole, Census{
				Sources:  SourcesPresent,
				Boundary: at(7),
				Kept: []rolelease.MailboxCopy{{
					StreamID: testStreamID, Sequence: 7, StoredAt: time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC),
					Subject: keptSubject, MsgID: tc.msgID, Body: body,
				}},
			}, refuseUnattributed(t))
			if err != nil || len(candidates) != 1 {
				t.Fatalf("Assemble = (%+v, %v), want one candidate", candidates, err)
			}
			if got := candidates[0].Evidence.Occurrences[0].Identities; !slices.Equal(got, tc.identities) {
				t.Fatalf("identities = %q, want %q", got, tc.identities)
			}
			if got := candidates[0].Send.Message; got != string(body) {
				t.Fatalf("Send.Message = %q, want the stored body %q", got, body)
			}
			plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
			if err != nil || len(plans) != 1 || plans[0].PublicationID != tc.publication {
				t.Fatalf("PlanImports = (%+v, %v), want one plan with id %q", plans, err, tc.publication)
			}
			requireImportable(t, plans[0])
		})
	}
}

func TestAssembleRestoresDerivedKeysOnForwardAndTakeover(t *testing.T) {
	t.Parallel()
	t.Run("live-forwarded Dispatch delivery keeps CallerDispatch and publish key", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		origKey := bus.PublishDedupePrefix + "dispatch-delivery-1"
		postID := "dispatch-post:message:11111111-2222-3333-4444-555555555555"
		fwd := testEnvelope(testRole, "evt-disp-fwd", "dispatch", postID, contracts.RoleForwardDedupePrefix+origKey, "")
		n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd, "fwd-disp-1", nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 1 {
			t.Fatalf("len(candidates) = %d, want 1", len(candidates))
		}
		cand := candidates[0]
		if cand.Send.SenderKind != rolelease.CallerDispatch {
			t.Fatalf("SenderKind = %q, want %q", cand.Send.SenderKind, rolelease.CallerDispatch)
		}
		var decoded contracts.Envelope
		if err := json.Unmarshal([]byte(cand.Send.Message), &decoded); err != nil {
			t.Fatalf("unmarshal Send.Message: %v", err)
		}
		if decoded.DedupeKey != origKey {
			t.Fatalf("Send.Message dedupe_key = %q, want %q", decoded.DedupeKey, origKey)
		}
		expiry := bus.KeptCopyExpiry{DedupeKey: decoded.DedupeKey, SourceEventID: postID}
		if got := expiry.CopyKind(); got != bus.KeptCopyDispatchDelivery {
			t.Fatalf("KeptCopyExpiry.CopyKind() = %q, want %q", got, bus.KeptCopyDispatchDelivery)
		}
		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
		if err != nil || len(plans) != 1 {
			t.Fatalf("PlanImports = (%+v, %v), want 1 plan", plans, err)
		}
		decision, err := rolelease.DecideImport(1, plans[0].Candidate.Evidence, testTargetCopy(30))
		if err != nil {
			t.Fatalf("DecideImport: %v", err)
		}
		if _, err := decision.ImportedRecord(plans[0].Candidate.Send); err != nil {
			t.Fatalf("ImportedRecord: %v", err)
		}
		if _, err := plans[0].Copy(testMailboxStreamID, 0); err != nil {
			t.Fatalf("PlannedImport.Copy: %v", err)
		}
	})

	t.Run("forward-only and takeover-of-forward daemon sends restore legion-outbox key", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		daemonSession := contracts.LegionDaemonSessionPrefix + "EXAMPLE"

		fwd := testEnvelope(testRole, "evt-daemon-fwd", "legion", "src-df1", contracts.RoleForwardDedupePrefix+"legion-outbox:42", daemonSession)
		n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd, "fwd-daemon-42", nil)

		const takeSeq = uint64(77)
		origForwardKey := contracts.RoleForwardDedupePrefix + "legion-outbox:43"
		taken := testEnvelope(testRole, "evt-daemon-take", "legion", "src-df2", roleturn.TakeoverDedupeKey(origForwardKey, "", takeSeq), daemonSession)
		n.storeEnvelope(t, keptSubject, taken, bus.KeptMsgID(origForwardKey, testRole)+":frame:"+strconv.FormatUint(takeSeq, 10), nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 2 {
			t.Fatalf("len(candidates) = %d, want 2", len(candidates))
		}
		for i, wantKey := range []string{"legion-outbox:42", "legion-outbox:43"} {
			send := candidates[i].Send
			if send.SenderKind != rolelease.CallerDaemon || send.Notice == nil || send.Notice.DedupeKey != wantKey {
				t.Fatalf("candidate %d send = %+v, want CallerDaemon Notice.DedupeKey=%q", i, send, wantKey)
			}
			var decoded contracts.Envelope
			if err := json.Unmarshal([]byte(send.Message), &decoded); err != nil {
				t.Fatalf("candidate %d unmarshal Send.Message: %v", i, err)
			}
			if decoded.DedupeKey != wantKey {
				t.Fatalf("candidate %d Send.Message dedupe_key = %q, want %q", i, decoded.DedupeKey, wantKey)
			}
		}
	})

	t.Run("forward-only session send keeps original key in Identities and Message and strips stale epoch", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		origKey := "agent.ses_sender.keep-again-1"
		fwd := testEnvelope(testRole, "evt-sess-fwd", "agent", "src-sf1", contracts.RoleForwardDedupePrefix+origKey, "ses_sender")
		epoch := int64(7)
		gen := int64(2)
		fwd.HolderEpoch = &epoch
		fwd.HolderGeneration = &gen
		n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd, "fwd-sess-1", nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 1 {
			t.Fatalf("len(candidates) = %d, want 1", len(candidates))
		}
		occ := candidates[0].Evidence.Occurrences[0]
		if !slices.Contains(occ.Identities, origKey) {
			t.Fatalf("forward Identities = %v, want to contain %q", occ.Identities, origKey)
		}
		var decoded contracts.Envelope
		if err := json.Unmarshal([]byte(candidates[0].Send.Message), &decoded); err != nil {
			t.Fatalf("unmarshal Send.Message: %v", err)
		}
		if decoded.DedupeKey != origKey {
			t.Fatalf("Send.Message dedupe_key = %q, want %q", decoded.DedupeKey, origKey)
		}
		if decoded.HolderEpoch != nil || decoded.HolderGeneration != nil {
			t.Fatalf("Send.Message kept stale epoch/generation: epoch=%v gen=%v", decoded.HolderEpoch, decoded.HolderGeneration)
		}
	})

	t.Run("forward-only mention send strips its stale epoch and keeps its key", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		want := testEnvelope(testRole, "evt-mention-fwd", "agent", "src-mention", "mention.ses_current.comment-1", "ses_sender")
		fwd := want
		epoch, generation := int64(7), int64(2)
		fwd.HolderEpoch, fwd.HolderGeneration = &epoch, &generation
		n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd, "fwd-mention-1", nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 1 {
			t.Fatalf("len(candidates) = %d, want 1", len(candidates))
		}
		var decoded contracts.Envelope
		if err := json.Unmarshal([]byte(candidates[0].Send.Message), &decoded); err != nil {
			t.Fatalf("unmarshal Send.Message: %v", err)
		}
		if !reflect.DeepEqual(decoded, want) {
			t.Fatalf("Send.Message = %+v, want %+v", decoded, want)
		}
	})

	for _, tc := range []struct{ name, holder, want string }{
		{
			"escaped top-level holder keys go and nested mentions stay",
			`,"holder\u005fepoch":7,"holder_generatio\u006e":2`,
			`,"meta":{"holder_epoch":9,"holder_generation":4}`,
		},
		{
			"nested mentions alone change nothing",
			"",
			`,"meta":{"holder_epoch":9,"holder_generation":4},"payload":"\"holder_epoch\":9"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := openNotifications(t)
			const fields = `{"event_id":"evt-raw","source":"agent","source_event_id":"src-raw","source_session":"ses_s",` +
				`"topic":"notifications.role.EXAMPLE.reviewer","dedupe_key":"mention.ses_current.comment-2",` +
				`"issued_at":1795191371979,"payload_summary":"raw","trace_id":"trace-raw"`
			n.store(t, contracts.LegacyAgentSubject("ses_current"), fields+tc.holder+tc.want+`}`)

			_, candidates := n.assemble(t, testRole, "ses_current")
			if len(candidates) != 1 {
				t.Fatalf("len(candidates) = %d, want 1", len(candidates))
			}
			var got, want map[string]any
			if err := json.Unmarshal([]byte(candidates[0].Send.Message), &got); err != nil {
				t.Fatalf("unmarshal Send.Message: %v", err)
			}
			if err := json.Unmarshal([]byte(fields+tc.want+`}`), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Send.Message = %v, want %v", got, want)
			}
		})
	}

	t.Run("forward before kept copy prefers non-forward canonical key while anchoring earliest time", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		fwd := testEnvelope(testRole, "evt-fwd-then-kept", "agent", "src-fk1", "mention.ses_holder.comment-1", "ses_sender")
		epoch := int64(5)
		fwd.HolderEpoch = &epoch
		_, fwdAt := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), fwd, "fwd-first", nil)
		time.Sleep(2 * time.Millisecond)
		kept := testEnvelope(testRole, "evt-fwd-then-kept", "agent", "src-fk1", "agent.ses_sender.canonical-key", "ses_sender")
		n.storeEnvelope(t, keptSubject, kept, bus.KeptMsgID(kept.DedupeKey, testRole), nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 1 {
			t.Fatalf("len(candidates) = %d, want 1", len(candidates))
		}
		cand := candidates[0]
		if !cand.Send.CreatedAt.Equal(fwdAt) {
			t.Fatalf("CreatedAt = %s, want earliest forward %s", cand.Send.CreatedAt, fwdAt)
		}
		if cand.SenderKey != "agent.ses_sender.canonical-key" {
			t.Fatalf("SenderKey = %q, want non-forward key", cand.SenderKey)
		}
		var decoded contracts.Envelope
		if err := json.Unmarshal([]byte(cand.Send.Message), &decoded); err != nil {
			t.Fatalf("unmarshal Send.Message: %v", err)
		}
		if decoded.DedupeKey != "agent.ses_sender.canonical-key" || decoded.HolderEpoch != nil {
			t.Fatalf("Send.Message = %+v, want canonical key with no epoch", decoded)
		}
	})

	t.Run("BOM and trailing whitespace frame normalizes cleanly and invalid daemon project does not fail range", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		item := testEnvelope(testRole, "evt-bom", "agent", "src-bom", "agent.ses_s.bom", contracts.LegionDaemonSessionPrefix+"bad project*")
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		bomWrapped := append(append([]byte("\xef\xbb\xbf  "), raw...), []byte("\n ")...)
		n.storeMsg(t, keptSubject, bomWrapped, nats.Header{nats.MsgIdHdr: {bus.KeptMsgID(item.DedupeKey, testRole)}})

		_, candidates := n.assemble(t, testRole)
		if len(candidates) != 1 {
			t.Fatalf("len(candidates) = %d, want 1", len(candidates))
		}
		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
		if err != nil || len(plans) != 1 {
			t.Fatalf("PlanImports = (%+v, %v), want 1 plan", plans, err)
		}
		decision, err := rolelease.DecideImport(1, plans[0].Candidate.Evidence, testTargetCopy(40))
		if err != nil {
			t.Fatalf("DecideImport: %v", err)
		}
		if _, err := decision.ImportedRecord(plans[0].Candidate.Send); err != nil {
			t.Fatalf("ImportedRecord: %v", err)
		}
		if _, err := plans[0].Copy(testMailboxStreamID, 0); err != nil {
			t.Fatalf("PlannedImport.Copy: %v", err)
		}
	})
}

func TestAssembleHandlesDualSpellingAndImmutableConflict(t *testing.T) {
	t.Parallel()
	t.Run("dual spelling matches qualified expiry takeover and withdrawal", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		const role = "legion-infra-41-tester"
		const qualified = "INFRA.legion-infra-41-tester"

		ended := testEnvelope(qualified, "evt-dual-ended", "dispatch", "outbox-dual", "outbox-dual", "")
		endedSeq, endedAt := n.storeEnvelope(t, bus.KeptRoleSubject(qualified), ended, bus.KeptMsgID(ended.DedupeKey, qualified), nil)
		expiryBody, err := json.Marshal(bus.KeptCopyExpiry{
			EventID:       ended.EventID,
			SourceEventID: ended.SourceEventID,
			Role:          qualified,
			Attempt:       1,
			DedupeKey:     ended.DedupeKey,
			Sequence:      endedSeq,
			KeptAt:        endedAt.UnixMilli(),
			DroppedAt:     endedAt.Add(time.Hour).UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		expirySeq, _ := n.storeMsg(t, bus.KeptExpiredSubject(qualified), expiryBody, nats.Header{
			nats.MsgIdHdr: {bus.KeptExpiryMsgID(qualified, endedSeq)},
		})

		fwdKey := bus.PublishDedupePrefix + "dual-withdraw"
		fwd := testEnvelope(qualified, "evt-dual-withdraw", "agent", "src-dual-w", contracts.RoleForwardDedupePrefix+fwdKey, "ses_sender")
		fwdSeq, _ := n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_former"), fwd, "dual-fwd", nil)
		mark := fwd
		mark.DedupeKey = "withdrawn." + roleturn.TakeoverDedupeKey(fwdKey, "", fwdSeq)
		mark.Payload = ""
		n.storeEnvelope(t, bus.KeptRoleSubject(qualified), mark, bus.KeptMsgID(fwdKey, qualified)+":frame:"+strconv.FormatUint(fwdSeq, 10), nil)

		const takeSeq = uint64(55)
		takeKey := bus.PublishDedupePrefix + "dual-takeover"
		take := testEnvelope(qualified, "evt-dual-takeover", "agent", "src-dual-t", roleturn.TakeoverDedupeKey(takeKey, "", takeSeq), "ses_sender")
		n.storeEnvelope(t, bus.KeptRoleSubject(qualified), take, bus.KeptMsgID(takeKey, qualified)+":frame:"+strconv.FormatUint(takeSeq, 10), nil)

		_, candidates := n.assemble(t, role, "ses_former")
		if len(candidates) != 3 {
			t.Fatalf("len(candidates) = %d, want 3", len(candidates))
		}
		if got := candidates[0].Evidence.Occurrences[0]; got.Left != rolelease.ImportEnded || got.EndSequence != expirySeq {
			t.Fatalf("dual ended = %+v, want ended at %d", got, expirySeq)
		}
		if got := candidates[1].Evidence.Occurrences[0]; got.Sequence != fwdSeq || got.Left != rolelease.ImportWithdrawn {
			t.Fatalf("dual withdrawn = %+v, want withdrawn at %d", got, fwdSeq)
		}
		if got := candidates[2]; got.Evidence.Occurrences[0].Kind != rolelease.OccurrenceTakeover || got.SenderKey != "dual-takeover" {
			t.Fatalf("dual takeover = %+v, want OccurrenceTakeover with sender key dual-takeover", got)
		}

		plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates})
		if err != nil {
			t.Fatalf("PlanImports: %v", err)
		}
		if len(plans) != 1 || plans[0].PublicationID != "dual-takeover" {
			t.Fatalf("plans = %+v, want only dual-takeover", plans)
		}
	})

	t.Run("conflicting immutable fields group together for rolelease refusal", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		first := testEnvelope(testRole, "evt-conflict", "agent", "src-conflict", "agent.ses_s.c1", "ses_s")
		n.storeEnvelope(t, keptSubject, first, "conflict-1", nil)
		second := first
		second.Payload = "tampered-payload"
		n.storeEnvelope(t, contracts.LegacyAgentSubject("ses_current"), second, "conflict-2", nil)

		_, candidates := n.assemble(t, testRole, "ses_current")
		if len(candidates) != 1 || len(candidates[0].Evidence.Occurrences) != 2 {
			t.Fatalf("candidates = %+v, want one group of two occurrences", candidates)
		}
		if _, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 1, Candidates: candidates}); !errors.Is(err, rolelease.ErrImmutableConflict) {
			t.Fatalf("PlanImports err = %v, want %v", err, rolelease.ErrImmutableConflict)
		}
	})
}
