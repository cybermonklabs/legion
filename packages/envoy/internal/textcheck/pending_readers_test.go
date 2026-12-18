package textcheck

//ci:reads **/*.go !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads Go references and parses request writers, including tests and support (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest, TestEveryRequestStateWriterHasItsHeldReadWakeBehavior, TestEveryMembershipSourceWriterHasItsDerivationRow)
//ci:reads **/*.ts !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads direct and indirect complete-list consumers, test fixtures included (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.tsx !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads JSX consumers and pendingBehaviorExists reads named JSX tests (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.sh !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads shell callers and maintenance SQL; pendingBehaviorExists reads named shell cases (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest, TestEveryMembershipSourceWriterHasItsDerivationRow)
//ci:reads **/*.md !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads documented callers, including historical documents (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.json !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads contract schemas and fixtures (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.jsonl !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads recorded text answers (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.yaml !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads release notes and configuration (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.yml !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads configuration (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.txt !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads adoption and route fixtures (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.har !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads every recorded browser answer (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest)
//ci:reads **/*.sql !**/node_modules/** !**/vendor/** !**/dist/** scanPendingSources reads migration references and request writes (TestEveryPendingReaderHasItsTraversalOrCompleteContractTest, TestEveryRequestStateWriterHasItsHeldReadWakeBehavior, TestEveryMembershipSourceWriterHasItsDerivationRow)

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// This is coverage accounting, not a runtime registry or evidence that a named
// behavior passed. A serving reader needs its complete-answer/traversal test;
// every other match needs its specific non-reader reason. Tests, fixtures,
// generated sources, recordings, comments and documented procedures are read,
// not silently passed over as in scanPackages' production-client-only walk.
// New behavior names deliberately remain requirements until their tests exist.
var pendingReaderContracts = []callerRow{
	{
		files: pendingFiles("packages/envoy/internal/cipher/", `requests/machine_read.go api/handlers_ui_pending.go wire/wire.go api/routes_table.go`),
		tests: []namedTest{
			goTest("packages/envoy/internal/cipher/api", "TestThePendingListAnswersPagesOfAtMostOneHundred"),
			goTest("packages/envoy/internal/cipher/api", "TestThePendingListDefaultsToAtMostOneHundred"),
			goTest("packages/envoy/internal/cipher/api", "TestLegacyPendingCannotSilentlyTruncate"),
			goTest("packages/envoy/internal/cipher/api", "TestExplicitPendingLimitCannotExceedOneHundred"),
			goTest("packages/envoy/internal/cipher/api", "TestExplicitPendingPagesAndLegacyResponseRemainComplete"),
			goTest("packages/envoy/internal/cipher/api", "TestPendingCursorKeepsApproverAndFilters"),
			goTest("packages/envoy/internal/cipher/api", "TestUnmarkedPendingOverflowUsesOnlyTheBoundedProbe"),
			goTest("packages/envoy/internal/cipher/api", "TestExplicitPendingCallsStayWithinTheirBudgets"),
			goTest("packages/envoy/internal/cipher/api", "TestPendingReadsTheGenerationItsBuildReads"),
			goTest("packages/envoy/internal/cipher/api", "TestPendingRefusesWithoutAReadyGeneration"),
			goTest("packages/envoy/internal/cipher/api", "TestPendingUsesTheBoundedPageOnceTheGenerationCommits"),
			goTest("packages/envoy/internal/cipher/requests", "TestTheNewQueriesAnswerWhatTodaysAnswer"),
		},
		why: "reader/producer: complete in-process method, unmarked route complete when its one batch selects fewer than 101 candidates and 409 PENDING_PAGING_REQUIRED otherwise, and bounded explicit response; preserve visibility, state order and string terminal cursor",
	},
	{
		files: []string{"packages/envoy/internal/cipher/approval/page.go"},
		tests: []namedTest{goTest("packages/envoy/internal/cipher/approval", "TestTheApprovalPageKeepsItsExactUnshownCount")},
		why:   "reader: direct complete in-process answer, 251 eligible rows, 100 buttons, current record once and exactly 151 unshown",
	},
	{
		files: []string{"packages/envoy/internal/dispatch/cipher/client.go"},
		tests: []namedTest{
			goTest("packages/envoy/internal/dispatch/cipher", "TestPendingTraversesEveryPageAndFailsTheWholeReadOnPageFailure"),
			goTest("packages/envoy/internal/cipher/api", "TestDispatchClientPendingFollowsEveryContinuation"),
		},
		why: "reader: explicit traversal; old complete answers replace accumulated prefixes; empty terminal cursors stop and later failures fail the whole read",
	},
	{
		files: pendingFiles("packages/envoy/", `internal/dispatch/api/credential_requests.go internal/dispatch/api/route_api_v1_credential-requests+get.go internal/dispatch/api/route_api_v2_credential-requests+get.go internal/dispatch/api/v2_credentials.go internal/dispatch/api/pending_relay_test.go cmd/dispatch/settings_test.go cmd/dispatch/settings_auth_test.go`),
		tests: []namedTest{
			goTest("packages/envoy/cmd/dispatch", "TestPendingCredentialRelayKeepsTheCompleteList"),
			goTest("packages/envoy/internal/dispatch/api", "TestPendingRelaysRecordActualTraversal"),
		},
		why: "reader/contract tests: v1 relays the complete answer and v2 pages over it; both record actual broker traversal on success and failure, and brokerless v1 records zero work beside null",
	},
	{
		files: pendingFiles("scripts/e2e/", `pending-relay-predicate.sh lib/pending-relay-predicate.ts lib/pending-relay-predicate.test.ts`),
		tests: []namedTest{
			tsTest("scripts/e2e/lib/pending-relay-predicate.test.ts", "good_v1"),
			tsTest("scripts/e2e/lib/pending-relay-predicate.test.ts", "legacy_409"),
		},
		why: "not a list reader: the saved predicate reads the two relays' request log lines from a file and calls no route; a 409 line fails, and a 200 line passes only with whole pending_rows, at least one pending_pages and pending_continuation_left=false",
	},
	{
		files: pendingFiles("scripts/e2e/lib/testdata/pending-relay-predicate/", `README.md bad-type.jsonl bad-type.txt captured-cloud.jsonl captured-json.jsonl captured-text.txt cloud-json-payload-good-v1.json cloud-json-payload-legacy-409.jsonl cloud-text-payload-good-v1.json cloud-text-payload-legacy-409.jsonl continuation-left.jsonl continuation-left.txt dismiss.jsonl dismiss.txt field-absent.jsonl field-absent.txt fields-absent.jsonl fields-absent.txt legacy-409.jsonl legacy-409.txt no-pages.jsonl no-pages.txt old-fields.jsonl old-fields.txt pages-wrong.jsonl pages-wrong.txt real-predeploy-text-payload.json refused.jsonl refused.txt rows-one-short.jsonl rows-one-short.txt v2.jsonl v2.txt`),
		why:   "test-only log fixtures: redacted real-handler renderings of one v1 relay request line, lines derived from them and Cloud Logging entries holding them, read by the predicate's cases; nothing here calls a route",
	},
	{
		files: []string{"scripts/e2e/docs/pending-relay-predicate.md"},
		why:   "predicate documentation: names the two relay routes whose request log lines pending-relay-predicate.sh reads, with no list-reading procedure",
	},
	{
		files: pendingFiles("packages/envoy-client/src/", `dispatch-http.ts dispatch-commands/session.ts __tests__/dispatch-inbox.test.ts`),
		tests: []namedTest{tsTest("packages/envoy-client/src/__tests__/dispatch-inbox.test.ts", "a complete relayed list retains all 251 credential requests")},
		why:   "reader: credentialPending and the Inbox side read consume Dispatch's complete relay, including all ids, URLs and brokerless null",
	},
	{
		files: pendingFiles("packages/dispatch/web/src/", `api/client.ts features/credentials/pending.ts features/credentials/pending.test.tsx features/credentials/CredentialRequestsSection.tsx features/credentials/CredentialRequestsSection.test.tsx features/inbox/Inbox.tsx features/inbox/useInboxCount.ts features/settings/SettingsPage.tsx`),
		tests: []namedTest{
			tsTest("packages/dispatch/web/src/features/credentials/pending.test.tsx", "the complete relayed list retains all 251 requests"),
			tsTest("packages/dispatch/web/src/features/credentials/CredentialRequestsSection.test.tsx", "the complete relayed list retains all 251 requests"),
		},
		why: "reader: shared complete-list hook, section, Inbox count hook, Inbox and Settings preserve all ids and URLs, failures and null; the count hook consumes the same complete credential query without slicing",
	},
	{
		files: []string{"packages/dispatch/e2e/fake-broker.ts"},
		tests: []namedTest{tsTest("packages/dispatch/e2e/broker-approval.e2e.ts", "complete pending traversal preserves 251 requests")},
		why:   "producer: explicit pages and unmarked complete answers must match the real broker when the actual Dispatch reader consumes each",
	},
	{
		files: []string{"packages/envoy/scripts/judge-check.sh"},
		tests: []namedTest{{where: "packages/envoy/scripts/judge-check.test.sh", name: "listed finds a request on page three"}},
		why:   "reader: actual listed shell function follows every explicit page before concluding absence",
	},
	{
		files: pendingFiles("docs/site/src/content/docs/broker/guides/", `approve-a-request.md run-locally.md`),
		tests: []namedTest{{where: "packages/envoy/scripts/judge-check.test.sh", name: "the documented pending examples traverse every page and preserve listener refusal"}},
		why:   "documented reader: authorized paging procedure must traverse completely; the listener-token example must still refuse rather than list",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/", `approval/approval.go requests/hide.go requests/machine_state.go requests/responsible.go requests/restricted_approver.go machine/machine.go store/pending_requests.go`),
		why:   "not readers: comments cross-reference the pending list's visibility, responsibility, record kind or ending-state rules; these files do not call its complete-list operation",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/requests/", `approvers_test.go both_credentials_read_test.go broker_moved_test.go caller_gone_test.go edge_audience_test.go expired_listed_test.go groups_project_test.go groups_test.go judge_alone_test.go kept_member_kind_test.go kept_project_test.go list_rows_test.go machine_read_test.go machine_test.go moved_session_test.go person_pod_responsible_test.go pod_project_record_test.go profile_restricted_test.go project_access_test.go project_fact_age_test.go reason_cap_test.go reason_fan_out_test.go requesters_test.go responsible_project_test.go responsible_test.go restricted_approver_test.go signin_off_test.go sweeper_test.go`),
		why:   "test-only readers: regression fixtures query the intentionally complete in-process method or bounded unmarked probe for visibility, state, responsibility, cancellation and ordering; none assembles transport pages or supplies a deployed reader",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/api/", `account_google_test.go account_limit_test.go api_test.go approver_group_test.go bound_ended_test.go dispatch_signin_test.go edge_test.go ended_request_test.go expired_requests_test.go issuers_test.go judge_hold_test.go machine_logins_test.go other_issuer_test.go project_access_unavailable_test.go refusal_record_test.go request_approver_test.go request_owner_test.go request_responsible_test.go restricted_approver_test.go route_bound_stall_test.go route_bounds_test.go`),
		why:   "test-only broker route callers: small pending responses exercise authentication, rate/deadline bounds, visibility, refusal and state; they do not implement page traversal",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/approval/", `approval_test.go project_page_test.go refusal_code_test.go`),
		why:   "test-only approval fixtures: reference the page's complete list while checking project access and page refusals; no independent reader implementation",
	},
	{
		files: []string{"packages/envoy/internal/cipher/e2e/e2e_test.go"},
		why:   "test-only broker flow: queries the pending route while exercising enrollment and decisions on a small corpus; not a complete-list client implementation",
	},
	{
		files: pendingFiles("packages/envoy/cmd/cipherd/", `account_powers_test.go approval_page_test.go edge_test.go google_api_caller_test.go named_issuers_fixture_test.go named_issuers_hang_routes_test.go named_issuers_hang_test.go named_issuers_test.go pod_audiences_test.go signin_off_test.go`),
		why:   "test-only process callers: pending-route powers, issuer acceptance and hang deadlines, approval URL, audience and sign-in-off assertions use small complete answers or refusals, not page assembly",
	},
	{
		files: pendingFiles("packages/envoy/cmd/cipherd/", `pending_process_test.go pending_process_transport_test.go pending_process_groups_test.go`),
		tests: []namedTest{
			goTest("packages/envoy/cmd/cipherd", "TestCipherdPendingProcess"),
			goTest("packages/envoy/cmd/cipherd", "TestCipherdPendingSkewProcess"),
		},
		why: "tagged actual-process readers: canonical signed requests and timestamp ties, actual Go client and Dispatch relay traversal with project access unset, scoped hidden-candidate fill and provider refusal through the existing synthetic HTTP visibility provider, line-anchored shell-function extraction and guide execution, and deterministic physical head/base routing; direct state/expiry SQL only prepares isolated read fixtures and proves no ending-writer notification",
	},
	{
		files: []string{"packages/envoy/cmd/cipherd/pending_process_inputs_test.go"},
		tests: []namedTest{
			goTest("packages/envoy/cmd/cipherd", "TestCipherdPendingProcess"),
			goTest("packages/envoy/cmd/cipherd", "TestCipherdPendingSkewProcess"),
		},
		why: "test-only exact-candidate source/binary builder: retained private overlays mutate Client.Pending and the complete in-process reader; source strings describe causal controls rather than introducing a serving reader or writer",
	},
	{
		files: pendingFiles("packages/envoy/cmd/cipherd/", `membership_process_scenarios_test.go membership_process_freshboot_test.go`),
		tests: []namedTest{goTest("packages/envoy/cmd/cipherd", "TestCipherdMembershipMigrateProcess"), goTest("packages/envoy/cmd/cipherd", "TestCipherdMembershipFreshBootProcess")},
		why:   "tagged actual-process membership-migrate driver: compares explicit keyset pages against the same-database complete in-process reader and authoritative SQL order across all state filters; on a genuinely fresh serving boot it verifies the typed unready-generation refusal on both route paths, its guarded-selection trace with no legacy statement and zero active-entry scans, unready observability, same-PID bounded activation and the 409 above 100; the separately labelled fresh-boot entrypoint proves only that component, never whole M4",
	},
	{
		files: []string{"packages/envoy/cmd/cipherd/membership_process_upgrade_test.go"},
		tests: []namedTest{goTest("packages/envoy/cmd/cipherd", "TestCipherdMembershipMigrateProcess"), goTest("packages/envoy/cmd/cipherd", "TestMembershipPriorReadyDoesNotActivateIncomplete")},
		why:   "tagged prior-ready readers over 125 signed machine-login records, more than one page, with generation 1 ready and the current generation incomplete: the membership-migrate driver requires authoritative SQL order to list exactly those records, then its explicit GET /v1/pending on a real head broker must answer HTTP 503 PENDING_GENERATION_NOT_READY with Retry-After and neither pending nor next_after; the focused in-process PendingPageForApprover, with those records' active entries removed, must return the typed PendingGenerationNotReady with no rows and an empty string continuation; each logs and counts one current-generation refusal and leaves that generation unready, never a legacy complete fallback",
	},
	{
		files: []string{"packages/envoy/cmd/cipherd/membership_process_fixture_test.go"},
		tests: []namedTest{goTest("packages/envoy/cmd/cipherd", "TestCipherdMembershipMigrateProcess"), goTest("packages/envoy/cmd/cipherd", "TestCipherdPageAccountingProcess")},
		why:   "tagged shared in-process complete reader (brokerOracleMachine) that the membership-migrate and page-accounting process drivers compare their explicit pages with; it calls Machine.PendingForApprover on the scenario's own database and reads no route",
	},
	{
		files: []string{"packages/envoy/internal/dispatch/cipher/client_test.go"},
		why:   "test-only HTTP stand-ins and client assertions: current exact query, typed failures, token refresh and cancellation fixtures; traversal is required separately on client.go's row",
	},
	{
		files: pendingFiles("packages/envoy/internal/dispatch/api/", `contract_test.go credential_requests_test.go conditional_reads_v1_test.go no_reach_test.go read_class_drive_test.go read_class_drive_v2_test.go routes_table_test.go routes_v2_tour_me_test.go routes_v2_tour_refusals_test.go v2_broker_refusals_test.go visual_shot_reads_test.go`),
		why:   "test-only relay callers/route inventories: auth, no-history/read class, broker refusals, nullable contract, route tours, conditional ETag/304 fixtures and visual-shot request accounting; no separately deployed pending reader",
	},
	{
		files: pendingFiles("packages/envoy/internal/dispatch/api/", `openapi_tables.go routes_shapes.go testdata/v1-only-routes.txt testdata/visual-shot-reads.json`),
		why:   "not readers: schema names/query declarations, v1-only route compatibility fixture and visual-shot allowlist describe the complete Dispatch relay without fetching or truncating it",
	},
	{
		files: pendingFiles("packages/envoy/cmd/cipherd/", `page_accounting_process_test.go page_accounting_process_matrix_test.go page_accounting_process_writers_test.go`),
		tests: []namedTest{goTest("packages/envoy/cmd/cipherd", "TestCipherdPageAccountingProcess"), goTest("packages/envoy/cmd/cipherd", "TestPageAccountingEpochControls")},
		why:   "tagged actual-process accounting readers: nonce-bounded wire capture, distinct candidate and full loading-envelope budgets, independent authoritative visibility/cursor equality, hidden-prefix traversal and same-head membership-migrate reference; no deployed reader",
	},
	{
		files: pendingFiles("packages/envoy/cmd/dispatch-route-adopt/testdata/", `main_routes_shapes.go.txt main_routes_table.go.txt old_read_classes.go.txt old_routes_shapes.go.txt old_routes_table.go.txt`),
		why:   "adoption fixtures only: frozen Go text for the route-layout migration, not compiled serving routes or broker callers",
	},
	{
		files: pendingFiles("packages/dispatch/web/src/", `api/types.ts __tests__/event-feed-socket.test.tsx __tests__/first-screen-replaced-entries.test.tsx __tests__/network.ts __tests__/responsive-shell.test.tsx __tests__/settings.test.tsx __tests__/sidebar.test.ts features/credentials/MachineLoginPage.test.tsx features/inbox/Inbox.no-broker.test.tsx features/inbox/Inbox.reading-view.test.tsx features/inbox/Inbox.test.tsx features/inbox/ThreadBody.test.tsx features/inbox/dismiss-fixture.tsx features/inbox/inbox-fixture.ts features/inbox/read-state.test.tsx features/settings/SettingsPage.test.tsx features/sidebar/Sidebar.test.tsx`),
		why:   "not independent readers: API type re-export and explicit UI/network stand-ins for counts, null, failure, refetch and navigation; the shared production consumers have their own 251-row tests above",
	},
	{
		files: pendingFiles("packages/envoy-client/src/", `__tests__/as-of-stand-in.ts __tests__/dispatch-as-of-calls.test.ts __tests__/dispatch-as-of.test.ts __tests__/dispatch-client-calls.ts __tests__/dispatch-command-surface.test.ts __tests__/dispatch-resolved-priority.test.ts __tests__/fixtures/command-surface.json dispatch-commands/as-of.ts`),
		why:   "not independent readers: explicit test stand-ins, command-surface captures and as-of support metadata mark this route as having no history; actual Inbox traversal consumes the session side read above",
	},
	{
		files: pendingFiles("packages/dispatch/e2e/", `__tests__/outside-edge-refusals-fixtures.ts __tests__/outside-edge-refusals.test.ts inbox.e2e.ts question-map-load.e2e.ts refetch-budget.e2e.ts review-routes.ts shard-weights.json poll-cut-count.e2e.ts poll-cut-fresh.e2e.ts poll-cut-quiet-tab.e2e.ts wire-reads.ts`),
		why:   "test-only browser callers/artifacts: edge-refusal probes, small pending-request fixtures, response barriers, wire observations, poll freshness, conditional 304s and visual accounting; these seed or observe the shared reader rather than implementing complete-list transport",
	},
	{
		files: pendingFiles("packages/contracts/", `schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fcredential-requests.json src/dispatch-api-constants.ts src/export-surface.main.json`),
		why:   "generated/public contract artifacts: committed per-path v1 schema references CredentialPendingResponse; other entries document credential state helpers and export names. No HTTP traversal. Generated broker reference pages are build output, rebuilt from the inventoried route/type/handler source, not tracked readers",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/store/migrations/", `0011_credential_requests_approver.up.sql 0033_credential_request_dismissals.up.sql 0034_request_judge_until.up.sql 0036_request_notify.up.sql`),
		why:   "not readers: SQL migration comments explain which pending-list query an index, dismissal, hold or responsibility column serves",
	},
	{
		files: pendingFiles("packages/envoy/.changes/unreleased/", `INFRA-5943-Added-20261126-085740.yaml INFRA-6421-Fixed-20261128-174755.yaml INFRA-8052-Added-20261206-035629.yaml INFRA-8218-Added-20261208-122417.yaml INFRA-8218-Changed-20261208-110010.yaml pr4148-shared-request-responsible.yaml pr4195-pending-and-drain.yaml pr4374-expired-credential-requests.yaml pr4838-Fixed-20261121-131608.yaml pr8081-pending-pages.yaml`),
		why:   "release-note artifacts: describe earlier and current pending state, responsibility, refusal, paging or conditional transport behavior, including the bounded unmarked read's 409 PENDING_PAGING_REQUIRED and unready-generation 503 refusals, and the relays' request-line fields; contain no executable list reader",
	},
	{
		files: pendingFiles("packages/contracts/.changes/unreleased/", `INFRA-5943-Added-20261126-113742.yaml INFRA-8052-Added-20261206-035629.yaml pr6663-pending-request-ended.yaml`),
		why:   "release-note artifacts: describe published pending row fields, conditional-read schemas and route errors, not a reader or query procedure",
	},
	{
		files: []string{"docs/site/src/content/docs/broker/operate.md", "docs/solutions/testing/the-real-dispatch-stack-runs-inside-a-legion-pod-with-no-postgres-no-docker-and-no-root-INFRA-42.md", "packages/envoy/cmd/dispatch/README.md"},
		why:   "not executable readers: operational deadline/logging prose, a historical stack explanation and the access-log field reference name the pending routes without a list-reading procedure",
	},
	{
		files: pendingFiles("packages/dispatch/e2e/", `fake-broker-helpers.ts broker-approval.e2e.ts`),
		tests: []namedTest{tsTest("packages/dispatch/e2e/broker-approval.e2e.ts", "complete pending traversal preserves 251 requests")},
		why:   "fixture producer and real-stack consumer: seed pending rows through the fake helper and compare the actual Dispatch reader against fake and real broker answers",
	},
	{
		files: []string{"packages/dispatch/e2e/pending-process.ts", "packages/dispatch/e2e/README.md"},
		tests: []namedTest{tsTest("packages/dispatch/e2e/broker-approval.e2e.ts", "complete pending traversal preserves 251 requests")},
		why:   "test-only browser ownership adapter: reaches the live tagged driver's loopback transport control and reuses its canonical corpus and actual broker/Dispatch; contains no alternate pending traversal or broker implementation",
	},
	{
		files: pendingFiles("packages/envoy/", `scripts/README.md cmd/cipherd/README.md`),
		tests: []namedTest{
			goTest("packages/envoy/cmd/cipherd", "TestCipherdPendingProcess"),
			goTest("packages/envoy/cmd/cipherd", "TestCipherdPendingSkewProcess"),
			goTest("packages/envoy/cmd/cipherd", "TestCipherdMembershipMigrateProcess"),
			goTest("packages/envoy/cmd/cipherd", "TestMembershipPriorReadyDoesNotActivateIncomplete"),
			goTest("packages/envoy/cmd/cipherd", "TestMembershipDriverSmoke"),
		},
		why: "process-proof invocation documentation: describes retained build/run inputs, assertion/control judgments, the same-database complete-reader oracle and the prior-ready history's typed refusal; executable paging procedures remain in the two separately inventoried broker guides",
	},
	{
		files: pendingFiles("packages/dispatch/e2e/", `credential-expired.e2e.ts inbox-cli.e2e.ts inbox-search.ts inbox-threads.stub.e2e.ts table-controls.e2e.ts`),
		why:   "fixture-only consumers: explicitly seed small pending/expired lists for credential state, Inbox count/search and interaction assertions, without an independent broker traversal",
	},
	{
		files: []string{"packages/envoy/internal/textcheck/pending_readers_test.go"},
		why:   "inventory-only artifact: records reader spellings, future behavior names and disposable scanner controls; it neither calls the broker nor proves the listed runtime behaviors",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/pending_page.go"},
		tests: []namedTest{
			goTest("packages/envoy/internal/cipher/api", "TestPendingCursorKeepsApproverAndFilters"),
			goTest("packages/envoy/internal/cipher/requests", "TestPendingProbeKeepsLenientVisibilityWithinOneBatch"),
			goTest("packages/envoy/internal/cipher/requests", "TestPendingProbeCountsFallbackCutsWithinOneBatch"),
			goTest("packages/envoy/internal/cipher/requests", "TestPendingPageAccountingStaysWithinApprovedBounds"),
		},
		why: "reader/producer: bounded keyset operation shares decoding and visibility with the complete in-process reader; explicit pages refuse failed visibility reads and keep selection/loading accounting within approved bounds, while the unmarked probe keeps the complete reader's per-row rules and fallback-cut counts within one batch",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/", `api/pending_page_test.go approval/page_test.go requests/frozen_corpus_test.go requests/membership_writers_test.go store/storetest/pending.go`),
		why:   "test-only readers/fixtures: real signed corpus, page traversal, complete direct approval page, frozen-answer oracle and maintained-membership comparison; shared fixture preserves request and secret visibility facts",
	},
	{
		files: []string{"packages/envoy/scripts/judge-check.test.sh"},
		why:   "test-only reader: executes the actual listed function and both authorized guide procedures against a disposable HTTP paging stand-in, including refusal and later-page failure controls",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/page_accounting_test.go"},
		tests: []namedTest{goTest("packages/envoy/internal/cipher/requests", "TestPendingPageAccountingStaysWithinApprovedBounds")},
		why:   "test-only page reader: captured SQL and bindings from the real explicit page operation, independent complete-reader oracle (PendingForApprover), and complete selection/loading envelope accounting against approved bounds over fixed one-times and tenfold populations; it supplies no client",
	},
	{
		files: pendingFiles("packages/envoy/internal/cipher/requests/", `plan_test.go baseline_queries_test.go baseline_generated_test.go`),
		tests: []namedTest{
			goTest("packages/envoy/internal/cipher/requests", "TestReuseReadsWithinTheWholeCallAllowance"),
			goTest("packages/envoy/internal/cipher/requests", "TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase"),
			goTest("packages/envoy/internal/cipher/requests", "TestLogicalReadEnvelopeIncludesEveryStatement"),
			goTest("packages/envoy/internal/cipher/requests", "TestGeneratedBaselineLoadingFollowsSelectedSource"),
		},
		why: "test-only SQL readers: actual-source baseline selection and executed query/EXPLAIN comparisons, with whole-statement block bounds independent of protocol proof",
	},
	{
		files: []string{"packages/envoy-client/README.md"},
		why:   "client documentation: describes the complete Dispatch relay and skew/failure behavior, with no direct broker-reading procedure",
	},
	{
		files: []string{"packages/envoy/cmd/cipher-refgen/routes_test.go"},
		tests: []namedTest{goTest("packages/envoy/cmd/cipher-refgen", "TestThePendingReferenceNamesEveryPageParameter")},
		why:   "test-only source reader: parses the real pending route for generated query-parameter documentation; the alias/cycle fixture calls no serving broker",
	},
	{
		files: []string{"packages/envoy/scripts/pending-cap-check.sh", "packages/envoy/scripts/pending-cap-check.test.sh"},
		tests: []namedTest{{where: "packages/envoy/scripts/pending-cap-check.test.sh", name: "captured pre-paging Dispatch is incompatible although its health route answered"}},
		why:   "test-only process driver and deployment reader: traverses the disposable broker and complete Dispatch relays, reads the existing inventory, and judges recorded serving identities rather than supplying a separately deployed list client",
	},
	{
		files: []string{
			"packages/envoy/scripts/testdata/pending-cap-driver/evidence_test.go",
			"packages/envoy/scripts/testdata/pending-cap-driver/service_test.go",
		},
		why: "test-only process-proof adapter: observes the supplied broker's actual HTTP responses and opt-in PostgreSQL capture, then replays captured statements for accounting; provides no independent deployed pending-list reader",
	},
	{
		files: []string{"docs/site/src/content/docs/dispatch/running-dispatch.md"},
		why:   "operator documentation: applies the shared request-line predicate locally and in production, with no pending-list curl procedure",
	},
}

func pendingFiles(prefix, names string) []string {
	files := strings.Fields(names)
	for i := range files {
		files[i] = prefix + files[i]
	}
	return files
}

// Writer entries name declarations, not line numbers. Calls of the shared end
// and ownership paths are inventoried as well as SQL, so a new caller in an
// already-listed file cannot hide behind that file's existing classification.
var pendingWriterContracts = []callerRow{
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).applyDecisionAttempt::update requests"},
		tests: pendingWriterTests("approve", "deny", "judge_approve", "judge_deny", "rollback", "already_terminal"),
		why:   "ending writer: person/page/Dispatch and judge decisions notify only actual committed pending transitions, in the decision transaction",
	},
	{
		files: []string{"packages/envoy/internal/cipher/store/pending_requests.go::const endPendingRequests::update requests"},
		tests: pendingWriterTests("cancel", "expiry", "signin_off", "broker_moved", "enrollment_end", "zero_rows", "rollback", "batch_1000"),
		why:   "shared ending writer: every returned id notifies after rows close inside the caller transaction; zero rows, already-terminal and rollback produce no notification-driven read; 1000 affected subscribed ids all wake",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).Cancel::call EndPendingRequests"},
		tests: pendingWriterTests("cancel"),
		why:   "ending caller: RequestByID cancellation after visibility, ownership and pending-state checks",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).endSignedForAnotherBroker::call EndPendingRequests", "packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).createChecked::call endSignedForAnotherBroker", "packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).endBesideReusedGrant::call endSignedForAnotherBroker"},
		tests: pendingWriterTests("broker_moved", "broker_moved_reused_grant", "zero_rows"),
		why:   "ending caller: Create's new-request and live-grant-reuse paths cancel requests signed for another broker; a concurrent terminal decision leaves zero rows",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).endPending::call EndPendingRequests", "packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).expirePending::call endPending", "packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).denyUndecidable::call endPending"},
		tests: pendingWriterTests("expiry", "signin_off", "batch_1000", "zero_rows", "rollback"),
		why:   "ending callers: deadline scope and sign-in-off selected-id batch share a transaction; empty selections and failed transactions end no hold",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).LogJudged::update requests"},
		tests: pendingWriterTests("judge_handover", "judge_unknown", "judge_no_hold", "rollback"),
		why:   "judge-hold writer: explicit hand-over clears a real pending hold and wakes with its approval URL; an uncertain approval, absent hold or rollback does not send an ending hint",
	},
	{
		files: []string{"packages/envoy/internal/cipher/enroll/enroll.go::moveHeld::update requests", "packages/envoy/internal/cipher/enroll/enroll.go::(*Service).adopt::call moveHeld", "packages/envoy/internal/cipher/enroll/enroll.go::handOver::call moveHeld"},
		tests: pendingWriterTests("adoption_changed_owner", "adoption_same_owner", "handover_same_owner", "adoption_terminal", "rollback"),
		why:   "ownership writer: pending rows whose resolved owner changes wake and refuse the old owner; session-id-only/same-owner moves keep the hold and read budget, and terminal rows/rollback send no ending hint",
	},
	{
		files: []string{"packages/envoy/internal/cipher/enroll/enroll.go::endEnrollment::call EndPendingRequests", "packages/envoy/internal/cipher/enroll/enroll.go::endLapsed::call endEnrollment", "packages/envoy/internal/cipher/enroll/enroll.go::(*Service).recoverConflict::call endLapsed", "packages/envoy/internal/cipher/enroll/enroll.go::(*Service).endLapsedBatch::call endLapsed", "packages/envoy/internal/cipher/enroll/enroll.go::(*Service).endCarriedBatch::call endEnrollment", "packages/envoy/internal/cipher/enroll/enroll.go::(*Service).Revoke::call endEnrollment", "packages/envoy/internal/cipher/enroll/enroll.go::endCredential::call endEnrollment"},
		tests: pendingWriterTests("enrollment_end", "enrollment_lease", "enrollment_carry", "enrollment_conflict", "credential_revoke", "enrollment_dormant", "batch_1000", "rollback"),
		why:   "ending callers: launcher revoke, conflict recovery, lease batch, carry expiry and credential/sign-in revocation reach the same terminal end; a dormant carry leaves request state/owner/judge hold intact and sends no ending hint",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).insertRequest::insert requests"},
		why:   "non-ending writer: creates a fresh id with its initial state, owner link and judge deadline; no existing visible held read can have registered for a request that has not committed",
	},
	{
		files: []string{"packages/envoy/internal/cipher/enroll/enrolltest/enrolltest.go::InsertLiveGrant::insert requests"},
		why:   "test fixture only: inserts an already-granted synthetic request to seed a live grant, never transitions a request observed by a held route",
	},
	{
		files: []string{"packages/envoy/internal/cipher/store/storetest/pending.go::ClonePendingRecords::insert requests"},
		why:   "test fixture only: inserts fresh synthetic request IDs for signed-corpus API, approval-page, query and actual-process held-read tests, copying visibility facts; the real process sweeper, not this fixture, ends the 1000 subscribed rows",
	},
	{
		files: []string{"packages/envoy/internal/cipher/store/storetest/bulk_history.sql::SQL::insert requests"},
		why:   "test fixture only: the Go plan tests and real-process harness run this one source to insert a million fresh, already-granted synthetic requests as decided history; updates, adopts, reuses and ends no existing held request",
	},
	{
		files: []string{"packages/envoy/internal/cipher/store/migrations/0012_one_session_kind.up.sql::SQL::update enrollment owner", "packages/envoy/internal/cipher/store/migrations/0026_drop_vm_enrollment_kind.up.sql::SQL::update enrollment owner", "packages/envoy/internal/cipher/store/migrations/0026_drop_vm_enrollment_kind.up.sql::SQL::update requests"},
		why:   "historical applied migrations, not serving writer paths: normalize removed box/host/vm kinds and retire vm requests; the current enrollment API cannot create any of those removed kinds. Keep immutable upgrade history rather than pretending it is a new per-request writer",
	},
}

func pendingWriterTests(cases ...string) []namedTest {
	tests := make([]namedTest, 0, len(cases)+1)
	for _, name := range cases {
		tests = append(tests, goTest("packages/envoy/internal/cipher/api", "TestEveryHeldReadEndingWriterNotifies/"+name))
	}
	// Require the opt-in executable proof as well as every existing in-process case.
	// Its API/boot writers share real PostgreSQL with a separately pinned receiver;
	// fixture SQL prepares deadlines/identities and observes, but ends no request.
	// Each process owns its observer; boot sweeps are causally staged before the
	// original held reads, retaining the deadline, notification and budget contract.
	return append(tests, goTest("packages/envoy/cmd/cipherd", "TestCipherdHeldReadProcess"))
}

// Membership entries count individual statements within each declaration, so a
// second write of the same kind cannot hide behind an already classified site.
var pendingMembershipWriterContracts = []callerRow{
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).createPending::insert credential_requests #1"},
		tests: pendingMembershipWriterTests("record_insert", "old_writer", "rollback", "secret_record_without_request"),
		why:   "source writer: Create inserts the immutable signed secret record before its request in the same transaction; an older writer's record alone has no request-derived membership",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).insertRequest::insert requests #1"},
		tests: pendingMembershipWriterTests("request_insert_state_deadline_hold", "exact_judge_boundary", "exact_deadline_boundary", "immediately_decided_no_record", "old_writer", "rollback"),
		why:   "source writer: inserts initial state, deadline, judge hold and optional record link; requests decided immediately have no record or membership anchor",
	},
	{
		files: []string{
			"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).applyDecisionAttempt::update requests #1",
			"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).applyDecisionAttempt::insert credential_request_events #1",
		},
		tests: pendingMembershipWriterTests("apply_decision_grant", "apply_decision_deny", "requests_then_terminal_event_same_record", "rollback"),
		why:   "source writers: person/judge decisions change the request and append its terminal event together; secret membership follows the request, not that event",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).Dismiss::insert credential_request_dismissals #1"},
		tests: pendingMembershipWriterTests("dismissal", "dismiss_keeps_stored_pending", "rollback"),
		why:   "source writer: first dismissal removes expired membership for all approvers without ending an unswept stored-pending request or login; repeated dismissals write nothing",
	},
	{
		files: []string{"packages/envoy/internal/cipher/requests/machine_state.go::(*Machine).LogJudged::update requests #1"},
		tests: pendingMembershipWriterTests("log_judged_handover", "exact_judge_boundary"),
		why:   "source writer: clears judge_until on hand-over; membership becomes visible at that write or at the exact half-open clock boundary",
	},
	{
		files: []string{"packages/envoy/internal/cipher/machine/machine.go::(*Service).LoginDevice::insert credential_requests #1"},
		tests: pendingMembershipWriterTests("record_insert", "login_device_no_requests_row", "old_writer", "rollback"),
		why:   "source writer: machine login inserts an immutable launcher record and no requests row; its membership follows its deadline and terminal events",
	},
	{
		files: []string{"packages/envoy/internal/cipher/machine/machine.go::(*Service).ApplyDecision::insert credential_request_events #1"},
		tests: pendingMembershipWriterTests("machine_terminal_event", "rollback"),
		why:   "source writer: a machine-login approval or denial appends the terminal event in the decision transaction",
	},
	{
		files: []string{"packages/envoy/internal/cipher/machine/machine.go::(*Service).ExpirePending::insert credential_request_events #1"},
		tests: pendingMembershipWriterTests("expire_pending", "end_pending_requests_idempotent_event", "exact_deadline_boundary"),
		why:   "source writer: set-oriented machine-login expiry appends terminal events; repeated ON CONFLICT DO NOTHING inserts must not maintain an anchor again",
	},
	{
		files: []string{
			"packages/envoy/internal/cipher/store/pending_requests.go::const endPendingRequests::update requests #1",
			"packages/envoy/internal/cipher/store/pending_requests.go::const endPendingRequests::insert credential_request_events #1",
		},
		tests: pendingMembershipWriterTests("end_pending_requests_idempotent_event", "cancel_before_deadline", "cancel_at_or_after_deadline", "cancel_null_deadline", "deny_undecidable", "broker_moved_end", "enrollment_end", "expire_pending", "rollback"),
		why:   "source writers: shared cancellation, expiry, sign-in-off, broker-moved and enrollment-end statement changes pending requests and appends their events atomically; deadline and null-deadline rules and zero-row idempotence remain",
	},
	{
		files: []string{"packages/envoy/internal/cipher/enroll/enroll.go::moveHeld::update requests #1"},
		tests: pendingMembershipWriterTests("adopt_move_held_keys_unchanged", "backfill_dismiss_expire_adopt"),
		why:   "source writer: adoption moves enrollment/session ownership while preserving the record id, approver and creation key and all membership families",
	},
	{
		files: []string{
			"packages/envoy/internal/cipher/store/migrations/0026_drop_vm_enrollment_kind.up.sql::SQL::update requests #1",
			"packages/envoy/internal/cipher/store/migrations/0026_drop_vm_enrollment_kind.up.sql::SQL::insert credential_request_events #1",
		},
		tests: pendingMembershipWriterTests("migration_0026_0033_and_maintenance_sql"),
		why:   "historical migration writers: retire vm enrollments by cancelling their pending requests and recording their terminal events in the migrating login's transaction",
	},
	{
		files: []string{
			"packages/envoy/internal/cipher/store/migrations/0033_credential_request_dismissals.up.sql::SQL::insert credential_request_dismissals #1",
			"packages/envoy/internal/cipher/store/migrations/0033_credential_request_dismissals.up.sql::SQL::insert credential_request_dismissals #2",
		},
		tests: pendingMembershipWriterTests("migration_0026_0033_and_maintenance_sql"),
		why:   "historical migration writers: first backfill dismisses expired/late-cancelled secret requests; second dismisses expired machine-login events; both leave unswept pending rows listed",
	},
	{
		files: []string{
			"packages/envoy/scripts/judge-check.sh::SQL::insert credential_request_events #1",
			"packages/envoy/scripts/judge-check.sh::SQL::update requests #1",
			"packages/envoy/scripts/judge-check.sh::SQL::update requests #2",
		},
		tests: pendingMembershipWriterTests("migration_0026_0033_and_maintenance_sql"),
		why:   "maintenance/test SQL: forge_judged_approval inserts an approved event and grants its request in one disposable-stack transaction; the later control rewrites decided_by without changing membership",
	},
	{
		files: []string{
			"packages/envoy/internal/cipher/store/storetest/pending.go::ClonePendingRecords::insert credential_requests #1",
			"packages/envoy/internal/cipher/store/storetest/pending.go::ClonePendingRecords::insert requests #1",
			"packages/envoy/internal/cipher/store/storetest/storetest.go::insertApprovedCopy::insert credential_requests #1",
			"packages/envoy/internal/cipher/store/storetest/storetest.go::insertApprovedCopy::insert credential_request_events #1",
		},
		tests: pendingMembershipWriterTests("direct_fixture_write"),
		why:   "test-support writers in non-test Go: ClonePendingRecords inserts signed-corpus records and linked requests; insertApprovedCopy inserts chain-tamper copies and approved events, all through the installed maintenance triggers",
	},
	{
		files: []string{
			"packages/envoy/internal/cipher/store/storetest/bulk_history.sql::SQL::insert credential_requests #1",
			"packages/envoy/internal/cipher/store/storetest/bulk_history.sql::SQL::insert requests #1",
		},
		why: "test-only bulk-history fixture: inserts one million expired historical credential records and fresh already-granted linked requests for the shared query-plan/process corpus; does not transition an existing request",
	},
	{
		files: []string{
			"packages/envoy/scripts/pending-cap-check.sh::SQL::update requests #1",
		},
		why: "test-only cap-driver deadline fixture: advances pending_expires_at so the real sweeper performs expiry; immutable credential timestamp and approver edits run offline in the adapter's BulkFixture",
	},
	{
		files: []string{"packages/envoy/internal/cipher/enroll/enrolltest/enrolltest.go::InsertLiveGrant::insert requests #1"},
		why:   "test-only non-membership fixture: inserts an already-granted request with no record_id to seed a live grant for identity replay; no credential record or membership anchor can be derived",
	},
}

func pendingMembershipWriterTests(cases ...string) []namedTest {
	tests := make([]namedTest, 0, len(cases))
	for _, name := range cases {
		tests = append(tests, goTest("packages/envoy/internal/cipher/requests", "TestPendingMembershipMatchesAuthoritativeListsAcrossWritersAndClockBoundaries/"+name))
	}
	return tests
}

type pendingSourceScan struct {
	readers, writers, membershipWriters map[string][]int
	files                               int
}

var repositoryPendingSources = sync.OnceValues(func() (pendingSourceScan, error) { return scanPendingSources(repository) })

func TestEveryPendingReaderHasItsTraversalOrCompleteContractTest(t *testing.T) {
	t.Parallel()
	if t.Run("inventory_controls", testPendingReaderInventoryControls) {
		t.Log("inventory controls passed: added full-method, page-only and probe-only Go callers, shell caller, TSX consumer and segmented v2 caller rejected as unclassified; deleted Go test and TSX title rejected; deleted caller rejected as stale")
	}
	scan, err := repositoryPendingSources()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scanned %d source/doc/fixture/recording files; discovered %d pending reader/artifact files", scan.files, len(scan.readers))
	rows := append(slices.Clone(pendingReaderContracts), pendingRecordingContract())
	index := newTestIndex(t)
	for _, problem := range pendingInventoryProblems("pending reader", scan.readers, rows, func(test namedTest) bool { return pendingBehaviorExists(index, test) }) {
		t.Error(problem)
	}
}

func TestEveryRequestStateWriterHasItsHeldReadWakeBehavior(t *testing.T) {
	t.Parallel()
	if t.Run("inventory_controls", testPendingWriterInventoryControls) {
		t.Log("inventory controls passed: added state, judge-hold, request-owner and resolved-owner writers and shared-end caller rejected as unclassified; deleted named writer subcase rejected")
	}
	scan, err := repositoryPendingSources()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scanned %d source/doc/fixture/recording files; discovered %d request state/hold/ownership writer sites", scan.files, len(scan.writers))
	index := newTestIndex(t)
	for _, problem := range pendingInventoryProblems("request writer", scan.writers, pendingWriterContracts, func(test namedTest) bool { return pendingBehaviorExists(index, test) }) {
		t.Error(problem)
	}
}

func TestEveryMembershipSourceWriterHasItsDerivationRow(t *testing.T) {
	t.Parallel()
	if t.Run("inventory_controls", testPendingMembershipWriterInventoryControls) {
		t.Log("inventory controls passed: unlisted INSERT/UPDATE/DELETE on each membership source, schema-qualified Go/SQL writes and repeated sites rejected; deleted named M1 subcase rejected")
	}
	scan, err := repositoryPendingSources()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scanned %d source/doc/fixture/recording files; discovered %d membership source writer sites", scan.files, len(scan.membershipWriters))
	index := newTestIndex(t)
	for _, problem := range pendingInventoryProblems("membership source writer", scan.membershipWriters, pendingMembershipWriterContracts, func(test namedTest) bool { return pendingBehaviorExists(index, test) }) {
		t.Error(problem)
	}
}

func pendingInventoryProblems(kind string, found map[string][]int, rows []callerRow, has func(namedTest) bool) []string {
	var problems []string
	listed := map[string]bool{}
	checked := map[namedTest]bool{}
	for _, row := range rows {
		if row.why == "" {
			problems = append(problems, fmt.Sprintf("unclassified %s row: %v has no contract/non-reader reason", kind, row.files))
		}
		for _, file := range row.files {
			if listed[file] {
				problems = append(problems, fmt.Sprintf("duplicate %s row: %s", kind, file))
			}
			listed[file] = true
			if _, ok := found[file]; !ok {
				problems = append(problems, fmt.Sprintf("stale %s row: %s no longer matches (%s)", kind, file, row.why))
			}
		}
		for _, test := range row.tests {
			if !checked[test] && !has(test) {
				problems = append(problems, fmt.Sprintf("missing named behavior test %q in %s for %s (%s)", test.name, test.where, kind, row.why))
			}
			checked[test] = true
		}
	}
	for _, file := range slices.Sorted(maps.Keys(found)) {
		if !listed[file] {
			problems = append(problems, fmt.Sprintf("unclassified %s: %s (lines %v); add its behavioral test or exact non-reader/non-ending reason", kind, file, found[file]))
		}
	}
	return problems
}

// has remains the route inventory's lookup. The local adapter adds TSX and
// quoted shell-case titles through its existing titledIn convention. Standard
// Go subtest paths additionally require their literal case name inside that
// named Test function, not in some unrelated function/comment in the package.
func pendingBehaviorExists(index *testIndex, test namedTest) bool {
	if strings.HasSuffix(test.where, ".ts") || strings.HasSuffix(test.where, ".tsx") || strings.HasSuffix(test.where, ".sh") {
		text, read := index.tsTexts[test.where]
		if !read {
			if _, err := os.Stat(filepath.Join(repository, filepath.FromSlash(test.where))); err != nil {
				return false
			}
			text = typeScriptText(index.t, test.where)
			index.tsTexts[test.where] = text
		}
		return titledIn(text, test.name)
	}
	name, subtest, nested := strings.Cut(test.name, "/")
	if !nested {
		return index.has(test)
	}
	tests := index.goTestsIn(test.where)
	literals, found := tests.functions[name]
	if !found {
		return false
	}
	if tests.parseErr != nil {
		index.t.Fatal(tests.parseErr)
	}
	return literals[subtest]
}

var pendingReference = regexp.MustCompile("Pending(?:Page|Probe)?ForApprover|PendingResponse|Client\\.Pending\\b|credentialPending|getCredentialPending|useCredentialRequests|setPendingCredentialRequests|FakePendingRequest|/v1/pending\\b|/credential-requests(?:[^A-Za-z0-9_/-]|$)|[\"'`]credential-requests[\"'`]\\s*\\]")
var pendingSQLWrite = regexp.MustCompile(`(?i)\b(update\s+|insert\s+into\s+|delete\s+from\s+)(?:only\s+)?(?:(?:"[^"]+"|[a-z_][a-z0-9_$]*)\s*\.\s*)?"?(credential_requests|requests|credential_request_events|credential_request_dismissals)\b"?`)
var pendingEnrollmentWrite = regexp.MustCompile(`(?is)\bupdate\s+enrollments\s+set\s+([^;]*?)(?:\bwhere\b|\breturning\b|$)`)
var pendingOwnerAssignment = regexp.MustCompile(`(?i)\b(owner|operator|subject|kind)\s*=`)

// Only dependencies, VCS/index data and generated build products are omitted.
// There is deliberately no test, testdata, e2e, scripts, generated-source or
// recordings exclusion. Build-generated contract aggregates, types and reference
// pages are regenerated from the inventoried schemas and broker sources; their
// presence on one developer's machine must not change repository membership.
func scanPendingSources(root string) (pendingSourceScan, error) {
	scan := pendingSourceScan{readers: map[string][]int{}, writers: map[string][]int{}, membershipWriters: map[string][]int{}}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if slices.Contains([]string{".git", ".jj", ".codegraph", "node_modules", "vendor", "dist", ".astro", ".tsbuild"}, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if slices.Contains([]string{"packages/contracts/schemas/dispatch-openapi.json", "packages/contracts/schemas/dispatch-openapi-v2.json", "packages/contracts/src/dispatch-api.generated.ts", "packages/contracts/src/dispatch-api-v2.generated.ts", "packages/dispatch/e2e/row-map.md"}, rel) || strings.Contains(rel, "/playwright-report/") || strings.Contains(rel, "/test-results/") || strings.Contains(rel, "/blob-report/") || strings.HasPrefix(rel, "docs/site/src/content/docs/") && strings.Contains(rel, "/reference/") {
			return nil
		}
		ext := filepath.Ext(path)
		if !slices.Contains([]string{".go", ".ts", ".tsx", ".sh", ".md", ".json", ".jsonl", ".yaml", ".yml", ".txt", ".har", ".sql"}, ext) {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scan.files++
		text := string(source)
		line, previous := 1, 0
		for _, match := range pendingReference.FindAllStringIndex(text, -1) {
			line += strings.Count(text[previous:match[0]], "\n")
			scan.readers[rel] = append(scan.readers[rel], line)
			previous = match[0]
		}
		if ext == ".sql" || ext == ".sh" {
			scan.pendingSQL(rel, "SQL", text, 1)
		}
		if ext != ".go" {
			return nil
		}
		// Go AST catches two-argument Client.Pending calls even when the file
		// writes no route/type name (and takes an arbitrary receiver/import name).
		if !strings.Contains(text, "Pending") && !strings.Contains(text, "requests") && !strings.Contains(text, "enrollments") && !strings.Contains(text, "moveHeld") && !strings.Contains(text, "endEnrollment") && !strings.Contains(text, "endLapsed") && !strings.Contains(text, "endSignedForAnotherBroker") && !pendingSQLWrite.MatchString(text) {
			return nil
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, source, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse inventoried source %s: %w", rel, err)
		}
		isTest := strings.HasSuffix(rel, "_test.go")
		for _, decl := range file.Decls {
			label := ""
			if !isTest {
				label = declName(decl)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Pending" && len(call.Args) == 2 {
						scan.readers[rel] = append(scan.readers[rel], set.Position(call.Pos()).Line)
					}
				}
				if isTest {
					return true
				}
				switch node := node.(type) {
				case *ast.BasicLit:
					if node.Kind == token.STRING {
						if value, err := strconv.Unquote(node.Value); err == nil {
							scan.pendingSQL(rel, label, value, set.Position(node.Pos()).Line)
						}
					}
				case *ast.CallExpr:
					name := ""
					switch fun := node.Fun.(type) {
					case *ast.SelectorExpr:
						name = fun.Sel.Name
					case *ast.Ident:
						name = fun.Name
					}
					if slices.Contains([]string{"EndPendingRequests", "endPending", "endSignedForAnotherBroker", "moveHeld", "endEnrollment", "endLapsed"}, name) {
						key := rel + "::" + label + "::call " + name
						scan.writers[key] = append(scan.writers[key], set.Position(node.Pos()).Line)
					}
				}
				return true
			})
		}
		return nil
	})
	for _, matches := range []map[string][]int{scan.readers, scan.writers} {
		for key, lines := range matches {
			slices.Sort(lines)
			matches[key] = slices.Compact(lines)
		}
	}
	// Unlike the held-wake inventory, membership accounts for every statement,
	// including repeated writes in one declaration or maintenance SQL file.
	sites := scan.membershipWriters
	scan.membershipWriters = map[string][]int{}
	for key, lines := range sites {
		for i, line := range lines {
			scan.membershipWriters[fmt.Sprintf("%s #%d", key, i+1)] = []int{line}
		}
	}
	return scan, err
}

func (scan *pendingSourceScan) pendingSQL(file, decl, sql string, line int) {
	for _, match := range pendingSQLWrite.FindAllStringSubmatchIndex(sql, -1) {
		verb := strings.ToLower(strings.Fields(sql[match[2]:match[3]])[0])
		table := strings.ToLower(sql[match[4]:match[5]])
		key := file + "::" + decl + "::" + verb + " " + table
		at := line + strings.Count(sql[:match[0]], "\n")
		scan.membershipWriters[key] = append(scan.membershipWriters[key], at)
		// The held-wake inventory covers Go and SQL files; shell SQL is
		// additionally inventoried here for membership maintenance coverage.
		if table == "requests" && !strings.HasSuffix(file, ".sh") {
			scan.writers[key] = append(scan.writers[key], line)
		}
	}
	for _, match := range pendingEnrollmentWrite.FindAllStringSubmatch(sql, -1) {
		if pendingOwnerAssignment.MatchString(match[1]) {
			key := file + "::" + decl + "::update enrollment owner"
			scan.writers[key] = append(scan.writers[key], line)
		}
	}
}

func pendingFixture(t *testing.T, root, file, source string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testPendingReaderInventoryControls(t *testing.T) {
	t.Helper()
	for _, probe := range []struct{ file, text string }{
		{"new.go", "package probe\nfunc read(m interface { PendingForApprover() }) { m.PendingForApprover() }\n"},
		{"new_page.go", "package probe\nfunc read(m interface { PendingPageForApprover() }) { m.PendingPageForApprover() }\n"},
		{"new_probe.go", "package probe\nfunc read(m interface { PendingProbeForApprover() }) { m.PendingProbeForApprover() }\n"},
		{"new.sh", "curl \"$BROKER/v1/pending?limit=100\"\n"},
		{"new.tsx", "export const Page = () => useCredentialRequests();\n"},
		{"new.ts", "client.call([\"api\", \"v2\", \"credential-requests\"]);\n"},
	} {
		t.Run("added_unlisted_"+probe.file, func(t *testing.T) {
			root := t.TempDir()
			pendingFixture(t, root, probe.file, probe.text)
			scan, err := scanPendingSources(root)
			if err != nil {
				t.Fatal(err)
			}
			problems := pendingInventoryProblems("pending reader", scan.readers, nil, func(namedTest) bool { return true })
			if len(problems) != 1 || !strings.Contains(problems[0], "unclassified pending reader: "+probe.file) {
				t.Fatalf("added caller control: %v; want the unclassified actual path", problems)
			}
			t.Log(problems[0])
		})
	}
	t.Run("deleted_named_test_and_stale_row", func(t *testing.T) {
		root := t.TempDir()
		pendingFixture(t, root, "reader.go", "package probe\nfunc read(m interface { PendingForApprover() }) { m.PendingForApprover() }\n")
		pendingFixture(t, root, "behavior_test.go", "package probe\nimport \"testing\"\nfunc TestComplete(t *testing.T) {}\n")
		dir := pendingFixtureRelative(t, root)
		rows := []callerRow{{files: []string{"reader.go"}, tests: []namedTest{goTest(dir, "TestComplete")}, why: "disposable positive lookup fixture, not product behavior"}}
		check := func(found map[string][]int) []string {
			index := newTestIndex(t)
			return pendingInventoryProblems("pending reader", found, rows, func(test namedTest) bool { return pendingBehaviorExists(index, test) })
		}
		scan, err := scanPendingSources(root)
		if err != nil {
			t.Fatal(err)
		}
		if problems := check(scan.readers); len(problems) != 0 {
			t.Fatalf("positive named-test control: %v", problems)
		}
		pendingFixture(t, root, "behavior_test.go", "package probe\nimport \"testing\"\nfunc TestOther(t *testing.T) {}\n")
		if problems := check(scan.readers); len(problems) != 1 || !strings.Contains(problems[0], "missing named behavior test \"TestComplete\"") {
			t.Fatalf("deleted named-test control: %v", problems)
		} else {
			t.Log(problems[0])
		}
		if err := os.Remove(filepath.Join(root, "reader.go")); err != nil {
			t.Fatal(err)
		}
		scan, err = scanPendingSources(root)
		if err != nil {
			t.Fatal(err)
		}
		if problems := check(scan.readers); !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "stale pending reader row: reader.go") }) {
			t.Fatalf("stale row control: %v", problems)
		} else {
			t.Log("stale pending reader row: reader.go rejected")
		}
	})
	t.Run("tsx_title_lookup", func(t *testing.T) {
		root := t.TempDir()
		pendingFixture(t, root, "reader.test.tsx", "test(\"complete relay\", () => expect(rows).toHaveLength(251));\n")
		file := pendingFixtureRelative(t, filepath.Join(root, "reader.test.tsx"))
		if !pendingBehaviorExists(newTestIndex(t), tsTest(file, "complete relay")) {
			t.Fatal("existing TSX title was not discovered")
		}
		pendingFixture(t, root, "reader.test.tsx", "test(\"other\", () => {});\n")
		if pendingBehaviorExists(newTestIndex(t), tsTest(file, "complete relay")) {
			t.Fatal("deleted TSX title still satisfied the inventory")
		}
		t.Log("TSX named-test positive and deleted-title controls passed")
	})
}

func testPendingWriterInventoryControls(t *testing.T) {
	t.Helper()
	for _, probe := range []struct{ name, source, site string }{
		{"state", "`update requests set state='denied' where id=$1`", "update requests"},
		{"hold", "`update requests set judge_until=null where id=$1`", "update requests"},
		{"owner", "`update requests set enrollment_id=$2 where id=$1`", "update requests"},
		{"resolved_owner", "`update enrollments set owner=$2 where id=$1`", "update enrollment owner"},
		{"shared_end_caller", "store.EndPendingRequests(ctx, tx, scope, id, end)", "call EndPendingRequests"},
	} {
		t.Run("added_unlisted_"+probe.name, func(t *testing.T) {
			root := t.TempDir()
			pendingFixture(t, root, "writer.go", "package probe\nfunc change() { use("+probe.source+") }\n")
			scan, err := scanPendingSources(root)
			if err != nil {
				t.Fatal(err)
			}
			problems := pendingInventoryProblems("request writer", scan.writers, nil, func(namedTest) bool { return true })
			if len(problems) != 1 || !strings.Contains(problems[0], "unclassified request writer: writer.go::change::"+probe.site) {
				t.Fatalf("added writer control: %v; want the unclassified declaration", problems)
			}
			t.Log(problems[0])
		})
	}
	t.Run("deleted_named_writer_case", func(t *testing.T) {
		root := t.TempDir()
		pendingFixture(t, root, "behavior_test.go", "package probe\nimport \"testing\"\nfunc TestWakes(t *testing.T) { t.Run(\"cancel\", func(t *testing.T) {}) }\n")
		dir := pendingFixtureRelative(t, root)
		test := goTest(dir, "TestWakes/cancel")
		if !pendingBehaviorExists(newTestIndex(t), test) {
			t.Fatal("positive writer subcase lookup failed")
		}
		pendingFixture(t, root, "behavior_test.go", "package probe\nimport \"testing\"\nfunc TestWakes(t *testing.T) { t.Run(\"other\", func(t *testing.T) {}) }\n")
		if pendingBehaviorExists(newTestIndex(t), test) {
			t.Fatal("deleted writer subcase still satisfied the inventory")
		}
		t.Log("missing named behavior test TestWakes/cancel rejected after deleting its literal case")
	})
}

func testPendingMembershipWriterInventoryControls(t *testing.T) {
	t.Helper()
	for _, table := range []string{"credential_requests", "requests", "credential_request_events", "credential_request_dismissals"} {
		for _, write := range []struct{ verb, prefix, suffix string }{
			{"insert", "INSERT INTO ", " DEFAULT VALUES"},
			{"update", "UPDATE ONLY ", " SET id=id"},
			{"delete", "DELETE FROM ", " WHERE false"},
		} {
			for _, ext := range []string{".go", ".sql", ".sh"} {
				t.Run("added_unlisted_"+table+"_"+write.verb+ext, func(t *testing.T) {
					root := t.TempDir()
					file, decl := "maintenance"+ext, "SQL"
					sql := write.prefix + `"broker"."` + table + `"` + write.suffix
					source := sql
					if ext == ".go" {
						decl = "change"
						source = "package probe\nfunc change() { use(`" + sql + "`) }\n"
					}
					pendingFixture(t, root, file, source)
					scan, err := scanPendingSources(root)
					if err != nil {
						t.Fatal(err)
					}
					problems := pendingInventoryProblems("membership source writer", scan.membershipWriters, nil, func(namedTest) bool { return true })
					site := file + "::" + decl + "::" + write.verb + " " + table + " #1"
					if len(problems) != 1 || !strings.Contains(problems[0], "unclassified membership source writer: "+site) {
						t.Fatalf("added membership writer control: %v; want the unclassified statement %s", problems, site)
					}
					t.Log(problems[0])
				})
			}
		}
	}
	t.Run("repeated_sites_and_test_exclusion", func(t *testing.T) {
		root := t.TempDir()
		pendingFixture(t, root, "writer.go", "package probe\nfunc change() { use(`insert into requests default values; insert into requests default values`) }\n")
		pendingFixture(t, root, "writer_test.go", "package probe\nvar fixture = `insert into requests default values`\n")
		pendingFixture(t, root, "migrations/change.sql", "delete from broker.credential_request_events where false;\ndelete from broker.credential_request_events where false;\n")
		scan, err := scanPendingSources(root)
		if err != nil {
			t.Fatal(err)
		}
		rows := []callerRow{
			{files: []string{"writer.go::change::insert requests #1"}, why: "first disposable statement"},
			{files: []string{"migrations/change.sql::SQL::delete credential_request_events #1"}, why: "first disposable migration statement"},
		}
		problems := pendingInventoryProblems("membership source writer", scan.membershipWriters, rows, func(namedTest) bool { return true })
		if len(scan.membershipWriters) != 4 || len(problems) != 2 ||
			!slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "writer.go::change::insert requests #2") }) ||
			!slices.ContainsFunc(problems, func(problem string) bool {
				return strings.Contains(problem, "migrations/change.sql::SQL::delete credential_request_events #2")
			}) {
			t.Fatalf("repeated statement/test exclusion control: sites=%v problems=%v", scan.membershipWriters, problems)
		}
		for _, problem := range problems {
			t.Log(problem)
		}
	})
	t.Run("deleted_named_M1_subcase", func(t *testing.T) {
		root := t.TempDir()
		pendingFixture(t, root, "writer.go", "package probe\nfunc change() { use(`insert into credential_requests default values`) }\n")
		name := "TestPendingMembershipMatchesAuthoritativeListsAcrossWritersAndClockBoundaries"
		pendingFixture(t, root, "behavior_test.go", "package probe\nimport \"testing\"\nfunc "+name+"(t *testing.T) { t.Run(\"record_insert\", func(t *testing.T) {}) }\n")
		dir := pendingFixtureRelative(t, root)
		scan, err := scanPendingSources(root)
		if err != nil {
			t.Fatal(err)
		}
		rows := []callerRow{{
			files: []string{"writer.go::change::insert credential_requests #1"},
			tests: []namedTest{goTest(dir, name+"/record_insert")},
			why:   "disposable M1 subcase lookup, not product behavior",
		}}
		check := func() []string {
			index := newTestIndex(t)
			return pendingInventoryProblems("membership source writer", scan.membershipWriters, rows, func(test namedTest) bool { return pendingBehaviorExists(index, test) })
		}
		if problems := check(); len(problems) != 0 {
			t.Fatalf("positive M1 subcase control: %v", problems)
		}
		pendingFixture(t, root, "behavior_test.go", "package probe\nimport \"testing\"\nfunc "+name+"(t *testing.T) { t.Run(\"other\", func(t *testing.T) {}) }\nfunc TestUnrelated(t *testing.T) { t.Run(\"record_insert\", func(t *testing.T) {}) }\n")
		if problems := check(); len(problems) != 1 || !strings.Contains(problems[0], "missing named behavior test \""+name+"/record_insert\"") {
			t.Fatalf("deleted M1 subcase control: %v", problems)
		} else {
			t.Log(problems[0])
		}
	})
}

func pendingFixtureRelative(t *testing.T, path string) string {
	t.Helper()
	root, err := filepath.Abs(repository)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(relative)
}

// These are individual files, not a recordings-directory exemption: a newly
// recorded matching answer must be classified, and a removed recording is stale.
func pendingRecordingContract() callerRow {
	return callerRow{
		why: "recorded browser artifacts only: fixed Dispatch complete-list responses replayed by the stub layer; no broker cursor is followed or synthesized by a HAR. Serving web consumers and fake/real broker parity have separate behavioral rows",
		files: pendingFiles("packages/dispatch/e2e/__recordings__/", `
stub-phone/agent-name/a-claimed-issue-s-conversation-fits-a-phone-screen-with-its-agent-turns-phone-phone-only-pr.har
stub-phone/agent-name/a-tap-on-a-board-card-s-agent-link-opens-the-agent-rather-than-dragging-the-card-phone-phone-only-pr.har
stub-phone/agent-name/on-a-phone-the-ask-card-s-asker-still-opens-its-copy-handles-and-the-live-link-beside-it-opens-the-conversation-phone-ph.har
stub-phone/table-controls/k-one-row-the-phone-inbox-keeps-its-list-bar-reading-strip-and-selection-to-one-line-phone-phone-only-pr.har
stub-phone/table-controls/k-one-row-each-page-on-the-bar-s-slots-draws-one-bar-of-one-line-above-its-list-or-table-its-search-box-first-or-in-the-.har
stub-phone/table-controls/k-bar-each-page-on-the-bar-s-slots-draws-its-design-s-controls-and-no-other-quiet-at-rest-with-its-trigger-s-count-its-c.har
stub-phone/table-controls/k-bar-the-phone-inbox-lists-its-controls-in-options-and-badges-three-narrowings-phone-phone-only-pr.har
stub-phone/table-controls/k-no-growth-no-narrowing-panel-display-menu-or-selection-moves-the-first-row-of-a-page-on-the-bar-s-slots-in-the-layout-.har
stub-phone/search/phone-search-rows-are-at-least-44px-do-not-overflow-and-a-comment-result-opens-conversation-phone-phone-only-pr.har
stub-phone/spec-primary/on-a-phone-the-issue-s-open-asks-come-up-behind-the-review-panel-toggle-phone-phone-only-pr.har
stub-phone/project/the-project-page-fits-a-phone-screen-with-touch-sized-tabs-filters-and-document-controls-phone-phone-only-pr.har
stub-phone/project/a-1-000-character-table-search-stays-inside-the-page-phone-pr.har
stub-phone/project/a-table-keeps-its-key-whole-and-uses-its-title-cell-without-overflowing-the-phone-phone-pr.har
stub-phone/inbox-threads/below-1280-px-a-deleted-root-s-line-ends-in-an-ellipsis-inside-the-row-s-title-however-long-the-deleting-name-phone-pr.har
stub-phone/nav/the-inbox-count-is-the-same-badge-in-the-phone-top-bar-and-the-drawer-phone-phone-only-pr.har
stub-phone/inbox-reading-pane/below-1280-px-the-inbox-reads-the-row-it-opens-in-place-of-the-list-and-the-drawer-keeps-the-card-phone-pr.har
stub-phone/inbox-reading-pane/a-short-row-s-checkbox-takes-a-press-anywhere-in-a-44-px-square-beside-the-column-and-below-it-phone-pr.har
stub-phone/inbox-drawer/on-a-phone-the-inbox-drawer-opens-from-the-compact-top-bar-and-covers-the-screen-phone-phone-only-pr.har
stub/threads-order/an-ask-s-thread-leaves-every-unread-reply-on-screen-and-folds-only-the-read-ones-pr.har
stub/threads-order/an-ask-s-thread-folds-and-places-its-box-by-the-chosen-order-pr.har
stub/unknown-directive/conversation-draws-an-unknown-or-broken-block-as-formatted-markdown-with-its-fence-lines-as-text-in-a-comment-a-message-.har
stub/theme/the-inbox-an-issue-s-spec-and-its-conversation-render-each-palette-token-in-light-and-in-dark-pr.har
stub/text-typed-blocks/a-comment-s-ask-block-shows-the-decision-card-pr.har
stub/table-controls/the-inbox-is-rows-with-their-marks-and-no-table-and-opening-one-opens-the-reading-pane-at-its-own-width-pr.har
stub/table-controls/k-one-row-each-page-on-the-bar-s-slots-draws-one-bar-of-one-line-above-its-list-or-table-its-search-box-first-or-in-the-.har
stub/table-controls/one-search-box-and-chip-across-the-inbox-and-the-board-one-bar-trigger-across-the-board-and-the-list-and-the-list-s-comp.har
stub/table-controls/k-no-growth-no-narrowing-panel-display-menu-or-selection-moves-the-first-row-of-a-page-on-the-bar-s-slots-in-the-layout-.har
stub/table-controls/k-bar-each-page-on-the-bar-s-slots-draws-its-design-s-controls-and-no-other-quiet-at-rest-with-its-trigger-s-count-its-c.har
stub/table-controls/each-page-s-pager-selection-bar-and-column-filters-take-the-size-the-page-passes-compact-on-the-list-comfortable-on-the-.har
stub/table-controls/each-page-draws-every-shared-control-its-design-gives-it-and-no-other-pr.har
stub/project/a-table-keeps-its-key-whole-and-uses-its-title-cell-without-overflowing-the-phone-phone-pr.har
stub/project/a-1-000-character-table-search-stays-inside-the-page-phone-pr.har
stub/project/clearing-the-table-search-keeps-the-next-keystroke-in-the-search-box-pr.har
stub/project/status-groups-stay-expandable-and-the-project-key-sits-beside-its-name-pr.har
stub/project/an-issue-s-artifacts-tab-lists-its-reference-closure-and-a-document-page-lists-its-referrers-pr.har
stub/spec-primary/issue-landing-keeps-spec-primary-and-puts-open-asks-in-needs-you-pr.har
stub/strikethrough/tilde-runs-of-different-lengths-stay-text-in-a-past-version-of-the-spec-and-a-run-after-an-escaped-tilde-strikes-pr.har
stub/shell/an-entry-chunk-s-reloads-and-a-page-chunk-s-share-the-tab-s-three-pr.har
stub/shell/the-sidebar-scrolls-so-sign-out-is-reachable-with-a-navigation-taller-than-the-viewport-pr.har
stub/shell/a-route-with-no-margin-reserves-no-gutter-for-a-margin-rail-pr.har
stub/shell/a-script-from-another-origin-that-fails-under-an-assets-path-leaves-the-page-alone-pr.har
stub/shell/a-missing-entry-chunk-after-a-page-chunk-spent-the-tab-s-reloads-stays-pr.har
stub/shell/a-page-chunk-that-fails-on-every-load-reloads-three-times-and-then-shows-the-failed-download-pr.har
stub/shell/a-page-whose-entry-chunk-is-missing-once-reloads-and-renders-the-app-pr.har
stub/shell/a-page-whose-main-stylesheet-fails-once-reloads-and-renders-styled-pr.har
stub/smoke/an-authenticated-user-sees-their-empty-inbox-pr.har
stub/plan-tab/the-plan-tab-shows-each-plan-task-with-the-requirements-it-serves-and-the-tasks-it-needs-and-the-plan-review-s-approval-.har
stub/polish/project-filters-stay-collapsed-until-needed-and-margin-asks-use-the-compact-composer-pr.har
stub/search/each-palette-group-is-named-by-its-owner-row-pr.har
stub/search/no-results-and-short-queries-are-stated-not-silent-pr.har
stub/search/the-rail-search-control-opens-the-palette-and-escape-returns-focus-to-it-pr.har
stub-layout/layout-rule/person-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/pipeline-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/machines-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/not-found-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/machine-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-verification-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-spec-outline-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-spec-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/settings-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/project-issues-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-plan-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/project-documents-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-decisions-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/project-document-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-conversation-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-dashboard-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/project-board-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/project-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/project-architecture-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-children-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-artifacts-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/priority-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-artifact-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/issue-activity-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/priorities-in-flight-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/inbox-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/priorities-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/delivery-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/priorities-backlog-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/agents-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/agent-workspace-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/credentials-machine-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/broadcasts-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/agent-artifact-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/agent-live-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/broadcast-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub-layout/layout-rule/answers-breaks-no-layout-rule-from-360-to-1920-px-pr.har
stub/machines/machines-width-at-1440-pixels-the-strip-is-one-row-the-drawing-fills-the-width-of-the-page-and-every-pane-keeps-its-prop.har
stub/machines/machines-honesty-a-machine-name-several-sessions-share-with-different-directories-is-marked-a-logical-name-pr.har
stub/machines/machines-honesty-a-machine-whose-sessions-are-all-outside-tmux-draws-nothing-and-sends-the-reader-to-its-agents-pr.har
stub/machines/machines-readonly-every-control-on-a-drawn-machine-page-is-a-link-to-a-page-of-the-app-and-every-request-it-makes-is-a-r.har
stub/machines/machines-two-servers-one-window-id-a-deep-link-to-one-server-s-window-draws-that-window-and-leaves-the-other-server-at-i.har
stub/machines/machines-two-servers-one-window-id-picking-a-window-id-two-servers-share-draws-the-window-of-the-server-it-was-picked-on.har
stub/machines/machines-draw-the-machines-list-names-the-machine-with-its-session-count-and-how-many-of-those-are-in-a-pane-pr.har
stub/machines/machines-accounts-for-every-session-a-session-in-a-pane-the-drawn-layout-does-not-name-is-still-accounted-for-pr.har
stub/nav/issue-tabs-are-url-driven-and-keyboard-navigable-and-titles-follow-direct-issue-routes-pr.har
stub/nav/the-rail-s-new-issue-button-opens-the-create-dialog-preselecting-the-page-s-project-pr.har
stub/leaf-marks/no-mark-reaches-an-inline-leaf-in-a-past-version-of-the-spec-and-a-declaration-is-raw-html-pr.har
stub/keyboard-inbox/l-focuses-the-pane-and-escape-returns-from-it-where-the-pane-draws-the-question-as-a-card-pr.har
stub/keyboard-inbox/j-from-inside-the-reading-pane-leaves-the-focus-on-a-row-not-on-the-body-pr.har
stub/keyboard-inbox/inbox-selection-h-does-not-pull-the-reader-out-of-an-ask-they-are-answering-pr.har
stub/keyboard-inbox/inbox-selection-keys-still-work-with-a-pointer-ticked-checkbox-holding-focus-pr.har
stub/keyboard-inbox/inbox-selection-escape-inside-the-assignee-popover-closes-it-and-clears-nothing-pr.har
stub/keyboard-inbox/inbox-selection-escape-leaves-the-bulk-picker-for-the-row-it-was-opened-from-keeping-the-marks-pr.har
stub/keyboard-inbox/inbox-selection-escape-dismisses-a-refusal-the-reader-has-already-unticked-pr.har
stub/keyboard-inbox/inbox-selection-escape-from-a-pointer-opened-bulk-picker-goes-to-the-list-not-a-stale-row-pr.har
stub/keyboard-inbox/inbox-selection-each-row-s-controls-are-named-after-its-own-ask-pr.har
stub/keyboard-inbox/inbox-selection-a-mark-made-outside-the-agent-filter-does-not-count-inside-it-pr.har
stub/keyboard-inbox/inbox-selection-a-mark-made-under-a-wider-filter-neither-counts-nor-snoozes-once-its-row-is-out-of-the-list-pr.har
stub/keyboard-inbox/inbox-selection-a-bulk-snooze-refused-two-different-ways-names-the-first-reason-and-says-so-pr.har
stub/keyboard-inbox/l-moves-no-focus-below-1280-px-where-the-inbox-draws-no-reading-pane-pr.har
stub/keyboard-inbox/l-moves-no-focus-with-an-empty-list-where-no-row-is-selected-pr.har
stub/keyboard-inbox/lists-l-for-the-reading-pane-and-f-for-the-search-box-under-inbox-alone-pr.har
stub/layout/a-comment-deep-link-keeps-the-compact-review-panel-toggle-hit-testable-pr.har
stub/layout/tablet-keeps-the-conversation-readable-and-exposes-the-review-sheet-pr.har
stub/keyboard-palette/the-rail-s-search-control-shows-the-same-actions-as-the-keyboard-palette-pr.har
stub/keyboard-palette/shift-s-and-shift-m-toggle-the-sidebar-and-the-margin-and-the-choice-survives-a-reload-pr.har
stub/keyboard-palette/the-architecture-tab-offers-its-focused-component-s-open-row-and-not-its-movement-keys-pr.har
stub/keyboard-palette/the-arrows-keep-the-highlighted-row-in-view-when-the-list-is-longer-than-the-palette-pr.har
stub/keyboard-palette/the-inbox-offers-the-selection-s-snooze-but-not-the-keys-that-mark-and-clear-it-pr.har
stub/keyboard-palette/below-xl-the-margin-is-the-route-s-own-sheet-so-shift-m-and-its-row-change-nothing-pr.har
stub/keyboard-palette/g-d-opens-the-route-s-project-documents-from-an-issue-key-or-a-project-path-and-g-p-picks-a-project-pr.har
stub/keyboard-palette/keyboard-shortcuts-is-a-row-that-opens-its-own-dialog-and-a-project-is-a-row-of-the-bar-itself-pr.har
stub/keyboard-palette/on-a-short-window-the-palette-fits-the-screen-and-each-highlighted-row-shows-whole-pr.har
stub/keyboard-palette/a-list-row-s-own-row-runs-on-the-row-that-opened-the-palette-and-its-movement-keys-are-no-rows-pr.har
stub/keyboard-palette/a-nested-architecture-level-offers-up-one-level-and-not-the-keys-that-move-into-children-pr.har
stub/keyboard-palette/a-window-that-shrinks-under-an-open-palette-keeps-the-highlighted-row-in-view-pr.har
stub/keyboard-palette/a-fresh-open-starts-on-an-empty-query-so-it-lists-the-new-page-s-actions-pr.har
stub/keyboard-palette/a-board-card-s-row-runs-on-the-card-that-opened-the-palette-pr.har
stub/keyboard-palette/a-failed-palette-search-keeps-its-retry-action-pr.har
stub/keyboard-palette/a-focus-dependent-row-is-offered-survives-filtering-and-runs-on-the-row-that-opened-the-palette-pr.har
stub/keyboard-issue/with-every-band-collapsed-j-and-k-do-nothing-and-greys-them-and-opening-one-restores-both-pr.har
stub/keyboard-issue/the-project-list-view-roves-with-j-k-and-opens-the-focused-row-with-enter-and-o-pr.har
stub/keyboard-issue/j-and-k-cross-a-collapsed-band-instead-of-dead-ending-in-it-and-reach-its-rows-once-it-opens-pr.har
stub/keyboard-issue/the-board-lists-its-own-roving-keys-once-the-list-s-are-not-registered-while-it-shows-pr.har
stub/keyboard-issue/a-closed-issue-greys-the-shortcuts-its-header-disables-and-keeps-the-ones-it-does-not-pr.har
stub/keyboard/lists-the-registry-with-unavailable-rows-greyed-filters-live-and-escape-returns-to-the-row-pr.har
stub/keyboard/g-then-i-goes-to-the-inbox-showing-the-pending-chord-until-it-completes-pr.har
stub/keyboard/j-k-move-the-reading-column-s-selection-digits-pick-its-options-enter-and-escape-move-between-row-and-answer-y-copies-th.har
stub/keyboard/board-focus-roves-with-j-k-h-l-over-cards-empty-columns-and-the-done-rail-and-lists-the-board-and-project-scopes-pr.har
stub/keyboard/an-unfinished-chord-expires-after-a-second-and-the-next-key-stands-alone-pr.har
stub/inbox-search/inbox-search-the-text-narrows-inside-the-assignee-filter-agent-and-section-needs-you-and-leaves-the-sections-above-the-b.har
stub/inbox-search/inbox-search-the-header-holds-one-search-asks-box-which-f-puts-the-focus-in-pr.har
stub/inbox-search/inbox-search-the-row-last-clicked-and-the-row-under-the-pointer-drop-with-the-rest-pr.har
stub/inbox-search/inbox-search-the-band-counts-and-the-row-ordinals-count-the-narrowed-list-pr.har
stub/inbox-search/inbox-search-the-box-keeps-the-focus-through-a-word-that-matches-no-row-pr.har
stub/inbox-search/inbox-search-escape-leaves-a-column-held-open-over-a-hidden-row-for-the-row-l-was-pressed-on-pr.har
stub/inbox-search/inbox-search-escape-leaves-the-box-for-the-selected-row-and-clearing-it-restores-every-row-pr.har
stub/inbox-search/inbox-search-text-matching-no-row-says-so-ahead-of-every-other-empty-line-pr.har
stub/inbox-search/inbox-search-a-step-that-moves-nothing-inside-a-held-column-leaves-escape-its-way-back-pr.har
stub/inbox-search/inbox-search-clear-agent-filter-keeps-the-typed-text-and-the-list-it-narrows-pr.har
stub/inbox-search/inbox-search-a-marked-row-the-box-hides-leaves-the-bulk-count-and-comes-back-marked-pr.har
stub/inbox-search/inbox-search-a-question-on-a-project-document-is-found-by-a-word-of-the-document-s-name-pr.har
stub/inbox-search/inbox-search-without-a-reading-column-the-drawer-s-box-narrows-its-own-list-writes-no-address-and-leaves-l-idle-pr.har
stub/inbox-search/inbox-search-without-a-reading-column-the-box-narrows-the-short-rows-at-1024-px-and-at-390-px-pr.har
stub/inbox-search/inbox-search-the-typed-text-rides-in-the-address-cut-to-the-cap-and-survives-a-reload-and-j-pr.har
stub/inbox-search/inbox-search-two-words-keep-the-rows-holding-both-matched-on-the-key-the-title-the-question-and-the-author-pr.har
stub/issue-header-layout/today-s-issue-header-below-its-title-with-details-closed-is-at-most-360-px-tall-at-1280-px-and-560-at-360-pr.har
stub/issue-header-layout/every-issue-tab-lies-inside-the-tab-list-and-the-viewport-and-opens-its-panel-at-360-and-1280-px-pr.har
stub/indented-code-whitespace-lines/an-indented-code-block-s-trailing-whitespace-lines-stay-in-the-block-and-spread-nothing-in-a-past-version-of-the-spec-pr.har
stub/inbox-view/each-of-the-five-fields-filters-bands-and-orders-the-list-pr.har
stub/inbox-view/the-divider-resizes-the-two-columns-the-width-survives-a-reload-and-the-pane-opens-at-about-60-pr.har
stub/inbox-view/a-band-folds-and-stays-folded-and-a-thread-the-reader-has-read-stays-in-the-list-pr.har
stub/inbox-view/a-row-wears-its-marks-without-overlap-shows-its-issue-key-whole-and-the-bar-holds-the-switch-filter-view-and-more-with-n.har
stub/inbox-reading-pane/the-arrow-keys-j-k-enter-and-item-drive-the-reading-pane-pr.har
stub/inbox-reading-pane/the-reading-pane-shows-an-anchored-question-and-a-question-in-no-document-as-cards-pr.har
stub/inbox-reading-pane/below-1280-px-the-inbox-reads-the-row-it-opens-in-place-of-the-list-and-the-drawer-keeps-the-card-phone-pr.har
stub/inbox-reading-pane/a-short-row-s-checkbox-takes-a-press-anywhere-in-a-44-px-square-beside-the-column-and-below-it-phone-pr.har
stub/inbox-threads/the-type-filter-counts-and-narrows-the-one-list-of-asks-approvals-replies-and-agent-messages-pr.har
stub/inbox-threads/below-1280-px-a-deleted-root-s-line-ends-in-an-ellipsis-inside-the-row-s-title-however-long-the-deleting-name-phone-pr.har
stub/inbox-threads/the-old-replies-address-opens-the-inbox-on-its-reply-rows-under-one-inbox-count-pr.har
stub/inbox-grouping/the-list-bands-by-priority-and-by-whose-turn-it-is-and-its-rows-stay-one-flat-keyboard-list-pr.har
stub/inbox-drawer/over-an-issue-page-the-drawer-opens-from-the-header-keeps-its-page-and-escape-returns-focus-to-the-button-pr.har
stub/inbox-drawer/i-toggles-the-drawer-is-listed-in-and-is-not-offered-on-the-inbox-page-itself-pr.har
stub/inbox-approval-layout/an-opened-approval-s-pane-never-grows-shorter-from-its-skeleton-to-its-document-s-text-and-a-resize-of-it-raises-no-wind.har
stub/hover-preview/hovering-a-board-card-previews-the-issue-and-moving-onto-the-card-keeps-it-open-pr.har
stub/hover-preview/hovering-a-dispatch-reference-in-a-comment-previews-the-target-issue-escape-closes-it-pr.har
stub/hover-preview/a-card-survives-a-held-button-drag-that-leaves-its-reference-and-comes-back-pr.har
stub/hover-preview/a-card-survives-a-held-button-move-from-the-card-back-onto-its-reference-pr.har
stub/external-links/an-unsafe-stored-external-link-is-rendered-as-inert-text-pr.har
stub/emphasis-beside-a-tilde/an-asterisk-beside-a-tilde-emphasizes-as-the-engine-reads-it-in-a-past-version-of-the-spec-pr.har
stub/block-references/two-paragraphs-of-one-document-version-citing-an-issue-are-two-rows-under-that-document-each-linked-to-its-block-pr.har
stub/block-references/a-block-of-another-document-citing-a-block-shows-as-that-document-s-row-linked-to-the-citing-block-pr.har
stub/block-references/a-comment-citing-two-blocks-of-the-shown-document-is-two-rows-each-linked-to-the-block-it-cites-pr.har
stub/agent-name/a-long-agent-name-with-no-space-never-widens-the-conversation-tab-pr.har
stub/agent-name/a-claimed-list-row-and-board-card-open-their-issue-by-keyboard-and-the-claim-s-agent-link-opens-the-agent-pr.har
`),
	}
}
