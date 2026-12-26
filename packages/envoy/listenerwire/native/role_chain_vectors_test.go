//go:build natslive

package native_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type roleChainRequestValue struct {
	Kind         string  `json:"kind"`
	Session      string  `json:"session"`
	Continuation *string `json:"continuation"`
	Role         string  `json:"role"`
	Subject      string  `json:"subject"`
}

type roleChainRowValue struct {
	Successor    string `json:"successor"`
	Predecessor  string `json:"predecessor"`
	EffectiveEnd string `json:"effective_end"`
	State        string `json:"state"`
}

type roleChainAnswerValue struct {
	Outcome      string              `json:"outcome"`
	Rows         []roleChainRowValue `json:"rows"`
	Continuation *string             `json:"continuation"`
	RetryAfterMs uint64              `json:"retry_after_ms"`
	Reason       string              `json:"reason"`
	StreamID     string              `json:"stream_id"`
	Sequence     uint64              `json:"sequence"`
}

type roleChainVectors struct {
	Requests []struct {
		Name      string                `json:"name"`
		Encoded   string                `json:"encoded"`
		Bytes     *int                  `json:"bytes"`
		Decoded   roleChainRequestValue `json:"decoded"`
		Canonical *string               `json:"canonical"`
	} `json:"requests"`
	RequestRefusals []roleChainRequestRefusal `json:"request_refusals"`
	Answers         []struct {
		Name      string                 `json:"name"`
		Request   *roleChainRequestValue `json:"request"`
		Encoded   string                 `json:"encoded"`
		Bytes     *int                   `json:"bytes"`
		Decoded   roleChainAnswerValue   `json:"decoded"`
		Canonical *string                `json:"canonical"`
	} `json:"answers"`
	DecodeOnly []struct {
		Name    string                 `json:"name"`
		Request *roleChainRequestValue `json:"request"`
		Encoded string                 `json:"encoded"`
		Decoded roleChainAnswerValue   `json:"decoded"`
	} `json:"decode_only"`
	AnswerRefusals []struct {
		Name    string                 `json:"name"`
		Request *roleChainRequestValue `json:"request"`
		Encoded string                 `json:"encoded"`
		Splice  *byteSplice            `json:"splice"`
		Bytes   *int                   `json:"bytes"`
	} `json:"answer_refusals"`
	EncoderRefusals []struct {
		Name    string                 `json:"name"`
		Request *roleChainRequestValue `json:"request"`
		Answer  *roleChainAnswerValue  `json:"answer"`
	} `json:"encoder_refusals"`
	PageTake []roleChainTakeCase `json:"page_take"`
}

type roleChainRequestRefusal struct {
	Name    string      `json:"name"`
	Encoded string      `json:"encoded"`
	Splice  *byteSplice `json:"splice"`
	Bytes   *int        `json:"bytes"`
	Refusal string      `json:"refusal"`
}

type roleChainTakeCase struct {
	Name         string   `json:"name"`
	Continuation string   `json:"continuation"`
	Sessions     []string `json:"sessions"`
	State        string   `json:"state"`
	EffectiveEnd string   `json:"effective_end"`
	Take         int      `json:"take"`
	PageBytes    int      `json:"page_bytes"`
}

var roleChainFill = regexp.MustCompile(`\{\{(.)\*(\d+)\}\}`)

func readRoleChainVectors(t *testing.T) roleChainVectors {
	t.Helper()
	var raw json.RawMessage
	readVectors(t, "role-chain", &raw)
	expanded := roleChainFill.ReplaceAllStringFunc(string(raw), func(fill string) string {
		parts := roleChainFill.FindStringSubmatch(fill)
		count, err := strconv.Atoi(parts[2])
		if err != nil {
			t.Fatalf("fill %s: %v", fill, err)
		}
		return strings.Repeat(parts[1], count)
	})
	var v roleChainVectors
	if err := json.Unmarshal([]byte(expanded), &v); err != nil {
		t.Fatalf("decode the expanded role-chain vectors: %v", err)
	}
	return v
}

func (v *roleChainRequestValue) request() native.RoleChainRequest {
	if v == nil {
		return native.RoleChainRequest{}
	}
	request := native.RoleChainRequest{Kind: v.Kind, Session: v.Session, Role: v.Role, Subject: v.Subject}
	if v.Continuation != nil {
		request.Continuation = *v.Continuation
	}
	return request
}

func (v *roleChainRequestValue) writableRequest(t *testing.T) native.RoleChainRequest {
	t.Helper()
	request := v.request()
	switch {
	case v == nil:
	case v.Continuation != nil && *v.Continuation == "":
		t.Fatalf("the row's request has an empty-string continuation, which no Go request carries")
	case request == (native.RoleChainRequest{}):
		t.Fatalf("the row's request %+v reads as no request in Go", *v)
	default:
		if _, err := native.EncodeRoleChainRequest(request); err != nil {
			t.Fatalf("the row's request is one the request encoder refuses: %v", err)
		}
	}
	return request
}

func (v roleChainAnswerValue) answer(t *testing.T) native.RoleChainAnswer {
	t.Helper()
	answer := native.RoleChainAnswer{Outcome: v.Outcome, RetryAfterMs: v.RetryAfterMs, Reason: v.Reason, StreamID: v.StreamID, Sequence: v.Sequence}
	if v.Continuation != nil {
		answer.Continuation = *v.Continuation
	}
	for _, row := range v.Rows {
		end, err := time.Parse(time.RFC3339Nano, row.EffectiveEnd)
		if err != nil {
			t.Fatalf("effective_end %s: %v", row.EffectiveEnd, err)
		}
		answer.Rows = append(answer.Rows, native.RoleChainRow{Successor: row.Successor, Predecessor: row.Predecessor, EffectiveEnd: end, State: row.State})
	}
	return answer
}

func roleChainPlain(t *testing.T, a native.RoleChainAnswer) roleChainAnswerValue {
	t.Helper()
	plain := roleChainAnswerValue{Outcome: a.Outcome, RetryAfterMs: a.RetryAfterMs, Reason: a.Reason, StreamID: a.StreamID, Sequence: a.Sequence}
	if a.Outcome != native.RoleChainOutcomePage {
		return plain
	}
	if a.Continuation != "" {
		plain.Continuation = &a.Continuation
	}
	plain.Rows = []roleChainRowValue{}
	for _, row := range a.Rows {
		end, err := native.FormatNatsTimeStamp(row.EffectiveEnd)
		if err != nil {
			t.Fatalf("a decoded row's end: %v", err)
		}
		plain.Rows = append(plain.Rows, roleChainRowValue{Successor: row.Successor, Predecessor: row.Predecessor, EffectiveEnd: end, State: row.State})
	}
	return plain
}

func checkRoleChainBytes(t *testing.T, encoded string, want *int) {
	t.Helper()
	if want != nil && len(encoded) != *want {
		t.Fatalf("the expanded body is %d bytes, want %d", len(encoded), *want)
	}
}

func TestRoleChainRequestVectors(t *testing.T) {
	t.Parallel()
	v := readRoleChainVectors(t)
	atLeast(t, "requests", len(v.Requests), 17)
	atLeast(t, "request_refusals", len(v.RequestRefusals), 67)
	for _, vector := range v.Requests {
		t.Run(vector.Name, func(t *testing.T) {
			checkRoleChainBytes(t, vector.Encoded, vector.Bytes)
			request, err := native.DecodeRoleChainRequest([]byte(vector.Encoded))
			if err != nil {
				t.Fatalf("DecodeRoleChainRequest: %v", err)
			}
			if want := vector.Decoded.request(); request != want {
				t.Fatalf("request = %+v, want %+v", request, want)
			}
			want := vector.Encoded
			if vector.Canonical != nil {
				want = *vector.Canonical
			}
			if encoded, err := native.EncodeRoleChainRequest(request); err != nil || string(encoded) != want {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, want)
			}
		})
	}
	for _, vector := range v.RequestRefusals {
		t.Run(vector.Name, func(t *testing.T) {
			checkRoleChainBytes(t, vector.Encoded, vector.Bytes)
			request, err := native.DecodeRoleChainRequest(spliced(vector.Encoded, vector.Splice))
			var refusal *native.RoleChainRequestError
			if !errors.As(err, &refusal) {
				t.Fatalf("taken as %+v (%v), want refused %s", request, err, vector.Refusal)
			}
			if refusal.Reason != vector.Refusal {
				t.Fatalf("refused %s (%v), want %s", refusal.Reason, err, vector.Refusal)
			}
		})
	}
	for _, vector := range v.EncoderRefusals {
		if vector.Answer != nil {
			continue
		}
		t.Run(vector.Name, func(t *testing.T) {
			if encoded, err := native.EncodeRoleChainRequest(vector.Request.request()); err == nil {
				t.Fatalf("wrote %s", encoded)
			}
		})
	}

	sweep := native.RoleChainRequest{Kind: native.RoleChainKindSweepWatermark, Role: "legion-infra-architect", Subject: "notifications.envoy.mailbox.role.INFRA.legion-infra-architect"}
	first := native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: "ses_d"}
	for _, extra := range []struct {
		name    string
		request native.RoleChainRequest
		set     func(*native.RoleChainRequest)
	}{
		{"a session beside sweep_watermark", sweep, func(r *native.RoleChainRequest) { r.Session = "ses_d" }},
		{"a continuation beside sweep_watermark", sweep, func(r *native.RoleChainRequest) { r.Continuation = "Q2hhaW4tcGFnZS0y" }},
		{"a role beside chain", first, func(r *native.RoleChainRequest) { r.Role = sweep.Role }},
		{"a subject beside chain", first, func(r *native.RoleChainRequest) { r.Subject = sweep.Subject }},
	} {
		t.Run(extra.name, func(t *testing.T) {
			if _, err := native.EncodeRoleChainRequest(extra.request); err != nil {
				t.Fatalf("the request without the extra field: %v", err)
			}
			extra.set(&extra.request)
			if encoded, err := native.EncodeRoleChainRequest(extra.request); err == nil {
				t.Fatalf("wrote %s", encoded)
			}
		})
	}
}

func TestRoleChainAnswerVectors(t *testing.T) {
	t.Parallel()
	v := readRoleChainVectors(t)
	atLeast(t, "answers", len(v.Answers), 41)
	atLeast(t, "decode_only", len(v.DecodeOnly), 1)
	atLeast(t, "answer_refusals", len(v.AnswerRefusals), 78)
	atLeast(t, "encoder_refusals", len(v.EncoderRefusals), 27)
	for _, vector := range v.Answers {
		t.Run(vector.Name, func(t *testing.T) {
			checkRoleChainBytes(t, vector.Encoded, vector.Bytes)
			request := vector.Request.request()
			answer, err := native.DecodeRoleChainAnswer([]byte(vector.Encoded), request)
			if err != nil {
				t.Fatalf("DecodeRoleChainAnswer: %v", err)
			}
			if got := roleChainPlain(t, answer); !reflect.DeepEqual(got, vector.Decoded) {
				t.Fatalf("answer = %+v, want %+v", got, vector.Decoded)
			}
			want := vector.Encoded
			if vector.Canonical != nil {
				want = *vector.Canonical
			}
			if encoded, err := native.EncodeRoleChainAnswer(answer, request); err != nil || string(encoded) != want {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, want)
			}
		})
	}
	for _, vector := range v.DecodeOnly {
		t.Run(vector.Name, func(t *testing.T) {
			request := vector.Request.request()
			answer, err := native.DecodeRoleChainAnswer([]byte(vector.Encoded), request)
			if err != nil {
				t.Fatalf("DecodeRoleChainAnswer: %v", err)
			}
			if got := roleChainPlain(t, answer); !reflect.DeepEqual(got, vector.Decoded) {
				t.Fatalf("answer = %+v, want %+v", got, vector.Decoded)
			}
			if encoded, err := native.EncodeRoleChainAnswer(answer, request); err == nil {
				t.Fatalf("wrote %s", encoded)
			}
		})
	}
	for _, vector := range v.AnswerRefusals {
		t.Run(vector.Name, func(t *testing.T) {
			checkRoleChainBytes(t, vector.Encoded, vector.Bytes)
			request := vector.Request.writableRequest(t)
			if answer, err := native.DecodeRoleChainAnswer(spliced(vector.Encoded, vector.Splice), request); err == nil {
				t.Fatalf("taken as %+v, want refused", answer)
			}
		})
	}
	for _, vector := range v.EncoderRefusals {
		if vector.Answer == nil {
			continue
		}
		t.Run(vector.Name, func(t *testing.T) {
			request := vector.Request.writableRequest(t)
			if encoded, err := native.EncodeRoleChainAnswer(vector.Answer.answer(t), request); err == nil {
				t.Fatalf("wrote %s", encoded)
			}
		})
	}

	first := native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: "ses_d"}
	continued := native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: "ses_d", Continuation: "Q2hhaW4tcGFnZS0y"}
	sweep := native.RoleChainRequest{Kind: native.RoleChainKindSweepWatermark, Role: "legion-infra-architect", Subject: "notifications.envoy.mailbox.role.INFRA.legion-infra-architect"}
	row := native.RoleChainRow{Successor: "ses_d", Predecessor: "ses_c", EffectiveEnd: time.Unix(1766434868, 183085123), State: native.RoleChainStateLive}
	watermark := native.RoleChainAnswer{Outcome: native.RoleChainOutcomeWatermark, StreamID: "0123456789abcdef0123456789abcdef", Sequence: 7}
	for _, extra := range []struct {
		name    string
		request native.RoleChainRequest
		answer  native.RoleChainAnswer
		set     func(*native.RoleChainAnswer)
	}{
		{"rows beside restart", continued, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRestart}, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{row} }},
		{"a continuation beside restart", continued, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRestart}, func(a *native.RoleChainAnswer) { a.Continuation = "Q2hhaW4tcGFnZS0z" }},
		{"retry_after_ms beside a page", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: []native.RoleChainRow{row}}, func(a *native.RoleChainAnswer) { a.RetryAfterMs = 1000 }},
		{"a reason beside a page", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: []native.RoleChainRow{row}}, func(a *native.RoleChainAnswer) { a.Reason = native.RoleChainRefusalMalformed }},
		{"rows beside unavailable", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: 1000}, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{row} }},
		{"a continuation beside unavailable", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: 1000}, func(a *native.RoleChainAnswer) { a.Continuation = "Q2hhaW4tcGFnZS0z" }},
		{"a reason beside unavailable", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: 1000}, func(a *native.RoleChainAnswer) { a.Reason = native.RoleChainRefusalMalformed }},
		{"retry_after_ms beside refused", native.RoleChainRequest{}, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRefused, Reason: native.RoleChainRefusalMalformed}, func(a *native.RoleChainAnswer) { a.RetryAfterMs = 1000 }},
		{"rows beside a watermark", sweep, watermark, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{row} }},
		{"empty rows beside a watermark", sweep, watermark, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{} }},
		{"a continuation beside a watermark", sweep, watermark, func(a *native.RoleChainAnswer) { a.Continuation = "Q2hhaW4tcGFnZS0z" }},
		{"retry_after_ms beside a watermark", sweep, watermark, func(a *native.RoleChainAnswer) { a.RetryAfterMs = 1000 }},
		{"a reason beside a watermark", sweep, watermark, func(a *native.RoleChainAnswer) { a.Reason = native.RoleChainRefusalMalformed }},
		{"a stream_id beside a page", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: []native.RoleChainRow{row}}, func(a *native.RoleChainAnswer) { a.StreamID = watermark.StreamID }},
		{"a sequence beside unavailable", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: 1000}, func(a *native.RoleChainAnswer) { a.Sequence = 7 }},
		{"a stream_id beside refused", native.RoleChainRequest{}, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRefused, Reason: native.RoleChainRefusalMalformed}, func(a *native.RoleChainAnswer) { a.StreamID = watermark.StreamID }},
		{"an empty rows beside restart", continued, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRestart}, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{} }},
		{"an empty rows beside unavailable", first, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: 1000}, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{} }},
		{"an empty rows beside refused", native.RoleChainRequest{}, native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRefused, Reason: native.RoleChainRefusalMalformed}, func(a *native.RoleChainAnswer) { a.Rows = []native.RoleChainRow{} }},
	} {
		t.Run(extra.name, func(t *testing.T) {
			if _, err := native.EncodeRoleChainAnswer(extra.answer, extra.request); err != nil {
				t.Fatalf("the answer without the extra field: %v", err)
			}
			extra.set(&extra.answer)
			if encoded, err := native.EncodeRoleChainAnswer(extra.answer, extra.request); err == nil {
				t.Fatalf("wrote %s", encoded)
			}
		})
	}
}

func TestRoleChainAnswerOfARequestTheEncoderRefuses(t *testing.T) {
	t.Parallel()
	restart := []byte(`{"protocol":1,"outcome":"restart"}`)
	unavailable := []byte(`{"protocol":1,"outcome":"unavailable","retry_after_ms":1000}`)
	for _, tc := range []struct {
		name    string
		request native.RoleChainRequest
	}{
		{"an empty session beside a continuation", native.RoleChainRequest{Continuation: "Q2hhaW4tcGFnZS0y"}},
		{"a chain request with an empty session beside a continuation", native.RoleChainRequest{Kind: native.RoleChainKindChain, Continuation: "Q2hhaW4tcGFnZS0y"}},
		{"a chain request with an empty session and no continuation", native.RoleChainRequest{Kind: native.RoleChainKindChain}},
		{"a session id with a dot", native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: "ses.d", Continuation: "Q2hhaW4tcGFnZS0y"}},
		{"a kind this version does not know", native.RoleChainRequest{Kind: "sweep_watermark_v2", Session: "ses_d", Continuation: "Q2hhaW4tcGFnZS0y"}},
		{"a continuation outside the base64url alphabet", native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: "ses_d", Continuation: "Q2hh+W4"}},
		{"a sweep_watermark request with an empty role", native.RoleChainRequest{Kind: native.RoleChainKindSweepWatermark, Subject: "notifications.envoy.mailbox.role.INFRA.legion-infra-architect"}},
		{"a sweep_watermark request for another role's mailbox", native.RoleChainRequest{Kind: native.RoleChainKindSweepWatermark, Role: "legion-infra-architect", Subject: "notifications.envoy.mailbox.role.INFRA.legion-infra-reviewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := native.EncodeRoleChainRequest(tc.request); err == nil {
				t.Fatalf("EncodeRoleChainRequest(%+v) took the request", tc.request)
			}
			for _, raw := range [][]byte{restart, unavailable} {
				if answer, err := native.DecodeRoleChainAnswer(raw, tc.request); err == nil {
					t.Errorf("DecodeRoleChainAnswer(%s, %+v) = %+v, want a refusal", raw, tc.request, answer)
				}
			}
			if encoded, err := native.EncodeRoleChainAnswer(native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRestart}, tc.request); err == nil {
				t.Errorf("EncodeRoleChainAnswer(restart, %+v) wrote %s", tc.request, encoded)
			}
			if encoded, err := native.EncodeRoleChainAnswer(native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: 1000}, tc.request); err == nil {
				t.Errorf("EncodeRoleChainAnswer(unavailable, %+v) wrote %s", tc.request, encoded)
			}
		})
	}
}

func roleChainTakeRows(t *testing.T, vector roleChainTakeCase) ([]native.RoleChainRow, []int) {
	t.Helper()
	end, err := time.Parse(time.RFC3339Nano, vector.EffectiveEnd)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]native.RoleChainRow, 0, len(vector.Sessions)-1)
	rowBytes := make([]int, 0, len(vector.Sessions)-1)
	for i, predecessor := range vector.Sessions[1:] {
		row := native.RoleChainRow{Successor: vector.Sessions[i], Predecessor: predecessor, EffectiveEnd: end, State: vector.State}
		bytes, err := native.RoleChainRowBytes(row)
		if err != nil {
			t.Fatalf("RoleChainRowBytes: %v", err)
		}
		rows, rowBytes = append(rows, row), append(rowBytes, bytes)
	}
	return rows, rowBytes
}

func TestRoleChainPageTakeVectors(t *testing.T) {
	t.Parallel()
	v := readRoleChainVectors(t)
	atLeast(t, "page_take", len(v.PageTake), 15)
	for _, vector := range v.PageTake {
		t.Run(vector.Name, func(t *testing.T) {
			rows, rowBytes := roleChainTakeRows(t, vector)
			take := native.RoleChainPageTake(rowBytes)
			if take != vector.Take {
				t.Fatalf("take %d, want %d", take, vector.Take)
			}
			sum := native.RoleChainPageMetadataMaxBytes + take - 1
			for _, bytes := range rowBytes[:take] {
				sum += bytes
			}
			if sum != vector.PageBytes {
				t.Fatalf("the take's sum is %d bytes, want %d", sum, vector.PageBytes)
			}
			page, err := native.EncodeRoleChainAnswer(
				native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage, Rows: rows[:take], Continuation: vector.Continuation},
				native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: vector.Sessions[0]},
			)
			if err != nil || len(page) != vector.PageBytes {
				t.Fatalf("the page is %d bytes (%v), want %d", len(page), err, vector.PageBytes)
			}
		})
	}
}

const goJSONMaxDepth = 10000

var (
	roleChainProtocolField = regexp.MustCompile(`"protocol":(-?[0-9][0-9.eE+-]*)`)
	wholeNumberToken       = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	fractionDigits         = regexp.MustCompile(`\.([0-9]+)Z$`)
)

func protocolOfItsForm(encoded string) (uint64, bool) {
	matches := roleChainProtocolField.FindAllStringSubmatch(encoded, -1)
	if len(matches) != 1 || !wholeNumberToken.MatchString(matches[0][1]) {
		return 0, false
	}
	value, err := strconv.ParseUint(matches[0][1], 10, 64)
	return value, err == nil && value <= native.JSONSequenceMax
}

func jsonNesting(text string) (depth int, trailing bool) {
	level, closedAt, inString := 0, -1, false
	for at := 0; at < len(text); at++ {
		switch c := text[at]; {
		case inString:
			if c == '\\' {
				at++
			} else if c == '"' {
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			level++
			depth = max(depth, level)
		case c == '}' || c == ']':
			level--
			if level == 0 && closedAt < 0 {
				closedAt = at
			}
		}
	}
	return depth, closedAt >= 0 && strings.TrimSpace(text[closedAt+1:]) != ""
}

func holdsLoneSurrogate(text string) bool {
	unit := func(at int) int {
		if at+6 > len(text) || text[at] != '\\' || text[at+1] != 'u' {
			return -1
		}
		value, err := strconv.ParseUint(text[at+2:at+6], 16, 16)
		if err != nil {
			return -1
		}
		return int(value)
	}
	for at := 0; at < len(text); at++ {
		if text[at] != '\\' {
			continue
		}
		switch first := unit(at); {
		case first >= 0xd800 && first <= 0xdbff:
			if second := unit(at + 6); second < 0xdc00 || second > 0xdfff {
				return true
			}
			at += 11
		case first >= 0xdc00 && first <= 0xdfff:
			return true
		case first < 0:
			at++
		default:
			at += 5
		}
	}
	return false
}

func TestRoleChainVectorClasses(t *testing.T) {
	t.Parallel()
	v := readRoleChainVectors(t)

	t.Run("a body fault refuses a request malformed whose protocol is of its form and not 1, for each fault", func(t *testing.T) {
		faults := []struct {
			name  string
			holds func(encoded string, body []byte) bool
		}{
			{"bytes after the object", func(encoded string, _ []byte) bool { _, trailing := jsonNesting(encoded); return trailing }},
			{"bytes that are not UTF-8", func(_ string, body []byte) bool { return !utf8.Valid(body) }},
			{"a lone surrogate", func(encoded string, _ []byte) bool { return holdsLoneSurrogate(encoded) }},
			{"a JSON list", func(encoded string, _ []byte) bool {
				trimmed := strings.TrimSpace(encoded)
				return json.Valid([]byte(trimmed)) && strings.HasPrefix(trimmed, "[")
			}},
			{"a body opening 10,001 levels", func(encoded string, _ []byte) bool { depth, _ := jsonNesting(encoded); return depth > goJSONMaxDepth }},
			{"a body past the request bound", func(encoded string, _ []byte) bool { return len(encoded) > native.RoleChainRequestMaxBytes }},
		}
		for _, fault := range faults {
			if !slices.ContainsFunc(v.RequestRefusals, func(vector roleChainRequestRefusal) bool {
				protocol, ofItsForm := protocolOfItsForm(vector.Encoded)
				return vector.Refusal == native.RoleChainRefusalMalformed && ofItsForm && protocol != native.RoleChainProtocol &&
					fault.holds(vector.Encoded, spliced(vector.Encoded, vector.Splice))
			}) {
				t.Errorf("no request refused malformed for %s carries a protocol of its form other than 1", fault.name)
			}
		}
	})

	t.Run("the take cases at the page byte bound give ends of each length from 0 to 9 fraction digits", func(t *testing.T) {
		var lengths []int
		for _, vector := range v.PageTake {
			if vector.PageBytes != native.RoleChainAnswerMaxBytes {
				continue
			}
			digits := 0
			if match := fractionDigits.FindStringSubmatch(vector.EffectiveEnd); match != nil {
				digits = len(match[1])
			}
			lengths = append(lengths, digits)
		}
		slices.Sort(lengths)
		if got, want := slices.Compact(lengths), []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}; !slices.Equal(got, want) {
			t.Errorf("the fraction digits of the ends at the bound are %v, want %v", got, want)
		}
	})

	t.Run("a take case stops at the first row that does not fit while a later row fits what is left", func(t *testing.T) {
		if !slices.ContainsFunc(v.PageTake, func(vector roleChainTakeCase) bool {
			_, rowBytes := roleChainTakeRows(t, vector)
			take := native.RoleChainPageTake(rowBytes)
			used := native.RoleChainPageMetadataMaxBytes + take - 1
			for _, bytes := range rowBytes[:take] {
				used += bytes
			}
			return take < len(rowBytes) && slices.ContainsFunc(rowBytes[take+1:], func(bytes int) bool {
				return used+1+bytes <= native.RoleChainAnswerMaxBytes
			})
		}) {
			t.Error("no take case has a row after the first that does not fit which would fit what is left")
		}
	})
}
