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
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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
	unmirrored  checkKind = "unmirrored"
)

type checkClass struct {
	kind             checkKind
	reason           string
	values           func() []string
	allowsNull       bool
	reserved         []string
	reservedReason   string
	rows             func() []storetest.CheckRow
	internalTest     string
	unmirroredClause string
	clauseReason     string
	listed           string
	listedReason     string
}

var checkKinds = map[string]checkClass{
	"agent_read_tokens.agent_read_tokens_scopes_check": {
		kind: enumeration, reason: "model.ReadTokenScopes names the words tokenScopes allows on the read-only token path",
		values: goWords(&model.ReadTokenScopes), unmirroredClause: "'read' = any(scopes)",
		clauseReason: "the mint route selects this table inline when the request includes read",
	},
	"agent_tokens.agent_tokens_scopes_check": {
		kind: enumeration, reason: "model.Scopes names personal write-token scopes; legion-status and read are stored elsewhere",
		values: goWords(&model.Scopes), unmirroredClause: "'approve' <> all(scopes) or 'person' = any(scopes)",
		clauseReason: "api.tokenScopes checks the dependency inline while handling HTTP, with no standalone predicate",
	},
	"artifact_reviews.artifact_reviews_kind_check":                 words("docs.ReviewKinds", goWords(&docs.ReviewKinds), false),
	"artifacts.artifacts_role_check":                               reserving(words("model.ArtifactRoles", goWords(&model.ArtifactRoles), true), "Earlier builds write decisions documents. Their stored role remains until retirement.", "decisions"), // kept for one release: check-narrowings
	"ask_rewrites.ask_rewrites_state_check":                        words("model.RewriteStates", goWords(&model.RewriteStates), false),
	"asks.asks_state_check":                                        words("asks.States", goWords(&asks.States), false),
	"check_states.check_states_state_check":                        words("model.PassStandsYes, PassStandsNo and PassStandsUnknown, the answers passStandsOf gives and the check states settler stores (upsertCheckState)", func() []string { return []string{model.PassStandsYes, model.PassStandsNo, model.PassStandsUnknown} }, false),
	"ci_event_parked.ci_event_parked_reason_check":                 words("cievents.ParkedReasons, the reasons the CI-lane intake parks a message for", goWords(&cievents.ParkedReasons), false),
	"ci_loss_recovery.ci_loss_recovery_phase_check":                words("the phases the CI loss cursor writes", func() []string { return []string{"waiting", "ready", "finished", "unknown"} }, false),
	"ci_reconcile_passes.ci_reconcile_passes_outcome_check":        words("the outcomes the CI reconcile wrote while it ran", func() []string { return []string{"complete", "deadline", "rate_limit", "cancelled"} }, true),
	"comment_deliveries.comment_deliveries_state_check":            words("model.DeliveryStates", goWords(&model.DeliveryStates), false),
	"component_depends.component_depends_kind_check":               words("notes.Build and notes.Runtime (notes.Parse)", func() []string { return []string{string(notes.Build), string(notes.Runtime)} }, true),
	"delivery_changes.delivery_changes_kind_check":                 changeWords("delivery.ChangeKinds", &delivery.ChangeKinds),
	"delivery_changes_pending.delivery_changes_pending_kind_check": changeWords("delivery.PendingChangeKinds", &delivery.PendingChangeKinds),
	"delivery_intents.delivery_intents_post_kind_check":            words("model.IntentPostKinds", goWords(&model.IntentPostKinds), false),
	"delivery_intents.delivery_intents_reason_check":               words("model.IntentReasons", goWords(&model.IntentReasons), false),
	"delivery_intents.delivery_intents_state_check":                words("model.IntentStates", goWords(&model.IntentStates), false),
	"delivery_run_jobs.delivery_run_jobs_conclusion_check":         words("delivery.DeliveryJobConclusions", goWords(&delivery.DeliveryJobConclusions), true),
	"delivery_runs.delivery_runs_conclusion_check":                 words("delivery.DeliveryRunConclusions", goWords(&delivery.DeliveryRunConclusions), true),
	"delivery_runs.delivery_runs_kind_check":                       words("delivery.DeliveryRunKinds", goWords(&delivery.DeliveryRunKinds), false),
	"design_gates.design_gates_step_check":                         reserving(words("model.GatedStepsKnown", goWords(&model.GatedStepsKnown), false), "The decisions step leaves retired design_gates rows in place. This build's reads ignore them.", "decisions"), // kept for one release: check-narrowings
	"embedding_window_states.embedding_window_states_kind_check":   words("embedqueue.WindowCoverageKinds", embedqueue.WindowCoverageKinds, false),
	"github_connections.github_connections_state_check":            words("store.GitHubConnectionStates: the states the store's statements write and its readers compare against", goWords(&store.GitHubConnectionStates), false),
	"github_read_attempts.github_read_attempts_read_check":         words("githubreads.Reads", func() []string { return stringsOf(githubreads.Reads()) }, false),
	"github_repository_observations.github_repository_observations_source_check": words(
		"store.GitHubRepositoryObservationSources, the provider provenance kinds retained as identity evidence",
		goWords(&store.GitHubRepositoryObservationSources), false),
	"github_repository_visibility.github_repository_visibility_visibility_check": words(
		"githubauthority.Visibilities, the set ParseVisibility reads, and \"\" for an answer that named no visibility, a decision githubauthority.Judge denies until its minute passes",
		visibilityWords, false),
	"going_plan_rows.going_plan_rows_state_check":                              words("goingplan.Row.State's enum", enumWords[goingplan.Row]("State"), false),
	"going_plans.going_plans_state_check":                                      words("goingplan.Plan.State's enum", enumWords[goingplan.Plan]("State"), false),
	"going_runs.going_runs_kind_check":                                         words("agentwire.RunKinds", goWords(&agentwire.RunKinds), true),
	"going_runs.going_runs_level_check":                                        words("goingrun.Run.Level's enum", enumWords[goingrun.Run]("Level"), true),
	"going_runs.going_runs_line_check":                                         words("agentwire.Lines", goWords(&agentwire.Lines), true),
	"going_runs.going_runs_mode_check":                                         words("goingrun.Run.Mode's enum", enumWords[goingrun.Run]("Mode"), true),
	"going_runs.going_runs_state_check":                                        words("goingrun.Run.State's enum", enumWords[goingrun.Run]("State"), true),
	"issue_filings.issue_filings_class_check":                                  words("metrics.FilingClasses", metrics.FilingClasses, false),
	"kept_delivery_expiries.kept_delivery_expiries_post_kind_check":            words("bus.ValidDispatchPost's kinds, listenerwire.DispatchPostComment and DispatchPostMessage", func() []string { return []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} }, false),
	"legion_reads.legion_reads_kind_check":                                     words("legion.ReadKinds", goWords(&legion.ReadKinds), false),
	"merge_bot_merges.merge_bot_merges_action_check":                           words("mergebot.MergeActions", goWords(&mergebot.MergeActions), false),
	"merge_bot_merges.merge_bot_merges_refused_kind_check":                     words("mergebot.RefusalKinds, and \"\" for a row no refusal stopped", mergeBotRefusalKinds, false),
	"merge_bot_outcomes.merge_bot_outcomes_kind_check":                         words("mergebot.Outcome kinds", mergeBotOutcomeKinds, false),
	"merge_bot_run_causes.merge_bot_run_causes_verdict_check":                  words("mergebot.Bot.recordCause stores CauseVerdict values or unknown", mergeBotRunCauseVerdicts, false),
	"merge_group_cancel_calls.merge_group_cancel_calls_state_check":            words("cancel.CallStates", goWords(&cancel.CallStates), false),
	"merge_group_cancel_events.merge_group_cancel_events_action_check":         words("cancel.Actions", goWords(&cancel.Actions), false),
	"message_deliveries.message_deliveries_accepted_as_check":                  words("api.MessageDeliveryAcceptances", goWords(&api.MessageDeliveryAcceptances), true),
	"message_deliveries.message_deliveries_connected_only_check":               words("model.ConnectedOnlyMarks", goWords(&model.ConnectedOnlyMarks), true),
	"message_deliveries.message_deliveries_state_check":                        words("model.DeliveryStates", goWords(&model.DeliveryStates), false),
	"near_copy_checks.near_copy_checks_outcome_check":                          words("api.NearCopyOutcomes", goWords(&api.NearCopyOutcomes), false),
	"near_copy_checks.near_copy_checks_read_stage_check":                       words("api.NearCopyReadStages", goWords(&api.NearCopyReadStages), true),
	"near_copy_checks.near_copy_checks_reason_check":                           words("api.NearCopyNotMadeReasons", goWords(&api.NearCopyNotMadeReasons), true),
	"outbox_role_copy_expiries.outbox_role_copy_expiries_outcome_check":        words("outbox.RoleCopyExpiryOutcomes", goWords(&outbox.RoleCopyExpiryOutcomes), true),
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_reason_check": words("model.RoleUndeliveredReasons", goWords(&model.RoleUndeliveredReasons), false),
	"people.people_member_kind_check":                                          words("model.MemberKinds", goWords(&model.MemberKinds), false),
	"project_access.project_access_principal_kind_check":                       words("access.PrincipalKinds", goWords(&access.PrincipalKinds), false),
	"project_rank_orders.project_rank_orders_rank_order_check":                 words("deliveryrank.Settings", goWords(&deliveryrank.Settings), true),
	"projects.projects_gated_steps_check":                                      reserving(words("model.GatedStepsKnown", goWords(&model.GatedStepsKnown), false), "Project lists can retain 'decisions' until the decisions step rewrites them.", "decisions"), // kept for one release: check-narrowings
	"projects.projects_visibility_check":                                       words("model.ProjectVisibilities", goWords(&model.ProjectVisibilities), false),
	"pull_request_closes.pull_request_closes_rule_check":                       words("prclose.Rules", goWords(&prclose.Rules), false),
	"pull_request_heads.pull_request_heads_state_check":                        words("delivery.PullRequestHeadStates", delivery.PullRequestHeadStates, false),
	"related_checks.related_checks_outcome_check":                              words("api.RelatedCheckOutcomes", goWords(&api.RelatedCheckOutcomes), false),
	"related_checks.related_checks_reason_check":                               words("api.RelatedCheckReasons", goWords(&api.RelatedCheckReasons), true),
	"related_checks.related_checks_search_check":                               words("api.RelatedCheckSearchModes", goWords(&api.RelatedCheckSearchModes), true),
	"search_items.search_items_kind_check":                                     words("store's search item sources (searchItemSources)", store.SearchItemKindsForTest, false),
	"search_records.search_records_fallback_reason_check":                      words("api.SearchRecordFallbackReasons", goWords(&api.SearchRecordFallbackReasons), true),
	"search_records.search_records_source_check":                               words("searchorigin.Sources", searchorigin.Sources, false),
	"search_records.search_records_status_check":                               words("api.SearchRecordStatuses", goWords(&api.SearchRecordStatuses), false),
	"search_text_versions.search_text_versions_body_from_check":                words("textversions.BodySources", goWords(&textversions.BodySources), false),
	"search_text_versions.search_text_versions_kind_check":                     words("textversions.ItemKinds", goWords(&textversions.ItemKinds), false),
	"spec_check_run_reads.spec_check_run_reads_outcome_check":                  words("specresults.ReadOutcomes", goWords(&specresults.ReadOutcomes), false),
	"word_questions.word_questions_source_check": reserving(
		words("store.WordQuestionSources", goWords(&store.WordQuestionSources), false),
		"Migration 20261119050003 reserves event for event classification; RecordDefineUse is the only writer and writes define.", "event"),
	"word_questions.word_questions_state_check": reserving(
		words("store.WordQuestionStates", goWords(&store.WordQuestionStates), false),
		"Migration 20261119050003 reserves pending and failed for event classification; RecordDefineUse is the only writer and writes done.", "pending", "failed"),
	"writing_check_events.writing_check_events_outcome_check": reserving(
		words("store.WritingCheckOutcomes", goWords(&store.WritingCheckOutcomes), false),
		"Migrations 20261119050001 and 20261119050002 reserve writing-check and automated-reviewer outcomes; only Rewrite requests have a writer.",
		"findings", "exempt_person", "exempt_daemon", "exempt_system", "exempt_unread_upload",
		"exempt_generated", "exempt_person_typed", "exempt_no_reader", "clean", "held", "passed",
		"edited", "posted_as_written", "rewrite_posted", "posted_unreviewed", "reviewed_after"),

	"artifact_version_forms.artifact_version_forms_shape": {
		kind: predicate, reason: "versions.Insert and versions.Form.CopyRow refuse a schema_version below 1 through versions.CheckSchemaVersion (versions.ErrInvalidSchemaVersion)",
		rows: versionFormShapeRows, unmirroredClause: "the delta fields' shape (text_form, delta, delta_base, text_sha256 and text_length all null, or text_form 2 with delta and delta_base set, a 32-byte text_sha256 and text_length >= 0) and a null schema_version",
		clauseReason: "no build writes a delta form row outside tests, and every writer writes a whole version's form row with its delta fields null, so no Go predicate checks the delta shape (TestTheVersionRowShapeRefusesEveryInvalidDelta holds the check to each invalid shape); a null schema_version is a form row that records no schema version, which no Go writer writes",
	},
	"check_results.check_results_check":                    testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_commit_sha_check":         testedBy("commitid.Valid", commitIDRows("commit_sha")),
	"check_results.check_results_excluded_check":           testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_failed_check":             testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_skipped_check":            testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_verdict_check":            testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"comment_deliveries.comment_deliveries_delivery_check": testedIn("api.validDelivery", "api.TestTheCheckRowsAgreeWithValidDelivery"),
	"comment_mentions.comment_mentions_delivery_check":     testedIn("api.validDelivery", "api.TestTheCheckRowsAgreeWithValidDelivery"),
	"deploys.deploys_commit_sha_check":                     testedBy("commitid.Valid", commitIDRows("commit_sha")),
	"deploys.deploys_program_check":                        testedIn("api.deployProgram", "api.TestTheCheckRowsAgreeWithDeployProgram"),
	"deploys.deploys_config_fingerprint_check":             testedIn("api.validDeployFingerprint", "api.TestTheCheckRowsAgreeWithDeployInput"),
	"deploys.deploys_generation_check":                     testedIn("api.validDeployGeneration", "api.TestTheCheckRowsAgreeWithDeployInput"),
	"deploys.deploys_image_digest_check":                   testedIn("api.deployImageDigest", "api.TestTheCheckRowsAgreeWithDeployInput"),
	"github_read_attempts.github_read_attempts_cause_fits": testedBy("githubreads.Cause", causeLengthRows),
	"handoffs.handoffs_phase_check":                        testedBy("contracts.HandoffPhasePattern", handoffPhaseRows),
	"issues.issues_priority_check":                         testedIn("api.parseIssuePriority", "api.TestTheCheckRowsAgreeWithParseIssuePriority"),

	"merge_bot_pull_request_claims.merge_bot_pull_request_claims_body_issue_key_check": testedIn("delivery.dispatchClaimKey: the stored key is its answer for a body's standalone Dispatch line, or \"\" for none", "delivery.TestTheCheckRowsAgreeWithDispatchClaimKey"),

	"merge_bot_run_causes.merge_bot_run_causes_check": testedIn("mergebot.Bot.recordCause names members only for leaves or splits", "mergebot.TestRunCauseKeepsVerdictMembersTestsAndCancellation"),
	"message_deliveries.message_deliveries_command_outcome_check": {
		kind: predicate, reason: "model.SessionAnswerCommandOutcome.Terminal, as used by api.answerMessageDelivery",
		rows: commandOutcomeRows, unmirroredClause: "command_outcome/command_outcome_at null pairing and non-null accepted_at for a recorded outcome",
		clauseReason: "answerMessageDelivery allows an omitted outcome, checks acceptance inline, and writes command_outcome_at with now(); no Go predicate checks stored timestamp coherence",
	},
	"message_deliveries.message_deliveries_delivery_check":     testedIn("api.validDelivery", "api.TestTheCheckRowsAgreeWithValidDelivery"),
	"message_deliveries.message_deliveries_urgency_check":      testedIn("api.validMessageUrgency", "api.TestTheCheckRowsAgreeWithValidMessageUrgency"),
	"projects.projects_key_check":                              testedBy("contracts.ProjectKeyPattern", projectKeyRows),
	"spec_check_results.spec_check_results_commit_sha_check":   testedBy("commitid.Valid", commitIDRows("commit_sha")),
	"spec_check_results.spec_check_results_attempt_check":      testedBy("oauthwire.ParseCIRun", ciRunNumberRows("attempt")),
	"spec_check_results.spec_check_results_check_run_id_check": testedBy("oauthwire.ParseCIRun", ciRunNumberRows("check_run_id")),
	"spec_check_results.spec_check_results_run_id_check":       testedBy("oauthwire.ParseCIRun", ciRunNumberRows("run_id")),
	"spec_check_results.spec_check_results_verdict_check":      testedIn("api.validSpecCheckResultInput", "api.TestTheCheckRowsAgreeWithValidSpecCheckResultInput"),
	"access_groups.access_groups_name_check":                   testedBy("access.ValidGroupName", groupNameRows),
	"check_results.check_results_role_check": {
		kind: predicate, reason: "readIssueActorRole reads the holder's role, which legionclaim.IsRole decides",
		rows: resultRoleRows, unmirroredClause: "role = ''",
		clauseReason: "readIssueActorRole produces an empty role when it cannot take a session's held role",
	},
	"issue_role_holders.issue_role_holders_role_check":                 testedBy("legionclaim.IsRole", issueRoleRows),
	"issue_role_session_holders.issue_role_session_holders_role_check": testedBy("legionclaim.IsRole", issueRoleRows),
	"projects.projects_slack_channels_check": {
		kind: predicate, reason: "access.slackChannel for each element and MaxSlackChannels for the count", internalTest: "access.TestTheCheckRowsAgreeWithSlackChannel",
		listed:       "one element that holds a comma, such as C12345678,G87654321, which the comma-joined match admits and slackChannel refuses",
		listedReason: "access.SetSlackChannels refuses such an element with slackChannel before any write, so no stored row holds one",
	},
	"browser_principals.browser_principals_issuer_check":       testedBy("auth.Principal.Valid, which SignInPrincipal and SignInSubjectPrincipal (store/peoplestore/browser_principals.go) apply before binding", principalIssuerRows),
	"browser_principals.browser_principals_subject_check":      testedBy("auth.Principal.Valid, which SignInPrincipal and SignInSubjectPrincipal (store/peoplestore/browser_principals.go) apply before binding", principalSubjectRows),
	"github_connections.github_connections_access_token_check": testedBy("githubTokenSeal.open refuses a stored token outside the sealed form (sealedGitHubTokenBody)", sealedTokenRows("access_token")),
	"github_connections.github_connections_check1": testedBy(
		"auth.Principal.Valid: a connection's issuer and subject are the verified browser principal the link routes take (routes/github_link.go's browserPrincipal), which a sign-in binds, and an IAP assertion names, only when Valid",
		principalRows),
	"github_connections.github_connections_refresh_token_check": testedBy("githubTokenSeal.open refuses a stored token outside the sealed form (sealedGitHubTokenBody)", sealedTokenRows("refresh_token")),

<<<<<<< 05a4f6ee
	"session_moves.session_moves_check":                                                   onlySQL("the move statements write generation and consumed_at together; no Go predicate checks stored timestamp pairing"),
	"session_moves.session_moves_generation_submicro_check":                               onlySQL("assignSessionMove produces the nanosecond remainder modulo 1000; no Go predicate validates stored remainders"),
	"embedder_active.embedder_active_one_check":                                           singleton,
	"access_group_members.access_group_members_person_check":                              canonicalText,
	"access_groups.access_groups_owner_check":                                             canonicalText,
	"agent_tokens.agent_tokens_projects_check":                                            onlySQL("api.tokenProjects refuses a list past maxTokenProjects inline while handling the mint, with no standalone predicate"),
	"artifact_deletions.artifact_deletions_deleted_together":                              rowInvariant,
	"artifact_reviews.artifact_reviews_carries_version_check":                             numericInvariant,
	"artifact_reviews.artifact_reviews_content_sha256_hex":                                onlySQL("the database's review trigger and hash function produce the digest; no Go writer validates the stored grammar"),
	"artifact_reviews.artifact_reviews_content_sha256_source_check":                       onlySQL("database triggers set review digest provenance during insert or backfill; Go reads it but does not validate the pairing"),
	"artifact_reviews.artifact_reviews_event_seq_positive":                                numericInvariant,
	"artifact_reviews.artifact_reviews_state_check":                                       onlySQL("the review routes map answers to state literals and give those to QueueReview; they have no state enum or validator"),
	"artifact_version_counts.artifact_version_counts_version_count_check":                 numericInvariant,
	"artifacts.artifacts_kind_check":                                                      onlySQL("artifactKind detects the upload's kind and returns literals; it does not check a supplied kind"),
	"artifacts.artifacts_one_owner":                                                       rowInvariant,
	"artifacts.artifacts_primary_has_issue":                                               rowInvariant,
	"artifacts.artifacts_primary_is_doc":                                                  rowInvariant,
	"artifacts.artifacts_role_is_an_issue_document":                                       rowInvariant,
	"asks.asks_answer_state_check":                                                        rowInvariant,
	"asks.asks_approval_kind_check":                                                       onlySQL("approval JSON is assembled from typed documents and versions; Go does not validate the stored JSON shape or its regex bounds"),
	"asks.asks_handed_back_reply_approval":                                                rowInvariant,
	"asks.asks_kind_check":                                                                onlySQL("the question and approval writers each choose their own kind literal"),
	"asks.asks_one_owner":                                                                 rowInvariant,
	"asks.asks_options_array":                                                             onlySQL("the Go writer marshals a list; it does not validate that the result is a JSON array"),
	"asks.asks_resolution_state_check":                                                    rowInvariant,
	"ask_rewrites.ask_rewrites_finished":                                                  rowInvariant,
	"ask_blocks.ask_blocks_check":                                                         rowInvariant,
	"backlink_count_epochs.backlink_count_epochs_id_check":                                singleton,
	"block_grammar_owed.block_grammar_owed_kind_check":                                    onlySQL("migrations seed this queue; Go drains it but does not choose its stored kinds"),
	"broker_revocations.broker_revocations_check":                                         rowInvariant,
	"broker_revocations.broker_revocations_email_check":                                   canonicalText,
	"broker_revocations.broker_revocations_issuer_check":                                  canonicalText,
	"broker_revocations.broker_revocations_subject_check":                                 canonicalText,
	"check_result_retractions.check_result_retractions_reason_check":                      canonicalText,
	"check_run_verdicts.check_run_verdicts_conclusion_check":                              onlySQL("CheckPublisher.Publish requires success or failure inline; no standalone Go predicate checks the stored conclusion"),
	"check_state_serials.check_state_serials_serial_check":                                numericInvariant,
	"check_state_sets.check_state_sets_head_sha_check":                                    onlySQL("the check states settler stores the head of a pull_request_heads or pull_request_former_heads row it read (subjectsOf, upsertCheckStateSet); no Go predicate checks the stored commit"),
	"check_states.check_states_check_block_id_check":                                      canonicalText,
	"check_states.check_states_head_sha_check":                                            onlySQL("the check states settler stores the head of a pull_request_heads or pull_request_former_heads row it read (subjectsOf, upsertCheckState); no Go predicate checks the stored commit"),
	"check_states_owed.check_states_owed_failures_check":                                  numericInvariant,
	"ci_check_map_heads.ci_check_map_heads_retired_together":                              rowInvariant,
	"ci_check_maps.ci_check_maps_status_creator_together":                                 rowInvariant,
	"ci_check_runs.ci_check_runs_whole":                                                   rowInvariant,
	"ci_check_suites.ci_check_suites_whole":                                               rowInvariant,
	"ci_commit_statuses.ci_commit_statuses_held_status":                                   rowInvariant,
	"ci_loss_recovery.ci_loss_recovery_check":                                             rowInvariant,
	"ci_reconcile_passes.ci_reconcile_passes_ended_with_an_outcome":                       rowInvariant,
	"ci_workflow_runs.ci_workflow_runs_whole":                                             rowInvariant,
	"comment_blocks.comment_blocks_check":                                                 rowInvariant,
	"comment_fallback_copies.comment_fallback_copies_check":                               rowInvariant,
	"comment_list_marks.comment_list_marks_one_owner":                                     rowInvariant,
	"comment_thread_follows.comment_thread_follows_session_id_check":                      canonicalText,
	"comment_watermarks.comment_watermarks_one_owner":                                     rowInvariant,
	"comments.comments_one_owner":                                                         rowInvariant,
	"comments.comments_turn_requires_ask":                                                 rowInvariant,
	"comments.comments_turn_value":                                                        onlySQL("writers choose the turn literal from the author; no Go set for the persisted turn"),
	"core_outage_effects.core_outage_effects_effect_check":                                onlySQL("api.postLegionOutage refuses a nonpositive effect inline before it writes; no standalone Go predicate checks the stored value"),
	"core_outage_effects.core_outage_effects_operation_check":                             onlySQL("api.postLegionOutage's switch accepts only the actions join and end and writes the action as the operation; no Go set names the two"),
	"core_outage_items.core_outage_items_item_check":                                      onlySQL("api.postLegionOutage refuses a nonpositive item inline before it writes; no standalone Go predicate checks the stored value"),
	"definitions.definitions_one_subject":                                                 rowInvariant,
	"delivery_owed_envelopes.delivery_owed_envelopes_delivery_guid_check":                 canonicalText,
	"delivery_pull_requests.delivery_pull_requests_attribution_inputs":                    onlySQL("all four attribution inputs are present together or all absent; ANY counts null columns, not enum values"),
	"delivery_session_groups.delivery_session_groups_name_check":                          canonicalText,
	"delivery_settings.delivery_settings_production_job_names_check":                      onlySQL("settings normalize names and supply a default; no Go validator checks cardinality and NULL elements of the stored array together"),
	"delivery_settings.delivery_settings_singleton_check":                                 singleton,
	"deploys.deploys_source_check":                                                        onlySQL("the route and delivery run paths insert different SQL literals"),
	"doc_conditional_edit_queue.doc_conditional_edit_queue_queued_check":                  numericInvariant,
	"document_edit_notices.document_edit_notices_named_when_due":                          rowInvariant,
	"document_search_backfill.document_search_backfill_singleton_check":                   singleton,
	"embeddings.embeddings_kind_check":                                                    onlySQL("no Go list holds all nine kinds; embedqueue's windowCoverageKinds covers four"),
	"embeddings_project_key_backfill.embeddings_project_key_backfill_singleton_check":     singleton,
	"embeddings_rate_limit.embeddings_rate_limit_id_check":                                singleton,
	"embeddings_write_counts.embeddings_write_counts_class_check":                         onlySQL("the write counts' trigger function writes the class literals; Go folds and sums the stored classes, and the fold's group budget is tied to this check by TestAFoldPastManySingleRowGroupsStillFolds"),
	"embeddings_write_counts.embeddings_write_counts_n_check":                             numericInvariant,
	"event_horizon.event_horizon_id_check":                                                singleton,
	"events.events_one_owner":                                                             rowInvariant,
	"file_text.file_text_state_check":                                                     onlySQL("the trigger and the claim write and read pending in SQL, and store.FileTextColumns answers text or not_text as literals; no Go set governs the stored states"),
	"file_text.file_text_text_in_state_text":                                              rowInvariant,
	"github_connections.github_connections_check":                                         rowInvariant,
	"github_connections.github_connections_check2":                                        rowInvariant,
	"github_connections.github_connections_connection_generation_check":                   numericInvariant,
	"github_connections.github_connections_token_generation_check":                        numericInvariant,
	"github_read_attempts.github_read_attempts_cause_when_failed":                         rowInvariant,
	"github_repository_generations.github_repository_generations_generation_check":        numericInvariant,
	"github_repository_identity_cursor.github_repository_identity_cursor_singleton_check": singleton,
	"github_repository_identity_cursor.github_repository_identity_cursor_cycle_check":     numericInvariant,
	"github_repository_observations.github_repository_observations_repository_id_check":   numericInvariant,
	"github_repository_observations.github_repository_observations_source_key_check":      canonicalText,
	"github_repository_observations.github_repository_observations_observation_shape":     rowInvariant,
	"github_repository_observations.github_repository_observations_observation_times":     rowInvariant,
	"github_snippet_files.github_snippet_files_charge_check":                              onlySQL("GitHubSnippets.Publish charges each kept file the lengths of its repository, commit, path and content plus GitHubSnippetEntryBytes, positive by construction; no Go predicate rechecks the stored charge"),
	"going_events.going_events_sequence_check":                                            numericInvariant,
	"going_plan_landings.going_plan_landings_call_check":                                  numericInvariant,
	"going_plan_landings.going_plan_landings_step_check":                                  numericInvariant,
	"going_plan_rows.going_plan_rows_row_check":                                           numericInvariant,
	"going_plans.going_plans_approver_check":                                              rowInvariant,
	"going_plans.going_plans_plan_check":                                                  numericInvariant,
	"going_plans.going_plans_step_check":                                                  numericInvariant,
	"going_request_posts.going_request_posts_one_post":                                    rowInvariant,
	"going_run_events.going_run_events_sequence_check":                                    numericInvariant,
	"going_run_grants.going_run_grants_kind_check":                                        onlySQL("the server selects a private grant kind for each supported identity; the storage package has no separate Go set"),
	"handoffs.handoffs_check_states_serial_check":                                         numericInvariant,
	"handoffs.handoffs_step_session_check":                                                canonicalText,
	"handoffs.handoffs_version_check":                                                     numericInvariant,
	"issue_components.issue_components_check":                                             rowInvariant,
	"issue_components.issue_components_mode_check":                                        onlySQL("the component write paths use SQL mode literals rather than a Go enum"),
	"issue_links.issue_links_check":                                                       rowInvariant,
	"issue_links.issue_links_kind_check":                                                  onlySQL("replaceBlockers writes the SQL literal blocked_by, not a Go enum"),
	"issue_role_holders.issue_role_holders_session_check":                                 canonicalText,
	"issue_role_session_holders.issue_role_session_holders_session_check":                 canonicalText,
	"issue_resolved_fill.issue_resolved_fill_singleton_check":                             singleton,
	"issue_sessions_fill.issue_sessions_fill_singleton_check":                             singleton,
	"issues.issues_claim_complete":                                                        rowInvariant,
	"issues.issues_task_progress_complete":                                                rowInvariant,
	"item_person_mentions.item_person_mentions_check":                                     rowInvariant,
	"key_fill_control.key_fill_control_singleton_check":                                   singleton,
	"legion_event_cursors.legion_event_cursors_check":                                     rowInvariant,
	"legion_reads.legion_reads_bytes_check":                                               numericInvariant,
	"legion_reads.legion_reads_check":                                                     rowInvariant,
	"machine_login_revocations.machine_login_revocations_email_check":                     canonicalText,
	"meaning_vectors_fill.meaning_vectors_fill_backup_ref_check":                          canonicalText,
	"meaning_vectors_fill.meaning_vectors_fill_check":                                     rowInvariant,
	"meaning_vectors_fill.meaning_vectors_fill_singleton_check":                           singleton,
	"merge_bot_marks.merge_bot_marks_kind_check":                                          onlySQL("marker writers and compatibility triggers select judgement, outcome, staging or tree as SQL literals"),
	"merge_bot_marks.merge_bot_marks_check":                                               rowInvariant,
	"merge_bot_marks.merge_bot_marks_check1":                                              rowInvariant,
	"merge_bot_runner_event_failures.merge_bot_runner_event_failures_count":               numericInvariant,
	"merge_bot_runner_event_positions.merge_bot_runner_event_positions_sequence":          numericInvariant,
	"merge_bot_runner_events_parked.merge_bot_runner_events_parked_deliveries":            numericInvariant,
	"merge_bot_runner_events_parked.merge_bot_runner_events_parked_sequence":              numericInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check":                             rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check1":                            rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check2":                            rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check":                           rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check1":                          rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check2":                          rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check3":                          rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check4":                          rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check5":                          rowInvariant,
	"merge_window_decisions.merge_window_decisions_verdict_check":                         onlySQL("mergewindow writes the verdict from its unexported journal constants held, free and unread; no exported Go set holds them"),
	"merge_window_events.merge_window_events_kind_check":                                  canonicalText,
	"merge_window_events.merge_window_events_number_check":                                numericInvariant,
	"merge_window_events.merge_window_events_source_check":                                onlySQL("delivery writes github and the window's journal of Dispatch's changes writes dispatch, each as a string literal"),
	"merge_window_events.merge_window_events_verdict_check":                               onlySQL("mergewindow writes the verdict from its unexported journal constants, or '' for a row that names no judged pull request"),
	"merge_window_label_writes.merge_window_label_writes_action_check":                    onlySQL("mergewindow writes the action as the string literals add and remove (labelWrite.action); no exported Go set holds them"),
	"merge_window_label_writes.merge_window_label_writes_number_check":                    numericInvariant,
	"merge_window_label_writes.merge_window_label_writes_outcome_check":                   onlySQL("mergewindow writes the outcome from its unexported constants written, absent and failed"),
	"merge_window_stack_lending.merge_window_stack_lending_check":                         rowInvariant,
	"merge_window_stack_lending.merge_window_stack_lending_check1":                        rowInvariant,
	"merge_window_stack_lending.merge_window_stack_lending_check2":                        onlySQL("mergewindow's stackLending skips a stack with no number or no trunk inline; no standalone Go predicate checks the stored stack"),
	"merge_window_verdicts.merge_window_verdicts_conclusion_check":                        onlySQL("mergewindow assigns the conclusion as the string literals success and failure inline; no Go set or constants hold them"),
	"message_blocks.message_blocks_check":                                                 rowInvariant,
	"message_deliveries.message_deliveries_accepted_check":                                rowInvariant,
	"messages.messages_issue_or_target":                                                   rowInvariant,
	"near_copy_checks.near_copy_checks_check":                                             rowInvariant,
	"near_copy_checks.near_copy_checks_check1":                                            rowInvariant,
	"near_copy_checks.near_copy_checks_check2":                                            rowInvariant,
	"near_copy_checks.near_copy_checks_check3":                                            rowInvariant,
	"near_copy_checks.near_copy_checks_read_ms_check":                                     numericInvariant,
	"new_issue_settings.new_issue_settings_singleton_check":                               singleton,
	"outbox_kept_expiry_cursor.outbox_kept_expiry_cursor_id_check":                        singleton,
	"outbox_role_copy_expiries.outbox_role_copy_expiries_check":                           rowInvariant,
	"outbox_role_copy_expiries.outbox_role_copy_expiries_keep_attempt_check":              numericInvariant,
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_check":                   rowInvariant,
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_keeps_check":             numericInvariant,
	"owner_lock_legacy_mark.owner_lock_legacy_mark_singleton_check":                       singleton,
	"parent_status_fix.parent_status_fix_id_check":                                        singleton,
	"parent_status_fix.parent_status_fix_moved_check":                                     numericInvariant,
	"parent_status_fix.parent_status_fix_unlinked_check":                                  numericInvariant,
	"people.people_check":                                                                 rowInvariant,
	"people.people_email_check":                                                           canonicalText,
	"post_body_history.post_body_history_one_owner":                                       rowInvariant,
	"priority_members.priority_members_check":                                             rowInvariant,
	"priority_members_fields_fill.priority_members_fields_fill_singleton_check":           singleton,
	"priority_members_fill.priority_members_fill_singleton_check":                         singleton,
	"priority_members_order_fill.priority_members_order_fill_singleton_check":             singleton,
	"project_access.project_access_principal_check":                                       canonicalText,
	"project_controllers.project_controllers_publication_revision_check":                  numericInvariant,
	"project_controllers.project_controllers_session_check":                               canonicalText,
	"project_privacy_acks.project_privacy_acks_held_check":                                onlySQL("the acknowledgement handler checks the two hold values inline; no standalone Go validator governs the stored column"),
	"project_privacy_preparations.project_privacy_preparations_revision_check":            numericInvariant,
	"project_privacy_preparations.project_privacy_preparations_state_check":               onlySQL("stored preparation states include cancelled and committed; the API exposes a different set of states"),
	"projects.projects_default_assignee_check":                                            canonicalText,
	"projects.projects_default_repo_check":                                                canonicalText,
	"projects.projects_owner_check":                                                       canonicalText,
	"pull_request_closes.pull_request_closes_check":                                       rowInvariant,
	"pull_request_closes.pull_request_closes_check1":                                      rowInvariant,
	"pull_request_closes.pull_request_closes_check2":                                      rowInvariant,
	"pull_request_reads_owed.pull_request_reads_owed_reason_check":                        onlySQL("the reconciliation statements write their own reason literals"),
	"pull_request_reviews.pull_request_reviews_state_check":                               onlySQL("the intake maps GitHub review events and states; it has no separate Go closed set for the stored states"),
	"push_subscriptions.push_subscriptions_device_label_check":                            onlySQL("api.postPushSubscription refuses a label past contracts.PushDeviceLabelMaxRunes characters inline before it writes; no standalone Go predicate checks the stored length"),
	"question_owner_revisions.question_owner_revisions_one_owner":                         rowInvariant,
	"refs_decisions_forms_owed.refs_decisions_forms_owed_kind_check":                      sourceQueueKinds,
	"refs_decisions_forms_seed_owed.refs_decisions_forms_seed_owed_kind_check":            onlySQL("the seed migration supplies the kinds. Go drains the queue"),
	"refs_forms_owed.refs_forms_owed_kind_check":                                          sourceQueueKinds,
	"refs_grammar_owed.refs_grammar_owed_kind_check":                                      sourceQueueKinds,
	"refs_one_source_owed.refs_one_source_owed_kind_check":                                sourceQueueKinds,
	"refs_one_source_seed_cursor.refs_one_source_seed_cursor_kind_check":                  onlySQL("its migration writes the four rows. Go reads and moves them (refs.SeedOneSourceBatch)"),
	"refs_one_source_seed_owed.refs_one_source_seed_owed_kind_check":                      onlySQL("the forms duty's seed (refs.SeedOneSourceBatch) supplies the kinds. Go drains the queue"),
	"refs_result_forms_owed.refs_result_forms_owed_kind_check":                            sourceQueueKinds,
	"refs_store_forms_owed.refs_store_forms_owed_kind_check":                              sourceQueueKinds,
	"related_checks.related_checks_check":                                                 rowInvariant,
	"related_checks.related_checks_check1":                                                rowInvariant,
	"related_checks.related_checks_check2":                                                rowInvariant,
	"related_checks.related_checks_check3":                                                rowInvariant,
	"related_checks.related_checks_source_kind_check":                                     onlySQL("relatedSourceKinds filters reads; the check writers supply source kinds as literals"),
	"repo_projects.repo_projects_check":                                                   rowInvariant,
	"request_keys.request_keys_attempt_check":                                             numericInvariant,
	"request_keys.request_keys_check":                                                     rowInvariant,
	"request_keys.request_keys_check1":                                                    rowInvariant,
	"route_roster.route_roster_id_check":                                                  singleton,
	"route_roster_session_projects.route_roster_session_projects_id_check":                singleton,
	"search_coverage_filled.search_coverage_filled_id_check":                              singleton,
	"search_items_bm25_terms.search_items_bm25_terms_elements":                            rowInvariant,
	"search_items_bm25_terms_fill.search_items_bm25_terms_fill_singleton_check":           singleton,
	"search_items_fill.search_items_fill_singleton_check":                                 singleton,
	"search_items_queue.search_items_queue_kind_check":                                    onlySQL("search item triggers write the queue; Go reads and drains it"),
	"search_opened_hits.search_opened_hits_rank_check":                                    numericInvariant,
	"search_records.search_records_check":                                                 rowInvariant,
	"search_records.search_records_check1":                                                rowInvariant,
	"search_term_queue.search_term_queue_kind_check":                                      onlySQL("search term triggers write the queue; Go reads and drains it"),
	"search_text_versions_fill.search_text_versions_fill_id_check":                        singleton,
	"search_text_versions_spec.search_text_versions_spec_spec_vector_check":               onlySQL("the keyword fill's statement (textversions/specvectors.go) decides row or version in SQL; no Go value is stored"),
	"session_history_complete.session_history_complete_singleton_check":                   singleton,
	"session_owners.session_owners_login_check":                                           canonicalText,
	"session_owners.session_owners_session_id_check":                                      canonicalText,
	"session_projects.session_projects_project_key_check":                                 canonicalText,
	"session_projects.session_projects_session_id_check":                                  canonicalText,
	"session_reached_projects.session_reached_projects_project_key_check":                 canonicalText,
	"session_reached_projects.session_reached_projects_session_id_check":                  canonicalText,
	"session_titles.session_titles_title_check":                                           canonicalText,
	"session_titles_backfill.session_titles_backfill_singleton_check":                     singleton,
	"spec_check_run_reads.spec_check_run_reads_attempt_check":                             numericInvariant,
	"spec_check_run_reads.spec_check_run_reads_head_sha_check":                            onlySQL("specresults.claimRead writes the head commit its caller gives, and neither a refused read nor a recorded read with no rows checks it; its caller, delivery's CI-results reader, passes the commit GitHub names for the run, and no Go code checks it against the pattern, so no Go code decides the stored commit"),
	"spec_check_run_reads.spec_check_run_reads_reason":                                    onlySQL("the check pairs the outcome with the code, the reason and the result count, and holds the code to ^[A-Z][A-Z0-9_]*$ and the reason to non-empty text; specresults.RefuseRead writes the code and the words its caller gives, and no Go code applies the code pattern"),
	"spec_check_run_reads.spec_check_run_reads_repository_check":                          canonicalText,
	"spec_check_run_reads.spec_check_run_reads_results_check":                             numericInvariant,
	"spec_check_run_reads.spec_check_run_reads_run_id_check":                              numericInvariant,
	"suggestion_outcome_cursor.suggestion_outcome_cursor_singleton_check":                 singleton,
	"text_trees_legacy.text_trees_legacy_versions":                                        onlySQL("migration 20261221081300 bounds the legacy partition's versions so its attach for those versions reads no row; Go stores every tree through the partitioned parent, whose partitions route each version"),
	"user_threads.user_threads_kind_check":                                                onlySQL("user_threads_record and the triggers that call it choose the stored kind"),
	"word_questions.word_questions_event":                                                 rowInvariant,
	"word_questions.word_questions_verdict":                                               rowInvariant,
	"word_questions.word_questions_verdict_check":                                         onlySQL("RecordDefineUse writes asks_word_meaning as a SQL literal; the other verdicts are reserved for event classification, and no Go constants or predicate govern the verdict set"),
	"word_records_cursor.word_records_cursor_singleton_check":                             singleton,
	"write_suggestions.write_suggestions_check":                                           rowInvariant,
	"write_suggestions.write_suggestions_check1":                                          rowInvariant,
	"write_suggestions.write_suggestions_check2":                                          rowInvariant,
	"write_suggestions.write_suggestions_outcome_check":                                   onlySQL("the outcome sweeper's SQL derives and writes the outcomes, not a Go enum"),
	"write_suggestions.write_suggestions_role_check":                                      onlySQL("the check admits related, decision and other_project; persistSuggestions writes related and other_project as literals. decision remains for rows from releases before 20261111212235_write_suggestions_other_project"),
	"write_suggestions.write_suggestions_source_kind_check":                               onlySQL("persistSuggestions writes rows only for the issue and ask callers; no Go enum decides the stored kinds"),
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"session_moves.session_moves_check":                                               onlySQL("the move statements write generation and consumed_at together; no Go predicate checks stored timestamp pairing"),
	"session_moves.session_moves_generation_submicro_check":                           onlySQL("assignSessionMove produces the nanosecond remainder modulo 1000; no Go predicate validates stored remainders"),
	"embedder_active.embedder_active_one_check":                                       singleton,
	"access_group_members.access_group_members_person_check":                          canonicalText,
	"access_groups.access_groups_owner_check":                                         canonicalText,
	"agent_tokens.agent_tokens_projects_check":                                        onlySQL("api.tokenProjects refuses a list past maxTokenProjects inline while handling the mint, with no standalone predicate"),
	"artifact_deletions.artifact_deletions_deleted_together":                          rowInvariant,
	"artifact_reviews.artifact_reviews_carries_version_check":                         numericInvariant,
	"artifact_reviews.artifact_reviews_content_sha256_hex":                            onlySQL("the database's review trigger and hash function produce the digest; no Go writer validates the stored grammar"),
	"artifact_reviews.artifact_reviews_content_sha256_source_check":                   onlySQL("database triggers set review digest provenance during insert or backfill; Go reads it but does not validate the pairing"),
	"artifact_reviews.artifact_reviews_event_seq_positive":                            numericInvariant,
	"artifact_reviews.artifact_reviews_state_check":                                   onlySQL("the review routes map answers to state literals and give those to QueueReview; they have no state enum or validator"),
	"artifact_version_counts.artifact_version_counts_version_count_check":             numericInvariant,
	"artifacts.artifacts_kind_check":                                                  onlySQL("artifactKind detects the upload's kind and returns literals; it does not check a supplied kind"),
	"artifacts.artifacts_one_owner":                                                   rowInvariant,
	"artifacts.artifacts_primary_has_issue":                                           rowInvariant,
	"artifacts.artifacts_primary_is_doc":                                              rowInvariant,
	"artifacts.artifacts_role_is_an_issue_document":                                   rowInvariant,
	"asks.asks_answer_state_check":                                                    rowInvariant,
	"asks.asks_approval_kind_check":                                                   onlySQL("approval JSON is assembled from typed documents and versions; Go does not validate the stored JSON shape or its regex bounds"),
	"asks.asks_handed_back_reply_approval":                                            rowInvariant,
	"asks.asks_kind_check":                                                            onlySQL("the question and approval writers each choose their own kind literal"),
	"asks.asks_one_owner":                                                             rowInvariant,
	"asks.asks_options_array":                                                         onlySQL("the Go writer marshals a list; it does not validate that the result is a JSON array"),
	"asks.asks_resolution_state_check":                                                rowInvariant,
	"ask_rewrites.ask_rewrites_finished":                                              rowInvariant,
	"ask_blocks.ask_blocks_check":                                                     rowInvariant,
	"backlink_count_epochs.backlink_count_epochs_id_check":                            singleton,
	"block_grammar_owed.block_grammar_owed_kind_check":                                onlySQL("migrations seed this queue; Go drains it but does not choose its stored kinds"),
	"broker_revocations.broker_revocations_check":                                     rowInvariant,
	"broker_revocations.broker_revocations_email_check":                               canonicalText,
	"broker_revocations.broker_revocations_issuer_check":                              canonicalText,
	"broker_revocations.broker_revocations_subject_check":                             canonicalText,
	"check_result_retractions.check_result_retractions_reason_check":                  canonicalText,
	"check_run_verdicts.check_run_verdicts_conclusion_check":                          onlySQL("CheckPublisher.Publish requires success or failure inline; no standalone Go predicate checks the stored conclusion"),
	"check_state_serials.check_state_serials_serial_check":                            numericInvariant,
	"check_state_sets.check_state_sets_head_sha_check":                                onlySQL("the check states settler stores the head of a pull_request_heads or pull_request_former_heads row it read (subjectsOf, upsertCheckStateSet); no Go predicate checks the stored commit"),
	"check_states.check_states_check_block_id_check":                                  canonicalText,
	"check_states.check_states_head_sha_check":                                        onlySQL("the check states settler stores the head of a pull_request_heads or pull_request_former_heads row it read (subjectsOf, upsertCheckState); no Go predicate checks the stored commit"),
	"check_states_owed.check_states_owed_failures_check":                              numericInvariant,
	"ci_check_map_heads.ci_check_map_heads_retired_together":                          rowInvariant,
	"ci_check_maps.ci_check_maps_status_creator_together":                             rowInvariant,
	"ci_check_runs.ci_check_runs_whole":                                               rowInvariant,
	"ci_check_suites.ci_check_suites_whole":                                           rowInvariant,
	"ci_commit_statuses.ci_commit_statuses_held_status":                               rowInvariant,
	"ci_loss_recovery.ci_loss_recovery_check":                                         rowInvariant,
	"ci_reconcile_passes.ci_reconcile_passes_ended_with_an_outcome":                   rowInvariant,
	"ci_workflow_runs.ci_workflow_runs_whole":                                         rowInvariant,
	"comment_blocks.comment_blocks_check":                                             rowInvariant,
	"comment_fallback_copies.comment_fallback_copies_check":                           rowInvariant,
	"comment_list_marks.comment_list_marks_one_owner":                                 rowInvariant,
	"comment_thread_follows.comment_thread_follows_session_id_check":                  canonicalText,
	"comment_watermarks.comment_watermarks_one_owner":                                 rowInvariant,
	"comments.comments_one_owner":                                                     rowInvariant,
	"comments.comments_turn_requires_ask":                                             rowInvariant,
	"comments.comments_turn_value":                                                    onlySQL("writers choose the turn literal from the author; no Go set for the persisted turn"),
	"core_outage_effects.core_outage_effects_effect_check":                            onlySQL("api.postLegionOutage refuses a nonpositive effect inline before it writes; no standalone Go predicate checks the stored value"),
	"core_outage_effects.core_outage_effects_operation_check":                         onlySQL("api.postLegionOutage's switch accepts only the actions join and end and writes the action as the operation; no Go set names the two"),
	"core_outage_items.core_outage_items_item_check":                                  onlySQL("api.postLegionOutage refuses a nonpositive item inline before it writes; no standalone Go predicate checks the stored value"),
	"definitions.definitions_one_subject":                                             rowInvariant,
	"delivery_pull_requests.delivery_pull_requests_attribution_inputs":                onlySQL("all four attribution inputs are present together or all absent; ANY counts null columns, not enum values"),
	"delivery_session_groups.delivery_session_groups_name_check":                      canonicalText,
	"delivery_settings.delivery_settings_production_job_names_check":                  onlySQL("settings normalize names and supply a default; no Go validator checks cardinality and NULL elements of the stored array together"),
	"delivery_settings.delivery_settings_singleton_check":                             singleton,
	"deploys.deploys_source_check":                                                    onlySQL("the route and delivery run paths insert different SQL literals"),
	"doc_conditional_edit_queue.doc_conditional_edit_queue_queued_check":              numericInvariant,
	"document_edit_notices.document_edit_notices_named_when_due":                      rowInvariant,
	"document_search_backfill.document_search_backfill_singleton_check":               singleton,
	"embeddings.embeddings_kind_check":                                                onlySQL("no Go list holds all nine kinds; embedqueue's windowCoverageKinds covers four"),
	"embeddings_project_key_backfill.embeddings_project_key_backfill_singleton_check": singleton,
	"embeddings_rate_limit.embeddings_rate_limit_id_check":                            singleton,
	"event_horizon.event_horizon_id_check":                                            singleton,
	"events.events_one_owner":                                                         rowInvariant,
	"github_connections.github_connections_check":                                     rowInvariant,
	"github_connections.github_connections_check2":                                    rowInvariant,
	"github_connections.github_connections_connection_generation_check":               numericInvariant,
	"github_connections.github_connections_token_generation_check":                    numericInvariant,
	"github_read_attempts.github_read_attempts_cause_when_failed":                     rowInvariant,
	"github_repository_generations.github_repository_generations_generation_check":    numericInvariant,
	"github_snippet_files.github_snippet_files_charge_check":                          onlySQL("GitHubSnippets.Publish charges each kept file the lengths of its repository, commit, path and content plus GitHubSnippetEntryBytes, positive by construction; no Go predicate rechecks the stored charge"),
	"going_events.going_events_sequence_check":                                        numericInvariant,
	"going_plan_rows.going_plan_rows_row_check":                                       numericInvariant,
	"going_plans.going_plans_plan_check":                                              numericInvariant,
	"going_plans.going_plans_step_check":                                              numericInvariant,
	"going_request_posts.going_request_posts_one_post":                                rowInvariant,
	"going_run_events.going_run_events_sequence_check":                                numericInvariant,
	"going_run_grants.going_run_grants_kind_check":                                    onlySQL("the server selects a private grant kind for each supported identity; the storage package has no separate Go set"),
	"handoffs.handoffs_check_states_serial_check":                                     numericInvariant,
	"handoffs.handoffs_step_session_check":                                            canonicalText,
	"handoffs.handoffs_version_check":                                                 numericInvariant,
	"issue_components.issue_components_check":                                         rowInvariant,
	"issue_components.issue_components_mode_check":                                    onlySQL("the component write paths use SQL mode literals rather than a Go enum"),
	"issue_links.issue_links_check":                                                   rowInvariant,
	"issue_links.issue_links_kind_check":                                              onlySQL("replaceBlockers writes the SQL literal blocked_by, not a Go enum"),
	"issue_role_holders.issue_role_holders_session_check":                             canonicalText,
	"issue_role_session_holders.issue_role_session_holders_session_check":             canonicalText,
	"issue_resolved_fill.issue_resolved_fill_singleton_check":                         singleton,
	"issue_sessions_fill.issue_sessions_fill_singleton_check":                         singleton,
	"issues.issues_claim_complete":                                                    rowInvariant,
	"issues.issues_task_progress_complete":                                            rowInvariant,
	"legion_event_cursors.legion_event_cursors_check":                                 rowInvariant,
	"legion_reads.legion_reads_bytes_check":                                           numericInvariant,
	"legion_reads.legion_reads_check":                                                 rowInvariant,
	"machine_login_revocations.machine_login_revocations_email_check":                 canonicalText,
	"meaning_vectors_fill.meaning_vectors_fill_backup_ref_check":                      canonicalText,
	"meaning_vectors_fill.meaning_vectors_fill_check":                                 rowInvariant,
	"meaning_vectors_fill.meaning_vectors_fill_singleton_check":                       singleton,
	"merge_bot_runner_event_failures.merge_bot_runner_event_failures_count":           numericInvariant,
	"merge_bot_runner_event_positions.merge_bot_runner_event_positions_sequence":      numericInvariant,
	"merge_bot_runner_events_parked.merge_bot_runner_events_parked_deliveries":        numericInvariant,
	"merge_bot_runner_events_parked.merge_bot_runner_events_parked_sequence":          numericInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check":                         rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check1":                        rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check2":                        rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check":                       rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check1":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check2":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check3":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check4":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check5":                      rowInvariant,
	"merge_window_decisions.merge_window_decisions_verdict_check":                     onlySQL("mergewindow writes the verdict from its unexported journal constants held, free and unread; no exported Go set holds them"),
	"merge_window_events.merge_window_events_kind_check":                              canonicalText,
	"merge_window_events.merge_window_events_number_check":                            numericInvariant,
	"merge_window_events.merge_window_events_source_check":                            onlySQL("delivery writes github and the window's journal of Dispatch's changes writes dispatch, each as a string literal"),
	"merge_window_events.merge_window_events_verdict_check":                           onlySQL("mergewindow writes the verdict from its unexported journal constants, or '' for a row that names no judged pull request"),
	"merge_window_stack_lending.merge_window_stack_lending_check":                     rowInvariant,
	"merge_window_stack_lending.merge_window_stack_lending_check1":                    rowInvariant,
	"merge_window_stack_lending.merge_window_stack_lending_check2":                    onlySQL("mergewindow's stackLending skips a stack with no number or no trunk inline; no standalone Go predicate checks the stored stack"),
	"merge_window_verdicts.merge_window_verdicts_conclusion_check":                    onlySQL("mergewindow assigns the conclusion as the string literals success and failure inline; no Go set or constants hold them"),
	"message_blocks.message_blocks_check":                                             rowInvariant,
	"message_deliveries.message_deliveries_accepted_check":                            rowInvariant,
	"messages.messages_issue_or_target":                                               rowInvariant,
	"near_copy_checks.near_copy_checks_check":                                         rowInvariant,
	"near_copy_checks.near_copy_checks_check1":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_check2":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_check3":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_read_ms_check":                                 numericInvariant,
	"new_issue_settings.new_issue_settings_singleton_check":                           singleton,
	"outbox_kept_expiry_cursor.outbox_kept_expiry_cursor_id_check":                    singleton,
	"outbox_role_copy_expiries.outbox_role_copy_expiries_check":                       rowInvariant,
	"outbox_role_copy_expiries.outbox_role_copy_expiries_keep_attempt_check":          numericInvariant,
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_check":               rowInvariant,
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_keeps_check":         numericInvariant,
	"owner_lock_legacy_mark.owner_lock_legacy_mark_singleton_check":                   singleton,
	"parent_status_fix.parent_status_fix_id_check":                                    singleton,
	"parent_status_fix.parent_status_fix_moved_check":                                 numericInvariant,
	"parent_status_fix.parent_status_fix_unlinked_check":                              numericInvariant,
	"people.people_check":                                                             rowInvariant,
	"people.people_email_check":                                                       canonicalText,
	"post_body_history.post_body_history_one_owner":                                   rowInvariant,
	"priority_members.priority_members_check":                                         rowInvariant,
	"priority_members_fields_fill.priority_members_fields_fill_singleton_check":       singleton,
	"priority_members_fill.priority_members_fill_singleton_check":                     singleton,
	"priority_members_order_fill.priority_members_order_fill_singleton_check":         singleton,
	"project_access.project_access_principal_check":                                   canonicalText,
	"project_controllers.project_controllers_publication_revision_check":              numericInvariant,
	"project_controllers.project_controllers_session_check":                           canonicalText,
	"projects.projects_default_assignee_check":                                        canonicalText,
	"projects.projects_default_repo_check":                                            canonicalText,
	"projects.projects_owner_check":                                                   canonicalText,
	"pull_request_closes.pull_request_closes_check":                                   rowInvariant,
	"pull_request_closes.pull_request_closes_check1":                                  rowInvariant,
	"pull_request_closes.pull_request_closes_check2":                                  rowInvariant,
	"pull_request_reads_owed.pull_request_reads_owed_reason_check":                    onlySQL("the reconciliation statements write their own reason literals"),
	"pull_request_reviews.pull_request_reviews_state_check":                           onlySQL("the intake maps GitHub review events and states; it has no separate Go closed set for the stored states"),
	"question_owner_revisions.question_owner_revisions_one_owner":                     rowInvariant,
	"refs_decisions_forms_owed.refs_decisions_forms_owed_kind_check":                  sourceQueueKinds,
	"refs_decisions_forms_seed_owed.refs_decisions_forms_seed_owed_kind_check":        onlySQL("the seed migration supplies the kinds. Go drains the queue"),
	"refs_forms_owed.refs_forms_owed_kind_check":                                      sourceQueueKinds,
	"refs_grammar_owed.refs_grammar_owed_kind_check":                                  sourceQueueKinds,
	"refs_result_forms_owed.refs_result_forms_owed_kind_check":                        sourceQueueKinds,
	"refs_store_forms_owed.refs_store_forms_owed_kind_check":                          sourceQueueKinds,
	"related_checks.related_checks_check":                                             rowInvariant,
	"related_checks.related_checks_check1":                                            rowInvariant,
	"related_checks.related_checks_check2":                                            rowInvariant,
	"related_checks.related_checks_check3":                                            rowInvariant,
	"related_checks.related_checks_source_kind_check":                                 onlySQL("relatedSourceKinds filters reads; the check writers supply source kinds as literals"),
	"repo_projects.repo_projects_check":                                               rowInvariant,
	"request_keys.request_keys_attempt_check":                                         numericInvariant,
	"request_keys.request_keys_check":                                                 rowInvariant,
	"request_keys.request_keys_check1":                                                rowInvariant,
	"route_roster.route_roster_id_check":                                              singleton,
	"route_roster_session_projects.route_roster_session_projects_id_check":            singleton,
	"search_coverage_filled.search_coverage_filled_id_check":                          singleton,
	"search_items_fill.search_items_fill_singleton_check":                             singleton,
	"search_items_queue.search_items_queue_kind_check":                                onlySQL("search item triggers write the queue; Go reads and drains it"),
	"search_opened_hits.search_opened_hits_rank_check":                                numericInvariant,
	"search_records.search_records_check":                                             rowInvariant,
	"search_records.search_records_check1":                                            rowInvariant,
	"search_term_queue.search_term_queue_kind_check":                                  onlySQL("search term triggers write the queue; Go reads and drains it"),
	"search_text_versions_fill.search_text_versions_fill_id_check":                    singleton,
	"search_text_versions_spec.search_text_versions_spec_spec_vector_check":           onlySQL("the keyword fill's statement (textversions/specvectors.go) decides row or version in SQL; no Go value is stored"),
	"session_owners.session_owners_login_check":                                       canonicalText,
	"session_owners.session_owners_session_id_check":                                  canonicalText,
	"session_projects.session_projects_project_key_check":                             canonicalText,
	"session_projects.session_projects_session_id_check":                              canonicalText,
	"session_reached_projects.session_reached_projects_project_key_check":             canonicalText,
	"session_reached_projects.session_reached_projects_session_id_check":              canonicalText,
	"session_titles.session_titles_title_check":                                       canonicalText,
	"session_titles_backfill.session_titles_backfill_singleton_check":                 singleton,
	"spec_check_run_reads.spec_check_run_reads_attempt_check":                         numericInvariant,
	"spec_check_run_reads.spec_check_run_reads_head_sha_check":                        onlySQL("specresults.claimRead writes the head commit its caller gives, and neither a refused read nor a recorded read with no rows checks it; its caller, delivery's CI-results reader, passes the commit GitHub names for the run, and no Go code checks it against the pattern, so no Go code decides the stored commit"),
	"spec_check_run_reads.spec_check_run_reads_reason":                                onlySQL("the check pairs the outcome with the code, the reason and the result count, and holds the code to ^[A-Z][A-Z0-9_]*$ and the reason to non-empty text; specresults.RefuseRead writes the code and the words its caller gives, and no Go code applies the code pattern"),
	"spec_check_run_reads.spec_check_run_reads_repository_check":                      canonicalText,
	"spec_check_run_reads.spec_check_run_reads_results_check":                         numericInvariant,
	"spec_check_run_reads.spec_check_run_reads_run_id_check":                          numericInvariant,
	"suggestion_outcome_cursor.suggestion_outcome_cursor_singleton_check":             singleton,
	"text_trees_legacy.text_trees_legacy_versions":                                    onlySQL("migration 20261221081300 bounds the legacy partition's versions so its attach for those versions reads no row; Go stores every tree through the partitioned parent, whose partitions route each version"),
	"user_threads.user_threads_kind_check":                                            onlySQL("user_threads_record and the triggers that call it choose the stored kind"),
	"word_questions.word_questions_event":                                             rowInvariant,
	"word_questions.word_questions_verdict":                                           rowInvariant,
	"word_questions.word_questions_verdict_check":                                     onlySQL("RecordDefineUse writes asks_word_meaning as a SQL literal; the other verdicts are reserved for event classification, and no Go constants or predicate govern the verdict set"),
	"word_records_cursor.word_records_cursor_singleton_check":                         singleton,
	"write_suggestions.write_suggestions_check":                                       rowInvariant,
	"write_suggestions.write_suggestions_check1":                                      rowInvariant,
	"write_suggestions.write_suggestions_check2":                                      rowInvariant,
	"write_suggestions.write_suggestions_outcome_check":                               onlySQL("the outcome sweeper's SQL derives and writes the outcomes, not a Go enum"),
	"write_suggestions.write_suggestions_role_check":                                  onlySQL("the check admits related, decision and other_project; persistSuggestions writes related and other_project as literals. decision remains for rows from releases before 20261111212235_write_suggestions_other_project"),
	"write_suggestions.write_suggestions_source_kind_check":                           onlySQL("persistSuggestions writes rows only for the issue and ask callers; no Go enum decides the stored kinds"),
=======
	"session_moves.session_moves_check":                                               onlySQL("the move statements write generation and consumed_at together; no Go predicate checks stored timestamp pairing"),
	"session_moves.session_moves_generation_submicro_check":                           onlySQL("assignSessionMove produces the nanosecond remainder modulo 1000; no Go predicate validates stored remainders"),
	"embedder_active.embedder_active_one_check":                                       singleton,
	"access_group_members.access_group_members_person_check":                          canonicalText,
	"access_groups.access_groups_owner_check":                                         canonicalText,
	"agent_tokens.agent_tokens_projects_check":                                        onlySQL("api.tokenProjects refuses a list past maxTokenProjects inline while handling the mint, with no standalone predicate"),
	"artifact_deletions.artifact_deletions_deleted_together":                          rowInvariant,
	"artifact_reviews.artifact_reviews_carries_version_check":                         numericInvariant,
	"artifact_reviews.artifact_reviews_content_sha256_hex":                            onlySQL("the database's review trigger and hash function produce the digest; no Go writer validates the stored grammar"),
	"artifact_reviews.artifact_reviews_content_sha256_source_check":                   onlySQL("database triggers set review digest provenance during insert or backfill; Go reads it but does not validate the pairing"),
	"artifact_reviews.artifact_reviews_event_seq_positive":                            numericInvariant,
	"artifact_reviews.artifact_reviews_state_check":                                   onlySQL("the review routes map answers to state literals and give those to QueueReview; they have no state enum or validator"),
	"artifact_version_counts.artifact_version_counts_version_count_check":             numericInvariant,
	"artifacts.artifacts_kind_check":                                                  onlySQL("artifactKind detects the upload's kind and returns literals; it does not check a supplied kind"),
	"artifacts.artifacts_one_owner":                                                   rowInvariant,
	"artifacts.artifacts_primary_has_issue":                                           rowInvariant,
	"artifacts.artifacts_primary_is_doc":                                              rowInvariant,
	"artifacts.artifacts_role_is_an_issue_document":                                   rowInvariant,
	"asks.asks_answer_state_check":                                                    rowInvariant,
	"asks.asks_approval_kind_check":                                                   onlySQL("approval JSON is assembled from typed documents and versions; Go does not validate the stored JSON shape or its regex bounds"),
	"asks.asks_handed_back_reply_approval":                                            rowInvariant,
	"asks.asks_kind_check":                                                            onlySQL("the question and approval writers each choose their own kind literal"),
	"asks.asks_one_owner":                                                             rowInvariant,
	"asks.asks_options_array":                                                         onlySQL("the Go writer marshals a list; it does not validate that the result is a JSON array"),
	"asks.asks_resolution_state_check":                                                rowInvariant,
	"ask_rewrites.ask_rewrites_finished":                                              rowInvariant,
	"ask_blocks.ask_blocks_check":                                                     rowInvariant,
	"backlink_count_epochs.backlink_count_epochs_id_check":                            singleton,
	"block_grammar_owed.block_grammar_owed_kind_check":                                onlySQL("migrations seed this queue; Go drains it but does not choose its stored kinds"),
	"broker_revocations.broker_revocations_check":                                     rowInvariant,
	"broker_revocations.broker_revocations_email_check":                               canonicalText,
	"broker_revocations.broker_revocations_issuer_check":                              canonicalText,
	"broker_revocations.broker_revocations_subject_check":                             canonicalText,
	"check_result_retractions.check_result_retractions_reason_check":                  canonicalText,
	"check_run_verdicts.check_run_verdicts_conclusion_check":                          onlySQL("CheckPublisher.Publish requires success or failure inline; no standalone Go predicate checks the stored conclusion"),
	"check_state_serials.check_state_serials_serial_check":                            numericInvariant,
	"check_state_sets.check_state_sets_head_sha_check":                                onlySQL("the check states settler stores the head of a pull_request_heads or pull_request_former_heads row it read (subjectsOf, upsertCheckStateSet); no Go predicate checks the stored commit"),
	"check_states.check_states_check_block_id_check":                                  canonicalText,
	"check_states.check_states_head_sha_check":                                        onlySQL("the check states settler stores the head of a pull_request_heads or pull_request_former_heads row it read (subjectsOf, upsertCheckState); no Go predicate checks the stored commit"),
	"check_states_owed.check_states_owed_failures_check":                              numericInvariant,
	"ci_check_map_heads.ci_check_map_heads_retired_together":                          rowInvariant,
	"ci_check_maps.ci_check_maps_status_creator_together":                             rowInvariant,
	"ci_check_runs.ci_check_runs_whole":                                               rowInvariant,
	"ci_check_suites.ci_check_suites_whole":                                           rowInvariant,
	"ci_commit_statuses.ci_commit_statuses_held_status":                               rowInvariant,
	"ci_loss_recovery.ci_loss_recovery_check":                                         rowInvariant,
	"ci_reconcile_passes.ci_reconcile_passes_ended_with_an_outcome":                   rowInvariant,
	"ci_workflow_runs.ci_workflow_runs_whole":                                         rowInvariant,
	"comment_blocks.comment_blocks_check":                                             rowInvariant,
	"comment_fallback_copies.comment_fallback_copies_check":                           rowInvariant,
	"comment_list_marks.comment_list_marks_one_owner":                                 rowInvariant,
	"comment_thread_follows.comment_thread_follows_session_id_check":                  canonicalText,
	"comment_watermarks.comment_watermarks_one_owner":                                 rowInvariant,
	"comments.comments_one_owner":                                                     rowInvariant,
	"comments.comments_turn_requires_ask":                                             rowInvariant,
	"comments.comments_turn_value":                                                    onlySQL("writers choose the turn literal from the author; no Go set for the persisted turn"),
	"core_outage_effects.core_outage_effects_effect_check":                            onlySQL("api.postLegionOutage refuses a nonpositive effect inline before it writes; no standalone Go predicate checks the stored value"),
	"core_outage_effects.core_outage_effects_operation_check":                         onlySQL("api.postLegionOutage's switch accepts only the actions join and end and writes the action as the operation; no Go set names the two"),
	"core_outage_items.core_outage_items_item_check":                                  onlySQL("api.postLegionOutage refuses a nonpositive item inline before it writes; no standalone Go predicate checks the stored value"),
	"definitions.definitions_one_subject":                                             rowInvariant,
	"delivery_owed_envelopes.delivery_owed_envelopes_delivery_guid_check":             canonicalText,
	"delivery_pull_requests.delivery_pull_requests_attribution_inputs":                onlySQL("all four attribution inputs are present together or all absent; ANY counts null columns, not enum values"),
	"delivery_session_groups.delivery_session_groups_name_check":                      canonicalText,
	"delivery_settings.delivery_settings_production_job_names_check":                  onlySQL("settings normalize names and supply a default; no Go validator checks cardinality and NULL elements of the stored array together"),
	"delivery_settings.delivery_settings_singleton_check":                             singleton,
	"deploys.deploys_source_check":                                                    onlySQL("the route and delivery run paths insert different SQL literals"),
	"doc_conditional_edit_queue.doc_conditional_edit_queue_queued_check":              numericInvariant,
	"document_edit_notices.document_edit_notices_named_when_due":                      rowInvariant,
	"document_search_backfill.document_search_backfill_singleton_check":               singleton,
	"embeddings.embeddings_kind_check":                                                onlySQL("no Go list holds all nine kinds; embedqueue's windowCoverageKinds covers four"),
	"embeddings_project_key_backfill.embeddings_project_key_backfill_singleton_check": singleton,
	"embeddings_rate_limit.embeddings_rate_limit_id_check":                            singleton,
	"embeddings_write_counts.embeddings_write_counts_class_check":                     onlySQL("the write counts' trigger function writes the class literals; Go folds and sums the stored classes, and the fold's group budget is tied to this check by TestAFoldPastManySingleRowGroupsStillFolds"),
	"embeddings_write_counts.embeddings_write_counts_n_check":                         numericInvariant,
	"event_horizon.event_horizon_id_check":                                            singleton,
	"events.events_one_owner":                                                         rowInvariant,
	"file_text.file_text_state_check":                                                 onlySQL("the trigger and the claim write and read pending in SQL, and store.FileTextColumns answers text or not_text as literals; no Go set governs the stored states"),
	"file_text.file_text_text_in_state_text":                                          rowInvariant,
	"github_connections.github_connections_check":                                     rowInvariant,
	"github_connections.github_connections_check2":                                    rowInvariant,
	"github_connections.github_connections_connection_generation_check":               numericInvariant,
	"github_connections.github_connections_token_generation_check":                    numericInvariant,
	"github_read_attempts.github_read_attempts_cause_when_failed":                     rowInvariant,
	"github_repository_generations.github_repository_generations_generation_check":    numericInvariant,
	"github_snippet_files.github_snippet_files_charge_check":                          onlySQL("GitHubSnippets.Publish charges each kept file the lengths of its repository, commit, path and content plus GitHubSnippetEntryBytes, positive by construction; no Go predicate rechecks the stored charge"),
	"going_events.going_events_sequence_check":                                        numericInvariant,
	"going_plan_landings.going_plan_landings_call_check":                              numericInvariant,
	"going_plan_landings.going_plan_landings_step_check":                              numericInvariant,
	"going_plan_rows.going_plan_rows_row_check":                                       numericInvariant,
	"going_plans.going_plans_approver_check":                                          rowInvariant,
	"going_plans.going_plans_plan_check":                                              numericInvariant,
	"going_plans.going_plans_step_check":                                              numericInvariant,
	"going_request_posts.going_request_posts_one_post":                                rowInvariant,
	"going_run_events.going_run_events_sequence_check":                                numericInvariant,
	"going_run_grants.going_run_grants_kind_check":                                    onlySQL("the server selects a private grant kind for each supported identity; the storage package has no separate Go set"),
	"handoffs.handoffs_check_states_serial_check":                                     numericInvariant,
	"handoffs.handoffs_step_session_check":                                            canonicalText,
	"handoffs.handoffs_version_check":                                                 numericInvariant,
	"issue_components.issue_components_check":                                         rowInvariant,
	"issue_components.issue_components_mode_check":                                    onlySQL("the component write paths use SQL mode literals rather than a Go enum"),
	"issue_links.issue_links_check":                                                   rowInvariant,
	"issue_links.issue_links_kind_check":                                              onlySQL("replaceBlockers writes the SQL literal blocked_by, not a Go enum"),
	"issue_role_holders.issue_role_holders_session_check":                             canonicalText,
	"issue_role_session_holders.issue_role_session_holders_session_check":             canonicalText,
	"issue_resolved_fill.issue_resolved_fill_singleton_check":                         singleton,
	"issue_sessions_fill.issue_sessions_fill_singleton_check":                         singleton,
	"issues.issues_claim_complete":                                                    rowInvariant,
	"issues.issues_task_progress_complete":                                            rowInvariant,
	"item_person_mentions.item_person_mentions_check":                                 rowInvariant,
	"key_fill_control.key_fill_control_singleton_check":                               singleton,
	"legion_event_cursors.legion_event_cursors_check":                                 rowInvariant,
	"legion_reads.legion_reads_bytes_check":                                           numericInvariant,
	"legion_reads.legion_reads_check":                                                 rowInvariant,
	"machine_login_revocations.machine_login_revocations_email_check":                 canonicalText,
	"meaning_vectors_fill.meaning_vectors_fill_backup_ref_check":                      canonicalText,
	"meaning_vectors_fill.meaning_vectors_fill_check":                                 rowInvariant,
	"meaning_vectors_fill.meaning_vectors_fill_singleton_check":                       singleton,
	"merge_bot_runner_event_failures.merge_bot_runner_event_failures_count":           numericInvariant,
	"merge_bot_runner_event_positions.merge_bot_runner_event_positions_sequence":      numericInvariant,
	"merge_bot_runner_events_parked.merge_bot_runner_events_parked_deliveries":        numericInvariant,
	"merge_bot_runner_events_parked.merge_bot_runner_events_parked_sequence":          numericInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check":                         rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check1":                        rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check2":                        rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check":                       rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check1":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check2":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check3":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check4":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check5":                      rowInvariant,
	"merge_window_decisions.merge_window_decisions_verdict_check":                     onlySQL("mergewindow writes the verdict from its unexported journal constants held, free and unread; no exported Go set holds them"),
	"merge_window_events.merge_window_events_kind_check":                              canonicalText,
	"merge_window_events.merge_window_events_number_check":                            numericInvariant,
	"merge_window_events.merge_window_events_source_check":                            onlySQL("delivery writes github and the window's journal of Dispatch's changes writes dispatch, each as a string literal"),
	"merge_window_events.merge_window_events_verdict_check":                           onlySQL("mergewindow writes the verdict from its unexported journal constants, or '' for a row that names no judged pull request"),
	"merge_window_label_writes.merge_window_label_writes_action_check":                onlySQL("mergewindow writes the action as the string literals add and remove (labelWrite.action); no exported Go set holds them"),
	"merge_window_label_writes.merge_window_label_writes_number_check":                numericInvariant,
	"merge_window_label_writes.merge_window_label_writes_outcome_check":               onlySQL("mergewindow writes the outcome from its unexported constants written, absent and failed"),
	"merge_window_stack_lending.merge_window_stack_lending_check":                     rowInvariant,
	"merge_window_stack_lending.merge_window_stack_lending_check1":                    rowInvariant,
	"merge_window_stack_lending.merge_window_stack_lending_check2":                    onlySQL("mergewindow's stackLending skips a stack with no number or no trunk inline; no standalone Go predicate checks the stored stack"),
	"merge_window_verdicts.merge_window_verdicts_conclusion_check":                    onlySQL("mergewindow assigns the conclusion as the string literals success and failure inline; no Go set or constants hold them"),
	"message_blocks.message_blocks_check":                                             rowInvariant,
	"message_deliveries.message_deliveries_accepted_check":                            rowInvariant,
	"messages.messages_issue_or_target":                                               rowInvariant,
	"near_copy_checks.near_copy_checks_check":                                         rowInvariant,
	"near_copy_checks.near_copy_checks_check1":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_check2":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_check3":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_read_ms_check":                                 numericInvariant,
	"new_issue_settings.new_issue_settings_singleton_check":                           singleton,
	"outbox_kept_expiry_cursor.outbox_kept_expiry_cursor_id_check":                    singleton,
	"outbox_role_copy_expiries.outbox_role_copy_expiries_check":                       rowInvariant,
	"outbox_role_copy_expiries.outbox_role_copy_expiries_keep_attempt_check":          numericInvariant,
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_check":               rowInvariant,
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_keeps_check":         numericInvariant,
	"owner_lock_legacy_mark.owner_lock_legacy_mark_singleton_check":                   singleton,
	"parent_status_fix.parent_status_fix_id_check":                                    singleton,
	"parent_status_fix.parent_status_fix_moved_check":                                 numericInvariant,
	"parent_status_fix.parent_status_fix_unlinked_check":                              numericInvariant,
	"people.people_check":                                                             rowInvariant,
	"people.people_email_check":                                                       canonicalText,
	"post_body_history.post_body_history_one_owner":                                   rowInvariant,
	"priority_members.priority_members_check":                                         rowInvariant,
	"priority_members_fields_fill.priority_members_fields_fill_singleton_check":       singleton,
	"priority_members_fill.priority_members_fill_singleton_check":                     singleton,
	"priority_members_order_fill.priority_members_order_fill_singleton_check":         singleton,
	"project_access.project_access_principal_check":                                   canonicalText,
	"project_controllers.project_controllers_publication_revision_check":              numericInvariant,
	"project_controllers.project_controllers_session_check":                           canonicalText,
	"project_privacy_acks.project_privacy_acks_held_check":                            onlySQL("the acknowledgement handler checks the two hold values inline; no standalone Go validator governs the stored column"),
	"project_privacy_preparations.project_privacy_preparations_revision_check":        numericInvariant,
	"project_privacy_preparations.project_privacy_preparations_state_check":           onlySQL("stored preparation states include cancelled and committed; the API exposes a different set of states"),
	"projects.projects_default_assignee_check":                                        canonicalText,
	"projects.projects_default_repo_check":                                            canonicalText,
	"projects.projects_owner_check":                                                   canonicalText,
	"pull_request_closes.pull_request_closes_check":                                   rowInvariant,
	"pull_request_closes.pull_request_closes_check1":                                  rowInvariant,
	"pull_request_closes.pull_request_closes_check2":                                  rowInvariant,
	"pull_request_reads_owed.pull_request_reads_owed_reason_check":                    onlySQL("the reconciliation statements write their own reason literals"),
	"pull_request_reviews.pull_request_reviews_state_check":                           onlySQL("the intake maps GitHub review events and states; it has no separate Go closed set for the stored states"),
	"push_subscriptions.push_subscriptions_device_label_check":                        onlySQL("api.postPushSubscription refuses a label past contracts.PushDeviceLabelMaxRunes characters inline before it writes; no standalone Go predicate checks the stored length"),
	"question_owner_revisions.question_owner_revisions_one_owner":                     rowInvariant,
	"refs_decisions_forms_owed.refs_decisions_forms_owed_kind_check":                  sourceQueueKinds,
	"refs_decisions_forms_seed_owed.refs_decisions_forms_seed_owed_kind_check":        onlySQL("the seed migration supplies the kinds. Go drains the queue"),
	"refs_forms_owed.refs_forms_owed_kind_check":                                      sourceQueueKinds,
	"refs_grammar_owed.refs_grammar_owed_kind_check":                                  sourceQueueKinds,
	"refs_one_source_owed.refs_one_source_owed_kind_check":                            sourceQueueKinds,
	"refs_one_source_seed_cursor.refs_one_source_seed_cursor_kind_check":              onlySQL("its migration writes the four rows. Go reads and moves them (refs.SeedOneSourceBatch)"),
	"refs_one_source_seed_owed.refs_one_source_seed_owed_kind_check":                  onlySQL("the forms duty's seed (refs.SeedOneSourceBatch) supplies the kinds. Go drains the queue"),
	"refs_result_forms_owed.refs_result_forms_owed_kind_check":                        sourceQueueKinds,
	"refs_store_forms_owed.refs_store_forms_owed_kind_check":                          sourceQueueKinds,
	"related_checks.related_checks_check":                                             rowInvariant,
	"related_checks.related_checks_check1":                                            rowInvariant,
	"related_checks.related_checks_check2":                                            rowInvariant,
	"related_checks.related_checks_check3":                                            rowInvariant,
	"related_checks.related_checks_source_kind_check":                                 onlySQL("relatedSourceKinds filters reads; the check writers supply source kinds as literals"),
	"repo_projects.repo_projects_check":                                               rowInvariant,
	"request_keys.request_keys_attempt_check":                                         numericInvariant,
	"request_keys.request_keys_check":                                                 rowInvariant,
	"request_keys.request_keys_check1":                                                rowInvariant,
	"route_roster.route_roster_id_check":                                              singleton,
	"route_roster_session_projects.route_roster_session_projects_id_check":            singleton,
	"search_builtin_ranking.search_builtin_ranking_singleton_check":                   singleton,
	"search_coverage_filled.search_coverage_filled_id_check":                          singleton,
	"search_items_bm25_terms.search_items_bm25_terms_elements":                        rowInvariant,
	"search_items_bm25_terms_fill.search_items_bm25_terms_fill_singleton_check":       singleton,
	"search_items_fill.search_items_fill_singleton_check":                             singleton,
	"search_items_queue.search_items_queue_kind_check":                                onlySQL("search item triggers write the queue; Go reads and drains it"),
	"search_opened_hits.search_opened_hits_rank_check":                                numericInvariant,
	"search_records.search_records_check":                                             rowInvariant,
	"search_records.search_records_check1":                                            rowInvariant,
	"search_term_queue.search_term_queue_kind_check":                                  onlySQL("search term triggers write the queue; Go reads and drains it"),
	"search_text_versions_fill.search_text_versions_fill_id_check":                    singleton,
	"search_text_versions_spec.search_text_versions_spec_spec_vector_check":           onlySQL("the keyword fill's statement (textversions/specvectors.go) decides row or version in SQL; no Go value is stored"),
	"session_history_complete.session_history_complete_singleton_check":               singleton,
	"session_owners.session_owners_login_check":                                       canonicalText,
	"session_owners.session_owners_session_id_check":                                  canonicalText,
	"session_projects.session_projects_project_key_check":                             canonicalText,
	"session_projects.session_projects_session_id_check":                              canonicalText,
	"session_reached_projects.session_reached_projects_project_key_check":             canonicalText,
	"session_reached_projects.session_reached_projects_session_id_check":              canonicalText,
	"session_titles.session_titles_title_check":                                       canonicalText,
	"session_titles_backfill.session_titles_backfill_singleton_check":                 singleton,
	"spec_check_run_reads.spec_check_run_reads_attempt_check":                         numericInvariant,
	"spec_check_run_reads.spec_check_run_reads_head_sha_check":                        onlySQL("specresults.claimRead writes the head commit its caller gives, and neither a refused read nor a recorded read with no rows checks it; its caller, delivery's CI-results reader, passes the commit GitHub names for the run, and no Go code checks it against the pattern, so no Go code decides the stored commit"),
	"spec_check_run_reads.spec_check_run_reads_reason":                                onlySQL("the check pairs the outcome with the code, the reason and the result count, and holds the code to ^[A-Z][A-Z0-9_]*$ and the reason to non-empty text; specresults.RefuseRead writes the code and the words its caller gives, and no Go code applies the code pattern"),
	"spec_check_run_reads.spec_check_run_reads_repository_check":                      canonicalText,
	"spec_check_run_reads.spec_check_run_reads_results_check":                         numericInvariant,
	"spec_check_run_reads.spec_check_run_reads_run_id_check":                          numericInvariant,
	"suggestion_outcome_cursor.suggestion_outcome_cursor_singleton_check":             singleton,
	"text_trees_legacy.text_trees_legacy_versions":                                    onlySQL("migration 20261221081300 bounds the legacy partition's versions so its attach for those versions reads no row; Go stores every tree through the partitioned parent, whose partitions route each version"),
	"user_threads.user_threads_kind_check":                                            onlySQL("user_threads_record and the triggers that call it choose the stored kind"),
	"word_questions.word_questions_event":                                             rowInvariant,
	"word_questions.word_questions_verdict":                                           rowInvariant,
	"word_questions.word_questions_verdict_check":                                     onlySQL("RecordDefineUse writes asks_word_meaning as a SQL literal; the other verdicts are reserved for event classification, and no Go constants or predicate govern the verdict set"),
	"word_records_cursor.word_records_cursor_singleton_check":                         singleton,
	"workflow_run_launches.workflow_run_launches_launch_check":                        numericInvariant,
	"workflow_run_launches.workflow_run_launches_place_check":                         numericInvariant,
	"workflow_run_launches.workflow_run_launches_session_check":                       canonicalText,
	"workflow_run_launches.workflow_run_launches_start_no_check":                      numericInvariant,
	"workflow_run_launch_seals.workflow_run_launch_seals_launch_check":                numericInvariant,
	"workflow_run_reports.workflow_run_reports_check":                                 rowInvariant,
	"workflow_run_reports.workflow_run_reports_rating_pair":                           rowInvariant,
	"workflow_run_reports.workflow_run_reports_state_check":                           words("report.Receipt.Status's enum", enumWords[report.Receipt]("Status"), false),
	"write_suggestions.write_suggestions_check":                                       rowInvariant,
	"write_suggestions.write_suggestions_check1":                                      rowInvariant,
	"write_suggestions.write_suggestions_check2":                                      rowInvariant,
	"write_suggestions.write_suggestions_outcome_check":                               onlySQL("the outcome sweeper's SQL derives and writes the outcomes, not a Go enum"),
	"write_suggestions.write_suggestions_role_check":                                  onlySQL("the check admits related, decision and other_project; persistSuggestions writes related and other_project as literals. decision remains for rows from releases before 20261111212235_write_suggestions_other_project"),
	"write_suggestions.write_suggestions_source_kind_check":                           onlySQL("persistSuggestions writes rows only for the issue and ask callers; no Go enum decides the stored kinds"),
>>>>>>> origin/legion/i19-e812

	"merge_window_file_bootstrap_budget.merge_window_file_bootstrap_budget_singleton_check": singleton,
}

var (
	rowInvariant     = onlySQL("the check relates fields of the stored row; no Go predicate rechecks that relation")
	canonicalText    = onlySQL("the check rejects noncanonical or empty stored text; no Go predicate checks the same storage rule")
	numericInvariant = onlySQL("the check bounds an internal count, sequence or identifier; no matching Go bound governs the stored value")
	singleton        = onlySQL("the schema restricts the primary key to one value to keep a single state row")
	sourceQueueKinds = onlySQL("migrations and their triggers supply the kinds. Go drains the queue")
)

func onlySQL(reason string) checkClass {
	return checkClass{kind: unmirrored, reason: reason}
}

func reserving(class checkClass, reason string, values ...string) checkClass {
	class.reserved = values
	class.reservedReason = reason
	return class
}

func changeWords(goCode string, values *[]string) checkClass {
	return reserving(words(goCode, goWords(values), false),
		"migration 20261117100001 reserves these kinds for a writer that does not yet exist",
		"eval_readings", "eval_versions", "eval_days")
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

func testedBy(goCode string, rows func() []storetest.CheckRow) checkClass {
	return checkClass{kind: predicate, reason: goCode, rows: rows}
}

func testedIn(goCode, test string) checkClass {
	return checkClass{kind: predicate, reason: goCode, internalTest: test}
}

func words(goCode string, values func() []string, allowsNull bool) checkClass {
	return checkClass{kind: enumeration, reason: goCode, values: values, allowsNull: allowsNull}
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

func TestEveryCheckConstraintHasAKind(t *testing.T) {
	t.Parallel()
	checks := readChecks(t, store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest()))
	counts := make(map[checkKind]int)
	for _, id := range slices.Sorted(maps.Keys(checks)) {
		class, ok := checkKinds[id]
		if !ok {
			t.Errorf("%s has no kind", id)
			continue
		}
		switch class.kind {
		case enumeration:
			if class.values == nil {
				t.Errorf("%s names no Go set", id)
			}
		case predicate:
			if (class.rows == nil) == (class.internalTest == "") {
				t.Errorf("%s must supply rows or name one internal test", id)
			}
			if class.rows != nil && len(class.rows()) == 0 {
				t.Errorf("%s has no predicate rows", id)
			}
		case unmirrored:
		default:
			t.Errorf("%s has invalid kind %q", id, class.kind)
		}
		counts[class.kind]++
		if class.reason == "" {
			t.Errorf("%s has no reason", id)
		}
		if len(class.reserved) != 0 && class.reservedReason == "" {
			t.Errorf("%s has reserved values without a reason", id)
		}
		if class.unmirroredClause != "" && class.clauseReason == "" {
			t.Errorf("%s has an unmirrored clause without a reason", id)
		}
		if class.listed != "" && class.listedReason == "" {
			t.Errorf("%s lists a case without a reason", id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(checkKinds)) {
		if _, ok := checks[id]; !ok {
			t.Errorf("%s is classified but absent from the migrated schema", id)
		}
	}
	t.Logf("check constraints: %d", len(checks))
	for _, kind := range []checkKind{enumeration, predicate, unmirrored} {
		t.Logf("%s: %d", kind, counts[kind])
	}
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
