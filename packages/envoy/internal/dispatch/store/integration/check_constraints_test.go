package integration_test

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func ciRunNumberRows(column string) []storetest.CheckRow {
	const repo = "example-org/example-repo"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	var rows []storetest.CheckRow
	for _, value := range []int64{-1, 0, 1, 2} {
		run := cipheroauth.CIRun{
			Repository: repo, WorkflowRef: repo + "/.github/workflows/check.yml@refs/heads/main",
			Ref: "refs/heads/main", SHA: sha, JobWorkflowSHA: sha, EventName: "push", RunnerEnvironment: "github-hosted",
			RunID: "1", RunAttempt: "1", CheckRunID: "1",
		}
		number := strconv.FormatInt(value, 10)
		switch column {
		case "attempt":
			run.RunAttempt = number
		case "check_run_id":
			run.CheckRunID = number
		case "run_id":
			run.RunID = number
		}
		_, err := cipheroauth.ParseCIRun(run)
		rows = append(rows, storetest.CheckRow{Name: number, Values: map[string]any{column: value}, Go: err == nil})
	}
	return rows
}

func issueRoleRows() []storetest.CheckRow {
	return storetest.StringCheckRows("role", legionclaim.IsRole, "architect", "planner", "implementer", "tester", "reviewer", "merger",
		"translator", "qa2", "qa-2", "controller", "Architect", "-x", "a", strings.Repeat("a", 32), strings.Repeat("a", 33), "1a", "qa_2", "a\n")
}

func resultRoleRows() []storetest.CheckRow {
	accepted, rule := true, time.Date(2026, 12, 2, 19, 20, 55, 0, time.UTC)
	rows := append(issueRoleRows(), storetest.CheckRow{
		Name: "''", Values: map[string]any{"role": ""}, Go: legionclaim.IsRole(""), Clause: &accepted,
	})
	for _, row := range rows {
		row.Values["created_at"] = rule
	}
	return append(rows, storetest.CheckRow{
		Name: "controller, on a result older than the rule", Values: map[string]any{"role": "controller", "created_at": rule.Add(-time.Second)},
		Go: legionclaim.IsRole("controller"), Clause: &accepted,
	})
}

func writeReceiptRows() []storetest.CheckRow {
	receipts := []string{
		model.WriteReceiptPending, model.WriteReceiptUnconfirmed, model.WriteReceiptWritten, model.WriteReceiptNotWritten,
		"", "unknown", "Written", "not written", model.WriteReceiptWritten + "\n",
	}
	at := time.Unix(0, 0).UTC()
	after := at.Add(time.Second)
	rows := make([]storetest.CheckRow, 0, 12*(len(receipts)+1))
	for _, receiptAt := range []any{nil, at} {
		for _, acceptedAt := range []any{nil, at} {
			for _, promisedAt := range []any{nil, at, after} {
				coherent := promisedAt == nil || (receiptAt != nil && promisedAt != after)
				acceptsNull := receiptAt == nil && promisedAt == nil
				rows = append(rows, storetest.CheckRow{
					Name: fmt.Sprintf("null receipt_at=%t accepted_at=%t promised=%v", receiptAt != nil, acceptedAt != nil, promisedAt),
					Values: map[string]any{"write_receipt": nil, "write_receipt_at": receiptAt, "accepted_at": acceptedAt,
						"write_receipt_promised_at": promisedAt},
					Go: true, Clause: &acceptsNull,
				})
				for _, receipt := range receipts {
					row := storetest.CheckRow{
						Name: fmt.Sprintf("%q receipt_at=%t accepted_at=%t promised=%v", receipt, receiptAt != nil, acceptedAt != nil, promisedAt),
						Values: map[string]any{"write_receipt": receipt, "write_receipt_at": receiptAt, "accepted_at": acceptedAt,
							"write_receipt_promised_at": promisedAt},
						Go: slices.Contains(model.WriteReceipts, receipt),
					}
					if receiptAt == nil || acceptedAt == nil || !coherent {
						refused := false
						row.Clause = &refused
					}
					rows = append(rows, row)
				}
			}
		}
	}
	return rows
}

func commandOutcomeRows() []storetest.CheckRow {
	outcomes := []model.SessionAnswerCommandOutcome{
		model.SessionAnswerCommandRan, model.SessionAnswerCommandRefused, model.SessionAnswerCommandNotSent,
		model.SessionAnswerCommandNotKnown, "", "unknown",
		model.SessionAnswerCommandOutcome(strings.ToUpper(string(model.SessionAnswerCommandRan))),
		model.SessionAnswerCommandOutcome(string(model.SessionAnswerCommandRan) + "\n"),
	}
	at := time.Unix(0, 0).UTC()
	rows := make([]storetest.CheckRow, 0, 4*(len(outcomes)+1))
	for _, outcomeAt := range []any{nil, at} {
		for _, acceptedAt := range []any{nil, at} {
			acceptsNull := outcomeAt == nil
			rows = append(rows, storetest.CheckRow{
				Name:   fmt.Sprintf("null outcome_at=%t accepted_at=%t", outcomeAt != nil, acceptedAt != nil),
				Values: map[string]any{"command_outcome": nil, "command_outcome_at": outcomeAt, "accepted_at": acceptedAt},
				Go:     true, Clause: &acceptsNull,
			})
			for _, outcome := range outcomes {
				row := storetest.CheckRow{
					Name:   fmt.Sprintf("%q outcome_at=%t accepted_at=%t", outcome, outcomeAt != nil, acceptedAt != nil),
					Values: map[string]any{"command_outcome": string(outcome), "command_outcome_at": outcomeAt, "accepted_at": acceptedAt},
					Go:     outcome.Terminal(),
				}
				if outcomeAt == nil || acceptedAt == nil {
					refused := false
					row.Clause = &refused
				}
				rows = append(rows, row)
			}
		}
	}
	return rows
}

func versionFormShapeRows() []storetest.CheckRow {
	goAccepts := func(schemaVersion int) bool { return versions.CheckSchemaVersion(schemaVersion) == nil }
	whole := func(schemaVersion any) map[string]any {
		return map[string]any{
			"text_form": nil, "delta": nil, "delta_base": nil, "text_sha256": nil, "text_length": nil, "schema_version": schemaVersion,
		}
	}
	sum := sha256.Sum256([]byte("hello\n"))
	delta := func(textForm, textSHA256, textLength any) map[string]any {
		return map[string]any{
			"text_form": textForm, "delta": `["hello\n"]`, "delta_base": 2, "text_sha256": textSHA256, "text_length": textLength, "schema_version": 1,
		}
	}
	rows := make([]storetest.CheckRow, 0, 10)
	for _, schemaVersion := range []int{-1, 0, 1, 2} {
		rows = append(rows, storetest.CheckRow{
			Name: fmt.Sprintf("whole version, schema_version %d", schemaVersion), Values: whole(schemaVersion), Go: goAccepts(schemaVersion),
		})
	}
	written := goAccepts(1)
	clause := func(name string, values map[string]any, accepted bool) storetest.CheckRow {
		return storetest.CheckRow{Name: name, Values: values, Go: written, Clause: &accepted}
	}
	return append(rows,
		clause("whole version, schema_version null", whole(nil), true),
		clause("valid delta form row", delta(int16(2), sum[:], 6), true),
		clause("text_form 2 with no text_length", delta(int16(2), sum[:], nil), false),
		clause("text_form 2 with a 9-byte text_sha256", delta(int16(2), []byte("too-short"), 6), false),
		clause("text_form null with the delta fields set", delta(nil, sum[:], 6), false),
		clause("text_form 1 with the delta fields set", delta(int16(1), sum[:], 6), false),
	)
}

func groupNameRows() []storetest.CheckRow {
	return storetest.StringCheckRows("name", access.ValidGroupName, "a", "0", "a.b_c-d9", strings.Repeat("a", 63), strings.Repeat("a", 64), ".a", "-a", "A", "a/b")
}

func projectKeyRows() []storetest.CheckRow {
	return storetest.StringCheckRows("key", regexp.MustCompile(contracts.ProjectKeyPattern).MatchString,
		"A", "A0", "AB", "A012345678", "A0123456789", "0A", "a0", "AA-", "A0\n")
}

func commitIDRows(column string) []storetest.CheckRow {
	return storetest.StringCheckRows(column, commitid.Valid,
		strings.Repeat("a", 39), strings.Repeat("a", 40), strings.Repeat("a", 41),
		strings.Repeat("a", 63), strings.Repeat("a", 64), strings.Repeat("a", 65),
		"0123456789abcdef0123456789abcdef01234567", strings.Repeat("A", 40), strings.Repeat("A", 64),
		strings.Repeat("g", 40), strings.Repeat("0", 39)+"-", strings.Repeat("a", 40)+"\n", strings.Repeat("a", 64)+"\n")
}

func handoffPhaseRows() []storetest.CheckRow {
	return storetest.StringCheckRows("phase", regexp.MustCompile(contracts.HandoffPhasePattern).MatchString,
		"", "a", "a2-b", strings.Repeat("a", 32), strings.Repeat("a", 33), "-a", "1a", "A", "a_b", "a\n")
}

func principalIssuerRows() []storetest.CheckRow {
	return storetest.StringCheckRows("issuer", func(issuer string) bool {
		return auth.Principal{Issuer: issuer, Subject: "subject"}.Valid()
	}, "", " ", "https://issuer.example")
}

func principalSubjectRows() []storetest.CheckRow {
	return storetest.StringCheckRows("subject", func(subject string) bool {
		return auth.Principal{Issuer: "https://issuer.example", Subject: subject}.Valid()
	}, "", " ", "subject")
}

func principalRows() []storetest.CheckRow {
	principals := []auth.Principal{
		{}, {Issuer: "https://issuer.example"}, {Subject: "subject"}, {Issuer: "https://issuer.example", Subject: "subject"}, {Issuer: " ", Subject: " "},
	}
	rows := make([]storetest.CheckRow, 0, len(principals))
	for _, principal := range principals {
		rows = append(rows, storetest.CheckRow{
			Name:   fmt.Sprintf("issuer=%q subject=%q", principal.Issuer, principal.Subject),
			Values: map[string]any{"issuer": principal.Issuer, "subject": principal.Subject}, Go: principal.Valid(),
		})
	}
	return rows
}

func causeLengthRows() []storetest.CheckRow {
	values := []string{"", strings.Repeat("a", 1024), strings.Repeat("a", 1025), strings.Repeat("é", 512), strings.Repeat("é", 513)}
	rows := make([]storetest.CheckRow, 0, len(values))
	for _, value := range values {
		rows = append(rows, storetest.CheckRow{
			Name:   fmt.Sprintf("%d bytes, %d runes", len(value), len([]rune(value))),
			Values: map[string]any{"cause": value}, Go: githubreads.Cause(value) == value,
		})
	}
	return rows
}

func TestTheCheckRowsAgreeWithTheirGoCode(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	for _, check := range []struct {
		constraint string
		rows       []storetest.CheckRow
	}{
		{"artifact_version_forms_shape", versionFormShapeRows()},
		{"check_results_commit_sha_check", commitIDRows("commit_sha")},
		{"deploys_commit_sha_check", commitIDRows("commit_sha")},
		{"github_read_attempts_cause_fits", causeLengthRows()},
		{"handoffs_phase_check", handoffPhaseRows()},
		{"message_deliveries_command_outcome_check", commandOutcomeRows()},
		{"comment_deliveries_write_receipt_check", writeReceiptRows()},
		{"projects_key_check", projectKeyRows()},
		{"spec_check_results_commit_sha_check", commitIDRows("commit_sha")},
		{"spec_check_results_attempt_check", ciRunNumberRows("attempt")},
		{"spec_check_results_check_run_id_check", ciRunNumberRows("check_run_id")},
		{"spec_check_results_run_id_check", ciRunNumberRows("run_id")},
		{"access_groups_name_check", groupNameRows()},
		{"check_results_role_check", resultRoleRows()},
		{"issue_role_holders_role_check", issueRoleRows()},
		{"issue_role_session_holders_role_check", issueRoleRows()},
		{"browser_principals_issuer_check", principalIssuerRows()},
		{"browser_principals_subject_check", principalSubjectRows()},
		{"github_connections_check1", principalRows()},
		{"writing_check_events_outcome_check", storetest.StringCheckRows("outcome", func(outcome string) bool { return outcome != "unknown" }, "findings", store.WritingCheckRewriteRequested, "unknown")},
	} {
		t.Run(check.constraint, func(t *testing.T) {
			storetest.HoldCheckRows(t, db, check.constraint, check.rows)
		})
	}
}

func TestSessionMoveGenerationCheckBoundaries(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	stamp := time.Date(2026, 12, 21, 14, 25, 0, 0, time.UTC)
	storetest.HoldCheckRows(t, db, "session_moves_check", []storetest.CheckRow{
		{Name: "pending reservation", Values: map[string]any{"generation": nil, "consumed_at": nil}, Go: true},
		{Name: "consumed reservation", Values: map[string]any{"generation": stamp, "consumed_at": stamp}, Go: true},
		{Name: "generation without consume", Values: map[string]any{"generation": stamp, "consumed_at": nil}, Go: false},
		{Name: "consume without generation", Values: map[string]any{"generation": nil, "consumed_at": stamp}, Go: false},
	})
	storetest.HoldCheckRows(t, db, "session_moves_generation_submicro_check", []storetest.CheckRow{
		{Name: "below minimum", Values: map[string]any{"generation_submicro": int16(-1)}, Go: false},
		{Name: "minimum", Values: map[string]any{"generation_submicro": int16(0)}, Go: true},
		{Name: "maximum", Values: map[string]any{"generation_submicro": int16(999)}, Go: true},
		{Name: "above maximum", Values: map[string]any{"generation_submicro": int16(1000)}, Go: false},
	})
}

func TestSessionMoveLegacyReceiptCheckBoundaries(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const source = "019a0000-1234-7000-8000-000000000001"
	const destination = "019a0000-1234-7000-8000-000000000002"
	stamp := time.Date(2026, 12, 21, 14, 25, 0, 0, time.UTC)
	rows := []storetest.CheckRow{}
	for _, tc := range []struct {
		name                  string
		source, consumed      any
		principal, thumbprint any
		want                  bool
	}{
		{name: "ordinary pending reservation", want: true},
		{name: "ordinary assignment", consumed: stamp, want: true},
		{name: "keyless legacy assignment", source: source, consumed: stamp, want: true},
		{name: "keyed legacy assignment", source: source, consumed: stamp, principal: "service:legacy", thumbprint: "key", want: true},
		{name: "legacy reservation", source: source},
		{name: "source is the destination", source: destination, consumed: stamp},
		{name: "key evidence on an ordinary assignment", consumed: stamp, principal: "service:legacy", thumbprint: "key"},
		{name: "principal without a key", source: source, consumed: stamp, principal: "service:legacy"},
		{name: "key without a principal", source: source, consumed: stamp, thumbprint: "key"},
		{name: "principal with an empty key", source: source, consumed: stamp, principal: "service:legacy", thumbprint: ""},
	} {
		rows = append(rows, storetest.CheckRow{Name: tc.name, Values: map[string]any{
			"sandbox_uid": destination, "legacy_source_sandbox_uid": tc.source, "consumed_at": tc.consumed,
			"prior_registration_principal": tc.principal, "prior_registration_key_thumbprint": tc.thumbprint,
		}, Go: tc.want})
	}
	storetest.HoldCheckRows(t, db, "session_moves_legacy_receipt_check", rows)
}
