package rolelease_test

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	admissionEnvelope = `{"event_id":"e-1","source":"agent","topic":"roles.INFRA.reviewer","payload":"hello"}`
	recDirectOrigin   = "envoy.roles.v1.send.session.agent-1"
	recListenerOrigin = "envoy.roles.v1.send.listener.listener-1"
)

func recKey(generation uint64, r rolelease.SendRecord) string {
	if r.Caller == nil {
		return rolelease.AdmissionKey(generation, rolelease.ImportedKeyHash(r.PublicationID))
	}
	return rolelease.AdmissionKey(generation, rolelease.SendKeyHash(*r.Caller, r.PublicationID))
}

func recControlKey(generation uint64, r rolelease.ControlRecord) string {
	return rolelease.AdmissionKey(generation, rolelease.ControlKeyHash(r.ID))
}

func canonicalSend() rolelease.SendRecord {
	return rolelease.SendRecord{
		State:         rolelease.SendAccepting,
		PublicationID: "pub-1",
		OriginSubject: recListenerOrigin,
		StatedSender:  recSender,
		SenderKind:    rolelease.CallerSession,
		Route:         rolelease.RouteListener,
		Caller:        &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender},
		Role:          recRole,
		Project:       recProject,
		Path:          rolelease.PathCanonical,
		Message:       admissionEnvelope,
		CreatedAt:     recNow,
	}
}

func storedSend() rolelease.SendRecord {
	r := canonicalSend()
	r.State, r.Message = rolelease.SendStored, ""
	r.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 88, StoredAt: recAt(time.Second)}
	r.WakePending, r.WakeID = true, recWakeID
	r.Source = &rolelease.NoticeSource{EventID: "e-1", Source: "agent", Naming: contracts.NoticeNaming{Form: contracts.NoticeNamingSummary}}
	return r
}

func decidedSends() []sendForm {
	marker := &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 95, StoredAt: recAt(73 * time.Hour)}
	owed := storedSend()
	owed.WakePending, owed.WakeID, owed.ReadUnknown = false, "", true
	owed.Original, owed.Copy = owed.Copy, marker
	owed.Source = &rolelease.NoticeSource{
		EventID: "e-1", SourceEventID: "se-1", Source: "dispatch", SourceSession: recSender, DedupeKey: "dk-1",
		Naming: contracts.NoticeNaming{Form: contracts.NoticeNamingDispatchPost, PostKind: "comment", PostID: "c-1", ProjectKey: recProject, ArtifactSlug: "design"},
	}
	owed.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnread, Owed: true}
	refused := storedSend()
	refused.State, refused.WakePending, refused.WakeID = rolelease.SendSettled, false, ""
	refused.Source = &rolelease.NoticeSource{EventID: "e-2", Source: "dispatch", Naming: contracts.NoticeNaming{Form: contracts.NoticeNamingDispatchEvent}}
	refused.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeRefused, Nonce: leaseNonce, Refusal: &rolelease.RefusalFacts{Reason: "not_mine", Holder: recSession, Pair: leasetest.Pair(3, 1)}}
	holderless := refused
	holderless.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 93, StoredAt: recAt(time.Second)}
	holderless.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeRefused, Nonce: leaseNonce, Refusal: &rolelease.RefusalFacts{}, Owed: true}
	lost := storedSend()
	lost.State, lost.WakePending, lost.WakeID = rolelease.SendEnded, false, ""
	lost.Copy, lost.Original = nil, lost.Copy
	lost.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
	lost.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Evidence: marker, Owed: true}
	return []sendForm{
		{"expiry-owed-on-its-marker", owed},
		{"refusal-settled", refused},
		{"refusal-owed-with-no-known-holder", holderless},
		{"loss-owed-after-its-marker", lost},
	}
}

func TestAStagedImportRecordKeepsOnlyTheEndsOfAStage(t *testing.T) {
	staged := storedSend()
	staged.Caller, staged.StatedSender, staged.ReadUnknown, staged.WakePending, staged.WakeID = nil, "", true, false, ""
	staged.OriginSubject = importSubject
	staged.Anchor = &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 12, StoredAt: recAt(-60 * time.Hour), Fence: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 57}}
	staged.StagedBy, staged.StageDebt = recActivation, true
	expired := staged
	expired.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
	lost := staged
	lost.State, lost.Copy, lost.Original = rolelease.SendEnded, nil, staged.Copy
	lost.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
	lost.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
	told := lost
	told.StagedBy = ""
	told.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown}
	key := recKey(3, staged)
	for name, r := range map[string]rolelease.SendRecord{"undecided": staged, "owing its expiry": expired, "lost to a recovery": lost, "lost and told": told} {
		data := encodeSend(t, key, r)
		got, err := rolelease.DecodeAdmissionRecord(key, data)
		if err != nil {
			t.Fatalf("a stage %s does not decode: %v", name, err)
		}
		if got.Send.StagedBy != r.StagedBy || !got.Send.StageDebt || string(encodeSend(t, key, *got.Send)) != string(data) {
			t.Errorf("a stage %s decodes as %+v", name, got.Send)
		}
	}
	settled := expired
	settled.State = rolelease.SendSettled
	settled.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown}
	refused := staged
	refused.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeRefused, Nonce: leaseNonce, Refusal: &rolelease.RefusalFacts{}, Owed: true}
	old := lost
	old.Original = nil
	old.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossOldRecord, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
	sent := storedSend()
	sent.StagedBy = recActivation
	for name, r := range map[string]rolelease.SendRecord{"settled": settled, "refused by its recipient": refused, "ended by the old-record rule": old, "of a send that no import made": sent} {
		if _, err := rolelease.EncodeAdmissionRecord(recKey(3, r), rolelease.AdmissionRecord{Send: &r}); recDecodeError(err, rolelease.KindAdmission) != nil {
			t.Errorf("a stage %s: %v", name, recDecodeError(err, rolelease.KindAdmission))
		}
		r.StagedBy, r.StageDebt = "", false
		if _, err := rolelease.EncodeAdmissionRecord(recKey(3, r), rolelease.AdmissionRecord{Send: &r}); err != nil {
			t.Errorf("the same record with no stage, %s: %v", name, err)
		}
	}
}

type sendForm struct {
	name   string
	record rolelease.SendRecord
}

func legacyForward() rolelease.SendRecord {
	return rolelease.SendRecord{
		State:         rolelease.SendAccepting,
		PublicationID: "daemon-notice-3",
		OriginSubject: recListenerOrigin,
		SenderKind:    rolelease.CallerDaemon,
		Route:         rolelease.RouteListener,
		Caller:        &rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: "legion-daemon"},
		Role:          recRole,
		Project:       recProject,
		Path:          rolelease.PathAction,
		Action: &rolelease.LegacyAction{
			Kind:      rolelease.ActionForward,
			Target:    "notifications.session.ses_01holder",
			Envelope:  admissionEnvelope,
			MessageID: "dk-3:notifications.session.ses_01holder",
			Mode:      rolelease.ModeOrdinary,
			Holder:    recHolder(),
			IDForm:    rolelease.ForwardIDLegacy,
		},
		Notice:    &rolelease.DaemonNotice{Topic: "notifications.legion.INFRA.notice", Summary: "a notice", Payload: "hello", DedupeKey: "dk-3"},
		CreatedAt: recNow,
	}
}

func controlRecord(state rolelease.ControlState) rolelease.ControlRecord {
	r := rolelease.ControlRecord{
		ID:        "ctl-" + string(state),
		State:     state,
		Command:   `{"op":"release","role":"INFRA.reviewer"}`,
		Digest:    recDigest,
		Owner:     rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender},
		Scope:     []string{"INFRA", "LEGION"},
		Role:      recRole,
		AttemptID: "attempt-1",
	}
	switch state {
	case rolelease.ControlDispatched:
		r.DispatchedAt = recAt(time.Second)
	case rolelease.ControlStarted, rolelease.ControlEffectUnknown:
		r.DispatchedAt, r.StartedBy, r.StartedAt = recAt(time.Second), controlExecutor(), recAt(2*time.Second)
	case rolelease.ControlDone:
		r.DispatchedAt, r.StartedBy, r.StartedAt, r.Result = recAt(time.Second), controlExecutor(), recAt(2*time.Second), `{"released":true}`
	case rolelease.ControlNeverExecuted:
		r.DispatchedAt, r.ClosedBy = recAt(time.Second), recActivation
	}
	return r
}

func controlExecutor() *rolelease.ExecutorIdentity {
	return &rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: "listener-17", Process: "proc-17"}
}

func controlDoneAfterClose() rolelease.ControlRecord {
	r := controlRecord(rolelease.ControlDone)
	r.ClosedBy = recActivation
	return r
}

func sendForms() []sendForm {
	refused := canonicalSend()
	refused.State, refused.Message = rolelease.SendRefused, ""
	refused.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped, Holder: &rolelease.HolderSnapshot{Session: recSession, State: rolelease.HolderStopped}}
	ended := legacyForward()
	ended.State = rolelease.SendEnded
	ended.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
	ended.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossOldRecord, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
	settled := storedSend()
	settled.State, settled.WakePending, settled.WakeID = rolelease.SendSettled, false, ""
	uncertain := legacyForward()
	uncertain.State = rolelease.SendUncertain
	converted := legacyForward()
	converted.Converted, converted.Answer = true, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recLeaseHolder()}
	bindingRefused := legacyForward()
	bindingRefused.State, bindingRefused.Notice = rolelease.SendRefused, nil
	bindingRefused.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonHolderLapsed, Holder: &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: rolelease.HolderUnresponsive}}
	keep := legacyForward()
	keep.SenderKind, keep.Caller, keep.Notice = rolelease.CallerDispatch, &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, nil
	keep.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: "notifications.envoy.kept.role.INFRA.reviewer", Envelope: admissionEnvelope, MessageID: "dk-5:notifications.envoy.kept.role.INFRA.reviewer", Mode: rolelease.ModeOrdinary}
	prefixed := legacyForward()
	prefixed.Action.IDForm, prefixed.Action.MessageID, prefixed.Action.NonceSuffix = rolelease.ForwardIDPrefixed, "role-forward:"+recDigest, recWakeID
	prefixed.Action.Mode = rolelease.ModeConnectedOnly
	imported := storedSend()
	imported.Caller, imported.StatedSender, imported.ReadUnknown, imported.WakePending, imported.WakeID = nil, "", true, false, ""
	imported.OriginSubject = importSubject
	imported.Anchor = &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 12, StoredAt: recAt(-60 * time.Hour), Fence: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 57}}
	direct := canonicalSend()
	direct.Route, direct.OriginSubject = rolelease.RouteDirect, recDirectOrigin
	retired := keep
	retired.State = rolelease.SendStored
	retired.Copy = &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 7, StoredAt: recAt(time.Second)}
	retired.Retired = &rolelease.StoredCopy{StreamID: recStream, Sequence: 41, StoredAt: recAt(time.Minute)}
	bound := keep
	bound.State = rolelease.SendStored
	bound.Copy = &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 12, StoredAt: recAt(time.Second), KeepUntil: recAt(72 * time.Hour)}
	answered := storedSend()
	answered.WakePending, answered.WakeID, answered.ReadUnknown = false, "", true
	answered.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 90, StoredAt: recAt(2 * time.Second)}
	answered.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}
	selected := canonicalSend()
	selected.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recLeaseHolder()}
	importedHolder := selected
	importedHolder.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recImportedHolder()}
	unheld, large := refused, refused
	unheld.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped}
	large.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonTooLarge}
	forwarded := legacyForward()
	forwarded.State, forwarded.Copy = rolelease.SendStored, &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 50, StoredAt: recAt(time.Second)}
	forwarded.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}
	waking := bound
	waking.Copy = &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 13, StoredAt: recAt(time.Second)}
	waking.Answer, waking.WakePending, waking.WakeID = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}, true, recWakeID
	anchored := answered
	anchored.AnsweredAt = recAt(2 * time.Hour)
	anchored.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 91, StoredAt: recAt(2 * time.Second)}
	anchoredSettled, anchoredRefused, anchoredEnded, anchoredRetired := settled, refused, ended, retired
	anchoredSettled.AnsweredAt, anchoredRefused.AnsweredAt = recAt(2*time.Hour), recAt(time.Hour)
	anchoredEnded.AnsweredAt, anchoredRetired.AnsweredAt = recAt(73*time.Hour), recAt(time.Hour)
	joined := canonicalSend()
	joined.State, joined.Message, joined.StatedSender, joined.AnsweredAt = rolelease.SendBound, "", "", recAt(time.Hour)
	joined.SenderKind, joined.Caller = rolelease.CallerDispatch, &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}
	joined.Binding = &rolelease.SendBinding{
		GroupID: rolelease.ImportGroupID(recRole, rolelease.KeepAgainSource, "dispatch-42", "42"), Owner: recIDHash,
		Target: rolelease.StoredCopy{StreamID: recStream, Sequence: 88, StoredAt: recAt(time.Second)}, Deadline: recAt(22 * time.Hour),
	}
	joinedFinal, unowned := joined, *joined.Binding
	unowned.Owner = ""
	joinedFinal.Binding = &unowned
	rebuilt := answered
	rebuilt.Rebuilt = true
	rebuilt.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 92, StoredAt: recAt(2 * time.Second)}
	forms := []sendForm{
		{"canonical-accepting", canonicalSend()},
		{"canonical-direct", direct},
		{"stored-wake-pending", storedSend()},
		{"settled", settled},
		{"admitted-refusal", refused},
		{"legacy-forward-open", legacyForward()},
		{"legacy-keep-open", keep},
		{"prefixed-forward-pre-empted", prefixed},
		{"uncertain", uncertain},
		{"converted-to-canonical", converted},
		{"binding-refused", bindingRefused},
		{"old-record-end", ended},
		{"imported-read-unknown", imported},
		{"legacy-keep-retired", retired},
		{"legacy-keep-bound-copy", bound},
		{"canonical-stored-with-answer", answered},
		{"canonical-accepting-with-answer", selected},
		{"canonical-accepting-for-an-imported-holder", importedHolder},
		{"refusal-with-no-holder", unheld},
		{"refusal-too-large", large},
		{"legacy-forward-delivered", forwarded},
		{"legacy-keep-wake-pending", waking},
		{"stored-after-first-reply", anchored},
		{"settled-after-first-reply", anchoredSettled},
		{"refused-after-first-reply", anchoredRefused},
		{"ended-after-first-reply", anchoredEnded},
		{"retired-after-first-reply", anchoredRetired},
		{"bound-to-an-owner", joined},
		{"bound-to-a-final-group", joinedFinal},
		{"rebuilt-by-a-recovery", rebuilt},
	}
	forms = append(forms, decidedSends()...)
	originals := map[string]string{
		"stored-after-first-reply":  "canonical-stored-with-answer",
		"settled-after-first-reply": "settled",
		"refused-after-first-reply": "admitted-refusal",
		"ended-after-first-reply":   "old-record-end",
		"retired-after-first-reply": "legacy-keep-retired",
	}
	for i, form := range forms {
		name := form.name
		if original, ok := originals[name]; ok {
			name = original
		}
		if name != "stored-wake-pending" && name != "legacy-forward-open" {
			forms[i].record.PublicationID = "pub-" + name
		}
	}
	return forms
}

type creationCodec struct {
	copyRecord     func(key string, value []byte, to uint64) (string, []byte, bool, error)
	decodeDecision func(key string, data []byte) (rolelease.MoveDecision, error)
}

func encodeSend(t *testing.T, key string, r rolelease.SendRecord) []byte {
	t.Helper()
	data, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &r})
	if err != nil {
		t.Fatalf("encode %+v: %v", r, err)
	}
	return data
}

func TestLegacyActionCreationTimeAndDecisionCodecsAreStrict(t *testing.T) {
	key, storedKey := recKey(3, legacyForward()), recKey(3, storedSend())
	actionValue, stageKey := encodeSend(t, key, legacyForward()), s3StageKey(key)
	decisions := map[string]rolelease.MoveDecision{
		"stored-own-copy":          {ActivationID: recActivation, Digest: recDigest, Stored: &rolelease.StoredCopy{StreamID: recStream, Sequence: 9, StoredAt: recNow}},
		"stored-bound-copy":        {ActivationID: recActivation, Digest: recDigest, Stored: &rolelease.StoredCopy{StreamID: recStream, Sequence: 10, StoredAt: recNow, KeepUntil: recAt(72 * time.Hour)}},
		"refused":                  {ActivationID: recActivation, Digest: recDigest, Refused: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}},
		"refused-too-large":        {ActivationID: recActivation, Digest: recDigest, Refused: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonTooLarge}},
		"canonical-ordinary":       {ActivationID: recActivation, Digest: recDigest, Canonical: rolelease.ModeOrdinary},
		"canonical-connected-only": {ActivationID: recActivation, Digest: recDigest, Canonical: rolelease.ModeConnectedOnly},
		"old-record-end":           {ActivationID: recActivation, Digest: recDigest, Lost: true},
		"never-executed":           {ActivationID: recActivation, Digest: recDigest, Close: rolelease.ControlNeverExecuted},
		"effect-unknown":           {ActivationID: recActivation, Digest: recDigest, Close: rolelease.ControlEffectUnknown},
		"stored-on-a-duplicate":    {ActivationID: recActivation, Digest: recDigest, DuplicateAt: recAt(time.Hour), Stored: &rolelease.StoredCopy{StreamID: recStream, Sequence: 11, StoredAt: recNow}},
	}
	storedDecision, err := rolelease.EncodeMoveDecision(stageKey, decisions["stored-own-copy"])
	if err != nil {
		t.Fatal(err)
	}
	real := creationCodec{copyRecord: rolelease.CopyRecordToGeneration, decodeDecision: rolelease.DecodeMoveDecision}
	rows := []recRow[creationCodec]{
		{"creation-time-fixed-size", func(creationCodec) error {
			sizes := map[int]time.Time{}
			for _, at := range []time.Time{recNow, recNow.Truncate(time.Second), time.Date(2000, 1, 1, 0, 0, 0, 1, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)} {
				r := legacyForward()
				r.CreatedAt = at
				sizes[len(encodeSend(t, key, r))] = at
			}
			if len(sizes) != 1 {
				return fmt.Errorf("the action's encoded size varies with its creation time: %v", sizes)
			}
			if n := len(rolelease.FormatFixedTime(recNow.Truncate(time.Second))); n != len(rolelease.FixedTimeLayout) {
				return fmt.Errorf("the creation time takes %d bytes, want %d", n, len(rolelease.FixedTimeLayout))
			}
			return nil
		}},
		{"answer-time-fixed-size-and-kept", func(codec creationCodec) error {
			r := storedSend()
			without := encodeSend(t, storedKey, r)
			sizes := map[int]time.Time{}
			for _, at := range []time.Time{recNow, recNow.Truncate(time.Second), recAt(200 * time.Hour), time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)} {
				r.AnsweredAt = at
				data := encodeSend(t, storedKey, r)
				sizes[len(data)] = at
				copiedKey, copied, carried, err := codec.copyRecord(storedKey, data, 4)
				if err != nil || !carried {
					return fmt.Errorf("the anchored record's generation copy: carried %t, %v", carried, err)
				}
				again, err := rolelease.DecodeAdmissionRecord(copiedKey, copied)
				if err != nil || again.Send == nil || !again.Send.AnsweredAt.Equal(at) || !again.Send.CreatedAt.Equal(recNow) {
					return fmt.Errorf("the copied record lost its answer or creation time: %+v, %v", again.Send, err)
				}
				t.Logf("SEND first-answer anchor: absent=%d bytes present=%d bytes added=%d bytes", len(without), len(data), len(data)-len(without))
			}
			if len(sizes) != 1 {
				return fmt.Errorf("the record's encoded size varies with its answer time: %v", sizes)
			}
			return nil
		}},
		{"creation-time-required", func(creationCodec) error {
			for name, value := range map[string][]byte{
				"no creation time":           recSet(t, actionValue, "send.created_at", recDelete),
				"a creation time in seconds": recSet(t, actionValue, "send.created_at", "2026-12-24T17:33:01Z"),
				"a zero creation time":       recSet(t, actionValue, "send.created_at", "0001-01-01T00:00:00.000000000Z"),
			} {
				if _, err := rolelease.DecodeAdmissionRecord(key, value); recDecodeError(err, rolelease.KindAdmission) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindAdmission))
				}
			}
			return nil
		}},
		{"creation-time-kept", func(codec creationCodec) error {
			r := legacyForward()
			r.Action.Mode = rolelease.ModeConnectedOnly
			uncertain := r
			uncertain.State = rolelease.SendUncertain
			preempted := r
			action := *r.Action
			action.NonceSuffix = recWakeID
			preempted.Action = &action
			converted := r
			converted.Converted, converted.Answer = true, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recLeaseHolder()}
			completed := converted
			completed.State, completed.Copy = rolelease.SendStored, &rolelease.StoredCopy{StreamID: recStream, Sequence: 90, StoredAt: recAt(time.Hour)}
			for name, write := range map[string]rolelease.SendRecord{"uncertain": uncertain, "pre-empted": preempted, "converted": converted, "completed": completed} {
				value := encodeSend(t, key, write)
				restarted, err := rolelease.DecodeAdmissionRecord(key, value)
				if err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				again := encodeSend(t, key, *restarted.Send)
				copiedKey, copied, carried, err := codec.copyRecord(key, again, 4)
				if err != nil || !carried {
					return fmt.Errorf("%s: the generation copy gives carried %t, %v", name, carried, err)
				}
				for step, data := range map[string][2]any{"restart": {key, again}, "generation copy": {copiedKey, copied}} {
					record, err := rolelease.DecodeAdmissionRecord(data[0].(string), data[1].([]byte))
					if err != nil || !record.Send.CreatedAt.Equal(recNow) || record.Send.Action.Mode != rolelease.ModeConnectedOnly {
						return fmt.Errorf("%s after its %s keeps %+v, %v; want creation time %s and mode %s", name, step, record.Send, err, recNow, rolelease.ModeConnectedOnly)
					}
				}
			}
			stored := encodeSend(t, storedKey, storedSend())
			copiedKey, copied, _, err := codec.copyRecord(storedKey, stored, 4)
			if err != nil {
				return err
			}
			record, err := rolelease.DecodeAdmissionRecord(copiedKey, copied)
			if err != nil || !record.Send.WakePending || record.Send.WakeID != recWakeID {
				return fmt.Errorf("the generation copy of a record whose wake is pending gives %+v, %v", record.Send, err)
			}
			return nil
		}},
		{"move-decisions", func(codec creationCodec) error {
			for name, decision := range decisions {
				data, err := rolelease.EncodeMoveDecision(stageKey, decision)
				if err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				if got, err := codec.decodeDecision(stageKey, data); err != nil || !reflect.DeepEqual(got, decision) {
					return fmt.Errorf("%s decodes as %+v, %v", name, got, err)
				}
			}
			for name, c := range map[string]struct {
				key  string
				data []byte
			}{
				"no activation id":         {stageKey, recSet(t, storedDecision, "activation_id", recDelete)},
				"no digest":                {stageKey, recSet(t, storedDecision, "digest", recDelete)},
				"mixed outcomes":           {stageKey, recSet(t, storedDecision, "lost", true)},
				"no outcome":               {stageKey, recSet(t, storedDecision, "stored", recDelete)},
				"a canonical of no mode":   {stageKey, recSet(t, recSet(t, storedDecision, "stored", recDelete), "canonical", "require_running")},
				"a close of another state": {stageKey, recSet(t, recSet(t, storedDecision, "stored", recDelete), "close", "done")},
				"its action's own key":     {key, storedDecision},
			} {
				if _, err := codec.decodeDecision(c.key, c.data); recDecodeError(err, rolelease.KindMoveDecision) != nil {
					return fmt.Errorf("a decision with %s: %v", name, recDecodeError(err, rolelease.KindMoveDecision))
				}
			}
			return nil
		}},
		{"wake-mark", func(codec creationCodec) error {
			stored := encodeSend(t, storedKey, storedSend())
			for name, value := range map[string][]byte{
				"a mark without its wake id":   recSet(t, stored, "send.wake_id", recDelete),
				"a wake id without the mark":   recSet(t, stored, "send.wake_pending", recDelete),
				"a mark set false":             recSet(t, stored, "send.wake_pending", false),
				"a wake id that is not random": recSet(t, stored, "send.wake_id", "wake-1"),
			} {
				if _, err := rolelease.DecodeAdmissionRecord(storedKey, value); recDecodeError(err, rolelease.KindAdmission) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindAdmission))
				}
			}
			accepting := canonicalSend()
			accepting.WakePending, accepting.WakeID = true, recWakeID
			if _, err := rolelease.EncodeAdmissionRecord(recKey(3, accepting), rolelease.AdmissionRecord{Send: &accepting}); recDecodeError(err, rolelease.KindAdmission) != nil {
				return fmt.Errorf("a wake pending before the copy's store: %v", recDecodeError(err, rolelease.KindAdmission))
			}
			return nil
		}},
		{"send-and-control-forms", func(creationCodec) error {
			for _, form := range sendForms() {
				formKey := recKey(3, form.record)
				data := encodeSend(t, formKey, form.record)
				got, err := rolelease.DecodeAdmissionRecord(formKey, data)
				if err != nil || !reflect.DeepEqual(*got.Send, form.record) {
					return fmt.Errorf("the %s record decodes as %+v, %v", form.name, got.Send, err)
				}
				if form.record.Converted {
					older, err := rolelease.DecodeAdmissionRecord(formKey, recSet(t, data, "send.converted", recDelete))
					if err != nil || !older.Send.Converted {
						return fmt.Errorf("the %s record with no converted member decodes as %+v, %v", form.name, older.Send, err)
					}
				}
			}
			for _, state := range []rolelease.ControlState{rolelease.ControlAdmitted, rolelease.ControlDispatched, rolelease.ControlStarted, rolelease.ControlDone, rolelease.ControlEffectUnknown, rolelease.ControlNeverExecuted} {
				control := controlRecord(state)
				controlKey := recControlKey(3, control)
				data, err := rolelease.EncodeAdmissionRecord(controlKey, rolelease.AdmissionRecord{Control: &control})
				if err != nil {
					return fmt.Errorf("the %s CONTROL: %w", state, err)
				}
				if got, err := rolelease.DecodeAdmissionRecord(controlKey, data); err != nil || !reflect.DeepEqual(*got.Control, control) {
					return fmt.Errorf("the %s CONTROL decodes as %+v, %v", state, got.Control, err)
				}
			}
			send, control := canonicalSend(), controlRecord(rolelease.ControlAdmitted)
			for name, record := range map[string]rolelease.AdmissionRecord{"both kinds": {Send: &send, Control: &control}, "neither kind": {}} {
				if _, err := rolelease.EncodeAdmissionRecord(recKey(3, send), record); recDecodeError(err, rolelease.KindAdmission) != nil {
					return fmt.Errorf("a record of %s: %v", name, recDecodeError(err, rolelease.KindAdmission))
				}
			}
			return nil
		}},
		{"control-start-identity", func(creationCodec) error {
			closed := controlDoneAfterClose()
			key := recControlKey(3, closed)
			data, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: &closed})
			if err != nil {
				return fmt.Errorf("a late result over a move's effect-unknown close: %w", err)
			}
			if got, err := rolelease.DecodeAdmissionRecord(key, data); err != nil || !reflect.DeepEqual(*got.Control, closed) {
				return fmt.Errorf("the done record over a close decodes as %+v, %v", got.Control, err)
			}
			key = recControlKey(3, controlRecord(rolelease.ControlStarted))
			started, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: new(controlRecord(rolelease.ControlStarted))})
			if err != nil {
				return err
			}
			executor := map[string]any{"kind": "listener", "identity": "listener-17", "process": "proc-17"}
			refused := map[string]rolelease.ControlRecord{}
			for _, state := range []rolelease.ControlState{rolelease.ControlAdmitted, rolelease.ControlDispatched, rolelease.ControlNeverExecuted} {
				r := controlRecord(state)
				r.StartedBy = controlExecutor()
				refused["an executor on a record that is "+string(state)] = r
			}
			for name, r := range refused {
				if _, err := rolelease.EncodeAdmissionRecord(recControlKey(3, r), rolelease.AdmissionRecord{Control: &r}); recDecodeError(err, rolelease.KindAdmission) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindAdmission))
				}
			}
			for name, value := range map[string][]byte{
				"a won start claim with no executor":    recSet(t, started, "control.started_by", recDelete),
				"an executor of no caller kind":         recSet(t, started, "control.started_by.kind", "robot"),
				"an executor with no identity":          recSet(t, started, "control.started_by.identity", recDelete),
				"an executor with no process":           recSet(t, started, "control.started_by.process", recDelete),
				"an executor with an empty process":     recSet(t, started, "control.started_by.process", ""),
				"a listener executor with a session":    recSet(t, started, "control.started_by.session", recSession),
				"a session executor with no session":    recSet(t, recSet(t, started, "control.started_by.kind", "session"), "control.started_by.session", recDelete),
				"an executor whose session is no id":    recSet(t, recSet(t, started, "control.started_by.kind", "session"), "control.started_by.session", "ses.17 with a dot"),
				"an executor on a dispatched record":    recSet(t, recSet(t, recSet(t, started, "control.state", "dispatched"), "control.started_at", recDelete), "control.started_by", executor),
				"the executor connection of the record": recSet(t, started, "control.executor", "conn-17"),
			} {
				if _, err := rolelease.DecodeAdmissionRecord(key, value); recDecodeError(err, rolelease.KindAdmission) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindAdmission))
				}
			}
			return nil
		}},
	}
	faults := []recFault[creationCodec]{
		{"reset-creation-time-on-generation-copy", "creation-time-kept", creationCodec{decodeDecision: real.decodeDecision,
			copyRecord: func(key string, value []byte, to uint64) (string, []byte, bool, error) {
				copiedKey, copied, carried, err := rolelease.CopyRecordToGeneration(key, value, to)
				if err != nil || !carried {
					return copiedKey, copied, carried, err
				}
				record, err := rolelease.DecodeAdmissionRecord(copiedKey, copied)
				if err != nil {
					return "", nil, false, err
				}
				record.Send.CreatedAt = recAt(time.Hour)
				copied, err = rolelease.EncodeAdmissionRecord(copiedKey, record)
				return copiedKey, copied, true, err
			}}},
		{"change-the-delivery-mode-on-a-generation-copy", "creation-time-kept", creationCodec{decodeDecision: real.decodeDecision,
			copyRecord: func(key string, value []byte, to uint64) (string, []byte, bool, error) {
				copiedKey, copied, carried, err := rolelease.CopyRecordToGeneration(key, value, to)
				if err != nil || !carried {
					return copiedKey, copied, carried, err
				}
				record, err := rolelease.DecodeAdmissionRecord(copiedKey, copied)
				if err != nil || record.Send.Action == nil {
					return copiedKey, copied, true, err
				}
				record.Send.Action.Mode = rolelease.ModeOrdinary
				copied, err = rolelease.EncodeAdmissionRecord(copiedKey, record)
				return copiedKey, copied, true, err
			}}},
		{"decode-a-decision-under-any-key", "move-decisions", creationCodec{copyRecord: real.copyRecord,
			decodeDecision: func(_ string, data []byte) (rolelease.MoveDecision, error) {
				return rolelease.DecodeMoveDecision(stageKey, data)
			}}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		admissions := recVectors{Kind: rolelease.KindAdmission}
		forms, formKeys := map[string][]byte{}, map[string]string{}
		for _, form := range sendForms() {
			formKeys[form.name] = recKey(3, form.record)
			forms[form.name] = encodeSend(t, formKeys[form.name], form.record)
			admissions.valid("send-"+form.name, formKeys[form.name], forms[form.name], nil)
		}
		for _, state := range []rolelease.ControlState{rolelease.ControlAdmitted, rolelease.ControlDispatched, rolelease.ControlStarted, rolelease.ControlDone, rolelease.ControlEffectUnknown, rolelease.ControlNeverExecuted} {
			control := controlRecord(state)
			data, err := rolelease.EncodeAdmissionRecord(recControlKey(3, control), rolelease.AdmissionRecord{Control: &control})
			admissions.valid("control-"+string(state), recControlKey(3, control), data, err)
		}
		doneAfterClose, err := rolelease.EncodeAdmissionRecord(recControlKey(3, controlDoneAfterClose()), rolelease.AdmissionRecord{Control: new(controlDoneAfterClose())})
		admissions.valid("control-done-after-a-close", recControlKey(3, controlDoneAfterClose()), doneAfterClose, err)
		storedValue := encodeSend(t, storedKey, storedSend())
		started := controlRecord(rolelease.ControlStarted)
		controlKey := recControlKey(3, started)
		controlValue, err := rolelease.EncodeAdmissionRecord(controlKey, rolelease.AdmissionRecord{Control: &started})
		if err != nil {
			t.Fatal(err)
		}
		importedValue := forms["imported-read-unknown"]
		admissions.malformed("no-creation-time", key, string(recSet(t, actionValue, "send.created_at", recDelete)))
		admissions.malformed("no-path", key, string(recSet(t, actionValue, "send.path", recDelete)))
		admissions.malformed("action-path-without-action", key, string(recSet(t, actionValue, "send.action", recDelete)))
		admissions.malformed("action-without-delivery-mode", key, string(recSet(t, actionValue, "send.action.delivery_mode", recDelete)))
		admissions.malformed("action-of-unknown-delivery-mode", key, string(recSet(t, actionValue, "send.action.delivery_mode", "require_running")))
		admissions.malformed("canonical-path-with-action", key, string(recSet(t, actionValue, "send.path", "canonical")))
		admissions.malformed("forward-without-holder", key, string(recSet(t, actionValue, "send.action.holder", recDelete)))
		admissions.malformed("prefixed-form-of-a-legacy-id", key, string(recSet(t, actionValue, "send.action.forward_id_form", "prefixed")))
		admissions.malformed("daemon-send-without-notice-fields", key, string(recSet(t, actionValue, "send.daemon_notice", recDelete)))
		admissions.malformed("no-caller-no-anchor", storedKey, string(recSet(t, storedValue, "send.caller", recDelete)))
		admissions.malformed("caller-of-another-session", storedKey, string(recSet(t, storedValue, "send.caller.session", "ses_03other")))
		admissions.malformed("caller-of-another-identity", storedKey, string(recSet(t, storedValue, "send.caller.identity", "agent-2")))
		admissions.malformed("publication-of-another-id", storedKey, string(recSet(t, storedValue, "send.publication_id", "pub-2")))
		admissions.malformed("imported-record-under-a-caller-key", storedKey, string(recSet(t, importedValue, "send.publication_id", storedSend().PublicationID)))
		admissions.malformed("no-origin-subject", storedKey, string(recSet(t, storedValue, "send.origin_subject", recDelete)))
		admissions.malformed("empty-origin-subject", storedKey, string(recSet(t, storedValue, "send.origin_subject", "")))
		admissions.malformed("origin-subject-with-an-empty-token", storedKey, string(recSet(t, storedValue, "send.origin_subject", "envoy.roles..send")))
		admissions.malformed("origin-subject-too-long", storedKey, string(recSet(t, storedValue, "send.origin_subject", strings.Repeat("a", native.SubjectMaxBytes+1))))
		admissions.malformed("mark-without-wake-id", storedKey, string(recSet(t, storedValue, "send.wake_id", recDelete)))
		admissions.malformed("wake-id-without-mark", storedKey, string(recSet(t, storedValue, "send.wake_pending", recDelete)))
		admissions.malformed("stored-with-message", storedKey, string(recSet(t, storedValue, "send.message", admissionEnvelope)))
		admissions.malformed("sequence-above-2^53-1", storedKey, string(recSet(t, storedValue, "send.copy.sequence", 9007199254740992)))
		admissions.malformed("unknown-state", storedKey, string(recSet(t, storedValue, "send.state", "delivered")))
		admissions.malformed("unknown-member", storedKey, string(recSet(t, storedValue, "send.credential", "secret")))
		admissions.malformed("read-state-known", storedKey, string(recSet(t, storedValue, "send.read_state", "known")))
		admissions.malformed("retired-canonical-record", storedKey, string(recSet(t, storedValue, "send.retired_to", map[string]any{"stream_id": recStream, "sequence": 41, "stored_at": rolelease.FormatFixedTime(recAt(time.Minute))})))
		admissions.malformed("answer-time-empty", storedKey, string(recSet(t, storedValue, "send.answered_at", "")))
		admissions.malformed("answer-time-zero", storedKey, string(recSet(t, storedValue, "send.answered_at", "0001-01-01T00:00:00.000000000Z")))
		admissions.malformed("answer-time-in-seconds", storedKey, string(recSet(t, storedValue, "send.answered_at", "2026-12-24T17:33:01Z")))
		admissions.malformed("answer-time-on-accepting", key, string(recSet(t, actionValue, "send.answered_at", rolelease.FormatFixedTime(recNow))))
		admissions.malformed("answer-time-on-uncertain", formKeys["uncertain"], string(recSet(t, forms["uncertain"], "send.answered_at", rolelease.FormatFixedTime(recNow))))
		admissions.malformed("keep-deadline-on-a-canonical-copy", storedKey, string(recSet(t, storedValue, "send.copy.keep_until", rolelease.FormatFixedTime(recAt(72*time.Hour)))))
		admissions.malformed("refusal-answer-on-a-canonical-copy", storedKey, string(recSet(t, storedValue, "send.answer", map[string]any{"outcome": "refused", "reason": "unclaimed"})))
		admissions.malformed("refusal-answer-on-an-accepting-record", formKeys["canonical-accepting"], string(recSet(t, forms["canonical-accepting"], "send.answer", map[string]any{"outcome": "refused", "reason": "unclaimed"})))
		admissions.malformed("delivered-with-no-holder", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.answer.holder", recDelete)))
		admissions.malformed("holder-with-no-count", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.answer.holder.holder_epoch", recDelete)))
		admissions.malformed("holder-with-no-generation", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.answer.holder.holder_generation", recDelete)))
		admissions.malformed("holder-of-generation-0", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.answer.holder.holder_generation", 0)))
		admissions.malformed("holder-count-below-its-generations-range", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.answer.holder.holder_epoch", leasetest.Count(3, 0)-1)))
		admissions.malformed("holder-count-above-its-generations-range", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.answer.holder.holder_epoch", leasetest.Count(4, 0))))
		admissions.malformed("too-large-with-a-holder", formKeys["refusal-too-large"], string(recSet(t, forms["refusal-too-large"], "send.answer.holder", map[string]any{"session": recSession, "process": "", "holder_state": "stopped"})))
		admissions.malformed("converted-canonical-record", formKeys["canonical-accepting-with-answer"], string(recSet(t, forms["canonical-accepting-with-answer"], "send.converted", true)))
		admissions.malformed("not-converted-with-no-answer", formKeys["legacy-forward-open"], string(recSet(t, forms["legacy-forward-open"], "send.converted", false)))
		admissions.malformed("open-action-with-an-answer", formKeys["converted-to-canonical"], string(recSet(t, forms["converted-to-canonical"], "send.converted", false)))
		admissions.malformed("keep-deadline-on-a-retirement", formKeys["legacy-keep-retired"], string(recSet(t, forms["legacy-keep-retired"], "send.retired_to.keep_until", rolelease.FormatFixedTime(recAt(72*time.Hour)))))
		admissions.malformed("keep-deadline-on-an-import-anchor", formKeys["imported-read-unknown"], string(recSet(t, importedValue, "send.import_anchor.keep_until", rolelease.FormatFixedTime(recAt(72*time.Hour)))))
		admissions.malformed("import-anchor-without-its-fence", formKeys["imported-read-unknown"], string(recSet(t, importedValue, "send.import_anchor.fence", recDelete)))
		admissions.malformed("import-anchor-with-a-fence-at-0", formKeys["imported-read-unknown"], string(recSet(t, importedValue, "send.import_anchor.fence.sequence", 0)))
		admissions.malformed("keep-deadline-in-seconds", formKeys["legacy-keep-bound-copy"], string(recSet(t, forms["legacy-keep-bound-copy"], "send.copy.keep_until", "2026-12-27T17:33:01Z")))
		admissions.malformed("imported-record-under-its-ids-control-key", rolelease.AdmissionKey(3, rolelease.ControlKeyHash("pub-imported-read-unknown")), string(importedValue))
		admissions.malformed("no-notice-source-on-a-stored-record", storedKey, string(recSet(t, storedValue, "send.notice_source", recDelete)))
		admissions.malformed("notice-source-with-no-event-id", storedKey, string(recSet(t, storedValue, "send.notice_source.event_id", recDelete)))
		admissions.malformed("notice-source-with-an-empty-session", storedKey, string(recSet(t, storedValue, "send.notice_source.source_session", "")))
		admissions.malformed("notice-source-with-no-naming", storedKey, string(recSet(t, storedValue, "send.notice_source.naming", recDelete)))
		admissions.malformed("a-dispatch-message-named-by-its-first-line", storedKey, string(recSet(t, storedValue, "send.notice_source.source", "dispatch")))
		admissions.malformed("a-first-line-of-two-lines", storedKey, string(recSet(t, storedValue, "send.notice_source.naming.summary", "one\ntwo")))
		admissions.malformed("a-summary-beside-a-post", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.notice_source.naming.summary", "quoted")))
		admissions.malformed("a-post-on-two-owners", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.notice_source.naming.issue_key", "INFRA-1")))
		admissions.malformed("an-original-that-is-the-copy", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.copy", map[string]any{"stream_id": recStream, "sequence": 88, "stored_at": rolelease.FormatFixedTime(recAt(time.Second))})))
		admissions.malformed("a-stored-record-whose-decision-is-complete", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.decision.owed", recDelete)))
		admissions.malformed("an-expiry-with-no-read-state", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.decision.read_state", recDelete)))
		admissions.malformed("an-expiry-with-a-losss-evidence", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.decision.evidence", map[string]any{"stream_id": recStream, "sequence": 41, "stored_at": rolelease.FormatFixedTime(recAt(time.Minute))})))
		admissions.malformed("a-decision-with-a-short-nonce", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.decision.nonce", "0f1e")))
		admissions.malformed("a-decision-of-an-unknown-reason", formKeys["refusal-settled"], string(recSet(t, forms["refusal-settled"], "send.decision.reason", "late")))
		admissions.malformed("a-refusal-with-a-read-state", formKeys["refusal-settled"], string(recSet(t, forms["refusal-settled"], "send.decision.read_state", "unknown")))
		admissions.malformed("a-refusal-with-no-facts", formKeys["refusal-settled"], string(recSet(t, forms["refusal-settled"], "send.decision.refusal", recDelete)))
		admissions.malformed("a-refusal-with-a-holder-and-no-reason", formKeys["refusal-settled"], string(recSet(t, forms["refusal-settled"], "send.decision.refusal.reason", recDelete)))
		admissions.malformed("a-refusal-with-a-pair-and-no-holder", formKeys["refusal-settled"], string(recSet(t, forms["refusal-settled"], "send.decision.refusal.holder", recDelete)))
		admissions.malformed("a-loss-on-a-settled-record", formKeys["refusal-settled"], string(recSet(t, recSet(t, recSet(t, forms["refusal-settled"], "send.decision.reason", "lost"), "send.decision.read_state", "unknown"), "send.decision.refusal", recDelete)))
		lossKey, loss := formKeys["loss-owed-after-its-marker"], forms["loss-owed-after-its-marker"]
		admissions.malformed("an-expiry-on-an-ended-record", lossKey, string(recSet(t, recSet(t, recSet(t, loss, "send.decision.reason", "expired"), "send.decision.origin", recDelete), "send.decision.evidence", recDelete)))
		admissions.malformed("an-ended-record-with-no-decision", lossKey, string(recSet(t, loss, "send.decision", recDelete)))
		admissions.malformed("a-loss-with-no-origin", lossKey, string(recSet(t, loss, "send.decision.origin", recDelete)))
		admissions.malformed("a-loss-of-an-unknown-origin", lossKey, string(recSet(t, loss, "send.decision.origin", "purge")))
		admissions.malformed("an-old-record-loss-with-an-original", lossKey, string(recSet(t, loss, "send.decision.origin", "old_record")))
		admissions.malformed("an-expiry-with-a-loss-origin", formKeys["expiry-owed-on-its-marker"], string(recSet(t, forms["expiry-owed-on-its-marker"], "send.decision.origin", "recovery")))
		joinedKey, joined := formKeys["bound-to-an-owner"], forms["bound-to-an-owner"]
		coordinate := map[string]any{"stream_id": recStream, "sequence": 88, "stored_at": rolelease.FormatFixedTime(recAt(time.Second))}
		admissions.malformed("a-bound-record-with-no-binding", joinedKey, string(recSet(t, joined, "send.binding", recDelete)))
		admissions.malformed("a-bound-record-with-no-first-answer", joinedKey, string(recSet(t, joined, "send.answered_at", recDelete)))
		admissions.malformed("a-bound-record-with-a-copy", joinedKey, string(recSet(t, joined, "send.copy", coordinate)))
		admissions.malformed("a-bound-record-with-an-original", joinedKey, string(recSet(t, joined, "send.original", coordinate)))
		admissions.malformed("a-bound-record-with-a-message", joinedKey, string(recSet(t, joined, "send.message", admissionEnvelope)))
		admissions.malformed("a-bound-record-with-an-answer", joinedKey, string(recSet(t, joined, "send.answer", map[string]any{"outcome": "stored"})))
		admissions.malformed("a-bound-record-with-a-read-state", joinedKey, string(recSet(t, joined, "send.read_state", "unknown")))
		admissions.malformed("a-bound-record-with-a-wake", joinedKey, string(recSet(t, recSet(t, joined, "send.wake_pending", true), "send.wake_id", recWakeID)))
		admissions.malformed("a-bound-record-with-a-decision", joinedKey, string(recSet(t, joined, "send.decision", map[string]any{"reason": "expired", "nonce": leaseNonce, "read_state": "unread", "owed": true})))
		admissions.malformed("a-bound-record-with-a-notice-source", joinedKey, string(recSet(t, joined, "send.notice_source", map[string]any{"event_id": "e-1", "source": "dispatch", "naming": map[string]any{"form": "dispatch_event"}})))
		admissions.malformed("a-bound-record-with-a-stage", joinedKey, string(recSet(t, joined, "send.staged_by", recActivation)))
		admissions.malformed("a-bound-record-with-an-import-anchor", rolelease.AdmissionKey(3, rolelease.ImportedKeyHash("pub-bound-to-an-owner")), string(recSet(t, recSet(t, recSet(t, joined, "send.caller", recDelete), "send.import_anchor", coordinate), "send.import_anchor.fence", map[string]any{"stream_id": recOtherStream, "sequence": 57})))
		admissions.malformed("a-binding-with-no-group", joinedKey, string(recSet(t, joined, "send.binding.group_id", recDelete)))
		admissions.malformed("a-binding-with-a-short-owner", joinedKey, string(recSet(t, joined, "send.binding.owner", "c0ffee00")))
		admissions.malformed("a-binding-with-no-target", joinedKey, string(recSet(t, joined, "send.binding.target", recDelete)))
		admissions.malformed("a-binding-with-no-deadline", joinedKey, string(recSet(t, joined, "send.binding.deadline", recDelete)))
		admissions.malformed("a-binding-on-a-stored-record", storedKey, string(recSet(t, storedValue, "send.binding", map[string]any{"group_id": recIDHash, "target": coordinate, "deadline": rolelease.FormatFixedTime(recAt(22 * time.Hour))})))
		admissions.malformed("a-rebuilt-record-with-a-first-answer", formKeys["rebuilt-by-a-recovery"], string(recSet(t, forms["rebuilt-by-a-recovery"], "send.answered_at", rolelease.FormatFixedTime(recAt(time.Hour)))))
		admissions.malformed("a-rebuilt-record-that-is-accepting", formKeys["canonical-accepting"], string(recSet(t, forms["canonical-accepting"], "send.rebuilt", true)))
		admissions.malformed("both-kinds", storedKey, strings.Replace(string(storedValue), `}}`, `},"control":`+strings.TrimSuffix(strings.TrimPrefix(string(controlValue), `{"control":`), `}`)+`}`, 1))
		admissions.malformed("control-without-id", controlKey, string(recSet(t, controlValue, "control.id", recDelete)))
		admissions.malformed("control-of-another-id", controlKey, string(recSet(t, controlValue, "control.id", "ctl-other")))
		admissions.malformed("control-with-origin-subject", controlKey, string(recSet(t, controlValue, "control.origin_subject", recDirectOrigin)))
		admissions.malformed("control-under-its-ids-imported-key", rolelease.AdmissionKey(3, rolelease.ImportedKeyHash(started.ID)), string(controlValue))
		admissions.malformed("started-without-executor", controlKey, string(recSet(t, controlValue, "control.started_by", recDelete)))
		admissions.malformed("executor-without-start-claim", controlKey, string(recSet(t, recSet(t, recSet(t, controlValue, "control.state", "dispatched"), "control.started_at", recDelete), "control.started_by", map[string]any{"kind": "listener", "identity": "listener-17", "process": "proc-17"})))
		admissions.malformed("executor-of-no-caller-kind", controlKey, string(recSet(t, controlValue, "control.started_by.kind", "robot")))
		admissions.malformed("executor-without-process", controlKey, string(recSet(t, controlValue, "control.started_by.process", recDelete)))
		admissions.malformed("executor-with-an-empty-process", controlKey, string(recSet(t, controlValue, "control.started_by.process", "")))
		admissions.malformed("listener-executor-with-a-session", controlKey, string(recSet(t, controlValue, "control.started_by.session", recSession)))
		admissions.malformed("executor-connection-in-place-of-identity", controlKey, string(recSet(t, controlValue, "control.executor", "conn-17")))
		admissions.malformed("done-without-start", controlKey, string(recSet(t, recSet(t, controlValue, "control.state", "done"), "control.started_at", recDelete)))
		admissions.malformed("never-executed-with-start", controlKey, string(recSet(t, recSet(t, controlValue, "control.state", "never_executed"), "control.closed_by", recActivation)))
		admissions.malformed("scope-out-of-order", controlKey, string(recSet(t, controlValue, "control.scope", []any{"LEGION", "INFRA"})))
		admissions.malformed("short-command-digest", controlKey, string(recSet(t, controlValue, "control.command_digest", recDigest[:63])))
		storedHash := rolelease.SendKeyHash(*storedSend().Caller, storedSend().PublicationID)
		admissions.malformed("key-id-hash-uppercase", rolelease.AdmissionKey(3, strings.ToUpper(storedHash)), string(storedValue))
		admissions.malformed("key-without-generation", "adm."+storedHash, string(storedValue))
		admissions.malformed("empty", storedKey, "")
		recCheckVectors(t, admissions, func(key string, value []byte) ([]byte, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeAdmissionRecord(key, record)
		})

		moves := recVectors{Kind: rolelease.KindMoveDecision}
		for _, name := range slices.Sorted(maps.Keys(decisions)) {
			data, err := rolelease.EncodeMoveDecision(stageKey, decisions[name])
			moves.valid(name, stageKey, data, err)
		}
		noOutcome := recSet(t, storedDecision, "stored", recDelete)
		moves.malformed("no-outcome", stageKey, string(noOutcome))
		moves.malformed("mixed-outcomes", stageKey, string(recSet(t, storedDecision, "canonical", "ordinary")))
		moves.malformed("canonical-of-no-delivery-mode", stageKey, string(recSet(t, noOutcome, "canonical", "require_running")))
		moves.malformed("canonical-without-mode", stageKey, string(recSet(t, noOutcome, "canonical", "")))
		moves.malformed("convert-selects-at-decision", stageKey, string(recSet(t, noOutcome, "convert", map[string]any{"outcome": "delivered", "holder": map[string]any{"session": recSession, "process": "proc-1", "holder_state": "live"}})))
		moves.malformed("keep-deadline-in-seconds", stageKey, string(recSet(t, storedDecision, "stored.keep_until", "2026-12-27T17:33:01Z")))
		moves.malformed("close-of-another-state", stageKey, string(recSet(t, noOutcome, "close", "done")))
		moves.malformed("with-no-action", stageKey, string(recSet(t, storedDecision, "digest", recDelete)))
		moves.malformed("close-with-no-control", stageKey, string(recSet(t, recSet(t, noOutcome, "digest", recDelete), "close", "never_executed")))
		moves.malformed("duplicate-without-a-copy", stageKey, string(recSet(t, recSet(t, noOutcome, "lost", true), "duplicate_at", rolelease.FormatFixedTime(recNow))))
		moves.malformed("superseded-close", stageKey, string(recSet(t, recSet(t, noOutcome, "close", "never_executed"), "supersedes", recOtherMove)))
		moves.malformed("under-its-actions-key", key, string(storedDecision))
		moves.malformed("key-without-its-action", "kdec.3."+recRole, string(storedDecision))
		moves.malformed("empty", stageKey, "")
		recCheckVectors(t, moves, func(key string, value []byte) ([]byte, error) {
			decision, err := rolelease.DecodeMoveDecision(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeMoveDecision(key, decision)
		})

		indexKey := rolelease.IndexKey(3, recRole, recProject, 88)
		indexValue, err := rolelease.EncodeIndexEntry(indexKey, rolelease.IndexEntry{Admission: key})
		indexes := recVectors{Kind: rolelease.KindIndex}
		indexes.valid("project-role", indexKey, indexValue, err)
		bareKey := rolelease.IndexKey(rolelease.MaxGeneration, "legion-infra-reviewer", "_", rolelease.MaxCounter)
		bareValue, err := rolelease.EncodeIndexEntry(bareKey, rolelease.IndexEntry{Admission: rolelease.AdmissionKey(rolelease.MaxGeneration, recIDHash)})
		indexes.valid("bare-role-largest", bareKey, bareValue, err)
		indexes.malformed("admission-of-another-generation", indexKey, string(recSet(t, indexValue, "admission", rolelease.AdmissionKey(4, recIDHash))))
		indexes.malformed("no-admission-key", indexKey, string(recSet(t, indexValue, "admission", "lease.3.INFRA.reviewer")))
		indexes.malformed("no-admission", indexKey, `{}`)
		indexes.malformed("sequence-zero", "seq.3.INFRA.reviewer.INFRA.0", string(indexValue))
		indexes.malformed("lowercase-project", "seq.3.INFRA.reviewer.infra.88", string(indexValue))
		indexes.malformed("unknown-member", indexKey, string(recSet(t, indexValue, "sequence", 88)))
		indexes.malformed("empty", indexKey, "")
		recCheckVectors(t, indexes, func(key string, value []byte) ([]byte, error) {
			entry, err := rolelease.DecodeIndexEntry(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeIndexEntry(key, entry)
		})

		forwardKey := rolelease.ForwardKey(3)
		forwards := recVectors{Kind: rolelease.KindForward}
		for _, named := range []struct {
			name   string
			record rolelease.ForwardRecord
		}{
			{"empty-creation", rolelease.ForwardRecord{Generation: 3, Barrier: recNow}},
			{"unswitched", rolelease.ForwardRecord{Generation: 3, Barrier: recNow, Evidence: "deploy-record-7", Outstanding: 4}},
			{"switched", rolelease.ForwardRecord{Generation: 3, Barrier: recNow, Evidence: "deploy-record-7", SwitchedAt: recAt(rolelease.ForwardSwitchWait)}},
		} {
			data, err := rolelease.EncodeForwardRecord(forwardKey, named.record)
			forwards.valid(named.name, forwardKey, data, err)
		}
		switched := []byte(forwards.Valid[2].Value)
		forwards.malformed("switched-without-evidence", forwardKey, string(recSet(t, switched, "evidence", recDelete)))
		forwards.malformed("switched-with-outstanding", forwardKey, string(recSet(t, switched, "outstanding", 1)))
		forwards.malformed("switched-before-72-hours", forwardKey, string(recSet(t, switched, "switched_at", rolelease.FormatFixedTime(recAt(71*time.Hour)))))
		forwards.malformed("generation-of-another-key", rolelease.ForwardKey(4), string(switched))
		forwards.malformed("no-barrier", forwardKey, string(recSet(t, switched, "barrier", recDelete)))
		forwards.malformed("no-outstanding-count", forwardKey, string(recSet(t, switched, "outstanding", recDelete)))
		forwards.malformed("outstanding-above-2^53-1", forwardKey, string(recSet(t, recSet(t, switched, "switched_at", recDelete), "outstanding", 9007199254740992)))
		forwards.malformed("key-with-two-tokens", "fwd.3.4", string(switched))
		forwards.malformed("empty", forwardKey, "")
		recCheckVectors(t, forwards, func(key string, value []byte) ([]byte, error) {
			record, err := rolelease.DecodeForwardRecord(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeForwardRecord(key, record)
		})

		bindings := recVectors{Kind: rolelease.KindFenceBinding}
		boundCopy := &rolelease.StoredCopy{StreamID: recStream, Sequence: 77, StoredAt: recNow, KeepUntil: recAt(72 * time.Hour)}
		largestBinding := rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{
			Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped,
			Holder: &rolelease.HolderSnapshot{Session: strings.Repeat("s", native.NativeSessionIDMaxBytes), Process: strings.Repeat(`"`, native.PresenceClientInstanceIDMaxBytes), State: rolelease.HolderUnresponsive},
		}}
		for _, named := range []struct {
			name    string
			binding rolelease.FenceBinding
		}{
			{"repeat", rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRepeat, Copy: boundCopy}},
			{"foreign-duplicate", rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingForeignDuplicate, Copy: boundCopy}},
			{"refused-unclaimed", rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}}},
			{"refused-holder-lapsed", rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonHolderLapsed, Holder: recHolder()}}},
			{"refused-with-no-holder", rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped}}},
			{"refused-too-large", rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonTooLarge}}},
			{"largest", largestBinding},
		} {
			data, err := rolelease.EncodeFenceBinding(named.binding)
			bindings.valid(named.name, "", data, err)
		}
		if got := len(bindings.Valid[len(bindings.Valid)-1].Value); got != rolelease.FenceBindingMaxBytes {
			t.Errorf("the longest binding is %d bytes, and FenceBindingMaxBytes is %d", got, rolelease.FenceBindingMaxBytes)
		}
		lapsed := []byte(bindings.Valid[3].Value)
		repeat := []byte(bindings.Valid[0].Value)
		bindings.malformed("no-digest", "", string(recSet(t, repeat, "digest", recDelete)))
		bindings.malformed("unknown-kind", "", string(recSet(t, repeat, "kind", "duplicate")))
		bindings.malformed("repeat-without-copy", "", string(recSet(t, repeat, "copy", recDelete)))
		bindings.malformed("copy-without-keep-deadline", "", string(recSet(t, repeat, "copy.keep_until", recDelete)))
		bindings.malformed("holder-lapsed-without-holder", "", string(recSet(t, lapsed, "answer.holder", recDelete)))
		bindings.malformed("holder-with-an-epoch-pair", "", string(recSet(t, recSet(t, lapsed, "answer.holder.holder_generation", 3), "answer.holder.holder_epoch", 7)))
		bindings.malformed("refusal-without-reason", "", string(recSet(t, lapsed, "answer.reason", recDelete)))
		bindings.malformed("refused-lost", "", string(recSet(t, recSet(t, lapsed, "answer.reason", "lost"), "answer.holder", recDelete)))
		bindings.malformed("refused-with-copy", "", string(recSet(t, lapsed, "copy", map[string]any{"stream_id": recStream, "sequence": 1, "stored_at": rolelease.FormatFixedTime(recNow), "keep_until": rolelease.FormatFixedTime(recNow)})))
		bindings.malformed("empty", "", "")
		recCheckVectors(t, bindings, func(_ string, value []byte) ([]byte, error) {
			binding, err := rolelease.DecodeFenceBinding(value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeFenceBinding(binding)
		})

		turns := recVectors{Kind: rolelease.KindRoleTurn}
		for _, named := range []struct {
			name string
			turn rolelease.RoleTurn
		}{
			{"turn", rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a/executor", Duration: 1500 * time.Millisecond}},
			{"release", rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a/executor", Releases: 41}},
			{"fence", rolelease.FenceTurn(rolelease.FenceMove, recActivation)},
			{"commit", rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recActivation}},
			{"commit-of-a-recovery", rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 5}},
			{"unknown", rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: rolelease.MaxGeneration}},
			{"fence-of-a-recovery", rolelease.FenceTurn(rolelease.FenceRecovery, recActivation)},
		} {
			data, err := rolelease.EncodeRoleTurn(named.turn)
			turns.valid(named.name, "", data, err)
		}
		turn := []byte(turns.Valid[0].Value)
		turns.malformed("turn-without-duration", "", string(recSet(t, turn, "duration_ms", recDelete)))
		turns.malformed("turn-of-zero-duration", "", string(recSet(t, turn, "duration_ms", 0)))
		turns.malformed("turn-without-writer", "", string(recSet(t, turn, "writer", recDelete)))
		turns.malformed("turn-naming-a-release", "", string(recSet(t, turn, "releases", 3)))
		turns.malformed("release-without-turn", "", string(recSet(t, []byte(turns.Valid[1].Value), "releases", recDelete)))
		turns.malformed("fence-without-writer", "", string(recSet(t, []byte(turns.Valid[2].Value), "writer", recDelete)))
		turns.malformed("fence-of-another-writer", "", string(recSet(t, []byte(turns.Valid[2].Value), "writer", "listener-a/executor")))
		turns.malformed("commit-with-writer", "", string(recSet(t, []byte(turns.Valid[3].Value), "writer", string(rolelease.FenceMove))))
		turns.malformed("fence-of-a-generation", "", string(recSet(t, recSet(t, []byte(turns.Valid[2].Value), "activation_id", recDelete), "generation", 5)))
		turns.malformed("turn-of-a-generation", "", string(recSet(t, turn, "generation", 5)))
		turns.malformed("release-of-a-generation", "", string(recSet(t, []byte(turns.Valid[1].Value), "generation", 5)))
		turns.malformed("commit-of-nothing", "", `{"kind":"commit"}`)
		turns.malformed("commit-of-an-activation-and-a-recovery", "", string(recSet(t, []byte(turns.Valid[3].Value), "generation", 5)))
		turns.malformed("unknown-with-no-generation", "", `{"kind":"unknown"}`)
		turns.malformed("unknown-of-an-activation", "", string(recSet(t, []byte(turns.Valid[5].Value), "activation_id", recActivation)))
		turns.malformed("unknown-with-writer", "", string(recSet(t, []byte(turns.Valid[5].Value), "writer", "x")))
		turns.malformed("unknown-of-generation-0", "", `{"kind":"unknown","generation":0}`)
		turns.malformed("unknown-above-the-generation-bound", "", `{"kind":"unknown","generation":67108864}`)
		turns.malformed("unknown-member", "", string(recSet(t, []byte(turns.Valid[5].Value), "role", recRole)))
		turns.malformed("unknown-kind", "", string(recSet(t, turn, "kind", "lease")))
		turns.malformed("empty", "", "")
		recCheckVectors(t, turns, func(_ string, value []byte) ([]byte, error) {
			turn, err := rolelease.DecodeRoleTurn(value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeRoleTurn(turn)
		})
	})
}

type answerDecision func(rolelease.SendSituation) (rolelease.RoleSendAnswer, error)

func TestRoleSendAnswerDecisionIsStrict(t *testing.T) {
	want := func(d answerDecision, s rolelease.SendSituation, answer rolelease.RoleSendAnswer) error {
		got, err := d(s)
		if err != nil || !reflect.DeepEqual(got, answer) {
			return fmt.Errorf("%+v answers %+v, %v; want %+v", s, got, err, answer)
		}
		return nil
	}
	unavailable := func(reason rolelease.UnavailableReason, retry uint64) rolelease.RoleSendAnswer {
		return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeUnavailable, Reason: string(reason), RetryAfterMS: retry}
	}
	holder := recHolder()

	rows := []recRow[answerDecision]{
		{"delivered", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionDelivered, Holder: holder}, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: holder})
		}},
		{"stored", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionStored}, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeStored})
		}},
		{"refused", func(d answerDecision) error {
			for _, reason := range []rolelease.RefusalReason{rolelease.ReasonSessionStopped, rolelease.ReasonUnclaimed, rolelease.ReasonHolderLapsed, rolelease.ReasonLost, rolelease.ReasonSenderMismatch, rolelease.ReasonForbiddenCaller, rolelease.ReasonForbiddenMode, rolelease.ReasonNoSourceSession} {
				s := rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: reason}
				if reason == rolelease.ReasonSessionStopped || reason == rolelease.ReasonHolderLapsed {
					s.Holder = holder
				}
				if err := want(d, s, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(reason), Holder: s.Holder}); err != nil {
					return err
				}
			}
			return nil
		}},
		{"sender-rate-limited", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionRateLimited, WaitMS: 2500, LegacyRoleRoute: true}, unavailable(rolelease.UnavailableRateLimited, 2500))
		}},
		{"role-move-failed", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionMoveFailed, WaitMS: 60000}, unavailable(rolelease.UnavailableMoveFailed, 60000))
		}},
		{"mailbox-full", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionMailboxFull}, unavailable(rolelease.UnavailableMailboxFull, rolelease.PendingRetryAfterMS))
		}},
		{"lease-store-full", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionLeaseStoreFull}, unavailable(rolelease.UnavailableLeaseStoreFull, rolelease.PendingRetryAfterMS))
		}},
		{"full-store-on-legacy-route", func(d answerDecision) error {
			for _, condition := range []rolelease.SendCondition{rolelease.ConditionMailboxFull, rolelease.ConditionLeaseStoreFull} {
				if err := want(d, rolelease.SendSituation{Condition: condition, LegacyRoleRoute: true}, unavailable("", rolelease.PendingRetryAfterMS)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"pending-write-or-open-record", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionPending}, unavailable("", rolelease.PendingRetryAfterMS))
		}},
		{"other-unavailable", func(d answerDecision) error {
			return want(d, rolelease.SendSituation{Condition: rolelease.ConditionUnavailable, WaitMS: 60000}, unavailable("", 60000))
		}},
		{"invalid-situations", func(d answerDecision) error {
			for name, s := range map[string]rolelease.SendSituation{
				"delivered without its holder":    {Condition: rolelease.ConditionDelivered},
				"stored with a reason":            {Condition: rolelease.ConditionStored, Reason: rolelease.ReasonUnclaimed},
				"refused without a reason":        {Condition: rolelease.ConditionRefused},
				"unclaimed naming a holder":       {Condition: rolelease.ConditionRefused, Reason: rolelease.ReasonUnclaimed, Holder: holder},
				"holder_lapsed without a holder":  {Condition: rolelease.ConditionRefused, Reason: rolelease.ReasonHolderLapsed},
				"an unknown reason":               {Condition: rolelease.ConditionRefused, Reason: "full"},
				"a rate limit with no wait":       {Condition: rolelease.ConditionRateLimited},
				"a full store with a wait":        {Condition: rolelease.ConditionMailboxFull, WaitMS: 5},
				"a retry after with stored":       {Condition: rolelease.ConditionStored, WaitMS: 1000},
				"a pending write naming a holder": {Condition: rolelease.ConditionPending, Holder: holder},
				"an unknown condition":            {Condition: "throttled"},
			} {
				if _, err := d(s); !errors.Is(err, rolelease.ErrInvalidSendSituation) {
					return fmt.Errorf("%s answers %v, want ErrInvalidSendSituation", name, err)
				}
			}
			return nil
		}},
	}
	faults := []recFault[answerDecision]{
		{"role-move-failed-with-another-outcome", "role-move-failed", func(s rolelease.SendSituation) (rolelease.RoleSendAnswer, error) {
			answer, err := rolelease.DecideRoleSendAnswer(s)
			if answer.Reason == string(rolelease.UnavailableMoveFailed) {
				answer.Outcome = rolelease.OutcomeRefused
			}
			return answer, err
		}},
		{"never-mailbox-full", "mailbox-full", func(s rolelease.SendSituation) (rolelease.RoleSendAnswer, error) {
			answer, err := rolelease.DecideRoleSendAnswer(s)
			if answer.Reason == string(rolelease.UnavailableMailboxFull) {
				answer.Reason = ""
			}
			return answer, err
		}},
		{"full-store-reason-on-legacy-route", "full-store-on-legacy-route", func(s rolelease.SendSituation) (rolelease.RoleSendAnswer, error) {
			s.LegacyRoleRoute = false
			return rolelease.DecideRoleSendAnswer(s)
		}},
	}
	recRunRows(t, answerDecision(rolelease.DecideRoleSendAnswer), rows, faults)
}

type admissionKeys struct {
	caller   func(rolelease.SendingCaller, string) string
	imported func(native.PublicationID) string
	control  func(native.PublicationID) string
}

var realAdmissionKeys = admissionKeys{caller: rolelease.SendKeyHash, imported: rolelease.ImportedKeyHashOf, control: rolelease.ControlKeyHashOf}

const admCallerKeyBytes = "0000000000000018656e766f792d726f6c652d63616c6c65722d6b65792d7631000000000000000773657373696f6e00000000000000076167656e742d31000000000000000c7365735f303273656e6465720100000000000000057075622d31"

func admissionKeyFailures(keys admissionKeys) []string {
	session := rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender, Process: "proc-9", Projects: []string{recProject}}
	restarted, other := session, session
	restarted.Process, other.Session = "proc-10", "ses_03other"
	listener := rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: "listener-1", Process: "proc-77", Projects: []string{recProject}}
	dispatch := rolelease.VerifiedCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch", Projects: []string{recProject}}
	dispatchSession := dispatch
	dispatchSession.Session = "ses_04dispatch"
	operator := rolelease.VerifiedCaller{Kind: rolelease.CallerOperator, Identity: "operator-1", Projects: []string{recProject}}
	preimage, _ := hex.DecodeString(admCallerKeyBytes)
	callerKey := func(sender rolelease.VerifiedSender) string {
		caller, _, _ := rolelease.SendingCallerOf(sender)
		return keys.caller(rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session}, "pub-1")
	}
	vectors := []struct {
		name, got, want string
	}{
		{"direct-session", callerKey(rolelease.VerifiedSender{Caller: session}), "6370433315e3d887595f0515c0aec1c5729387912ef41337ea7dedaaa83a3f47"},
		{"delegated-session", callerKey(rolelease.VerifiedSender{Caller: listener, Delegated: &restarted}), "6370433315e3d887595f0515c0aec1c5729387912ef41337ea7dedaaa83a3f47"},
		{"restarted-session", callerKey(rolelease.VerifiedSender{Caller: restarted}), "6370433315e3d887595f0515c0aec1c5729387912ef41337ea7dedaaa83a3f47"},
		{"other-session", callerKey(rolelease.VerifiedSender{Caller: other}), "4f2e47f9a58ba073773950d2b0af5724fa34a1b5aa9e5b79c558a13427d5704b"},
		{"dispatch", callerKey(rolelease.VerifiedSender{Caller: dispatch}), "db9f486f7855af865a3f0fcb7cdc2449fab7036d3e13bb54ec71664813477839"},
		{"dispatch-with-a-session", callerKey(rolelease.VerifiedSender{Caller: dispatchSession}), "db9f486f7855af865a3f0fcb7cdc2449fab7036d3e13bb54ec71664813477839"},
		{"operator", callerKey(rolelease.VerifiedSender{Caller: operator}), "ae204fa6c21f795927b99067162196cc38cb35c1539c98d88b83a9031d1276c1"},
		{"imported-message-id", keys.imported(native.MsgIDPublicationID("pub-1")), "1a4d9352f1f53bb95793c685754f1da05f0d0209d9a469263f4338a1f41cdab3"},
		{"imported-position", keys.imported(native.PositionPublicationID(recStream, 12)), "4608e4bd7e8383f5276249b9e9da46d8dafb5b8b337b6ad474e0234f3a3be3ac"},
		{"imported-caller-key-bytes", keys.imported(native.MsgIDPublicationID(string(preimage))), "3ede179f0eff21a0835926fe55830082577689ee93dc1349ae2579b4e18948ee"},
		{"control-message-id", keys.control(native.MsgIDPublicationID("pub-1")), "372bee982703110770424345426a875a1880be3ab29c345215e427ba8c4c2b7f"},
	}
	var failed []string
	got := map[string]string{}
	for _, v := range vectors {
		got[v.name] = v.got
		if v.got != v.want {
			failed = append(failed, "adm: key vector "+v.name+" bytes differ")
		}
	}
	for _, pair := range [][2]string{
		{"imported-caller-key-bytes", "direct-session"},
		{"imported-message-id", "direct-session"},
		{"imported-message-id", "dispatch"},
		{"imported-message-id", "operator"},
		{"control-message-id", "imported-message-id"},
		{"control-message-id", "direct-session"},
	} {
		if got[pair[0]] == got[pair[1]] {
			failed = append(failed, "adm: key vector "+pair[0]+" equals "+pair[1])
		}
	}
	return failed
}

func admissionKeyFaults() []struct {
	name, row string
	keys      admissionKeys
} {
	sum := func(parts ...[]byte) string {
		h := sha256.Sum256(slices.Concat(parts...))
		return hex.EncodeToString(h[:])
	}
	prefixed := func(s string) []byte {
		return append(binary.BigEndian.AppendUint64(nil, uint64(len(s))), s...)
	}
	withCaller := func(caller func(rolelease.SendingCaller, string) string) admissionKeys {
		keys := realAdmissionKeys
		keys.caller = caller
		return keys
	}
	withImported := func(imported func(native.PublicationID) string) admissionKeys {
		keys := realAdmissionKeys
		keys.imported = imported
		return keys
	}
	session := func(c rolelease.SendingCaller) string {
		if c.Kind == rolelease.CallerSession {
			return c.Session
		}
		return ""
	}
	controlUnderImported := realAdmissionKeys
	controlUnderImported.control = rolelease.ImportedKeyHashOf
	return []struct {
		name, row string
		keys      admissionKeys
	}{
		{"encode-the-caller-key-without-its-own-tag", "adm: key vector direct-session bytes differ", withCaller(func(c rolelease.SendingCaller, pub string) string {
			return sum(prefixed(string(c.Kind)), prefixed(c.Identity), prefixed(session(c)), []byte{byte(native.PublicationIDKindMsgID)}, prefixed(pub))
		})},
		{"encode-the-caller-key-without-length-prefixes", "adm: key vector direct-session bytes differ", withCaller(func(c rolelease.SendingCaller, pub string) string {
			return sum([]byte("envoy-role-caller-key-v1"+string(c.Kind)+c.Identity+session(c)), []byte{byte(native.PublicationIDKindMsgID)}, []byte(pub))
		})},
		{"hash-the-id-alone-key-as-the-plain-sha-256-of-the-id", "adm: key vector imported-caller-key-bytes equals direct-session", withImported(func(id native.PublicationID) string {
			return sum([]byte(id.Text))
		})},
		{"hash-the-id-alone-key-without-its-own-tag", "adm: key vector imported-message-id bytes differ", withImported(func(id native.PublicationID) string {
			return sum([]byte{byte(id.Kind)}, prefixed(id.Text))
		})},
		{"key-control-records-under-the-id-alone-tag", "adm: key vector control-message-id equals imported-message-id", controlUnderImported},
	}
}

func admissionDecodeFaults() []struct {
	name, row string
	decode    valueDecoder
} {
	edited := func(edit func(send, control map[string]any)) valueDecoder {
		return func(key string, value []byte) (rolelease.Record, error) {
			var doc map[string]any
			if info, err := rolelease.ParseKey(key); err == nil && info.Kind == rolelease.KindAdmission && json.Unmarshal(value, &doc) == nil {
				send, _ := doc["send"].(map[string]any)
				control, _ := doc["control"].(map[string]any)
				edit(send, control)
				value, _ = json.Marshal(doc, json.Deterministic(true))
			}
			return rolelease.DecodeValue(key, value)
		}
	}
	return []struct {
		name, row string
		decode    valueDecoder
	}{
		{"accept-a-send-record-whose-caller-and-publication-id-give-another-key", "adm: caller-of-another-session refuses", func(key string, value []byte) (rolelease.Record, error) {
			var doc struct {
				Send *struct {
					PublicationID string `json:"publication_id"`
					Caller        *struct {
						Kind     rolelease.CallerKind `json:"kind"`
						Identity string               `json:"identity"`
						Session  string               `json:"session"`
					} `json:"caller"`
				} `json:"send"`
			}
			info, err := rolelease.ParseKey(key)
			if err == nil && info.Kind == rolelease.KindAdmission && json.Unmarshal(value, &doc) == nil && doc.Send != nil && doc.Send.Caller != nil {
				caller := rolelease.SendingCaller{Kind: doc.Send.Caller.Kind, Identity: doc.Send.Caller.Identity, Session: doc.Send.Caller.Session}
				key = rolelease.AdmissionKey(info.Generation, rolelease.SendKeyHash(caller, doc.Send.PublicationID))
			}
			return rolelease.DecodeValue(key, value)
		}},
		{"accept-a-send-record-without-origin-subject", "adm: no-origin-subject refuses", edited(func(send, _ map[string]any) {
			if send != nil && send["origin_subject"] == nil {
				send["origin_subject"] = recDirectOrigin
			}
		})},
		{"accept-a-control-record-with-origin-subject", "adm: control-with-origin-subject refuses", edited(func(_, control map[string]any) {
			delete(control, "origin_subject")
		})},
		{"accept-an-origin-subject-that-validOriginSubject-refuses", "adm: origin-subject-with-an-empty-token refuses", edited(func(send, _ map[string]any) {
			if subject, ok := send["origin_subject"].(string); ok && strings.Contains(subject, "..") {
				send["origin_subject"] = recDirectOrigin
			}
		})},
	}
}
