package store_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

type checkKind string

const (
	enumeration checkKind = "enumeration"
	predicate   checkKind = "predicate"
)

type checkClass struct {
	kind             checkKind
	values           func() []string
	allowsNull       bool
	reserved         []string
	rows             func() []storetest.CheckRow
	internalTest     string
	unmirroredClause string
}

var checkKinds = map[string]checkClass{
	// Enumerations name the set that governs the stored column, not a reader's similarly named set.
	"agent_read_tokens.agent_read_tokens_scopes_check": {
		kind: enumeration, values: goWords(&model.ReadTokenScopes),
		// The mint route selects this table when the request includes read.
		unmirroredClause: "'read' = any(scopes)",
	},
	"agent_tokens.agent_tokens_scopes_check": {
		kind: enumeration, values: goWords(&model.Scopes),
		// api.tokenScopes checks the dependency separately from the allowed scope names.
		unmirroredClause: "'approve' <> all(scopes) or 'person' = any(scopes)",
	},
	"artifact_reviews.artifact_reviews_kind_check":                               words(goWords(&docs.ReviewKinds), false),
	"artifacts.artifacts_role_check":                                             reserving(words(goWords(&model.ArtifactRoles), true), "decisions"), // kept for one release: check-narrowings
	"ask_rewrites.ask_rewrites_state_check":                                      words(goWords(&model.RewriteStates), false),
	"asks.asks_state_check":                                                      words(goWords(&asks.States), false),
	"check_states.check_states_state_check":                                      words(func() []string { return []string{model.PassStandsYes, model.PassStandsNo, model.PassStandsUnknown} }, false),
	"ci_event_parked.ci_event_parked_reason_check":                               words(goWords(&cievents.ParkedReasons), false),
	"ci_reconcile_passes.ci_reconcile_passes_outcome_check":                      words(goWords(&cireconcile.PassOutcomes), true),
	"comment_deliveries.comment_deliveries_state_check":                          words(goWords(&model.DeliveryStates), false),
	"delivery_changes.delivery_changes_kind_check":                               changeWords(&delivery.ChangeKinds),
	"delivery_changes_pending.delivery_changes_pending_kind_check":               changeWords(&delivery.PendingChangeKinds),
	"delivery_intents.delivery_intents_post_kind_check":                          words(goWords(&model.IntentPostKinds), false),
	"delivery_intents.delivery_intents_reason_check":                             words(goWords(&model.IntentReasons), false),
	"delivery_intents.delivery_intents_state_check":                              words(goWords(&model.IntentStates), false),
	"delivery_run_jobs.delivery_run_jobs_conclusion_check":                       words(goWords(&delivery.DeliveryJobConclusions), true),
	"delivery_runs.delivery_runs_conclusion_check":                               words(goWords(&delivery.DeliveryRunConclusions), true),
	"delivery_runs.delivery_runs_kind_check":                                     words(goWords(&delivery.DeliveryRunKinds), false),
	"design_gates.design_gates_step_check":                                       reserving(words(goWords(&model.GatedStepsKnown), false), "decisions"), // kept for one release: check-narrowings
	"embedding_window_states.embedding_window_states_kind_check":                 words(embedqueue.WindowCoverageKinds, false),
	"github_connections.github_connections_state_check":                          words(goWords(&store.GitHubConnectionStates), false),
	"github_read_attempts.github_read_attempts_read_check":                       words(func() []string { return stringsOf(githubreads.Reads()) }, false),
	"github_repository_visibility.github_repository_visibility_visibility_check": words(visibilityWords, false),
	"going_plan_rows.going_plan_rows_state_check":                                words(enumWords[goingplan.Row]("State"), false),
	"going_plans.going_plans_state_check":                                        words(enumWords[goingplan.Plan]("State"), false),
	"going_runs.going_runs_kind_check":                                           words(goWords(&agentwire.RunKinds), true),
	"going_runs.going_runs_level_check":                                          words(enumWords[goingrun.Run]("Level"), true),
	"going_runs.going_runs_line_check":                                           words(goWords(&agentwire.Lines), true),
	"going_runs.going_runs_mode_check":                                           words(enumWords[goingrun.Run]("Mode"), true),
	"going_runs.going_runs_state_check":                                          words(enumWords[goingrun.Run]("State"), true),
	"issue_filings.issue_filings_class_check":                                    words(metrics.FilingClasses, false),
	"kept_delivery_expiries.kept_delivery_expiries_post_kind_check":              words(func() []string { return []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} }, false),
	"legion_reads.legion_reads_kind_check":                                       words(goWords(&legion.ReadKinds), false),
	"merge_bot_merges.merge_bot_merges_action_check":                             words(goWords(&mergebot.MergeActions), false),
	"merge_bot_merges.merge_bot_merges_refused_kind_check":                       words(mergeBotRefusalKinds, false),
	"merge_bot_outcomes.merge_bot_outcomes_kind_check":                           words(mergeBotOutcomeKinds, false),
	"merge_bot_run_causes.merge_bot_run_causes_verdict_check":                    words(mergeBotRunCauseVerdicts, false),
	"merge_group_cancel_calls.merge_group_cancel_calls_state_check":              words(goWords(&cancel.CallStates), false),
	"merge_group_cancel_events.merge_group_cancel_events_action_check":           words(goWords(&cancel.Actions), false),
	"message_deliveries.message_deliveries_accepted_as_check":                    words(goWords(&api.MessageDeliveryAcceptances), true),
	"message_deliveries.message_deliveries_connected_only_check":                 words(goWords(&model.ConnectedOnlyMarks), true),
	"message_deliveries.message_deliveries_state_check":                          words(goWords(&model.DeliveryStates), false),
	"near_copy_checks.near_copy_checks_outcome_check":                            words(goWords(&api.NearCopyOutcomes), false),
	"near_copy_checks.near_copy_checks_read_stage_check":                         words(goWords(&api.NearCopyReadStages), true),
	"near_copy_checks.near_copy_checks_reason_check":                             words(goWords(&api.NearCopyNotMadeReasons), true),
	"outbox_role_copy_expiries.outbox_role_copy_expiries_outcome_check":          words(goWords(&outbox.RoleCopyExpiryOutcomes), true),
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_reason_check":   words(goWords(&model.RoleUndeliveredReasons), false),
	"people.people_member_kind_check":                                            words(goWords(&model.MemberKinds), false),
	"project_access.project_access_principal_kind_check":                         words(goWords(&access.PrincipalKinds), false),
	"project_rank_orders.project_rank_orders_rank_order_check":                   words(goWords(&deliveryrank.Settings), true),
	"projects.projects_gated_steps_check":                                        reserving(words(goWords(&model.GatedStepsKnown), false), "decisions"), // kept for one release: check-narrowings
	"projects.projects_visibility_check":                                         words(goWords(&model.ProjectVisibilities), false),
	"pull_request_closes.pull_request_closes_rule_check":                         words(goWords(&prclose.Rules), false),
	"pull_request_heads.pull_request_heads_state_check":                          words(delivery.PullRequestHeadStates, false),
	"related_checks.related_checks_outcome_check":                                words(goWords(&api.RelatedCheckOutcomes), false),
	"related_checks.related_checks_reason_check":                                 words(goWords(&api.RelatedCheckReasons), true),
	"related_checks.related_checks_search_check":                                 words(goWords(&api.RelatedCheckSearchModes), true),
	"search_items.search_items_kind_check":                                       words(store.SearchItemKindsForTest, false),
	"search_records.search_records_fallback_reason_check":                        words(goWords(&api.SearchRecordFallbackReasons), true),
	"search_records.search_records_source_check":                                 words(searchorigin.Sources, false),
	"search_records.search_records_status_check":                                 words(goWords(&api.SearchRecordStatuses), false),
	"search_text_versions.search_text_versions_body_from_check":                  words(goWords(&textversions.BodySources), false),
	"search_text_versions.search_text_versions_kind_check":                       words(goWords(&textversions.ItemKinds), false),
	"spec_check_run_reads.spec_check_run_reads_outcome_check":                    words(goWords(&specresults.ReadOutcomes), false),
	// The schema reserves these values for event classification. RecordDefineUse writes define and done.
	"word_questions.word_questions_source_check": reserving(words(goWords(&store.WordQuestionSources), false), "event"),
	"word_questions.word_questions_state_check":  reserving(words(goWords(&store.WordQuestionStates), false), "pending", "failed"),
	// The schema also admits writing-check and automated-reviewer outcomes. Only Rewrite requests have a writer.
	"writing_check_events.writing_check_events_outcome_check": reserving(
		words(goWords(&store.WritingCheckOutcomes), false),
		"findings", "exempt_person", "exempt_daemon", "exempt_system", "exempt_unread_upload",
		"exempt_generated", "exempt_person_typed", "exempt_no_reader", "clean", "held", "passed",
		"edited", "posted_as_written", "rewrite_posted", "posted_unreviewed", "reviewed_after"),

	// Predicate probes use the same Go decision as the writer. Private decisions stay in-package.
	// TestTheVersionRowShapeRefusesEveryInvalidDelta checks the delta shape separately.
	"artifact_version_forms.artifact_version_forms_shape":  testedBy(versionFormShapeRows),
	"check_results.check_results_check":                    testedIn("api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_commit_sha_check":         testedBy(commitIDRows("commit_sha")),
	"check_results.check_results_excluded_check":           testedIn("api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_failed_check":             testedIn("api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_skipped_check":            testedIn("api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_verdict_check":            testedIn("api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"comment_deliveries.comment_deliveries_delivery_check": testedIn("api.TestTheCheckRowsAgreeWithValidDelivery"),
	"comment_mentions.comment_mentions_delivery_check":     testedIn("api.TestTheCheckRowsAgreeWithValidDelivery"),
	"deploys.deploys_commit_sha_check":                     testedBy(commitIDRows("commit_sha")),
	"deploys.deploys_program_check":                        testedIn("api.TestTheCheckRowsAgreeWithDeployProgram"),
	"deploys.deploys_config_fingerprint_check":             testedIn("api.TestTheCheckRowsAgreeWithDeployInput"),
	"deploys.deploys_generation_check":                     testedIn("api.TestTheCheckRowsAgreeWithDeployInput"),
	"deploys.deploys_image_digest_check":                   testedIn("api.TestTheCheckRowsAgreeWithDeployInput"),
	"github_read_attempts.github_read_attempts_cause_fits": testedBy(causeLengthRows),
	"handoffs.handoffs_phase_check":                        testedBy(handoffPhaseRows),
	"issues.issues_priority_check":                         testedIn("api.TestTheCheckRowsAgreeWithParseIssuePriority"),

	"merge_bot_pull_request_claims.merge_bot_pull_request_claims_body_issue_key_check": testedIn("delivery.TestTheCheckRowsAgreeWithDispatchClaimKey"),

	"merge_bot_run_causes.merge_bot_run_causes_check":                  testedIn("mergebot.TestRunCauseKeepsVerdictMembersTestsAndCancellation"),
	"message_deliveries.message_deliveries_command_outcome_check":      testedBy(commandOutcomeRows),
	"message_deliveries.message_deliveries_delivery_check":             testedIn("api.TestTheCheckRowsAgreeWithValidDelivery"),
	"message_deliveries.message_deliveries_urgency_check":              testedIn("api.TestTheCheckRowsAgreeWithValidMessageUrgency"),
	"projects.projects_key_check":                                      testedBy(projectKeyRows),
	"spec_check_results.spec_check_results_commit_sha_check":           testedBy(commitIDRows("commit_sha")),
	"spec_check_results.spec_check_results_attempt_check":              testedBy(ciRunNumberRows("attempt")),
	"spec_check_results.spec_check_results_check_run_id_check":         testedBy(ciRunNumberRows("check_run_id")),
	"spec_check_results.spec_check_results_run_id_check":               testedBy(ciRunNumberRows("run_id")),
	"spec_check_results.spec_check_results_verdict_check":              testedIn("api.TestTheCheckRowsAgreeWithValidSpecCheckResultInput"),
	"access_groups.access_groups_name_check":                           testedBy(groupNameRows),
	"check_results.check_results_role_check":                           testedBy(resultRoleRows),
	"issue_role_holders.issue_role_holders_role_check":                 testedBy(issueRoleRows),
	"issue_role_session_holders.issue_role_session_holders_role_check": testedBy(issueRoleRows),
	// The SQL check joins elements with commas. access.SetSlackChannels refuses a comma within an element before writing.
	"projects.projects_slack_channels_check":                    testedIn("access.TestTheCheckRowsAgreeWithSlackChannel"),
	"browser_principals.browser_principals_issuer_check":        testedBy(principalIssuerRows),
	"browser_principals.browser_principals_subject_check":       testedBy(principalSubjectRows),
	"github_connections.github_connections_access_token_check":  testedBy(sealedTokenRows("access_token")),
	"github_connections.github_connections_check1":              testedBy(principalRows),
	"github_connections.github_connections_refresh_token_check": testedBy(sealedTokenRows("refresh_token")),
}

func reserving(class checkClass, values ...string) checkClass {
	class.reserved = values
	return class
}

func changeWords(values *[]string) checkClass {
	// The schema reserves these kinds for a writer that does not yet exist.
	return reserving(words(goWords(values), false), "eval_readings", "eval_versions", "eval_days")
}

func goWords[S ~string](values *[]S) func() []string {
	return func() []string { return stringsOf(*values) }
}

func stringsOf[S ~string](values []S) []string {
	words := make([]string, len(values))
	for i, value := range values {
		words[i] = string(value)
	}
	return words
}

func visibilityWords() []string {
	return append([]string{""}, stringsOf(githubauthority.Visibilities)...)
}

func mergeBotOutcomeKinds() []string {
	return []string{mergebot.OutcomeLanded, mergebot.OutcomeLeftOwnFailure, mergebot.OutcomeLeftOther}
}

func mergeBotRefusalKinds() []string {
	return append([]string{""}, mergebot.RefusalKinds...)
}

func mergeBotRunCauseVerdicts() []string {
	return []string{string(mergebot.CauseLands), string(mergebot.CauseLeaves), string(mergebot.CauseSplits), string(mergebot.CauseRunsAgain), "unknown"}
}

func ciRunNumberRows(column string) func() []storetest.CheckRow {
	return func() []storetest.CheckRow {
		const repo = "example-org/example-repo"
		const sha = "0123456789abcdef0123456789abcdef01234567"
		var rows []storetest.CheckRow
		for _, value := range []int64{-1, 0, 1, 2} {
			run := oauthwire.CIRun{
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
			_, err := oauthwire.ParseCIRun(run)
			rows = append(rows, storetest.CheckRow{Name: number, Values: map[string]any{column: value}, Go: err == nil})
		}
		return rows
	}
}

func testedBy(rows func() []storetest.CheckRow) checkClass {
	return checkClass{kind: predicate, rows: rows}
}

func testedIn(test string) checkClass {
	return checkClass{kind: predicate, internalTest: test}
}

func words(values func() []string, allowsNull bool) checkClass {
	return checkClass{kind: enumeration, values: values, allowsNull: allowsNull}
}

func enumWords[T any](name string) func() []string {
	return func() []string {
		field, ok := reflect.TypeFor[T]().FieldByName(name)
		if !ok || field.Tag.Get("enum") == "" {
			return nil
		}
		return strings.Split(field.Tag.Get("enum"), ",")
	}
}

func issueRoleRows() []storetest.CheckRow {
	return storetest.StringCheckRows("role", legionclaim.IsRole, "architect", "planner", "implementer", "tester", "reviewer", "merger",
		"translator", "qa2", "qa-2", "controller", "Architect", "-x", "a", strings.Repeat("a", 32), strings.Repeat("a", 33), "1a", "qa_2", "a\n")
}

func resultRoleRows() []storetest.CheckRow {
	accepted := true
	return append(issueRoleRows(), storetest.CheckRow{
		Name: "''", Values: map[string]any{"role": ""}, Go: legionclaim.IsRole(""), Clause: &accepted,
	})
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
	// No build writes a delta form row outside tests, nor a form row with a null schema_version, so
	// each row the clause decides carries versions.CheckSchemaVersion's answer for schema_version 1,
	// the value each of those rows holds where it holds one.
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

// commitIDRows are values of column, a stored commit, for the checks commitid.Valid mirrors: both
// lengths it takes and the lengths, cases and characters beside them it refuses.
func commitIDRows(column string) func() []storetest.CheckRow {
	return func() []storetest.CheckRow {
		return storetest.StringCheckRows(column, commitid.Valid,
			strings.Repeat("a", 39), strings.Repeat("a", 40), strings.Repeat("a", 41),
			strings.Repeat("a", 63), strings.Repeat("a", 64), strings.Repeat("a", 65),
			"0123456789abcdef0123456789abcdef01234567", strings.Repeat("A", 40), strings.Repeat("A", 64),
			strings.Repeat("g", 40), strings.Repeat("0", 39)+"-", strings.Repeat("a", 40)+"\n", strings.Repeat("a", 64)+"\n")
	}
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

func sealedTokenRows(column string) func() []storetest.CheckRow {
	return func() []storetest.CheckRow {
		// A NULL token is a connection with no such token.
		return append([]storetest.CheckRow{{Name: "NULL", Values: map[string]any{column: nil}, Go: true}},
			storetest.StringCheckRows(column, store.GitHubTokenInSealedFormForTest, "gh1:", "gh1:AAAA", "gh2:AAAA", "GH1:AAAA", "", "token")...)
	}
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

func readChecks(t *testing.T, db *store.Store) map[string]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select conrelid::regclass, conname, pg_get_constraintdef(oid) from pg_constraint where contype = 'c' and connamespace = 'public'::regnamespace order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	checks := make(map[string]string)
	for rows.Next() {
		var table, name, definition string
		if err := rows.Scan(&table, &name, &definition); err != nil {
			t.Fatal(err)
		}
		checks[table+"."+name] = definition
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(checks) == 0 {
		t.Fatal("migrated database returned no CHECK constraints")
	}
	return checks
}

func TestSessionMoveGenerationCheckBoundaries(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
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

func TestEveryEnumerationCheckMatchesItsGoSet(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	checks := readChecks(t, db)
	for _, id := range slices.Sorted(maps.Keys(checkKinds)) {
		class := checkKinds[id]
		if class.kind != enumeration {
			continue
		}
		t.Run(id, func(t *testing.T) {
			column, parsed, ok := parseCheckWords(checks[id], class.unmirroredClause != "")
			if !ok {
				t.Fatalf("%s: cannot parse enumeration definition %q", id, checks[id])
			}
			table, _, _ := strings.Cut(id, ".")
			var nullable bool
			// An enum comparison with NULL is unknown, which a CHECK accepts even without
			// an explicit IS NULL branch. Read the column's NOT NULL rule as well.
			if err := db.Pool.QueryRow(t.Context(), `
				select not attnotnull from pg_attribute
				where attrelid = ('public.' || quote_ident($1))::regclass and attname = $2
			`, table, column).Scan(&nullable); err != nil {
				t.Fatalf("%s: read nullability of %s: %v", id, column, err)
			}
			if nullable != class.allowsNull {
				t.Errorf("%s: allows NULL: postgres=%t go=%t", id, nullable, class.allowsNull)
			}
			if class.values == nil {
				t.Fatal("no Go set")
			}
			want := make(map[string]bool)
			for _, value := range class.values() {
				want[value] = true
			}
			for _, value := range class.reserved {
				if want[value] {
					t.Errorf("%s: reserved value %q is now in Go", id, value)
				}
				want[value] = true
			}
			for _, value := range slices.Sorted(maps.Keys(want)) {
				if !slices.Contains(parsed, value) {
					t.Errorf("%s: Go or reserved value %q is missing from Postgres", id, value)
				}
			}
			for _, value := range parsed {
				if !want[value] {
					t.Errorf("%s: Postgres value %q is missing from Go and reserved values", id, value)
				}
			}
		})
	}
}

// Postgres deparses IN as = ANY and puts parentheses around each operator. Only the documented
// leading enumeration may have a trailing AND clause; every other shape must match in full.
var (
	checkWord = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)
	wordCheck = regexp.MustCompile(`^\(([a-z_][a-z_0-9]*) (?:= ANY \(ARRAY\[(.*)\]\)|<@ ARRAY\[(.*)\]|= ('.*'::text))\)$`)
	nullCheck = regexp.MustCompile(`^\(\(([a-z_][a-z_0-9]*) IS NULL\) OR (.*)\)$`)
)

func parseCheckWords(definition string, hasClause bool) (column string, values []string, ok bool) {
	definition = strings.TrimSuffix(definition, " NOT VALID")
	if !strings.HasPrefix(definition, "CHECK (") || !strings.HasSuffix(definition, ")") {
		return "", nil, false
	}
	expr := definition[len("CHECK (") : len(definition)-1]
	var nullColumn string
	if match := nullCheck.FindStringSubmatch(expr); match != nil {
		nullColumn, expr = match[1], match[2]
	}
	if hasClause {
		if !strings.HasPrefix(expr, "(") || !strings.HasSuffix(expr, ")") {
			return "", nil, false
		}
		first, _, found := strings.Cut(expr[1:len(expr)-1], ") AND ")
		if !found {
			return "", nil, false
		}
		expr = first + ")"
	}
	match := wordCheck.FindStringSubmatch(expr)
	if match == nil || nullColumn != "" && match[1] != nullColumn {
		return "", nil, false
	}
	list := match[2] + match[3] + match[4]
	for _, literal := range strings.Split(list, ", ") {
		word := checkWord.FindStringSubmatch(literal)
		if word == nil {
			return "", nil, false
		}
		values = append(values, strings.ReplaceAll(word[1], "''", "'"))
	}
	return match[1], values, true
}

func TestEveryPredicateCheckAgreesWithItsGoCode(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	checks := readChecks(t, db)
	for _, id := range slices.Sorted(maps.Keys(checkKinds)) {
		class := checkKinds[id]
		if class.kind != predicate {
			continue
		}
		if _, ok := checks[id]; !ok {
			t.Errorf("%s is classified but absent from the migrated schema", id)
			continue
		}
		if class.internalTest != "" {
			continue
		}
		t.Run(id, func(t *testing.T) {
			if class.rows == nil {
				t.Fatal("predicate has no rows or internal test")
			}
			rows := class.rows()
			if len(rows) == 0 {
				t.Fatal("predicate has no rows")
			}
			_, name, _ := strings.Cut(id, ".")
			storetest.HoldCheckRows(t, db, name, rows)
		})
	}
}
