package importscan

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

const listenerDeadLetterPrefix = "envoy.dead-letter."

type decodedOccurrence struct {
	copy            rolelease.MailboxCopy
	item            contracts.Envelope
	restoredKey     string
	keep            bus.Keep
	keepKind        bus.KeptCopyKind
	kind            rolelease.OccurrenceKind
	matchedSpelling string
}

type noticeKey struct {
	subject string
	msgID   string
}

type groupKey struct {
	source        string
	eventID       string
	sourceEventID string
}

// Assemble builds canonical import candidates for role from a certified legacy census.
// It attributes raw copies through roleframe, excludes verified withdrawals by source
// sequence, resolves exact stored old-path end notices through the census boundary, and
// groups occurrences by their canonical import tuple without applying selection policy.
//
// A copy that cannot be read whole refuses role where it is on role's kept lane or is an agent
// copy that names role. An agent copy that names another role is skipped, whatever else is wrong
// with it, and so is one that names no role and can be read whole. An agent copy that names no
// role and cannot be read whole is passed over unchanged, and observeUnattributed gets its subject
// and stream sequence to count and log. Every call observes a retained copy again, and a refusal
// ends the scan before the copies after it are observed. A nil observeUnattributed is refused.
// No error holds text of a body.
func Assemble(ctx context.Context, mailbox *jsstore.Mailbox, role string, census Census, observeUnattributed func(ctx context.Context, subject string, sequence uint64)) ([]rolelease.ImportCandidate, error) {
	if observeUnattributed == nil {
		return nil, fmt.Errorf("importscan: an observer of unattributed copies is required")
	}
	if _, err := rolelease.LeaseKey(1, role); err != nil {
		return nil, fmt.Errorf("importscan: %q is no role key: %w", role, err)
	}
	if census.Boundary.StreamID == "" {
		return nil, fmt.Errorf("importscan: census boundary names no stream identity")
	}
	switch census.Sources {
	case SourcesAbsent:
		if len(census.Kept)+len(census.Agent)+len(census.Unassigned) > 0 {
			return nil, fmt.Errorf("importscan: census marks sources absent while holding candidate copies")
		}
		return nil, nil
	case SourcesPresent:
	default:
		return nil, fmt.Errorf("importscan: census has invalid sources state %q", census.Sources)
	}

	spellings := roleSpellings(role)
	project, _ := contracts.ParseRoleClaimKey(role)
	withdrawnSeqs := map[uint64]bool{}
	reportSubjectSet := map[string]bool{}
	var decoded []decodedOccurrence

	for _, copy := range census.Kept {
		frame, err := roleframe.Read(copy.Body)
		if err != nil {
			return nil, unreadableCopy(copy, roleframe.ErrUnreadable)
		}
		item, err := frame.WholeEnvelope()
		if err != nil {
			return nil, unreadableCopy(copy, err)
		}
		if seq, ok := withdrawnSequence(item.DedupeKey, copy.MsgID, spellings); ok {
			withdrawnSeqs[seq] = true
			continue
		}
		occKind := rolelease.OccurrenceOriginal
		restoredKey := item.DedupeKey
		matchedSpelling := ""
		if recovered, spelling, isTakeover := verifiedTakeover(item.DedupeKey, copy.MsgID, spellings); isTakeover {
			occKind = rolelease.OccurrenceTakeover
			restoredKey = strings.TrimPrefix(recovered, contracts.RoleForwardDedupePrefix)
			matchedSpelling = spelling
		}
		keep := bus.KeepOf(nats.Header(copy.Headers.Map()))
		classifiedItem := item
		classifiedItem.DedupeKey = restoredKey
		keepKind := bus.ClassifyKeptCopyFor(classifiedItem, keep.For)
		if !keepKind.IsDispatch() {
			if subj, ok := daemonReportSubject(item.SourceSession); ok {
				reportSubjectSet[subj] = true
			}
		}
		decoded = append(decoded, decodedOccurrence{
			copy:            copy,
			item:            item,
			restoredKey:     restoredKey,
			keep:            keep,
			keepKind:        keepKind,
			kind:            occKind,
			matchedSpelling: matchedSpelling,
		})
	}

	for _, copies := range [][]rolelease.MailboxCopy{census.Agent, census.Unassigned} {
		for _, copy := range copies {
			frame, err := roleframe.Read(copy.Body)
			if frame.Role == "" {
				if err == nil {
					_, err = frame.WholeEnvelope()
				}
				if err != nil {
					observeUnattributed(ctx, copy.Subject, copy.Sequence)
				}
				continue
			}
			if frame.Role != role {
				continue
			}
			if err != nil {
				return nil, unreadableCopy(copy, roleframe.ErrUnreadable)
			}
			item, err := frame.WholeEnvelope()
			if err != nil {
				return nil, unreadableCopy(copy, err)
			}
			restoredKey := strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
			keep := bus.KeepOf(nats.Header(copy.Headers.Map()))
			classifiedItem := item
			classifiedItem.DedupeKey = restoredKey
			decoded = append(decoded, decodedOccurrence{
				copy:        copy,
				item:        item,
				restoredKey: restoredKey,
				keep:        keep,
				keepKind:    bus.ClassifyKeptCopyFor(classifiedItem, keep.For),
				kind:        rolelease.OccurrenceForward,
			})
		}
	}

	if len(decoded) == 0 {
		return nil, nil
	}

	notices := map[noticeKey]uint64{}
	indexNotices(notices, census.Control)
	indexNotices(notices, census.Agent)
	indexNotices(notices, census.Unassigned)

	if len(reportSubjectSet) > 0 {
		if mailbox == nil {
			return nil, fmt.Errorf("importscan: daemon report subjects require a mailbox")
		}
		reportSubjects := slices.Sorted(maps.Keys(reportSubjectSet))
		read, err := mailbox.Range(ctx, census.Boundary.Sequence, reportSubjects...)
		if err != nil {
			return nil, fmt.Errorf("importscan: read daemon report notices for role %s through %d: %w", role, census.Boundary.Sequence, err)
		}
		if read.StreamID != census.Boundary.StreamID {
			return nil, fmt.Errorf("importscan: the boundary is of stream %q, and the mailbox reads stream %s", census.Boundary.StreamID, read.StreamID)
		}
		indexNotices(notices, read.Copies)
	}

	slices.SortStableFunc(decoded, func(a, b decodedOccurrence) int {
		return cmp.Compare(a.copy.Sequence, b.copy.Sequence)
	})

	var order []groupKey
	groups := map[groupKey][]decodedOccurrence{}
	for _, occ := range decoded {
		key := groupKey{
			source:        occ.item.Source,
			eventID:       occ.item.EventID,
			sourceEventID: occ.item.SourceEventID,
		}
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], occ)
	}

	candidates := make([]rolelease.ImportCandidate, 0, len(order))
	for _, key := range order {
		members := groups[key]
		earliest := members[0]
		canonical := members[0]
		hasNonForward := canonical.kind != rolelease.OccurrenceForward
		occurrences := make([]rolelease.ImportedOccurrence, 0, len(members))
		for _, occ := range members {
			if occ.copy.StoredAt.Before(earliest.copy.StoredAt) || occ.copy.StoredAt.Equal(earliest.copy.StoredAt) && occ.copy.Sequence < earliest.copy.Sequence {
				earliest = occ
			}
			if occ.kind != rolelease.OccurrenceForward && (!hasNonForward ||
				occ.copy.StoredAt.Before(canonical.copy.StoredAt) || occ.copy.StoredAt.Equal(canonical.copy.StoredAt) && occ.copy.Sequence < canonical.copy.Sequence) {
				canonical = occ
				hasNonForward = true
			} else if !hasNonForward && (occ.copy.StoredAt.Before(canonical.copy.StoredAt) || occ.copy.StoredAt.Equal(canonical.copy.StoredAt) && occ.copy.Sequence < canonical.copy.Sequence) {
				canonical = occ
			}
			senderSpelling := role
			if occ.matchedSpelling != "" {
				senderSpelling = occ.matchedSpelling
			}
			senderKey := roleturn.OriginalSenderKey(occ.item, occ.copy.MsgID, senderSpelling)
			imported := rolelease.ImportedOccurrence{
				ImportOccurrence: rolelease.ImportOccurrence{
					Kind:       occ.kind,
					Subject:    occ.copy.Subject,
					StreamID:   occ.copy.StreamID,
					Sequence:   occ.copy.Sequence,
					StoredAt:   occ.copy.StoredAt,
					Identities: occurrenceIdentities(occ.copy, occ.item, occ.restoredKey, senderKey),
				},
				Fields: rolelease.ImportFields{
					Source:        occ.item.Source,
					SourceEventID: occ.item.SourceEventID,
					IssuedAt:      occ.item.IssuedAt,
					Payload:       occ.item.Payload,
					Summary:       occ.item.PayloadSummary,
				},
			}
			if occ.kind == rolelease.OccurrenceForward {
				if withdrawnSeqs[occ.copy.Sequence] {
					imported.Left = rolelease.ImportWithdrawn
				}
			} else {
				imported.EndRead = true
				if endSeq, ended := findEndSequence(occ.keepKind, occ.item, occ.copy.Sequence, spellings, notices); ended {
					imported.Left = rolelease.ImportEnded
					imported.EndSequence = endSeq
				}
			}
			occurrences = append(occurrences, imported)
		}

		senderSpelling := role
		if canonical.matchedSpelling != "" {
			senderSpelling = canonical.matchedSpelling
		}
		messageBody, err := canonicalMessageBody(canonical.copy.Body, canonical.item.DedupeKey, canonical.restoredKey)
		if err != nil {
			return nil, fmt.Errorf("importscan: normalize envelope at %s:%d: %w", canonical.copy.Subject, canonical.copy.Sequence, err)
		}
		send := rolelease.SendRecord{
			State:        rolelease.SendAccepting,
			Path:         rolelease.PathCanonical,
			Route:        rolelease.RouteListener,
			Role:         role,
			Project:      project,
			StatedSender: native.StatedSender(messageBody),
			Message:      string(messageBody),
			CreatedAt:    earliest.copy.StoredAt,
		}
		switch {
		case canonical.keepKind.IsDispatch():
			send.SenderKind = rolelease.CallerDispatch
		case contracts.IsLegionDaemonSession(canonical.item.SourceSession):
			send.SenderKind = rolelease.CallerDaemon
			send.Notice = &rolelease.DaemonNotice{
				Topic:     canonical.item.Topic,
				Summary:   canonical.item.PayloadSummary,
				Payload:   canonical.item.Payload,
				DedupeKey: canonical.restoredKey,
			}
		default:
			send.SenderKind = rolelease.CallerSession
		}

		candidates = append(candidates, rolelease.ImportCandidate{
			Evidence: rolelease.ImportEvidence{
				Role:          role,
				EventID:       earliest.item.EventID,
				OriginSubject: headerValue(earliest.copy.Headers, native.HeaderOriginSubject),
				Occurrences:   occurrences,
			},
			SenderKey: roleturn.OriginalSenderKey(canonical.item, canonical.copy.MsgID, senderSpelling),
			Send:      send,
		})
	}
	return candidates, nil
}

func unreadableCopy(copy rolelease.MailboxCopy, err error) error {
	return fmt.Errorf("importscan: read copy %s at %d: %w", copy.Subject, copy.Sequence, err)
}

func roleSpellings(role string) []string {
	spellings := []string{role}
	project, name := contracts.ParseRoleClaimKey(role)
	if qualified := project + "." + name; qualified != role {
		spellings = append(spellings, qualified)
	}
	return spellings
}

func withdrawnSequence(dedupeKey, msgID string, spellings []string) (uint64, bool) {
	for _, spelling := range spellings {
		if seq, ok := roleturn.WithdrawnFrame(dedupeKey, msgID, spelling); ok {
			return seq, true
		}
	}
	return 0, false
}

func verifiedTakeover(dedupeKey, msgID string, spellings []string) (recoveredKey, matchedSpelling string, ok bool) {
	for _, spelling := range spellings {
		key, seq, parsed := roleturn.TakeoverFrame(msgID, spelling)
		if !parsed {
			continue
		}
		if dedupeKey == roleturn.TakeoverDedupeKey(key, "", seq) || dedupeKey == roleturn.TakeoverDedupeKey(key, "dispatch", seq) {
			return key, spelling, true
		}
	}
	return "", "", false
}

func indexNotices(index map[noticeKey]uint64, copies []rolelease.MailboxCopy) {
	for _, copy := range copies {
		if copy.MsgID == "" {
			continue
		}
		key := noticeKey{subject: copy.Subject, msgID: copy.MsgID}
		if _, exists := index[key]; !exists {
			index[key] = copy.Sequence
		}
	}
}

func findEndSequence(kind bus.KeptCopyKind, item contracts.Envelope, seq uint64, spellings []string, notices map[noticeKey]uint64) (uint64, bool) {
	if kind.IsDispatch() {
		for _, spelling := range spellings {
			if endSeq, ok := notices[noticeKey{subject: bus.KeptExpiredSubject(spelling), msgID: bus.KeptExpiryMsgID(spelling, seq)}]; ok {
				return endSeq, true
			}
		}
		return 0, false
	}
	if item.SourceSession == "" {
		return 0, false
	}
	agentSubject := contracts.LegacyAgentSubject(item.SourceSession)
	reportSubject, _ := daemonReportSubject(item.SourceSession)
	seqText := strconv.FormatUint(seq, 10)
	for _, spelling := range spellings {
		msgID := listenerDeadLetterPrefix + spelling + "." + seqText
		if endSeq, ok := notices[noticeKey{subject: agentSubject, msgID: msgID}]; ok {
			return endSeq, true
		}
		if reportSubject != "" {
			if endSeq, ok := notices[noticeKey{subject: reportSubject, msgID: msgID}]; ok {
				return endSeq, true
			}
		}
	}
	return 0, false
}

func daemonReportSubject(sourceSession string) (string, bool) {
	proj, isDaemon := strings.CutPrefix(sourceSession, contracts.LegionDaemonSessionPrefix)
	if !isDaemon || proj == "" || !native.ValidSubjectToken(proj) {
		return "", false
	}
	return bus.LegionReportSubject(proj), true
}

func canonicalMessageBody(raw []byte, rawDedupeKey, restoredDedupeKey string) ([]byte, error) {
	trimmed := bytes.TrimSpace(roleframe.TrimBOM(raw))
	needsKeyRewrite := restoredDedupeKey != rawDedupeKey
	needsEpochStrip := false
	if err := roleframe.EachTopLevelField(trimmed, func(key, _ []byte) {
		if roleframe.KeyNames(key, "holder_epoch") || roleframe.KeyNames(key, "holder_generation") {
			needsEpochStrip = true
		}
	}); err != nil {
		return nil, err
	}
	if !needsKeyRewrite && !needsEpochStrip {
		return trimmed, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, err
	}
	delete(fields, "holder_epoch")
	delete(fields, "holder_generation")
	if needsKeyRewrite {
		encodedKey, err := json.Marshal(restoredDedupeKey)
		if err != nil {
			return nil, err
		}
		fields["dedupe_key"] = encodedKey
	}
	return json.Marshal(fields)
}

func occurrenceIdentities(copy rolelease.MailboxCopy, item contracts.Envelope, restoredKey, senderKey string) []string {
	var ids []string
	for _, candidate := range []string{copy.MsgID, item.DedupeKey, restoredKey, senderKey} {
		if isRecordText(candidate) && !slices.Contains(ids, candidate) {
			ids = append(ids, candidate)
		}
	}
	if len(ids) == 0 {
		ids = []string{fmt.Sprintf("%s:%d", copy.StreamID, copy.Sequence)}
	}
	return ids
}

func isRecordText(s string) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func headerValue(headers native.Headers, name string) string {
	for _, field := range headers {
		if field.Name == name {
			return field.Value
		}
	}
	return ""
}
