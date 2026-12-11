package pendingcap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type judgment struct {
	Property string `json:"property"`
	Status   string `json:"status"`
	Reason   string `json:"reason"`
}

type measurement struct {
	Execution        uint64               `json:"execution"`
	Fingerprint      string               `json:"fingerprint"`
	Kind             string               `json:"kind"`
	Mode             string               `json:"mode"`
	Warmups          int                  `json:"warmups"`
	ExecutionOrdinal int                  `json:"execution_ordinal"`
	Envelope         explaintest.Envelope `json:"envelope"`
}

type pageCharge struct {
	Connection  uint64  `json:"connection"`
	Transaction uint64  `json:"transaction"`
	C           int     `json:"C"`
	Selectors   int     `json:"selectors"`
	Loaders     int     `json:"loaders"`
	S           float64 `json:"S"`
	H           float64 `json:"H"`
	T           float64 `json:"T"`
	Mode        string  `json:"mode"`
}

// httpExchange holds only response-side facts observed by the transparent
// loopback forwarder for one downstream /v1/pending call. Request credentials
// (Authorization, Cookie, tokens) are never stored or logged.
type httpExchange struct {
	Status      int
	ContentType string
	RetryAfter  string
	Body        []byte
}

// httpComparison is the safe, credential-free evidence record for same-call
// Dispatch v1 byte-for-byte comparison.
type httpComparison struct {
	ObservedCount     int    `json:"observed_count"`
	BrokerStatus      int    `json:"broker_status,omitempty"`
	CallerStatus      int    `json:"caller_status"`
	BrokerRetryAfter  string `json:"broker_retry_after,omitempty"`
	CallerRetryAfter  string `json:"caller_retry_after,omitempty"`
	BrokerContentType string `json:"broker_content_type,omitempty"`
	BrokerBodySHA256  string `json:"broker_body_sha256,omitempty"`
	CallerBodySHA256  string `json:"caller_body_sha256"`
	ExactByteMatch    bool   `json:"exact_byte_match"`
	BrokerRefusalBody string `json:"broker_refusal_body,omitempty"`
	CallerRefusalBody string `json:"caller_refusal_body,omitempty"`
}

type report struct {
	Version        int             `json:"version"`
	Capture        pgrelay.Capture `json:"capture"`
	Background     []uint64        `json:"background,omitempty"`
	Judgments      []judgment      `json:"judgments"`
	Measurements   []measurement   `json:"measurements"`
	Charges        []pageCharge    `json:"charges"`
	Snapshot       string          `json:"snapshot"`
	ReplayStarted  time.Time       `json:"replay_started,omitempty"`
	ReplayEnded    time.Time       `json:"replay_ended,omitempty"`
	HTTPStatus     int             `json:"http_status,omitempty"`
	Response       json.RawMessage `json:"response,omitempty"`
	ResponseSHA256 string          `json:"response_sha256,omitempty"`
	CallBegin      string          `json:"call_begin,omitempty"`
	CallEnd        string          `json:"call_end,omitempty"`
	V1Comparison   *httpComparison `json:"v1_comparison,omitempty"`
	complete       map[uint64]bool
}

func unknown(reason string) report {
	return report{
		Version:   1,
		Judgments: []judgment{{Property: "accounting", Status: "UNKNOWN", Reason: reason}},
	}
}

func (r *report) judge(property string, ok bool, reason string) {
	status := "PASS"
	if !ok {
		status = "FAIL"
	}
	r.Judgments = append(r.Judgments, judgment{Property: property, Status: status, Reason: reason})
}

func (r report) withUnknown(reason string) report {
	r.Judgments = append(r.Judgments, judgment{Property: "accounting", Status: "UNKNOWN", Reason: reason})
	return r
}

// Retain the response digest and the shell redactor's allowlisted shape, not
// pending payloads, approval URLs or continuation bytes.
func (r *report) recordResponse(status int, body []byte) {
	digest := sha256.Sum256(body)
	r.HTTPStatus = status
	r.ResponseSHA256 = hex.EncodeToString(digest[:])
	redacted, err := redactResponse(body)
	if err != nil {
		*r = r.withUnknown("actual HTTP response cannot be redacted")
		return
	}
	r.Response = redacted
}

func redactResponse(body []byte) (json.RawMessage, error) {
	var input map[string]json.RawMessage
	if err := json.Unmarshal(body, &input); err != nil {
		return nil, err
	}
	if input == nil {
		return json.RawMessage("null"), nil
	}
	output := map[string]json.RawMessage{}
	for _, key := range []string{"code", "total", "limit", "offset"} {
		if value, ok := input[key]; ok && strings.TrimSpace(string(value)) != "null" {
			output[key] = value
		}
	}
	for _, key := range []string{"pending", "items"} {
		value, ok := input[key]
		if !ok {
			continue
		}
		if strings.TrimSpace(string(value)) == "null" {
			output[key] = value
			continue
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(value, &rows); err != nil {
			return nil, err
		}
		identities := make([]map[string]json.RawMessage, 0, len(rows))
		for _, row := range rows {
			id, ok := row["record_id"]
			if !ok {
				id = json.RawMessage("null")
			}
			identities = append(identities, map[string]json.RawMessage{"record_id": id})
		}
		encoded, err := json.Marshal(identities)
		if err != nil {
			return nil, err
		}
		output[key] = encoded
	}
	if value, ok := input["next_after"]; ok {
		var cursor string
		if json.Unmarshal(value, &cursor) == nil && cursor != "" {
			output["next_after"] = json.RawMessage(`"<continuation>"`)
		} else {
			output["next_after"] = value
		}
	}
	return json.Marshal(output)
}

// budget is the single predicate shared by actual explicit/unmarked page
// measurements and deliberately changed fixed-C measurement controls.
func budget(c pageCharge) bool {
	return c.C <= 101 && c.S < 454 && c.H <= 41*float64(c.C) && c.T <= 4594
}

func budgetControls() []judgment {
	var out []judgment
	for _, route := range []string{"explicit", "unmarked"} {
		for _, tc := range []struct {
			name string
			s, h float64
			want bool
		}{
			{"S453_H82_passes", 453, 82, true},
			{"S454_fails", 454, 82, false},
			{"H83_fails", 453, 83, false},
		} {
			got := budget(pageCharge{C: 2, S: tc.s, H: tc.h, T: tc.s + tc.h})
			status := "PASS"
			if got != tc.want {
				status = "FAIL"
			}
			out = append(out, judgment{
				Property: route + "-" + tc.name,
				Status:   status,
				Reason:   fmt.Sprintf("changed measurement at fixed C=2: S=%g H=%g T=%g accepted=%t want=%t", tc.s, tc.h, tc.s+tc.h, got, tc.want),
			})
		}
	}
	return out
}

func compareSameCallHTTP(observed []httpExchange, callerStatus int, callerRetryAfter string, callerBody []byte) (judgment, *httpComparison) {
	callerSum := sha256.Sum256(callerBody)
	comp := &httpComparison{
		ObservedCount:    len(observed),
		CallerStatus:     callerStatus,
		CallerRetryAfter: callerRetryAfter,
		CallerBodySHA256: hex.EncodeToString(callerSum[:]),
	}
	if callerStatus >= 400 {
		comp.CallerRefusalBody = string(callerBody)
	}
	if len(observed) != 1 {
		return judgment{
			Property: "v1-same-call-bytes",
			Status:   "UNKNOWN",
			Reason:   fmt.Sprintf("observed %d downstream broker /v1/pending exchanges in call window, want 1", len(observed)),
		}, comp
	}
	broker := observed[0]
	brokerSum := sha256.Sum256(broker.Body)
	comp.BrokerStatus = broker.Status
	comp.BrokerRetryAfter = broker.RetryAfter
	comp.BrokerContentType = broker.ContentType
	comp.BrokerBodySHA256 = hex.EncodeToString(brokerSum[:])
	if broker.Status >= 400 {
		comp.BrokerRefusalBody = string(broker.Body)
	}
	exact := broker.Status == callerStatus && broker.RetryAfter == callerRetryAfter && bytes.Equal(broker.Body, callerBody)
	comp.ExactByteMatch = exact
	if !exact {
		return judgment{
			Property: "v1-same-call-bytes",
			Status:   "FAIL",
			Reason: fmt.Sprintf("same-call v1 mismatch: status=%d/%d retry_after=%q/%q sha256=%s/%s",
				broker.Status, callerStatus, broker.RetryAfter, callerRetryAfter, comp.BrokerBodySHA256, comp.CallerBodySHA256),
		}, comp
	}
	return judgment{
		Property: "v1-same-call-bytes",
		Status:   "PASS",
		Reason:   fmt.Sprintf("same-call v1 exact match: status=%d retry_after=%q sha256=%s", callerStatus, callerRetryAfter, comp.CallerBodySHA256),
	}, comp
}

func controlSQL(sql string) bool {
	switch strings.ToLower(strings.TrimSpace(sql)) {
	case "begin", "begin isolation level repeatable read read only", "commit", "rollback":
		return true
	}
	return false
}

var pendingRelations = regexp.MustCompile(`(?i)\b(from|join)\s+(credential_requests|requests|pending_memberships)\b`)
var membershipRelations = regexp.MustCompile(`(?i)\b(?:pending_memberships|pending_membership_generations)\b`)
var replayMutation = regexp.MustCompile(`(?i)\b(?:insert|update|delete|merge)\b`)
var replayRowLock = regexp.MustCompile(`(?i)\bfor\s+(?:no\s+key\s+update|key\s+share|update|share)\b`)
var replaySideEffect = regexp.MustCompile(`(?i)\b(?:set_config|pg_notify|nextval|setval|pg_(?:try_)?advisory[a-z0-9_]*|pg_sleep(?:_for|_until)?)"?\s*\(`)

func isReadSQL(sql string) bool {
	lower := strings.ToLower(strings.TrimSpace(sql))
	return strings.HasPrefix(lower, "select") || strings.HasPrefix(lower, "with")
}

// These checks are conservative: an uncertain background statement is retained
// but never run in the direct read-only replay transaction.
func sideEffectFreeSQL(sql string) bool {
	return isReadSQL(sql) && !replayMutation.MatchString(sql) &&
		!replayRowLock.MatchString(sql) && !replaySideEffect.MatchString(sql)
}

func kind(e pgrelay.Execution) string {
	if len(e.Results) == 1 {
		f := e.Results[0].Fields
		if len(f) == 5 &&
			f[0].Name == "generation" &&
			f[1].Name == "ready" &&
			f[2].Name == "record_id" &&
			f[3].Name == "created_at" &&
			f[4].Name == "family" {
			return "selector"
		}
		if len(f) >= 11 &&
			f[0].Name == "id" &&
			f[1].Name == "kind" &&
			len(e.Parameters) == 1 &&
			strings.Contains(strings.ToLower(e.SQL), "cr.id = any($1::text[])") {
			return "loader"
		}
	}
	if controlSQL(e.SQL) {
		return "control"
	}
	if len(e.Results) == 1 && e.Results[0].Empty {
		return "ping"
	}
	if isReadSQL(e.SQL) && pendingRelations.MatchString(e.SQL) {
		return "forbidden"
	}
	return "other"
}

func requiredEvidence(e pgrelay.Execution, pageTxs map[txKey]bool) bool {
	return e.SQL == "" || pageTxs[txKey{e.Connection, e.Transaction}] ||
		kind(e) == "forbidden" || membershipRelations.MatchString(e.SQL)
}

func validate(c pgrelay.Capture, pageTxs map[txKey]bool) (map[uint64]bool, error) {
	if c.Version != 1 || c.Through == 0 {
		return nil, errors.New("missing or unsupported protocol ledger")
	}
	frames := map[uint64]pgrelay.Frame{}
	var last uint64
	for _, f := range c.Frames {
		if f.Seq <= last || f.Seq > c.Through || f.Connection == 0 || f.Kind == 'p' || f.Kind == 'R' || f.Kind == 'K' {
			return nil, errors.New("tampered frame ordering or forbidden frame")
		}
		last = f.Seq
		frames[f.Seq] = f
	}
	for _, issue := range c.Issues {
		background := false
		for _, e := range c.Executions {
			if e.Connection == issue.Connection && e.Start <= issue.Seq && (e.Ready == 0 || issue.Seq <= e.Ready) {
				if requiredEvidence(e, pageTxs) {
					return nil, errors.New("ledger issue affects required pending evidence")
				}
				background = true
			}
		}
		if !background {
			return nil, errors.New("unassociated protocol ledger issue")
		}
	}
	complete := make(map[uint64]bool, len(c.Executions))
	seen := map[uint64]bool{}
	for _, e := range c.Executions {
		err := validateExecution(c, frames, e)
		if seen[e.ID] {
			err = errors.New("duplicate execution identity")
		}
		seen[e.ID] = true
		if err != nil {
			if requiredEvidence(e, pageTxs) {
				return nil, err
			}
			continue
		}
		complete[e.ID] = true
	}
	return complete, nil
}

func validateExecution(c pgrelay.Capture, frames map[uint64]pgrelay.Frame, e pgrelay.Execution) error {
	start, ok := frames[e.Start]
	end, eok := frames[e.End]
	ready, rok := frames[e.Ready]
	if e.ID != e.Start || !ok || !eok || !rok ||
		start.Direction != "client" || (start.Kind != 'E' && start.Kind != 'Q') ||
		end.Direction != "server" || (end.Kind != 'C' && end.Kind != 'I') ||
		ready.Kind != 'Z' || ready.Direction != "server" ||
		start.Connection != e.Connection || end.Connection != e.Connection || ready.Connection != e.Connection ||
		e.End <= e.Start || e.Ready <= e.End || e.Transaction == 0 || e.PID == 0 ||
		e.ErrorCode != "" || e.Skipped || len(e.Results) == 0 {
		return errors.New("incomplete, mismatched or failed execution association")
	}
	if c.WindowStart != 0 && (e.Start <= c.WindowStart || e.Ready >= c.WindowEnd) {
		return errors.New("required execution crosses a nonce boundary")
	}
	if e.Seal == "" || e.Seal != e.EvidenceSeal() {
		return errors.New("tampered execution evidence checksum")
	}
	if len(e.OIDs) != len(e.Parameters) {
		return errors.New("parameter OID provenance missing")
	}
	for i := range e.Parameters {
		if _, ok := pgrelay.Format(e.ParameterFormats, i, len(e.Parameters)); !ok {
			return errors.New("invalid parameter format vector")
		}
	}
	for _, result := range e.Results {
		if result.Suspended {
			return errors.New("suspended portal is not a complete result")
		}
		for _, row := range result.Rows {
			if len(row) != len(result.Fields) {
				return errors.New("incomplete result row")
			}
		}
	}
	return nil
}

func decodeArgs(m *pgtype.Map, e pgrelay.Execution) ([]any, error) {
	args := make([]any, len(e.Parameters))
	for i, raw := range e.Parameters {
		f, ok := pgrelay.Format(e.ParameterFormats, i, len(e.Parameters))
		if !ok {
			return nil, errors.New("invalid parameter format vector")
		}
		typ, ok := m.TypeForOID(e.OIDs[i])
		if !ok {
			return nil, fmt.Errorf("unknown captured parameter OID %d", e.OIDs[i])
		}
		value, err := typ.Codec.DecodeValue(m, e.OIDs[i], f, raw)
		if err != nil {
			return nil, fmt.Errorf("cannot decode captured binding %d: %w", i+1, err)
		}
		encoded, err := m.Encode(e.OIDs[i], f, value, []byte{})
		if err != nil || !pgrelay.EqualBytes(raw, encoded) {
			return nil, fmt.Errorf("captured binding %d fails exact format round trip", i+1)
		}
		args[i] = value
	}
	return args, nil
}

func values(m *pgtype.Map, r pgrelay.Result) ([][]any, error) {
	out := make([][]any, len(r.Rows))
	for i, row := range r.Rows {
		out[i] = make([]any, len(row))
		for j, raw := range row {
			f := r.Fields[j]
			typ, ok := m.TypeForOID(f.OID)
			if !ok {
				return nil, fmt.Errorf("unknown result OID %d", f.OID)
			}
			v, err := typ.Codec.DecodeValue(m, f.OID, f.Format, raw)
			if err != nil {
				return nil, fmt.Errorf("undecodable result value at row %d col %d: %w", i, j, err)
			}
			out[i][j] = v
		}
	}
	return out, nil
}

func selected(m *pgtype.Map, e pgrelay.Execution) ([]string, error) {
	rows, err := values(m, e.Results[0])
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, row := range rows {
		if row[2] != nil {
			id, ok := row[2].(string)
			if !ok {
				return nil, errors.New("non-text candidate identity")
			}
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func sameSet(a, b []string) bool {
	a = slices.Clone(a)
	b = slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func loaderIDs(args []any) ([]string, bool) {
	if len(args) != 1 {
		return nil, false
	}
	switch v := args[0].(type) {
	case []string:
		return v, true
	case []any:
		out := make([]string, len(v))
		for i, x := range v {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out[i] = s
		}
		return out, true
	}
	return nil, false
}

// equivalent checks complete result tuple equality (command tag, field names,
// OIDs, formats, row count, and exact bytes with NULL distinct from empty).
func equivalent(m *pgtype.Map, e pgrelay.Execution, got *pgconn.Result) error {
	if len(e.Results) != 1 {
		return errors.New("multi-command query cannot be semantically replayed as one statement")
	}
	want := e.Results[0]
	if got.Err != nil || got.CommandTag.String() != want.Tag || len(got.FieldDescriptions) != len(want.Fields) || len(got.Rows) != len(want.Rows) {
		return errors.New("replay completion or result shape mismatch")
	}
	for i, f := range got.FieldDescriptions {
		gotField := pgrelay.Field{Name: f.Name, OID: f.DataTypeOID, Format: f.Format}
		if gotField != want.Fields[i] {
			return errors.New("replay field or format mismatch")
		}
	}
	for i, row := range got.Rows {
		if len(row) != len(want.Rows[i]) {
			return errors.New("replay row width mismatch")
		}
		for j, v := range row {
			if !pgrelay.EqualBytes(v, want.Rows[i][j]) {
				return errors.New("semantic replay mismatch")
			}
		}
	}
	return nil
}

type txKey struct {
	connection, transaction uint64
}

func inspect(c pgrelay.Capture, expectedPages int, probe bool, m *pgtype.Map) (report, map[txKey]bool, error) {
	// Classify page transactions before requiring completed protocol evidence;
	// unrelated in-flight and failed background operations remain in Capture.
	r := report{
		Version:  1,
		Capture:  c,
		Snapshot: "new direct read-only REPEATABLE READ frozen-corpus replay; not the original HTTP snapshot",
	}
	groups := map[txKey][]pgrelay.Execution{}
	pageTxs := map[txKey]bool{}
	var order []txKey
	for _, e := range c.Executions {
		k := txKey{e.Connection, e.Transaction}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], e)
		if kind(e) == "selector" || kind(e) == "loader" {
			pageTxs[k] = true
		}
	}
	complete, err := validate(c, pageTxs)
	if err != nil {
		return r.withUnknown(err.Error()), nil, err
	}
	r.complete = complete
	pages := 0
	for _, k := range order {
		es := groups[k]
		var selectors, loaders []pgrelay.Execution
		for _, e := range es {
			switch kind(e) {
			case "selector":
				selectors = append(selectors, e)
			case "loader":
				loaders = append(loaders, e)
			}
		}
		if len(selectors) == 0 && len(loaders) == 0 {
			for _, e := range es {
				knd := kind(e)
				if knd == "forbidden" {
					r.judge("no-forbidden-read", false, "forbidden complete/count read outside page transaction")
				} else if knd != "control" || !complete[e.ID] {
					r.Background = append(r.Background, e.ID)
				}
			}
			continue
		}
		pageTxs[k] = true
		pages++
		r.judge("one-selection", len(selectors) == 1, fmt.Sprintf("selectors=%d in page transaction, want 1", len(selectors)))
		r.judge("one-loader", len(loaders) <= 1, fmt.Sprintf("loaders=%d in page transaction, want <=1", len(loaders)))
		committed := false
		begun := false
		for _, e := range es {
			q := strings.ToLower(strings.TrimSpace(e.SQL))
			begun = begun || q == "begin isolation level repeatable read read only"
			committed = committed || q == "commit"
			r.judge("no-forbidden-read", kind(e) != "forbidden", "complete/count read is forbidden")
		}
		r.judge("page-transaction", begun && committed, "page is a completed read-only REPEATABLE READ transaction")
		var ids []string
		for _, e := range selectors {
			part, err := selected(m, e)
			if err != nil {
				return r.withUnknown(err.Error()), nil, err
			}
			ids = append(ids, part...)
		}
		unique := slices.Clone(ids)
		slices.Sort(unique)
		unique = slices.Compact(unique)
		r.judge("candidate-bound", len(unique) <= 101, fmt.Sprintf("distinct selected candidates=%d, bound<=101", len(unique)))
		ready := false
		for _, e := range selectors {
			rows, err := values(m, e.Results[0])
			if err != nil {
				return r.withUnknown(err.Error()), nil, err
			}
			for _, row := range rows {
				if row[1] == true {
					ready = true
				}
			}
		}
		requireLoad := ready && len(unique) > 0 && (!probe || len(unique) < 101)
		r.judge("loader-required", !requireLoad || len(loaders) > 0, "nonempty non-refused batch loads selected payload")
		r.judge("zero-candidates-no-load", len(unique) > 0 || len(loaders) == 0, "no payload load for C=0")
		for _, e := range loaders {
			args, err := decodeArgs(m, e)
			if err != nil {
				return r.withUnknown(err.Error()), nil, err
			}
			bound, ok := loaderIDs(args)
			r.judge("loader-identities", ok && sameSet(bound, unique), "original loader binding equals distinct selected set in same transaction")
		}
	}
	r.judge("page-count", pages == expectedPages, fmt.Sprintf("completed page transactions=%d expected=%d", pages, expectedPages))
	return r, pageTxs, nil
}

func shouldReplay(e pgrelay.Execution, pageTxs map[txKey]bool) (bool, error) {
	knd := kind(e)
	// A known forbidden read is still a structural FAIL even when its locking
	// clause or side effect prevents safe replay.
	if knd == "forbidden" {
		return sideEffectFreeSQL(e.SQL), nil
	}
	if knd == "control" || knd == "ping" {
		return false, nil
	}
	if pageTxs[txKey{e.Connection, e.Transaction}] {
		if !sideEffectFreeSQL(e.SQL) {
			return false, errors.New("non-read or side-effect statement inside pending page transaction")
		}
		return true, nil
	}
	return sideEffectFreeSQL(e.SQL), nil
}

func replay(t *testing.T, ctx context.Context, raw string, c pgrelay.Capture, expected int, probe bool) (answer report) {
	defer func() {
		if answer.Capture.Version == 0 {
			answer.Capture = c
		}
	}()
	r, pageTxs, err := inspect(c, expected, probe, pgtype.NewMap())
	if err != nil {
		return r
	}
	conn, err := pgx.Connect(ctx, raw)
	if err != nil {
		return r.withUnknown("direct replay connection unavailable")
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return r.withUnknown("cannot begin replay snapshot")
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	r.ReplayStarted = time.Now().UTC()

	var toMeasure []pgrelay.Execution
	for _, e := range c.Executions {
		if !r.complete[e.ID] {
			continue
		}
		measure, err := shouldReplay(e, pageTxs)
		if err != nil {
			return r.withUnknown(err.Error())
		}
		if !measure {
			continue
		}
		if _, err := decodeArgs(conn.TypeMap(), e); err != nil {
			return r.withUnknown(err.Error())
		}
		reader := conn.PgConn().ExecParams(ctx, e.SQL, e.Parameters, e.OIDs, e.ParameterFormats, e.ResultFormats)
		// ExecParams has read the server's description here. pgconn.Read only
		// copies it when a DataRow arrives, so preserve it before closing an
		// expected zero-row result rather than replacing it with captured fields.
		var emptyFields []pgconn.FieldDescription
		if len(e.Results) == 1 && len(e.Results[0].Rows) == 0 {
			emptyFields = slices.Clone(reader.FieldDescriptions())
		}
		result := reader.Read()
		if len(result.Rows) == 0 {
			result.FieldDescriptions = emptyFields
		}
		if err := equivalent(conn.TypeMap(), e, result); err != nil {
			return r.withUnknown(err.Error())
		}
		toMeasure = append(toMeasure, e)
	}

	for _, mode := range []struct {
		name    string
		warmups int
	}{
		{"force_custom_plan", 0},
		{"force_generic_plan", 0},
		{"auto", 5},
	} {
		charges := map[txKey]*pageCharge{}
		candidateIDs := map[txKey]map[string]bool{}
		var order []txKey
		for _, e := range toMeasure {
			k := txKey{e.Connection, e.Transaction}
			charge := charges[k]
			if charge == nil {
				charge = &pageCharge{Connection: k.connection, Transaction: k.transaction, Mode: mode.name}
				charges[k] = charge
				order = append(order, k)
			}
			args, err := decodeArgs(conn.TypeMap(), e)
			if err != nil {
				return r.withUnknown(err.Error())
			}
			serialize := "none"
			if kind(e) == "loader" {
				serialize = "text"
				if len(e.ResultFormats) == 1 && e.ResultFormats[0] == 1 {
					serialize = "binary"
				}
			}
			var envelope explaintest.Envelope
			if !t.Run(fmt.Sprintf("measure-%d-%s", e.ID, mode.name), func(t *testing.T) {
				envelope = explaintest.ExplainEnvelopeIn(t, ctx, tx, explaintest.Statement{SQL: e.SQL, Args: args}, mode.name, serialize, mode.warmups)
			}) {
				return r.withUnknown("shared prepared replay measurement did not complete")
			}
			observed := envelope.PreparedPlanUse
			wantTotal := int64(mode.warmups + 1)
			if observed == nil ||
				observed.GenericPlans+observed.CustomPlans != wantTotal ||
				(mode.name == "force_generic_plan" && observed.GenericPlans != wantTotal) ||
				(mode.name == "force_custom_plan" && len(e.Parameters) > 0 && observed.CustomPlans != wantTotal) {
				return r.withUnknown("prepared replay mode lacks matching observed backend counters")
			}
			digest := sha256.Sum256([]byte(e.SQL))
			r.Measurements = append(r.Measurements, measurement{
				Execution:        e.ID,
				Fingerprint:      hex.EncodeToString(digest[:]),
				Kind:             kind(e),
				Mode:             mode.name,
				Warmups:          mode.warmups,
				ExecutionOrdinal: mode.warmups + 1,
				Envelope:         envelope,
			})
			blocks := envelope.SharedBlocks()
			charge.T += blocks
			switch kind(e) {
			case "selector":
				charge.Selectors++
				charge.S += blocks
				ids, err := selected(conn.TypeMap(), e)
				if err != nil {
					return r.withUnknown(err.Error())
				}
				if candidateIDs[k] == nil {
					candidateIDs[k] = map[string]bool{}
				}
				for _, id := range ids {
					candidateIDs[k][id] = true
				}
				charge.C = len(candidateIDs[k])
			case "loader":
				charge.Loaders++
				charge.H += blocks
			}
		}
		var total float64
		for _, k := range order {
			charge := *charges[k]
			total += charge.T
			if charge.Selectors > 0 {
				r.Charges = append(r.Charges, charge)
				r.judge("budget", budget(charge), fmt.Sprintf("%s C=%d S=%g H=%g T=%g", mode.name, charge.C, charge.S, charge.H, charge.T))
			}
		}
		// 4594 is the approved derived cap, not a measured call total.
		callCap := float64(expected) * 4594
		if expected == 0 {
			callCap = 4594
		}
		r.judge("call-total", total <= callCap, fmt.Sprintf("%s complete call T=%g cap=%g pages=%d", mode.name, total, callCap, expected))
	}
	r.ReplayEnded = time.Now().UTC()
	return r
}

// --- Pure and focused adapter tests (prefix TestPendingCapEvidence) ---

func makeSealedCapture(tx uint64, execs ...pgrelay.Execution) pgrelay.Capture {
	var frames []pgrelay.Frame
	var out []pgrelay.Execution
	var seq uint64
	for _, e := range execs {
		seq++
		start := seq
		clientKind := byte('E')
		if e.Simple {
			clientKind = 'Q'
		}
		frames = append(frames, pgrelay.Frame{Seq: start, Connection: 1, PID: 100, Direction: "client", Kind: clientKind})
		seq++
		end := seq
		frames = append(frames, pgrelay.Frame{Seq: end, Connection: 1, PID: 100, Direction: "server", Kind: 'C'})
		seq++
		ready := seq
		frames = append(frames, pgrelay.Frame{Seq: ready, Connection: 1, PID: 100, Direction: "server", Kind: 'Z'})
		e.ID = start
		e.Connection = 1
		e.PID = 100
		if e.Transaction == 0 {
			e.Transaction = tx
		}
		e.Start = start
		e.End = end
		e.Ready = ready
		e.Status = 'T'
		e.Seal = e.EvidenceSeal()
		out = append(out, e)
	}
	return pgrelay.Capture{
		Version:    1,
		Through:    seq,
		Frames:     frames,
		Executions: out,
	}
}

func selectorExec(ready bool, ids ...string) pgrelay.Execution {
	readyBytes := []byte("f")
	if ready {
		readyBytes = []byte("t")
	}
	fields := []pgrelay.Field{
		{Name: "generation", OID: 20, Format: 0},
		{Name: "ready", OID: 16, Format: 0},
		{Name: "record_id", OID: 25, Format: 0},
		{Name: "created_at", OID: 1184, Format: 0},
		{Name: "family", OID: 25, Format: 0},
	}
	var rows [][][]byte
	if len(ids) == 0 {
		rows = append(rows, [][]byte{[]byte("1"), readyBytes, nil, nil, nil})
	} else {
		for _, id := range ids {
			rows = append(rows, [][]byte{[]byte("1"), readyBytes, []byte(id), []byte("2026-12-08 00:00:00+00"), []byte("pending")})
		}
	}
	return pgrelay.Execution{
		SQL:     "with pending_generation as materialized (...) select g.generation,g.ready,c.record_id,c.created_at,c.family from pending_generation g ...",
		Results: []pgrelay.Result{{Fields: fields, Rows: rows, Tag: fmt.Sprintf("SELECT %d", len(rows))}},
	}
}

func loaderExec(ids []string) pgrelay.Execution {
	m := pgtype.NewMap()
	raw, err := m.Encode(1009, 0, ids, []byte{})
	if err != nil {
		panic(err)
	}
	fields := make([]pgrelay.Field, 11)
	fields[0] = pgrelay.Field{Name: "id", OID: 25, Format: 0}
	fields[1] = pgrelay.Field{Name: "kind", OID: 25, Format: 0}
	for i := 2; i < 11; i++ {
		fields[i] = pgrelay.Field{Name: fmt.Sprintf("c%d", i), OID: 25, Format: 0}
	}
	var rows [][][]byte
	for _, id := range ids {
		row := make([][]byte, 11)
		row[0] = []byte(id)
		row[1] = []byte("agent_secret")
		for i := 2; i < 11; i++ {
			row[i] = []byte("v")
		}
		rows = append(rows, row)
	}
	return pgrelay.Execution{
		SQL:              "select cr.id, cr.kind from credential_requests cr where cr.id = any($1::text[]) order by cr.created_at desc, cr.id desc",
		OIDs:             []uint32{1009},
		ParameterFormats: []int16{0},
		Parameters:       [][]byte{raw},
		Results:          []pgrelay.Result{{Fields: fields, Rows: rows, Tag: fmt.Sprintf("SELECT %d", len(rows))}},
	}
}

func txControlExec(sql string) pgrelay.Execution {
	return pgrelay.Execution{
		SQL:     sql,
		Simple:  true,
		Results: []pgrelay.Result{{Tag: strings.ToUpper(strings.Fields(sql)[0])}},
	}
}

func hasJudgment(r report, prop, status string) bool {
	for _, j := range r.Judgments {
		if j.Property == prop && j.Status == status {
			return true
		}
	}
	return false
}

func anyUnknown(r report) bool {
	for _, j := range r.Judgments {
		if j.Status == "UNKNOWN" {
			return true
		}
	}
	return false
}

func TestPendingCapEvidenceAdjacentBudgetControls(t *testing.T) {
	controls := budgetControls()
	if len(controls) != 6 {
		t.Fatalf("controls=%d, want 6 (one combined adjacent-positive and two negatives per route)", len(controls))
	}
	for _, j := range controls {
		if j.Status != "PASS" {
			t.Fatalf("control failed: %+v", j)
		}
	}
	if !budget(pageCharge{C: 101, S: 453, H: 4141, T: 4594}) {
		t.Fatal("exact approved boundary C=101 S=453 H=41*101 T=4594 rejected")
	}
	if budget(pageCharge{C: 101, S: 453, H: 4142, T: 4594}) {
		t.Fatal("H=41*C+1 accepted")
	}
	if budget(pageCharge{C: 101, S: 453, H: 4141, T: 4595}) {
		t.Fatal("T=4595 accepted")
	}
	if budget(pageCharge{C: 102, S: 10, H: 10, T: 20}) {
		t.Fatal("C=102 accepted")
	}
}

func TestPendingCapEvidenceInvalidLedgerIsUnknown(t *testing.T) {
	sealed := makeSealedCapture(1, txControlExec("begin isolation level repeatable read read only"), selectorExec(true), txControlExec("commit"))
	tampered := sealed
	tampered.Executions = slices.Clone(sealed.Executions)
	tampered.Executions[1].SQL = "select 1" // breaks Seal
	for name, c := range map[string]pgrelay.Capture{
		"empty":    {},
		"issues":   {Version: 1, Through: 1, Issues: []pgrelay.CaptureIssue{{Reason: "lost descriptor"}}},
		"tampered": tampered,
	} {
		r, _, err := inspect(c, 1, false, pgtype.NewMap())
		if err == nil || len(r.Judgments) != 1 || r.Judgments[0].Status != "UNKNOWN" {
			t.Fatalf("%s: got err=%v report=%+v, want UNKNOWN", name, err, r)
		}
	}
}

func TestPendingCapEvidenceReplayMismatchIsUnknown(t *testing.T) {
	e := pgrelay.Execution{
		Results: []pgrelay.Result{{
			Fields: []pgrelay.Field{{Name: "id", OID: 25}},
			Rows:   [][][]byte{{[]byte("first")}},
			Tag:    "SELECT 1",
		}},
	}
	got := &pgconn.Result{
		FieldDescriptions: []pgconn.FieldDescription{{Name: "id", DataTypeOID: 25}},
		Rows:              [][][]byte{{[]byte("different")}},
		CommandTag:        pgconn.NewCommandTag("SELECT 1"),
	}
	if err := equivalent(pgtype.NewMap(), e, got); err == nil {
		t.Fatal("changed payload accepted")
	}
	gotNull := &pgconn.Result{
		FieldDescriptions: []pgconn.FieldDescription{{Name: "id", DataTypeOID: 25}},
		Rows:              [][][]byte{{nil}},
		CommandTag:        pgconn.NewCommandTag("SELECT 1"),
	}
	eEmpty := pgrelay.Execution{
		Results: []pgrelay.Result{{
			Fields: []pgrelay.Field{{Name: "id", OID: 25}},
			Rows:   [][][]byte{{{}}},
			Tag:    "SELECT 1",
		}},
	}
	if err := equivalent(pgtype.NewMap(), eEmpty, gotNull); err == nil {
		t.Fatal("NULL matched empty bytes")
	}
}

func TestPendingCapEvidenceNullAndEmptyRemainDistinct(t *testing.T) {
	if pgrelay.EqualBytes(nil, []byte{}) {
		t.Fatal("NULL equals empty")
	}
	e := pgrelay.Execution{
		OIDs:             []uint32{25, 25},
		Parameters:       [][]byte{nil, {}},
		ParameterFormats: []int16{0},
	}
	args, err := decodeArgs(pgtype.NewMap(), e)
	if err != nil || args[0] != nil || args[1] != "" {
		t.Fatalf("args=%v err=%v", args, err)
	}
}

func TestPendingCapEvidenceStructuralViolationsAreFail(t *testing.T) {
	begin := txControlExec("begin isolation level repeatable read read only")
	commit := txControlExec("commit")

	t.Run("second-selector-is-FAIL", func(t *testing.T) {
		c := makeSealedCapture(1, begin, selectorExec(true, "r1"), selectorExec(true, "r1"), loaderExec([]string{"r1"}), commit)
		r, _, err := inspect(c, 1, false, pgtype.NewMap())
		if err != nil || anyUnknown(r) || !hasJudgment(r, "one-selection", "FAIL") {
			t.Fatalf("err=%v judgments=%+v", err, r.Judgments)
		}
	})

	t.Run("per-candidate-loaders-is-FAIL", func(t *testing.T) {
		c := makeSealedCapture(1, begin, selectorExec(true, "r1", "r2"), loaderExec([]string{"r1"}), loaderExec([]string{"r2"}), commit)
		r, _, err := inspect(c, 1, false, pgtype.NewMap())
		if err != nil || anyUnknown(r) || !hasJudgment(r, "one-loader", "FAIL") {
			t.Fatalf("err=%v judgments=%+v", err, r.Judgments)
		}
	})

	t.Run("forbidden-complete-read-is-FAIL", func(t *testing.T) {
		forbidden := pgrelay.Execution{
			Transaction: 2,
			SQL:         "select count(*) from credential_requests",
			Results:     []pgrelay.Result{{Fields: []pgrelay.Field{{Name: "count", OID: 20}}, Rows: [][][]byte{{[]byte("251")}}, Tag: "SELECT 1"}},
		}
		c := makeSealedCapture(1, begin, selectorExec(true, "r1"), loaderExec([]string{"r1"}), commit, forbidden)
		r, _, err := inspect(c, 1, false, pgtype.NewMap())
		if err != nil || anyUnknown(r) || !hasJudgment(r, "no-forbidden-read", "FAIL") {
			t.Fatalf("err=%v judgments=%+v", err, r.Judgments)
		}
	})

	t.Run("zero-candidates-with-loader-is-FAIL", func(t *testing.T) {
		c := makeSealedCapture(1, begin, selectorExec(true), loaderExec([]string{}), commit)
		r, _, err := inspect(c, 1, false, pgtype.NewMap())
		if err != nil || anyUnknown(r) || !hasJudgment(r, "zero-candidates-no-load", "FAIL") {
			t.Fatalf("err=%v judgments=%+v", err, r.Judgments)
		}
	})

	t.Run("legacy-truncate-probe-with-101-and-one-load-passes-structure", func(t *testing.T) {
		ids := make([]string, 101)
		for i := range ids {
			ids[i] = fmt.Sprintf("rec-%03d", i)
		}
		c := makeSealedCapture(1, begin, selectorExec(true, ids...), loaderExec(ids), commit)
		r, _, err := inspect(c, 1, true, pgtype.NewMap())
		if err != nil || anyUnknown(r) {
			t.Fatalf("err=%v judgments=%+v", err, r.Judgments)
		}
		for _, j := range r.Judgments {
			if j.Status != "PASS" {
				t.Fatalf("legacy-truncate structural judgment failed: %+v", j)
			}
		}
	})
}

func TestPendingCapEvidenceWindowAfterParseResolvesCachedDescriptors(t *testing.T) {
	raw := storetest.DatabaseURL(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("parse test database URL")
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	raw = u.String()
	relay, err := pgrelay.StartCapture(t, raw, strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), through)
	if err != nil {
		t.Fatal("connect through capture relay")
	}
	defer conn.Close(context.Background())

	stmtSQL := "select $1::int8 as generation, $2::bool as ready, $3::text as record_id, $4::timestamptz as created_at, $5::text as family"
	if _, err := conn.Prepare(t.Context(), "cached_selector", stmtSQL); err != nil {
		t.Fatal(err)
	}
	beginNonce := "select 'nonce_begin_cached_window'"
	endNonce := "select 'nonce_end_cached_window'"
	if _, err := conn.Exec(t.Context(), beginNonce); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), "cached_selector", int64(1), true, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		if _, err := rows.Values(); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), endNonce); err != nil {
		t.Fatal(err)
	}

	window, err := relay.Snapshot().Window(beginNonce, endNonce)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	for _, f := range window.Frames {
		if f.Direction == "client" && f.Kind == 'P' {
			t.Fatal("window unexpectedly contained Parse")
		}
	}
	rep := replay(t, t.Context(), raw, window, 1, false)
	if anyUnknown(rep) {
		t.Fatalf("cached window replay returned UNKNOWN: %+v", rep.Judgments)
	}
	for _, j := range rep.Judgments {
		if j.Status != "PASS" {
			t.Fatalf("cached window judgment failed: %+v", j)
		}
	}
	if len(rep.Measurements) != 3 {
		t.Fatalf("measurements=%d, want 3 (custom/generic/auto)", len(rep.Measurements))
	}
}

func TestPendingCapEvidenceLiveReplayAndBindingRoundTrip(t *testing.T) {
	raw := storetest.DatabaseURL(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("parse test database URL")
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	raw = u.String()
	relay, err := pgrelay.StartCapture(t, raw, strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), through)
	if err != nil {
		t.Fatal("connect through capture relay")
	}
	defer conn.Close(context.Background())

	beginNonce := "select 'nonce_begin_bindings'"
	endNonce := "select 'nonce_end_bindings'"
	if _, err := conn.Exec(t.Context(), beginNonce); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the exact parameter types used by pending_page.go: _text, int4, timestamptz, text, int8.
	now := time.Date(2026, 12, 8, 10, 0, 0, 123456000, time.UTC)
	selSQL := "select $5::bigint as generation, true as ready, null::text as record_id, $3::timestamptz as created_at, $4::text as family where $1::text[] is not null and $2::int4 > 0"
	rows, err := tx.Query(t.Context(), selSQL, []string{"ada@example.com", "anyone"}, 101, now, "", int64(1))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		if _, err := rows.Values(); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	zeroSQL := "select $1::text as absent where false"
	zeroRows, err := tx.Query(t.Context(), zeroSQL, "empty-result")
	if err != nil {
		t.Fatal(err)
	}
	if zeroRows.Next() {
		zeroRows.Close()
		t.Fatal("zero-row fixture returned a row")
	}
	if err := zeroRows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), endNonce); err != nil {
		t.Fatal(err)
	}

	window, err := relay.Snapshot().Window(beginNonce, endNonce)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	rep := replay(t, t.Context(), raw, window, 1, false)
	if anyUnknown(rep) {
		t.Fatalf("binding round-trip replay returned UNKNOWN: %+v", rep.Judgments)
	}
	for _, j := range rep.Judgments {
		if j.Status != "PASS" {
			t.Fatalf("binding round-trip judgment failed: %+v", j)
		}
	}
	if len(rep.Measurements) != 6 {
		t.Fatalf("measurements=%d, want 6 (selector and zero-row SELECT in each mode)", len(rep.Measurements))
	}
	for _, m := range rep.Measurements {
		if m.Envelope.PreparedPlanUse == nil {
			t.Fatalf("missing PreparedPlanUse for %s", m.Mode)
		}
	}
	zeroExecutions := 0
	for _, execution := range window.Executions {
		if execution.SQL == zeroSQL {
			zeroExecutions++
			got := execution.Results[0]
			if len(got.Rows) != 0 || len(got.Fields) != 1 || got.Fields[0].Name != "absent" {
				t.Fatalf("zero-row capture lost fields: %+v", got)
			}
		}
	}
	if zeroExecutions != 1 {
		t.Fatalf("zero-row executions=%d, want 1", zeroExecutions)
	}
}

func TestPendingCapEvidenceSameCallHTTPForwarder(t *testing.T) {
	const wantBody = `{"code":"PENDING_GENERATION_NOT_READY","error":"the pending membership generation 1 this broker reads is not ready; send the request again after Retry-After","answer_id":"answer-exact-42"}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(wantBody))
	}))
	defer backend.Close()

	obs := newHTTPForwarder(strings.TrimPrefix(backend.URL, "http://"))
	front := httptest.NewServer(obs)
	defer front.Close()

	const secretToken = "super-secret-bearer-token-never-retain"
	const secretCookie = "dispatch_session=super-secret-cookie-never-retain"

	obs.beginWindow()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, front.URL+"/v1/pending?approver=ada@example.com&limit=100", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secretToken)
	req.Header.Set("Cookie", secretCookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	gotBody := new(bytes.Buffer)
	_, _ = gotBody.ReadFrom(resp.Body)
	resp.Body.Close()
	exchanges := obs.endWindow()

	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "60" || gotBody.String() != wantBody {
		t.Fatalf("forwarder altered response: status=%d retry=%q body=%q", resp.StatusCode, resp.Header.Get("Retry-After"), gotBody.String())
	}

	// Exact same-call match -> PASS.
	j, comp := compareSameCallHTTP(exchanges, resp.StatusCode, resp.Header.Get("Retry-After"), gotBody.Bytes())
	if j.Status != "PASS" || !comp.ExactByteMatch {
		t.Fatalf("identical comparison=%+v comp=%+v", j, comp)
	}

	// Single-byte answer_id difference -> FAIL.
	alteredID := strings.Replace(wantBody, "answer-exact-42", "answer-exact-43", 1)
	jDiffID, _ := compareSameCallHTTP(exchanges, resp.StatusCode, "60", []byte(alteredID))
	if jDiffID.Status != "FAIL" {
		t.Fatalf("altered answer_id got %+v, want FAIL", jDiffID)
	}

	// Retry-After difference -> FAIL.
	jDiffRetry, _ := compareSameCallHTTP(exchanges, resp.StatusCode, "30", gotBody.Bytes())
	if jDiffRetry.Status != "FAIL" {
		t.Fatalf("altered Retry-After got %+v, want FAIL", jDiffRetry)
	}

	// Missing broker exchange -> UNKNOWN (fail closed).
	jMissing, _ := compareSameCallHTTP(nil, resp.StatusCode, "60", gotBody.Bytes())
	if jMissing.Status != "UNKNOWN" {
		t.Fatalf("missing exchange got %+v, want UNKNOWN", jMissing)
	}

	// Duplicate broker exchanges -> UNKNOWN (fail closed).
	jDup, _ := compareSameCallHTTP([]httpExchange{exchanges[0], exchanges[0]}, resp.StatusCode, "60", gotBody.Bytes())
	if jDup.Status != "UNKNOWN" {
		t.Fatalf("duplicate exchanges got %+v, want UNKNOWN", jDup)
	}

	// Verify zero request credentials in marshaled evidence.
	encoded, err := json.Marshal(comp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secretToken) || strings.Contains(string(encoded), secretCookie) ||
		strings.Contains(strings.ToLower(string(encoded)), "authorization") || strings.Contains(strings.ToLower(string(encoded)), "cookie") {
		t.Fatalf("credential leaked into HTTP comparison evidence: %s", encoded)
	}
}
