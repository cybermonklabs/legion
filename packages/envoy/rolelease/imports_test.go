package rolelease_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	importSubject  = "notifications.envoy.kept.role.INFRA.reviewer"
	importDedupe   = "dk-42"
	importMention  = "mention-dk-42-ses_01holder"
	importIssuedAt = 1766597581000
)

func importGroup() rolelease.ImportGroup {
	return rolelease.ImportGroup{
		Role:          recRole,
		Source:        rolelease.KeepAgainSource,
		EventID:       "dispatch-42",
		SourceEventID: "42",
		IssuedAt:      importIssuedAt,
		Payload:       "the payload",
		Summary:       "the summary",
		Occurrences: []rolelease.ImportOccurrence{
			{Kind: rolelease.OccurrenceOriginal, Subject: importSubject, StreamID: recStream, Sequence: 10, StoredAt: recAt(-50 * time.Hour), Identities: []string{importDedupe}},
			{Kind: rolelease.OccurrenceForward, Subject: "notifications.session.ses_01holder", StreamID: recStream, Sequence: 11, StoredAt: recAt(-49 * time.Hour), Identities: []string{importMention, "role-forward-ses_01holder"}},
			{Kind: rolelease.OccurrenceTakeover, Subject: importSubject, StreamID: recStream, Sequence: 30, StoredAt: recAt(-20 * time.Hour), Identities: []string{importDedupe}},
			{Kind: rolelease.OccurrenceForward, Subject: "notifications.session.ses_03next", StreamID: recStream, Sequence: 31, StoredAt: recAt(-19 * time.Hour), Identities: []string{"mention-dk-42-ses_03next"}},
		},
		Target:   rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 7, StoredAt: recAt(-50 * time.Hour)},
		Deadline: recAt(22 * time.Hour),
		Outcome:  rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}},
	}
}

func importGroupKey(generation uint64, g rolelease.ImportGroup) string {
	return rolelease.ImportGroupKey(generation, g.Role, rolelease.ImportGroupID(g.Role, g.Source, g.EventID, g.SourceEventID))
}

type importCodec struct {
	encodeGroup     func(key string, g rolelease.ImportGroup) ([]byte, error)
	decodeGroup     func(key string, data []byte) (rolelease.ImportGroup, error)
	decodeRequest   func(data []byte) (rolelease.PairLookupRequest, error)
	decodeAnswer    func(data []byte) (rolelease.PairLookupAnswer, error)
	decodeAdmission func(key string, data []byte) (rolelease.AdmissionRecord, error)
}

func TestKeepAgainImportCodecsAreStrict(t *testing.T) {
	group := importGroup()
	groupKey := importGroupKey(3, group)
	groupValue, err := rolelease.EncodeImportGroup(groupKey, group)
	if err != nil {
		t.Fatal(err)
	}
	coverageKey := rolelease.ImportCoverageKey(3, recRole)
	coverage := rolelease.ImportCoverage{StreamID: recStream, First: 10, Upper: 31}
	coverageValue, err := rolelease.EncodeImportCoverage(coverageKey, coverage)
	if err != nil {
		t.Fatal(err)
	}
	request := rolelease.PairLookupRequest{Role: recRole, DedupeKey: importDedupe, EventID: 9223372036854775807, StreamID: recStream, CopySequence: 12}
	requestValue, err := rolelease.EncodePairLookupRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	outcome := group.Outcome
	answers := map[string]rolelease.PairLookupAnswer{
		"carried-group":    {Result: rolelease.LookupCarried, Basis: rolelease.BasisGroup, Outcome: &outcome},
		"carried-lost":     {Result: rolelease.LookupCarried, Basis: rolelease.BasisGroup, Outcome: &rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}}},
		"carried-coverage": {Result: rolelease.LookupCarried, Basis: rolelease.BasisCoverage},
		"not-seen":         {Result: rolelease.LookupNotSeen},
		"unavailable":      {Result: rolelease.LookupUnavailable},
	}
	answerVectors := map[string]string{
		"carried-group":    `{"answer":"carried","basis":"group","outcome":{"answer":{"outcome":"stored"}}}`,
		"carried-lost":     `{"answer":"carried","basis":"group","outcome":{"answer":{"outcome":"refused","reason":"lost"}}}`,
		"carried-coverage": `{"answer":"carried","basis":"coverage"}`,
		"not-seen":         `{"answer":"not_seen"}`,
		"unavailable":      `{"answer":"unavailable"}`,
	}
	badAnswers := []string{
		`{"answer":"maybe"}`,
		`{"answer":"carried"}`,
		`{"answer":"carried","basis":"scan"}`,
		`{"answer":"carried","basis":"coverage","outcome":{"answer":{"outcome":"stored"}}}`,
		`{"answer":"carried","basis":"group"}`,
		`{"answer":"not_seen","basis":"coverage"}`,
		`{"answer":"unavailable","outcome":{"answer":{"outcome":"stored"}}}`,
		`{"answer":"carried","basis":"group","outcome":{"answer":{"outcome":"refused","reason":"unclaimed"}}}`,
		`{"answer":"carried","basis":"group","outcome":{"answer":{"outcome":"refused","reason":"lost"},"final":"lost"}}`,
	}
	badRequests := map[string][]byte{
		"event-id-fraction-text": recSet(t, requestValue, "event_id", "1.5"),
		"event-id-number":        recSet(t, requestValue, "event_id", 42),
		"event-id-float-number":  recSet(t, requestValue, "event_id", 42.5),
		"event-id-negative":      recSet(t, requestValue, "event_id", "-1"),
		"event-id-zero":          recSet(t, requestValue, "event_id", "0"),
		"event-id-leading-zero":  recSet(t, requestValue, "event_id", "042"),
		"event-id-plus":          recSet(t, requestValue, "event_id", "+42"),
		"event-id-exponent":      recSet(t, requestValue, "event_id", "4.2e1"),
		"event-id-above-int64":   recSet(t, requestValue, "event_id", "9223372036854775808"),
		"stream-id-uppercase":    recSet(t, requestValue, "stream_id", strings.ToUpper(recStream)),
		"stream-id-short":        recSet(t, requestValue, "stream_id", recStream[:31]),
		"no-copy-sequence":       recSet(t, requestValue, "copy_sequence", recDelete),
		"no-role":                recSet(t, requestValue, "role", recDelete),
		"unknown-member":         recSet(t, requestValue, "envelope", "{}"),
	}
	longestKept := bus.KeptAttemptMsgID(strings.Repeat("d", 64<<10), "ABCDEFGHIJ."+strings.Repeat("r", 256), 99999)
	real := importCodec{
		encodeGroup: rolelease.EncodeImportGroup, decodeGroup: rolelease.DecodeImportGroup,
		decodeRequest: rolelease.DecodePairLookupRequest, decodeAnswer: rolelease.DecodePairLookupAnswer,
		decodeAdmission: rolelease.DecodeAdmissionRecord,
	}

	rows := []recRow[importCodec]{
		{"group-round-trip", func(codec importCodec) error {
			data, err := codec.encodeGroup(groupKey, group)
			if err != nil {
				return err
			}
			decoded, err := codec.decodeGroup(groupKey, data)
			if err != nil || !reflect.DeepEqual(decoded, group) {
				return fmt.Errorf("the group decodes as %+v, %v; want its %d occurrences with their identities", decoded, err, len(group.Occurrences))
			}
			if len(data) != len(groupValue) {
				return fmt.Errorf("the group's encoding is %d bytes, and its actual encoding %d", len(data), len(groupValue))
			}
			return nil
		}},
		{"group-malformed", func(codec importCodec) error {
			for name, value := range map[string][]byte{
				"no-summary":              recSet(t, groupValue, "summary", recDelete),
				"no-target":               recSet(t, groupValue, "target", recDelete),
				"no-deadline":             recSet(t, groupValue, "deadline", recDelete),
				"no-outcome":              recSet(t, groupValue, "outcome", recDelete),
				"malformed-target-stream": recSet(t, groupValue, "target.stream_id", "not-a-stream"),
				"no-occurrences":          recSet(t, groupValue, "occurrences", []any{}),
				"unknown-member":          recSet(t, groupValue, "maxRoleKeeps", 3),
				"issued-at-above-2^53-1":  recSet(t, groupValue, "issued_at", 9007199254740992),
			} {
				if _, err := codec.decodeGroup(groupKey, value); recDecodeError(err, rolelease.KindImportGroup) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindImportGroup))
				}
			}
			return nil
		}},
		{"group-key", func(codec importCodec) error {
			info, err := rolelease.ParseKey(groupKey)
			if err != nil || info.Kind != rolelease.KindImportGroup || info.GroupID != rolelease.ImportGroupID(recRole, "dispatch", "dispatch-42", "42") {
				return fmt.Errorf("the key %s reads as %+v, %v", groupKey, info, err)
			}
			otherTuple := rolelease.ImportGroupKey(3, recRole, rolelease.ImportGroupID(recRole, "dispatch", "dispatch-43", "43"))
			for name, key := range map[string]string{
				"group-id-of-another-tuple": otherTuple,
				"uppercase-group-id":        groupKey[:len(groupKey)-64] + strings.ToUpper(groupKey[len(groupKey)-64:]),
				"short-group-id":            groupKey[:len(groupKey)-1],
				"another-role":              rolelease.ImportGroupKey(3, "INFRA.implementer", rolelease.ImportGroupID("INFRA.implementer", "dispatch", "dispatch-42", "42")),
			} {
				if _, err := codec.decodeGroup(key, groupValue); recDecodeError(err, rolelease.KindImportGroup) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindImportGroup))
				}
			}
			return nil
		}},
		{"coverage-round-trip", func(importCodec) error {
			if got, err := rolelease.DecodeImportCoverage(coverageKey, coverageValue); err != nil || got != coverage {
				return fmt.Errorf("the coverage decodes as %+v, %v; want %+v", got, err, coverage)
			}
			for name, value := range map[string][]byte{
				"no-stream":              recSet(t, coverageValue, "stream_id", recDelete),
				"malformed-stream":       recSet(t, coverageValue, "stream_id", strings.ToUpper(recStream)),
				"no-first":               recSet(t, coverageValue, "first_sequence", recDelete),
				"no-upper":               recSet(t, coverageValue, "upper_sequence", recDelete),
				"first-above-upper-next": recSet(t, coverageValue, "first_sequence", 33),
			} {
				if _, err := rolelease.DecodeImportCoverage(coverageKey, value); recDecodeError(err, rolelease.KindImportCoverage) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindImportCoverage))
				}
			}
			return nil
		}},
		{"generation-copy", func(importCodec) error {
			for key, value := range map[string][]byte{groupKey: groupValue, coverageKey: coverageValue} {
				copied, copiedValue, carried, err := rolelease.CopyRecordToGeneration(key, value, 4)
				want := strings.Replace(key, ".3.", ".4.", 1)
				if err != nil || !carried || copied != want || !bytes.Equal(copiedValue, value) {
					return fmt.Errorf("the generation copy of %s writes %s (%t, %v) with %d bytes, want %s with the same bytes", key, copied, carried, err, len(copiedValue), want)
				}
			}
			return nil
		}},
		{"pair-lookup-request", func(codec importCodec) error {
			if got, err := codec.decodeRequest(requestValue); err != nil || got != request {
				return fmt.Errorf("the request decodes as %+v, %v; want %+v", got, err, request)
			}
			noStream := request
			noStream.StreamID = ""
			data, err := rolelease.EncodePairLookupRequest(noStream)
			if err != nil {
				return err
			}
			if got, err := codec.decodeRequest(data); err != nil || got != noStream {
				return fmt.Errorf("a row with no stream_id decodes as %+v, %v", got, err)
			}
			for name, value := range badRequests {
				if _, err := codec.decodeRequest(value); recDecodeError(err, rolelease.KindImportGroup) != nil {
					return fmt.Errorf("%s: %v", name, recDecodeError(err, rolelease.KindImportGroup))
				}
			}
			return nil
		}},
		{"pair-lookup-answer", func(codec importCodec) error {
			for name, want := range answers {
				data, err := rolelease.EncodePairLookupAnswer(want)
				if err != nil || string(data) != answerVectors[name] {
					return fmt.Errorf("the %s answer encodes as %s, %v; want %s", name, data, err, answerVectors[name])
				}
				if got, err := codec.decodeAnswer(data); err != nil || !reflect.DeepEqual(got, want) {
					return fmt.Errorf("the %s answer decodes as %+v, %v", name, got, err)
				}
			}
			for _, bad := range badAnswers {
				if _, err := codec.decodeAnswer([]byte(bad)); recDecodeError(err, rolelease.KindImportGroup) != nil {
					return fmt.Errorf("%s: %v", bad, recDecodeError(err, rolelease.KindImportGroup))
				}
			}
			return nil
		}},
		{"longest-id", func(codec importCodec) error {
			send := canonicalSend()
			send.PublicationID = longestKept
			key := recKey(3, send)
			data, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &send})
			if err != nil {
				return err
			}
			if got, err := codec.decodeAdmission(key, data); err != nil || got.Send.PublicationID != longestKept {
				return fmt.Errorf("the admission record of the longest keep-again id decodes with %v", err)
			}
			w := importedWrapper()
			w.PublicationID = longestKept
			copied, err := rolelease.EncodeStoredRoleCopy([]byte(`{"payload":"p"}`), w)
			if err != nil {
				return err
			}
			if _, got, err := rolelease.DecodeStoredRoleCopy(copied); err != nil || got.PublicationID != longestKept {
				return fmt.Errorf("the wrapper of the longest keep-again id decodes with %v", err)
			}
			return nil
		}},
	}
	faults := []recFault[importCodec]{
		{"bound-occurrences-at-three", "group-round-trip", importCodec{
			encodeGroup: func(key string, g rolelease.ImportGroup) ([]byte, error) {
				g.Occurrences = g.Occurrences[:min(len(g.Occurrences), 3)]
				return rolelease.EncodeImportGroup(key, g)
			},
			decodeGroup: real.decodeGroup, decodeRequest: real.decodeRequest, decodeAnswer: real.decodeAnswer, decodeAdmission: real.decodeAdmission,
		}},
		{"drop-derived-forward-identities", "group-round-trip", importCodec{
			encodeGroup: func(key string, g rolelease.ImportGroup) ([]byte, error) {
				g.Occurrences = slices.Clone(g.Occurrences)
				for i, o := range g.Occurrences {
					if o.Kind == rolelease.OccurrenceForward {
						g.Occurrences[i].Identities = g.Occurrences[0].Identities
					}
				}
				return rolelease.EncodeImportGroup(key, g)
			},
			decodeGroup: real.decodeGroup, decodeRequest: real.decodeRequest, decodeAnswer: real.decodeAnswer, decodeAdmission: real.decodeAdmission,
		}},
		{"accept-group-id-of-another-tuple", "group-key", importCodec{
			encodeGroup: real.encodeGroup,
			decodeGroup: func(key string, data []byte) (rolelease.ImportGroup, error) {
				var tuple struct {
					Role          string `json:"role"`
					Source        string `json:"source"`
					EventID       string `json:"event_id"`
					SourceEventID string `json:"source_event_id"`
				}
				if json.Unmarshal(data, &tuple) == nil {
					key = key[:len(key)-64] + rolelease.ImportGroupID(tuple.Role, tuple.Source, tuple.EventID, tuple.SourceEventID)
				}
				return rolelease.DecodeImportGroup(key, data)
			},
			decodeRequest: real.decodeRequest, decodeAnswer: real.decodeAnswer, decodeAdmission: real.decodeAdmission,
		}},
		{"accept-floating-point-event-id", "pair-lookup-request", importCodec{
			encodeGroup: real.encodeGroup, decodeGroup: real.decodeGroup, decodeAnswer: real.decodeAnswer, decodeAdmission: real.decodeAdmission,
			decodeRequest: func(data []byte) (rolelease.PairLookupRequest, error) {
				var fields map[string]any
				if json.Unmarshal(data, &fields) == nil {
					switch id := fields["event_id"].(type) {
					case float64:
						fields["event_id"] = fmt.Sprint(int64(id))
					case string:
						if before, _, found := strings.Cut(id, "."); found {
							fields["event_id"] = before
						}
					}
					data, _ = json.Marshal(fields)
				}
				return rolelease.DecodePairLookupRequest(data)
			},
		}},
		{"accept-another-answer-form", "pair-lookup-answer", importCodec{
			encodeGroup: real.encodeGroup, decodeGroup: real.decodeGroup, decodeRequest: real.decodeRequest, decodeAdmission: real.decodeAdmission,
			decodeAnswer: func(data []byte) (rolelease.PairLookupAnswer, error) {
				answer, err := rolelease.DecodePairLookupAnswer(data)
				if err != nil {
					return rolelease.PairLookupAnswer{Result: rolelease.LookupCarried, Basis: rolelease.BasisCoverage}, nil
				}
				return answer, nil
			},
		}},
		{"refuse-longest-kept-id", "longest-id", importCodec{
			encodeGroup: real.encodeGroup, decodeGroup: real.decodeGroup, decodeRequest: real.decodeRequest, decodeAnswer: real.decodeAnswer,
			decodeAdmission: func(key string, data []byte) (rolelease.AdmissionRecord, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, data)
				if err == nil && record.Send != nil && len(record.Send.PublicationID) > 1024 {
					return rolelease.AdmissionRecord{}, errors.New("publication id past 1024 bytes")
				}
				return record, err
			},
		}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		groups := recVectors{Kind: rolelease.KindImportGroup}
		groups.valid("four-occurrences", groupKey, groupValue, nil)
		settled := importGroup()
		settled.Outcome = rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}, Final: rolelease.ImportSettled}
		for i := range 60 {
			settled.Occurrences = append(settled.Occurrences, rolelease.ImportOccurrence{Kind: rolelease.OccurrenceForward, Subject: "notifications.session.ses_" + fmt.Sprint(i), StreamID: recStream, Sequence: uint64(100 + i), StoredAt: recAt(time.Duration(i) * time.Minute), Identities: []string{fmt.Sprintf("mention-dk-42-ses_%d", i)}})
		}
		settledKey := importGroupKey(rolelease.MaxGeneration, settled)
		settledValue, err := rolelease.EncodeImportGroup(settledKey, settled)
		groups.valid("sixty-four-occurrences-settled", settledKey, settledValue, err)
		lost := importGroup()
		lost.Outcome = rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}, Final: rolelease.ImportLost}
		lostValue, err := rolelease.EncodeImportGroup(groupKey, lost)
		groups.valid("lost", groupKey, lostValue, err)
		groups.malformed("lost-beside-a-stored-answer", groupKey, string(recSet(t, groupValue, "outcome.final", "lost")))
		groups.malformed("settled-beside-a-lost-answer", groupKey, string(recSet(t, lostValue, "outcome.final", "settled")))
		groups.malformed("lost-with-no-final-state", groupKey, string(recSet(t, lostValue, "outcome.final", recDelete)))
		groups.malformed("refused-for-another-reason", groupKey, string(recSet(t, recSet(t, groupValue, "outcome.final", "settled"), "outcome.answer", map[string]any{"outcome": "refused", "reason": "unclaimed"})))
		groups.malformed("no-target", groupKey, string(recSet(t, groupValue, "target", recDelete)))
		groups.malformed("no-deadline", groupKey, string(recSet(t, groupValue, "deadline", recDelete)))
		groups.malformed("no-outcome", groupKey, string(recSet(t, groupValue, "outcome", recDelete)))
		groups.malformed("malformed-occurrence-stream", groupKey, strings.Replace(string(groupValue), `"stream_id":"`+recStream, `"stream_id":"`+strings.ToUpper(recStream), 1))
		groups.malformed("occurrence-without-identities", groupKey, strings.Replace(string(groupValue), `"identities":["`+importDedupe+`"]`, `"identities":[]`, 1))
		groups.malformed("group-id-of-another-tuple", rolelease.ImportGroupKey(3, recRole, rolelease.ImportGroupID(recRole, "dispatch", "dispatch-43", "43")), string(groupValue))
		groups.malformed("uppercase-group-id", groupKey[:len(groupKey)-64]+strings.ToUpper(groupKey[len(groupKey)-64:]), string(groupValue))
		groups.malformed("another-role", rolelease.ImportGroupKey(3, "INFRA.implementer", rolelease.ImportGroupID("INFRA.implementer", "dispatch", "dispatch-42", "42")), string(groupValue))
		groups.malformed("empty", groupKey, "")
		recCheckVectors(t, groups, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeImportGroup(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeImportGroup(key, decoded)
		})
		coverages := recVectors{Kind: rolelease.KindImportCoverage}
		coverages.valid("held", coverageKey, coverageValue, nil)
		largestKey := rolelease.ImportCoverageKey(rolelease.MaxGeneration, "ABCDEFGHIJ."+strings.Repeat("r", 64))
		largest, err := rolelease.EncodeImportCoverage(largestKey, rolelease.ImportCoverage{StreamID: recStream, First: rolelease.MaxCounter, Upper: rolelease.MaxCounter})
		coverages.valid("largest", largestKey, largest, err)
		empty, err := rolelease.EncodeImportCoverage(coverageKey, rolelease.ImportCoverage{StreamID: recStream, First: 1, Upper: 0})
		coverages.valid("empty-subject", coverageKey, empty, err)
		coverages.malformed("no-stream", coverageKey, string(recSet(t, coverageValue, "stream_id", recDelete)))
		coverages.malformed("malformed-stream", coverageKey, string(recSet(t, coverageValue, "stream_id", strings.ToUpper(recStream))))
		coverages.malformed("first-zero", coverageKey, string(recSet(t, coverageValue, "first_sequence", 0)))
		coverages.malformed("first-above-upper-next", coverageKey, string(recSet(t, coverageValue, "first_sequence", 33)))
		coverages.malformed("upper-above-2^53-1", coverageKey, string(recSet(t, coverageValue, "upper_sequence", 9007199254740992)))
		coverages.malformed("unknown-member", coverageKey, string(recSet(t, coverageValue, "stream_created", rolelease.FormatFixedTime(recNow))))
		coverages.malformed("empty", coverageKey, "")
		recCheckVectors(t, coverages, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeImportCoverage(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeImportCoverage(key, decoded)
		})
	})
}

type lookupAndGate struct {
	lookup         func(r rolelease.PairLookupRequest, group rolelease.GroupRead, coverage *rolelease.ImportCoverage) rolelease.PairLookupAnswer
	streamIdentity func(id string, created time.Time) string
	gate           func(generation uint64, recoveryID string, value []byte, found bool) error
}

func TestKeepAgainLookupAndRebuildGateDecisions(t *testing.T) {
	group := importGroup()
	coverage := &rolelease.ImportCoverage{StreamID: recStream, First: 10, Upper: 31}
	row := func(stream string, sequence uint64) rolelease.PairLookupRequest {
		return rolelease.PairLookupRequest{Role: recRole, DedupeKey: "dk-unseen", EventID: 42, StreamID: stream, CopySequence: sequence}
	}
	undecodable, err := rolelease.DecodeImportCoverage(rolelease.ImportCoverageKey(3, recRole), []byte(`{"stream_id":"`+recStream+`"}`))
	if err == nil {
		t.Fatalf("an incomplete coverage record decodes as %+v", undecodable)
	}
	answer := func(r rolelease.PairLookupAnswer, result rolelease.PairLookupResult, basis rolelease.PairLookupBasis) error {
		if r.Result != result || r.Basis != basis || (basis == rolelease.BasisGroup) != (r.Outcome != nil) {
			return fmt.Errorf("the lookup answers %+v, want %s with basis %q", r, result, basis)
		}
		return nil
	}
	rebuiltValue, err := rolelease.EncodeRebuiltRecord(rolelease.RebuiltKey(5), rolelease.RebuiltRecord{CheckedAt: recNow})
	if err != nil {
		t.Fatal(err)
	}
	refuses := func(err error) error {
		var refusal *rolelease.GateRefusal
		if !errors.Is(err, rolelease.ErrGateClosed) || !errors.As(err, &refusal) || refusal.Gate != rolelease.KindRebuilt {
			return fmt.Errorf("the rebuild gate answers %v, want its refusal, which raises the generation alert", err)
		}
		return nil
	}
	badRebuilt := map[string][]byte{
		"empty":                    {},
		"malformed":                []byte(`{"older_executors_ended":true`),
		"false":                    recSet(t, rebuiltValue, "older_executors_ended", false),
		"no-checked-at":            recSet(t, rebuiltValue, "checked_at", recDelete),
		"no-older-executors-ended": recSet(t, rebuiltValue, "older_executors_ended", recDelete),
	}
	real := lookupAndGate{
		lookup:         rolelease.DecidePairLookup,
		streamIdentity: func(id string, _ time.Time) string { return id },
		gate:           rolelease.CheckRebuildGate,
	}

	forms := map[string]rolelease.SendRecord{}
	for _, form := range sendForms() {
		forms[form.name] = form.record
	}
	told, decision := forms["loss-owed-after-its-marker"], *forms["loss-owed-after-its-marker"].Decision
	decision.Owed = false
	told.Decision = &decision
	ended := func(outcome rolelease.ImportOutcome) rolelease.OwnerRead {
		final := importGroup()
		final.Outcome = outcome
		return rolelease.OwnerRead{Group: &final}
	}
	owners := map[string]rolelease.OwnerRead{
		"stored":                {Send: new(forms["stored-wake-pending"])},
		"settled":               {Send: new(forms["settled"])},
		"lost and told":         {Send: &told},
		"lost, owing its word":  {Send: new(forms["loss-owed-after-its-marker"])},
		"gone, group settled":   ended(rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}, Final: rolelease.ImportSettled}),
		"gone, group lost":      ended(rolelease.ImportOutcome{Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}, Final: rolelease.ImportLost}),
		"gone, group left open": {},
	}

	rows := []recRow[lookupAndGate]{
		{"group-carried", func(d lookupAndGate) error {
			return answer(d.lookup(row(recStream, 12), rolelease.GroupRead{Group: &group, Owner: owners["stored"]}, coverage), rolelease.LookupCarried, rolelease.BasisGroup)
		}},
		{"group-answers-by-its-owner", func(d lookupAndGate) error {
			stored := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
			lost := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
			var errs []error
			for name, want := range map[string]*rolelease.ImportOutcome{
				"stored":                {Answer: stored},
				"settled":               {Answer: stored, Final: rolelease.ImportSettled},
				"lost and told":         {Answer: lost},
				"lost, owing its word":  nil,
				"gone, group settled":   {Answer: stored, Final: rolelease.ImportSettled},
				"gone, group lost":      {Answer: lost},
				"gone, group left open": nil,
			} {
				got := d.lookup(row(recStream, 12), rolelease.GroupRead{Group: &group, Owner: owners[name]}, coverage)
				if want == nil {
					errs = append(errs, s2Expect(reflect.DeepEqual(got, rolelease.PairLookupAnswer{Result: rolelease.LookupUnavailable}), "the lookup over an owner %s answers %+v, want unavailable", name, got))
					continue
				}
				_, err := rolelease.EncodePairLookupAnswer(got)
				errs = append(errs, s2Expect(err == nil && got.Result == rolelease.LookupCarried && reflect.DeepEqual(got.Outcome, want), "the lookup over an owner %s answers %+v, which encodes with %v; want %+v", name, got.Outcome, err, *want))
			}
			return errors.Join(errs...)
		}},
		{"inside-coverage", func(d lookupAndGate) error {
			for _, sequence := range []uint64{coverage.First, coverage.Upper} {
				if err := answer(d.lookup(row(recStream, sequence), rolelease.GroupRead{}, coverage), rolelease.LookupCarried, rolelease.BasisCoverage); err != nil {
					return fmt.Errorf("sequence %d: %w", sequence, err)
				}
			}
			return nil
		}},
		{"outside-coverage", func(d lookupAndGate) error {
			if err := answer(d.lookup(row(recStream, coverage.First-1), rolelease.GroupRead{}, coverage), rolelease.LookupNotSeen, ""); err != nil {
				return fmt.Errorf("one below the first held sequence: %w", err)
			}
			if err := answer(d.lookup(row(recOtherStream, 12), rolelease.GroupRead{}, coverage), rolelease.LookupNotSeen, ""); err != nil {
				return fmt.Errorf("another stream identity: %w", err)
			}
			return nil
		}},
		{"unavailable", func(d lookupAndGate) error {
			for name, c := range map[string]struct {
				request  rolelease.PairLookupRequest
				group    rolelease.GroupRead
				coverage *rolelease.ImportCoverage
			}{
				"one above the captured upper": {row(recStream, coverage.Upper+1), rolelease.GroupRead{}, coverage},
				"no stream_id":                 {row("", 12), rolelease.GroupRead{}, coverage},
				"an absent coverage record":    {row(recStream, 12), rolelease.GroupRead{}, nil},
				"an undecodable coverage":      {row(recStream, 12), rolelease.GroupRead{}, nil},
				"a failed group read":          {row(recStream, 12), rolelease.GroupRead{Failed: true}, coverage},
				"an undecided role's group":    {row(recStream, 12), rolelease.GroupRead{Group: &group, Owner: owners["stored"], Lease: undecidedRecord(false)}, coverage},
				"an undecided role's coverage": {row(recStream, 12), rolelease.GroupRead{Lease: undecidedRecord(true)}, coverage},
			} {
				if err := answer(d.lookup(c.request, c.group, c.coverage), rolelease.LookupUnavailable, ""); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
			return nil
		}},
		{"created-time-changed", func(d lookupAndGate) error {
			rowStream := d.streamIdentity(recStream, recAt(-100*time.Hour))
			covered := *coverage
			covered.StreamID = d.streamIdentity(recStream, recAt(-2*time.Hour))
			return answer(d.lookup(row(rowStream, 12), rolelease.GroupRead{}, &covered), rolelease.LookupCarried, rolelease.BasisCoverage)
		}},
		{"rebuild-gate-absent", func(d lookupAndGate) error {
			return refuses(d.gate(5, "recovery-7", nil, false))
		}},
		{"rebuild-gate-bad-value", func(d lookupAndGate) error {
			for name, value := range badRebuilt {
				if err := refuses(d.gate(5, "recovery-7", value, true)); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
			return nil
		}},
		{"rebuild-gate-valid", func(d lookupAndGate) error {
			if err := d.gate(5, "recovery-7", rebuiltValue, true); err != nil {
				return fmt.Errorf("a valid value: %v", err)
			}
			if err := d.gate(1, rolelease.BootstrapRecoveryID, nil, false); err != nil {
				return fmt.Errorf("the bootstrap generation with no key: %v", err)
			}
			return nil
		}},
		{"rebuild-gate-reread", func(d lookupAndGate) error {
			return refuses(d.gate(6, "recovery-8", nil, false))
		}},
	}
	faults := []recFault[lookupAndGate]{
		{"answer-the-groups-outcome-at-the-import", "group-answers-by-its-owner", lookupAndGate{streamIdentity: real.streamIdentity, gate: real.gate,
			lookup: func(r rolelease.PairLookupRequest, read rolelease.GroupRead, c *rolelease.ImportCoverage) rolelease.PairLookupAnswer {
				got := rolelease.DecidePairLookup(r, read, c)
				if read.Group != nil {
					got = rolelease.PairLookupAnswer{Result: rolelease.LookupCarried, Basis: rolelease.BasisGroup, Outcome: &read.Group.Outcome}
				}
				return got
			}}},
		{"require-dedupe-match", "group-carried", lookupAndGate{streamIdentity: real.streamIdentity, gate: real.gate,
			lookup: func(r rolelease.PairLookupRequest, read rolelease.GroupRead, c *rolelease.ImportCoverage) rolelease.PairLookupAnswer {
				if read.Group != nil && !slices.ContainsFunc(read.Group.Occurrences, func(o rolelease.ImportOccurrence) bool { return slices.Contains(o.Identities, r.DedupeKey) }) {
					read.Group = nil
				}
				return rolelease.DecidePairLookup(r, read, c)
			}}},
		{"compare-created-times", "created-time-changed", lookupAndGate{lookup: real.lookup, gate: real.gate,
			streamIdentity: func(id string, created time.Time) string { return id + "@" + created.String() }}},
		{"carried-above-captured-upper", "unavailable", lookupAndGate{streamIdentity: real.streamIdentity, gate: real.gate,
			lookup: func(r rolelease.PairLookupRequest, read rolelease.GroupRead, c *rolelease.ImportCoverage) rolelease.PairLookupAnswer {
				if c != nil {
					raised := *c
					raised.Upper = rolelease.MaxCounter
					c = &raised
				}
				return rolelease.DecidePairLookup(r, read, c)
			}}},
		{"answer-over-an-undecided-role", "unavailable", lookupAndGate{streamIdentity: real.streamIdentity, gate: real.gate,
			lookup: func(r rolelease.PairLookupRequest, read rolelease.GroupRead, c *rolelease.ImportCoverage) rolelease.PairLookupAnswer {
				read.Lease.Lease.Undecided = nil
				return rolelease.DecidePairLookup(r, read, c)
			}}},
		{"skip-completion-key", "rebuild-gate-absent", lookupAndGate{lookup: real.lookup, streamIdentity: real.streamIdentity,
			gate: func(generation uint64, recoveryID string, value []byte, found bool) error {
				if !found {
					return nil
				}
				return rolelease.CheckRebuildGate(generation, recoveryID, value, found)
			}}},
		{"gate-on-existence", "rebuild-gate-bad-value", lookupAndGate{lookup: real.lookup, streamIdentity: real.streamIdentity,
			gate: func(generation uint64, recoveryID string, value []byte, found bool) error {
				if found {
					return nil
				}
				return rolelease.CheckRebuildGate(generation, recoveryID, value, found)
			}}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindRebuilt}
		vectors.valid("rebuilt", rolelease.RebuiltKey(5), rebuiltValue, nil)
		largestKey := rolelease.RebuiltKey(rolelease.MaxGeneration)
		largest, err := rolelease.EncodeRebuiltRecord(largestKey, rolelease.RebuiltRecord{CheckedAt: recNow})
		vectors.valid("largest-generation", largestKey, largest, err)
		for _, name := range []string{"empty", "malformed", "false", "no-checked-at", "no-older-executors-ended"} {
			vectors.malformed(name, rolelease.RebuiltKey(5), string(badRebuilt[name]))
		}
		vectors.malformed("extra-member", rolelease.RebuiltKey(5), string(recSet(t, rebuiltValue, "generation", 5)))
		vectors.malformed("checked-at-not-rfc3339", rolelease.RebuiltKey(5), string(recSet(t, rebuiltValue, "checked_at", "yesterday")))
		for _, key := range []string{"dropped.rebuilt", "dropped.rebuilt.5.x", "dropped.other.5", "dropped.5", "dropped.rebuilt.0", "dropped.rebuilt.05"} {
			vectors.malformed("key-"+key, key, string(rebuiltValue))
		}
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeRebuiltRecord(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeRebuiltRecord(key, decoded)
		})
	})
}

func TestKeepAgainSendJoinDecision(t *testing.T) {
	group := importGroup()
	send := func(dedupe string) rolelease.KeepAgainSend {
		return rolelease.KeepAgainSend{
			Caller:        rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"},
			Role:          recRole,
			Source:        rolelease.KeepAgainSource,
			EventID:       "dispatch-42",
			SourceEventID: "42",
			IssuedAt:      importIssuedAt,
			Payload:       group.Payload,
			Summary:       group.Summary,
			DedupeKey:     dedupe,
		}
	}
	bound := func(j rolelease.KeepAgainJoin, g rolelease.ImportGroup) error {
		if j.Case != rolelease.JoinBound || j.Copy != g.Target || !j.Deadline.Equal(g.Deadline) {
			return fmt.Errorf("the join gives %+v, want the group's canonical copy %+v and original deadline %s", j, g.Target, g.Deadline)
		}
		return nil
	}
	type decide func(rolelease.KeepAgainSend, rolelease.GroupRead) rolelease.KeepAgainJoin

	rows := []recRow[decide]{
		{"canonical-occurrence", func(d decide) error {
			return bound(d(send(importDedupe), rolelease.GroupRead{Group: &group}), group)
		}},
		{"derived-forward", func(d decide) error {
			return bound(d(send(importMention), rolelease.GroupRead{Group: &group}), group)
		}},
		{"bound-send", func(d decide) error {
			j := d(send(importDedupe), rolelease.GroupRead{Group: &group})
			if err := bound(j, group); err != nil {
				return err
			}
			if j.Unavailable() || j.Ordinary() {
				return fmt.Errorf("a bound send takes the %s case, which appends a copy or answers unavailable", j.Case)
			}
			return nil
		}},
		{"settled-and-expired", func(d decide) error {
			for _, final := range []rolelease.ImportFinal{rolelease.ImportSettled, rolelease.ImportExpired} {
				ended := importGroup()
				ended.Outcome.Final = final
				if err := bound(d(send(importDedupe), rolelease.GroupRead{Group: &ended}), ended); err != nil {
					return fmt.Errorf("a %s group: %w", final, err)
				}
			}
			return nil
		}},
		{"mismatch", func(d decide) error {
			variants := map[string]rolelease.KeepAgainSend{"a dedupe identity no occurrence holds": send("dk-unseen")}
			for name, change := range map[string]func(*rolelease.KeepAgainSend){
				"another issued time": func(s *rolelease.KeepAgainSend) { s.IssuedAt++ },
				"another payload":     func(s *rolelease.KeepAgainSend) { s.Payload += "!" },
				"another summary":     func(s *rolelease.KeepAgainSend) { s.Summary += "!" },
			} {
				s := send(importDedupe)
				change(&s)
				variants[name] = s
			}
			for name, s := range variants {
				if j := d(s, rolelease.GroupRead{Group: &group}); j.Case != rolelease.JoinMismatch || !j.Unavailable() {
					return fmt.Errorf("%s: the join gives %s, want unavailable, never a refusal", name, j.Case)
				}
			}
			return nil
		}},
		{"lookup-failed", func(d decide) error {
			for name, read := range map[string]rolelease.GroupRead{
				"a failed lookup":                   {Failed: true},
				"a bare undecided mark":             {Group: &group, Lease: undecidedRecord(false)},
				"an Active lease that is undecided": {Lease: undecidedRecord(true)},
			} {
				if j := d(send(importDedupe), read); j.Case != rolelease.JoinLookupUnavailable || !j.Unavailable() {
					return fmt.Errorf("%s gives %s, want unavailable", name, j.Case)
				}
			}
			return nil
		}},
		{"no-group", func(d decide) error {
			if j := d(send(importDedupe), rolelease.GroupRead{}); j.Case != rolelease.JoinNoGroup || !j.Ordinary() {
				return fmt.Errorf("a complete lookup with no group gives %s, want the ordinary decision", j.Case)
			}
			return nil
		}},
		{"not-dispatch", func(d decide) error {
			for name, change := range map[string]func(*rolelease.KeepAgainSend){
				"a session send": func(s *rolelease.KeepAgainSend) {
					s.Caller = rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent", Session: recSender}
				},
				"a daemon send": func(s *rolelease.KeepAgainSend) {
					s.Caller = rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: "legion-daemon"}
				},
				"an envelope at odds with itself": func(s *rolelease.KeepAgainSend) { s.EventID = "dispatch-43" },
				"a non-canonical event number":    func(s *rolelease.KeepAgainSend) { s.EventID, s.SourceEventID = "dispatch-042", "042" },
			} {
				s := send(importDedupe)
				change(&s)
				if j := d(s, rolelease.GroupRead{Group: &group}); j.Case != rolelease.JoinNotKeepAgain || !j.Ordinary() {
					return fmt.Errorf("%s with the group's content: the join gives %s, want the ordinary decision", name, j.Case)
				}
			}
			return nil
		}},
	}
	faults := []recFault[decide]{
		{"match-canonical-occurrence-only", "derived-forward", func(s rolelease.KeepAgainSend, read rolelease.GroupRead) rolelease.KeepAgainJoin {
			if read.Group != nil {
				canonical := *read.Group
				canonical.Occurrences = slices.DeleteFunc(slices.Clone(canonical.Occurrences), func(o rolelease.ImportOccurrence) bool { return o.Kind != rolelease.OccurrenceOriginal })
				read.Group = &canonical
			}
			return rolelease.DecideKeepAgainJoin(s, read)
		}},
		{"refuse-on-mismatch", "mismatch", func(s rolelease.KeepAgainSend, read rolelease.GroupRead) rolelease.KeepAgainJoin {
			j := rolelease.DecideKeepAgainJoin(s, read)
			if j.Case == rolelease.JoinMismatch {
				j.Case = "refused"
			}
			return j
		}},
		{"append-copy-or-restart-retention", "bound-send", func(s rolelease.KeepAgainSend, read rolelease.GroupRead) rolelease.KeepAgainJoin {
			j := rolelease.DecideKeepAgainJoin(s, read)
			if j.Case == rolelease.JoinBound {
				j.Copy = rolelease.StoredCopy{StreamID: j.Copy.StreamID, Sequence: j.Copy.Sequence + 1000, StoredAt: recNow}
				j.Deadline = recNow.Add(72 * time.Hour)
			}
			return j
		}},
		{"join-non-dispatch-caller", "not-dispatch", func(s rolelease.KeepAgainSend, read rolelease.GroupRead) rolelease.KeepAgainJoin {
			s.Caller.Kind = rolelease.CallerDispatch
			return rolelease.DecideKeepAgainJoin(s, read)
		}},
		{"join-the-group-of-an-undecided-role", "lookup-failed", func(s rolelease.KeepAgainSend, read rolelease.GroupRead) rolelease.KeepAgainJoin {
			read.Lease.Lease.Undecided = nil
			return rolelease.DecideKeepAgainJoin(s, read)
		}},
	}
	recRunRows(t, decide(rolelease.DecideKeepAgainJoin), rows, faults)

	recBubble(t, "no-lookup-of-an-undecided-role-is-new", func(t *testing.T) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		b.Skip(100)
		lookup := rolelease.SendLookup{Step: rolelease.LookupNew, Key: rolelease.AdmissionKey(3, recDigest), Lease: undecidedRecord(true)}
		if joined, err := rolelease.JoinKeepAgain(t.Context(), b, lookup, send(importDedupe)); !errors.Is(err, rolelease.ErrLookupUnbound) {
			t.Fatalf("a join after an undecided lease answers %+v, %v; want ErrLookupUnbound", joined, err)
		}
		lookup.Lease.Lease.Undecided = nil
		if joined, err := rolelease.JoinKeepAgain(t.Context(), b, lookup, send(importDedupe)); err != nil || joined.Join == nil {
			t.Fatalf("the same join after the decided lease answers %+v, %v", joined, err)
		}
	})
}
