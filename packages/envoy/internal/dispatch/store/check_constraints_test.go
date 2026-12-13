package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/evaladapter"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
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
	// Enumerations name the set that governs the stored column, not a reader's similarly named set.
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
	"ci_reconcile_passes.ci_reconcile_passes_outcome_check":        words("cireconcile.PassOutcomes", goWords(&cireconcile.PassOutcomes), true),
	"comment_deliveries.comment_deliveries_state_check":            words("model.DeliveryStates", goWords(&model.DeliveryStates), false),
	"delivery_changes.delivery_changes_kind_check":                 words("delivery.ChangeKinds", goWords(&delivery.ChangeKinds), false),
	"delivery_changes_pending.delivery_changes_pending_kind_check": words("delivery.PendingChangeKinds", goWords(&delivery.PendingChangeKinds), false),
	"delivery_run_jobs.delivery_run_jobs_conclusion_check":         words("delivery.DeliveryJobConclusions", goWords(&delivery.DeliveryJobConclusions), true),
	"delivery_runs.delivery_runs_conclusion_check":                 words("delivery.DeliveryRunConclusions", goWords(&delivery.DeliveryRunConclusions), true),
	"delivery_runs.delivery_runs_kind_check":                       words("delivery.DeliveryRunKinds", goWords(&delivery.DeliveryRunKinds), false),
	"design_gates.design_gates_step_check":                         reserving(words("model.GatedStepsKnown", goWords(&model.GatedStepsKnown), false), "The decisions step leaves retired design_gates rows in place. This build's reads ignore them.", "decisions"), // kept for one release: check-narrowings
	"embedding_window_states.embedding_window_states_kind_check":   words("embedqueue.WindowCoverageKinds", embedqueue.WindowCoverageKinds, false),
	"eval_series.eval_series_agg_check": words("evals' aggregation constants used by validateRegistration and aggStatistics", func() []string {
		return []string{evals.AggSum, evals.AggRatio, evals.AggQuantile, evals.AggMax, evals.AggLast, evals.AggWeightedMean}
	}, false),
	"eval_series.eval_series_role_check": words("evals' series role constants used by validateRegistration", func() []string {
		return []string{evals.RoleHeadline, evals.RoleControl}
	}, false),
	"eval_versions.eval_versions_direction_check": words("evals' direction constants; insertDefinition stores an unset direction as NULL", func() []string {
		return []string{evals.DirectionHigherBetter, evals.DirectionLowerBetter}
	}, true),
	"eval_versions.eval_versions_kind_check": words("evals.Kinds", goWords(&evals.Kinds), false),
	"eval_versions.eval_versions_state_check": words("evals' state constants used by validateRegistration", func() []string {
		return []string{evals.StateActive, evals.StateStopped, evals.StateReplaced}
	}, false),
	"eval_versions.eval_versions_written_via_check": reserving(
		words("evals' version writer constants", func() []string {
			return []string{evals.ViaSeed, evals.ViaRegister, evals.ViaReading}
		}, false),
		"Migration 20261117100005 admits settings, but no version writer uses it.", "settings"),
	"github_read_attempts.github_read_attempts_read_check":                     words("githubreads.Reads", func() []string { return stringsOf(githubreads.Reads()) }, false),
	"issue_filings.issue_filings_class_check":                                  words("metrics.FilingClasses", metrics.FilingClasses, false),
	"kept_delivery_expiries.kept_delivery_expiries_post_kind_check":            words("bus.ValidDispatchPost's kinds, listenerwire.DispatchPostComment and DispatchPostMessage", func() []string { return []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} }, false),
	"legion_reads.legion_reads_kind_check":                                     words("legion.ReadKinds", goWords(&legion.ReadKinds), false),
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

	// Predicate probes use the same Go decision as the writer. Private decisions stay in-package.
	"check_results.check_results_check":                    testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_commit_sha_check":         testedIn("api.resultCommitSHA", "api.TestTheCheckRowsAgreeWithResultCommitSHA"),
	"check_results.check_results_excluded_check":           testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_failed_check":             testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_skipped_check":            testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"check_results.check_results_verdict_check":            testedIn("api.checkResultInput.refusal", "api.TestTheCheckRowsAgreeWithCheckResultInput"),
	"comment_deliveries.comment_deliveries_delivery_check": testedIn("api.validDelivery", "api.TestTheCheckRowsAgreeWithValidDelivery"),
	"comment_mentions.comment_mentions_delivery_check":     testedIn("api.validDelivery", "api.TestTheCheckRowsAgreeWithValidDelivery"),
	"deploys.deploys_commit_sha_check":                     testedIn("api.resultCommitSHA", "api.TestTheCheckRowsAgreeWithResultCommitSHA"),
	"deploys.deploys_program_check":                        testedIn("api.deployProgram", "api.TestTheCheckRowsAgreeWithDeployProgram"),
	"deploys.deploys_config_fingerprint_check":             testedIn("api.validDeployFingerprint", "api.TestTheCheckRowsAgreeWithDeployInput"),
	"deploys.deploys_generation_check":                     testedIn("api.validDeployGeneration", "api.TestTheCheckRowsAgreeWithDeployInput"),
	"deploys.deploys_image_digest_check":                   testedIn("api.deployImageDigest", "api.TestTheCheckRowsAgreeWithDeployInput"),
	"eval_readings.eval_readings_value_or_reason": {
		kind: predicate, reason: "evals.parseRow checks that a reading has a value or a reason", internalTest: "store_test.TestTheEvalChecksAgreeWithRegistryWrites",
		listed:       "a NULL value with a nonempty whitespace-only reason",
		listedReason: "parseRow trims the reason before checking it, while the stored CHECK rejects only the empty string",
	},
	"eval_series.eval_series_min_n_check": testedIn("evals.Store.validateRegistration checks min_n before Register writes it", "store_test.TestTheEvalChecksAgreeWithRegistryWrites"),
	"eval_series.eval_series_series_check": {
		kind: predicate, reason: "evals.validSeriesName and keyTooLong validate a series before Register writes it", internalTest: "store_test.TestTheEvalChecksAgreeWithRegistryWrites",
		listed:       "a nonempty series containing whitespace, a control character or a dot, or more than 512 bytes",
		listedReason: "Register refuses these ambiguous or oversized keys before writing, while the stored CHECK requires only a nonempty name",
	},
	"eval_versions.eval_versions_slug_check": {
		kind: predicate, reason: "evals.Store.validateRegistration checks slugPattern and keyTooLong before Register writes a slug", internalTest: "store_test.TestTheEvalChecksAgreeWithRegistryWrites",
		listed:       "a slug matching the stored pattern but longer than 512 bytes",
		listedReason: "Register bounds the key's bytes before writing, while the stored CHECK imposes only its character pattern",
	},
	"github_read_attempts.github_read_attempts_cause_fits": testedBy("githubreads.Cause", causeLengthRows),
	"handoffs.handoffs_phase_check":                        testedBy("contracts.HandoffPhasePattern", handoffPhaseRows),
	"issues.issues_priority_check":                         testedIn("api.parseIssuePriority", "api.TestTheCheckRowsAgreeWithParseIssuePriority"),
	"merge_bot_run_causes.merge_bot_run_causes_check":      testedIn("mergebot.Bot.recordCause names members only for leaves or splits", "mergebot.TestRunCauseKeepsVerdictMembersTestsAndCancellation"),
	"message_deliveries.message_deliveries_command_outcome_check": {
		kind: predicate, reason: "model.SessionAnswerCommandOutcome.Terminal, as used by api.answerMessageDelivery",
		rows: commandOutcomeRows, unmirroredClause: "command_outcome/command_outcome_at null pairing and non-null accepted_at for a recorded outcome",
		clauseReason: "answerMessageDelivery allows an omitted outcome, checks acceptance inline, and writes command_outcome_at with now(); no Go predicate checks stored timestamp coherence",
	},
	"message_deliveries.message_deliveries_delivery_check":     testedIn("api.validDelivery", "api.TestTheCheckRowsAgreeWithValidDelivery"),
	"message_deliveries.message_deliveries_urgency_check":      testedIn("api.validMessageUrgency", "api.TestTheCheckRowsAgreeWithValidMessageUrgency"),
	"projects.projects_key_check":                              testedBy("contracts.ProjectKeyPattern", projectKeyRows),
	"spec_check_results.spec_check_results_commit_sha_check":   testedIn("api.resultCommitSHA", "api.TestTheCheckRowsAgreeWithResultCommitSHA"),
	"spec_check_results.spec_check_results_attempt_check":      testedBy("oauthwire.ParseCIRun", ciRunNumberRows("attempt")),
	"spec_check_results.spec_check_results_check_run_id_check": testedBy("oauthwire.ParseCIRun", ciRunNumberRows("check_run_id")),
	"spec_check_results.spec_check_results_run_id_check":       testedBy("oauthwire.ParseCIRun", ciRunNumberRows("run_id")),
	"spec_check_results.spec_check_results_verdict_check":      testedIn("api.validSpecCheckResultInput", "api.TestTheCheckRowsAgreeWithValidSpecCheckResultInput"),
	"access_groups.access_groups_name_check":                   testedBy("access.ValidGroupName", groupNameRows),
	"check_results.check_results_role_check": {
		kind: predicate, reason: "resultRoleOf reads the holder's role, which legionclaim.IsRole decides",
		rows: resultRoleRows, unmirroredClause: "role = ''",
		clauseReason: "resultRoleOf produces an empty role inline when it cannot take a session's held role",
	},
	"issue_role_holders.issue_role_holders_role_check":                 testedBy("legionclaim.IsRole", issueRoleRows),
	"issue_role_session_holders.issue_role_session_holders_role_check": testedBy("legionclaim.IsRole", issueRoleRows),
	"projects.projects_slack_channels_check": {
		kind: predicate, reason: "access.slackChannel for each element and MaxSlackChannels for the count", internalTest: "access.TestTheCheckRowsAgreeWithSlackChannel",
		listed:       "one element that holds a comma, such as C12345678,G87654321, which the comma-joined match admits and slackChannel refuses",
		listedReason: "access.SetSlackChannels refuses such an element with slackChannel before any write, so no stored row holds one",
	},

	// Database invariants are grouped by the reason they have no Go mirror.
	"embedder_active.embedder_active_one_check":                                       singleton,
	"access_group_members.access_group_members_person_check":                          canonicalText,
	"access_groups.access_groups_owner_check":                                         canonicalText,
	"agent_tokens.agent_tokens_projects_check":                                        onlySQL("the mint route does not write this legacy project list or apply its cardinality limit"),
	"artifact_deletions.artifact_deletions_deleted_together":                          rowInvariant,
	"artifact_reviews.artifact_reviews_carries_version_check":                         numericInvariant,
	"artifact_reviews.artifact_reviews_content_sha256_hex":                            onlySQL("the database's review trigger and hash function produce the digest; no Go writer validates the stored grammar"),
	"artifact_reviews.artifact_reviews_content_sha256_source_check":                   onlySQL("database triggers set review digest provenance during insert or backfill; Go reads it but does not validate the pairing"),
	"artifact_reviews.artifact_reviews_event_seq_positive":                            numericInvariant,
	"artifact_reviews.artifact_reviews_state_check":                                   onlySQL("the review routes map answers to state literals and give those to QueueReview; they have no state enum or validator"),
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
	"block_grammar_owed.block_grammar_owed_kind_check":                                onlySQL("migrations seed this queue; Go drains it but does not choose its stored kinds"),
	"broker_revocations.broker_revocations_check":                                     rowInvariant,
	"broker_revocations.broker_revocations_email_check":                               canonicalText,
	"broker_revocations.broker_revocations_issuer_check":                              canonicalText,
	"broker_revocations.broker_revocations_subject_check":                             canonicalText,
	"check_result_retractions.check_result_retractions_reason_check":                  canonicalText,
	"ci_reconcile_passes.ci_reconcile_passes_ended_with_an_outcome":                   rowInvariant,
	"comment_blocks.comment_blocks_check":                                             rowInvariant,
	"comment_fallback_copies.comment_fallback_copies_check":                           rowInvariant,
	"comment_thread_follows.comment_thread_follows_session_id_check":                  canonicalText,
	"comment_watermarks.comment_watermarks_one_owner":                                 rowInvariant,
	"comments.comments_one_owner":                                                     rowInvariant,
	"comments.comments_turn_requires_ask":                                             rowInvariant,
	"comments.comments_turn_value":                                                    onlySQL("writers choose the turn literal from the author; no Go set for the persisted turn"),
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
	"eval_day_owners.eval_day_owners_owner_check":                                     onlySQL("the day-row trigger records generated owner keys and evals.recordOwners parses their repository and delimiters; no Go writer applies this prefix-only check"),
	"eval_days.eval_days_counts_check":                                                onlySQL("the day writers marshal typed count maps; no Go predicate validates the stored JSON object's shape"),
	"eval_days.eval_days_eval_of_project":                                             rowInvariant,
	"eval_days.eval_days_writer_check":                                                onlySQL("evals.Definition.writer and the day writers choose computation or readings; no Go set validates a supplied writer"),
	"eval_days_serving.eval_days_serving_family_check":                                onlySQL("the refresher records the delivery and Legion families it builds; no Go set validates a supplied serving family"),
	"eval_days_settings.eval_days_settings_singleton_check":                           singleton,
	"eval_days_walks.eval_days_walks_family_check":                                    onlySQL("the refresher chooses each walk's family internally; figures remains admitted for a writer absent from this build"),
	"eval_readings.eval_readings_attributes_check":                                    onlySQL("parseRow decodes attributes into a map and normalizes nil to an empty map; no Go predicate validates the stored JSON object's shape"),
	"eval_readings.eval_readings_links_check":                                         onlySQL("parseRow builds a typed link slice; no Go predicate validates the stored JSON array's shape"),
	"eval_rebuild_day_figures.eval_rebuild_day_figures_op_check":                      onlySQL("the schema admits u and d for staged day figures, which have no writer in this build"),
	"eval_rebuild_days.eval_rebuild_days_op_check":                                    onlySQL("the rebuild stages changed rows as u and gone rows as d literals; no Go set validates a supplied operation"),
	"eval_rebuild_firsts.eval_rebuild_firsts_family_check":                            onlySQL("the rebuild records first days for its delivery and Legion walks; no Go set validates a supplied first-day family"),
	"eval_rebuild_members.eval_rebuild_members_op_check":                              onlySQL("the rebuild stages counted members as u and gone members as d literals; no Go set validates a supplied operation"),
	"eval_rebuild_range_figures.eval_rebuild_range_figures_op_check":                  onlySQL("the schema admits u and d for staged range figures, which have no writer in this build"),
	"eval_rebuild_reverify.eval_rebuild_reverify_family_check":                        onlySQL("the day and member triggers queue delivery and Legion walks; figures remains admitted for a writer absent from this build"),
	"eval_rebuild_walks.eval_rebuild_walks_family_check":                              onlySQL("the rebuild chooses delivery and Legion walk keys; figures remains admitted for a writer absent from this build"),
	"eval_rebuilds.eval_rebuilds_reason_check":                                        onlySQL("the refresher chooses release, cursor, settings or first through private reason constants; no Go set validates a supplied reason"),
	"eval_rebuilds.eval_rebuilds_state_check":                                         onlySQL("the rebuild's statements write building, flipped and abandoned as SQL literals; no Go enum validates a supplied state"),
	"eval_series.eval_series_links_check":                                             onlySQL("the version writer marshals a typed link slice; no Go predicate validates the stored JSON array's shape"),
	"eval_series.eval_series_version_check":                                           numericInvariant,
	"eval_versions.eval_versions_eval_id_check":                                       rowInvariant,
	"eval_versions.eval_versions_failure_modes_check":                                 onlySQL("the version writer marshals a typed failure-mode slice; no Go predicate validates the stored JSON array's shape"),
	"eval_versions.eval_versions_links_check":                                         onlySQL("the version writer marshals a typed link slice; no Go predicate validates the stored JSON array's shape"),
	"eval_versions.eval_versions_source_check":                                        onlySQL("Register accepts logged alone and the seed selects known computed functions; neither validates the full stored computed-source grammar"),
	"eval_versions.eval_versions_version_check":                                       numericInvariant,
	"event_horizon.event_horizon_id_check":                                            singleton,
	"events.events_one_owner":                                                         rowInvariant,
	"github_read_attempts.github_read_attempts_cause_when_failed":                     rowInvariant,
	"going_events.going_events_sequence_check":                                        numericInvariant,
	"going_request_posts.going_request_posts_one_post":                                rowInvariant,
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
	"merge_group_cancel_calls.merge_group_cancel_calls_check":                         rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check1":                        rowInvariant,
	"merge_group_cancel_calls.merge_group_cancel_calls_check2":                        rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check":                       rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check1":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check2":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check3":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check4":                      rowInvariant,
	"merge_group_cancel_events.merge_group_cancel_events_check5":                      rowInvariant,
	"merge_window_verdicts.merge_window_verdicts_conclusion_check":                    onlySQL("mergewindow assigns the conclusion as the string literals success and failure inline; no Go set or constants hold them"),
	"message_blocks.message_blocks_check":                                             rowInvariant,
	"message_deliveries.message_deliveries_accepted_check":                            rowInvariant,
	"messages.messages_issue_or_target":                                               rowInvariant,
	"near_copy_checks.near_copy_checks_check":                                         rowInvariant,
	"near_copy_checks.near_copy_checks_check1":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_check2":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_check3":                                        rowInvariant,
	"near_copy_checks.near_copy_checks_read_ms_check":                                 numericInvariant,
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

func mergeBotOutcomeKinds() []string {
	return []string{mergebot.OutcomeLanded, mergebot.OutcomeLeftOwnFailure, mergebot.OutcomeLeftOther}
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

func groupNameRows() []storetest.CheckRow {
	return storetest.StringCheckRows("name", access.ValidGroupName, "a", "0", "a.b_c-d9", strings.Repeat("a", 63), strings.Repeat("a", 64), ".a", "-a", "A", "a/b")
}

func projectKeyRows() []storetest.CheckRow {
	return storetest.StringCheckRows("key", regexp.MustCompile(contracts.ProjectKeyPattern).MatchString,
		"A", "A0", "AB", "A012345678", "A0123456789", "0A", "a0", "AA-", "A0\n")
}

func handoffPhaseRows() []storetest.CheckRow {
	return storetest.StringCheckRows("phase", regexp.MustCompile(contracts.HandoffPhasePattern).MatchString,
		"", "a", "a2-b", strings.Repeat("a", 32), strings.Repeat("a", 33), "-a", "1a", "A", "a_b", "a\n")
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

func TestTheEvalChecksAgreeWithRegistryWrites(t *testing.T) {
	t.Parallel()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: db, Events: broker, Settle: time.Hour})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	registry := evals.New(db, evaladapter.Documents(documents, broker), evaladapter.Delivery(delivery.NewAttributor()))
	caller := dispatchwire.ActorRecord{Kind: "user", ID: "alice"}
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('EVAL', 'Evaluation', 'alice')`); err != nil {
		t.Fatal(err)
	}
	registers := func(t *testing.T, change evals.Registration, field string) bool {
		t.Helper()
		change.Project, change.Caller = "EVAL", caller
		_, err := registry.Register(t.Context(), change)
		if err == nil {
			return true
		}
		var refused *evals.Error
		if !errors.As(err, &refused) || refused.Field != field {
			t.Fatalf("register %+v: %v; want a refusal of %s or a successful write", change, err, field)
		}
		return false
	}
	t.Run("slug", func(t *testing.T) {
		var rows []storetest.CheckRow
		for _, test := range []struct {
			value string
			want  bool
		}{
			{"", false}, {"-a", false}, {"A", false}, {"a/b", false},
			{"a", true}, {"0-a", true}, {"a-1", true}, {strings.Repeat("a", 512), true},
			{strings.Repeat("a", 513), false},
		} {
			got := registers(t, evals.Registration{Slug: test.value}, "slug")
			if got != test.want {
				t.Errorf("Register slug %q: accepted=%t, want %t", test.value, got, test.want)
			}
			row := storetest.CheckRow{Name: strconv.Quote(test.value), Values: map[string]any{"slug": test.value}, Go: got}
			if len(test.value) > 512 {
				row.Listed = new(true)
			}
			rows = append(rows, row)
		}
		storetest.HoldCheckRows(t, db, "eval_versions_slug_check", rows)
	})
	t.Run("series", func(t *testing.T) {
		var rows []storetest.CheckRow
		for _, test := range []struct {
			value string
			want  bool
		}{
			{"", false}, {"minutes", true}, {"job:build", true},
			{" ", false}, {"a\tb", false}, {"a\n", false}, {"a.b", false}, {"a\x01b", false},
			{strings.Repeat("s", 512), true}, {strings.Repeat("s", 513), false},
		} {
			got := registers(t, evals.Registration{Slug: "census-series", Series: []evals.SeriesChange{{Series: test.value}}}, "series[0].series")
			if got != test.want {
				t.Errorf("Register series %q: accepted=%t, want %t", test.value, got, test.want)
			}
			row := storetest.CheckRow{Name: strconv.Quote(test.value), Values: map[string]any{"series": test.value}, Go: got}
			if test.value != "" && !test.want {
				row.Listed = new(true)
			}
			rows = append(rows, row)
		}
		storetest.HoldCheckRows(t, db, "eval_series_series_check", rows)
	})
	t.Run("min_n", func(t *testing.T) {
		if _, err := db.Pool.Exec(t.Context(), `
			with definition as (
				insert into eval_versions (eval_id, version, project_key, slug, kind, source, written_via, written_by)
				values ('EVAL/pr-ci', 1, 'EVAL', 'pr-ci', 'ci', $1, 'seed', '{"kind":"user","id":"alice"}')
				returning eval_id
			)
			insert into eval_series (eval_id, series, version, unit, role, is_primary, listed, agg)
			select eval_id, $2, 1, 'minutes', 'headline', false, false, 'quantile' from definition
		`, evals.SourceFoldTiming, registry.SeriesJobs()); err != nil {
			t.Fatal(err)
		}
		var rows []storetest.CheckRow
		for _, test := range []struct {
			name  string
			value *int
			want  bool
		}{
			{"null", nil, true}, {"-1", new(-1), false}, {"0", new(0), true},
			{"1", new(1), true}, {"int32 maximum", new(int(math.MaxInt32)), true},
			{"int64 maximum", new(int(math.MaxInt64)), true},
		} {
			got := registers(t, evals.Registration{Slug: evals.SlugPRCI, Series: []evals.SeriesChange{
				{Series: registry.SeriesJobs(), MinN: evals.Set(test.value)},
			}}, "series[0].min_n")
			if got != test.want {
				t.Errorf("Register min_n %s: accepted=%t, want %t", test.name, got, test.want)
			}
			rows = append(rows, storetest.CheckRow{Name: test.name, Values: map[string]any{"min_n": test.value}, Go: got})
		}
		storetest.HoldCheckRows(t, db, "eval_series_min_n_check", rows)
	})
	t.Run("value_or_reason", func(t *testing.T) {
		var measured time.Time
		if err := db.Pool.QueryRow(t.Context(), `select now()`).Scan(&measured); err != nil {
			t.Fatal(err)
		}
		var rows []storetest.CheckRow
		for _, test := range []struct {
			value  *float64
			reason string
			want   bool
		}{
			{nil, "", false}, {nil, "not measured", true}, {new(0.0), "", true},
			{new(1.0), "measured", true}, {nil, " \t", false},
		} {
			encoded, err := json.Marshal(map[string]any{
				"series": "score", "row_kind": "run", "value": test.value,
				"value_absent_reason": test.reason, "measured_at": measured,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = registry.WriteReadings(t.Context(), evals.Batch{
				Project: "EVAL", Slug: "census-reading", Rows: []json.RawMessage{encoded}, Caller: caller, BuiltBy: "census",
			})
			got := err == nil
			if !got {
				var refused *evals.Error
				if !errors.As(err, &refused) || len(refused.Rows) != 1 || refused.Rows[0].Code != evals.CodeValueOrReason {
					t.Fatalf("WriteReadings %s: %v; want a value-or-reason refusal or a successful write", encoded, err)
				}
			}
			if got != test.want {
				t.Errorf("WriteReadings %s: accepted=%t, want %t", encoded, got, test.want)
			}
			row := storetest.CheckRow{
				Name: string(encoded), Values: map[string]any{"value": test.value, "value_absent_reason": test.reason}, Go: got,
			}
			if test.value == nil && test.reason != "" && strings.TrimSpace(test.reason) == "" {
				row.Listed = new(true)
			}
			rows = append(rows, row)
		}
		storetest.HoldCheckRows(t, db, "eval_readings_value_or_reason", rows)
	})
}
