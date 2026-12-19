# Hub literal census (INFRA-7486 R14): testServerOptions, DepsInput, Deps, bootConfig

Workspace: /legion/workspaces/cybermonklabs/legion/infra-7486.hubs (main b53a7a8dc628). D/ = packages/envoy/internal/dispatch/, C/ = packages/envoy/cmd/dispatch/.
Written to local:// because this agent has no shell and cannot write under $TMPDIR.

## Method (so the numbers can be re-derived)
- A "literal that sets field f" = a match of `testServerOptions\{(?:[^{}]|\n|\{(?:[^{}]|\n|\{[^{}]*\})*\})*?\bf:` in D/api. The body cannot cross the literal's closing brace and skips nested `{...}` values (3 levels), so only top-level keys count.
- Literal counts are exact sums of F(k) = "files holding >= k such literals", read from grep's file total for `(?:LIT[\s\S]*?){k}` (skip past the end). Total = sum over k of F(k).
- Total literal count 1524 in 493 files comes from the CodeGraph index (`unresolved_refs`, reference_name 'testServerOptions', kind 'instantiates'). Its per-file distribution matches grep's F(1) and F(9..13) exactly.
- Module owners: the prior scout's (local://hubs-go-research.md sections 5-7). [J] = judgment call.

## 1. testServerOptions (D/api/server_test.go:145-436), 79 fields

Totals: 1524 literals in 493 files. Empty `testServerOptions{}`: 511 in 215 files. Non-empty: 1013 in 320 files.

| shape | fields moved into module structs | literals that break | files |
|---|---|---|---|
| A. scout owners (21 platform fields direct) | 58 | 675 | 269 |
| R. recommended: A, but settle, identity, documentClock stay direct | 55 | 447 | 162 |
| non-empty literals that set only platform fields under A | - | 338 | - |
| non-empty literals that set no moved field under R | - | 566 | - |

F(k) series. A: 269,118,67,43,29,24,20,16,14,10,10,8,6,6,5,4,4,4,4,2, then 1 for k=21..32, 0 at 33. R: 162,72,41,30,20,18,15,12,10,8,8,6,5,5,5,4,4,4,4,2, then 1 for k=21..32.

Worst files (literals that break).
A: spec_form_terms_routes_test.go 32, agent_interrupts_test.go 20, live_agent_test.go 19, search_meaning_test.go 19, spec_form_routes_test.go 15, issue_dependencies_test.go 14, decision_entries_test.go 12, spec_form_terms_containers_test.go 12, spec_form_visible_test.go 11, related_cross_project_test.go 11 (165 of 675).
R: spec_form_terms_routes 32, agent_interrupts 20, live_agent 19, search_meaning 19, spec_form_routes 15, spec_form_terms_containers 12, spec_form_visible 11, related_cross_project 11 (139 of 447). issue_dependencies (14) and decision_entries (12) set only settle, so they leave the list under R.

Per module (a literal counts once per module it touches; the sum exceeds the union by the cross-module literals: 59 under A, 22 under R):

| module | A: literals / files | R: literals / files |
|---|---|---|
| documents | 332 / 128 | 113 / 27 |
| search | 122 / 45 | 122 / 45 |
| identity | 75 / 52 | 29 / 17 |
| agents | 54 / 9 | 54 / 9 |
| issues | 39 / 19 | 39 / 19 |
| posts | 36 / 17 | 36 / 17 |
| github | 25 / 18 | 25 / 18 |
| delivery | 11 / 9 | 11 / 9 |
| going | 11 / 5 | 11 / 5 |
| graph | 11 / 5 | 11 / 5 |
| checks | 8 / 7 | 8 / 7 |
| Rewrite/Define | 6 / 6 | 6 / 6 |
| projects | 4 / 3 | 4 / 3 |

Cross-module literals under R (22 extra counts): routes_v2_tour_fixtures_test.go:94 (6 modules), read_class_drive_seed_test.go:141 (4), project_repositories_test.go:49 and :270, project_repositories_reader_test.go:85, check_states_test.go:122, results_read_only_test.go:1564, forward_merges_test.go:101, merge_bot_shadow_checks_test.go:117, merge_bot_shadow_test.go:179, issue_link_window_test.go:208, status_change_test.go:709, visual_shot_reads_test.go:531, search_project_access_test.go:80, search_record_test.go:1139, search_records_callers_test.go:45 (2 each).

### 1a. Field table
Use in buildTestServer (D/api/server_test.go:569-751): DI = into the DepsInput literal (635-698); DOC = into docs.Deps of the document service (603-606); DEPS = assigned to deps after NewDeps (702-713); SRV = assigned to the registered *server (716-735); SETUP = other setup.
n/s = literal count not swept: a platform field stays direct and breaks nothing. Its file count is exact.

| line | field | module | use in buildTestServer | literals | files |
|---|---|---|---|---|---|
| 149 | newIssueLabel | issues | DI NewIssueLabel (640) | 2 | new_issue_settings 2 |
| 150 | newIssueSession | issues | DI NewIssueSession (641) | 2 | new_issue_settings 2 |
| 153 | specRoots | documents | DI SpecForm via specFormOn (642) | 91 | 14: spec_form_terms_routes 32, spec_form_routes 15, spec_form_terms_containers 12, spec_form_visible 11, spec_form_reader 5, spec_form_carry 4, spec_form_terms_carry 3, spec_form_reopen 2, spec_form_workload 2, answer_node, ask_event_scope, spec_form_bound, spec_form_lines, spec_form_terms_work 1 |
| 154 | testHooks | platform | DI TestHooksEnabled (654) | n/s | 36 |
| 158 | searchItemsWorkerRuns | search | DEPS (703) | 2 | read_class_drive_seed:141, search_deleted_post:23 |
| 162 | servedOrigins | platform | DI (644), origins for DOC (598) | n/s | 1 |
| 163 | formerOrigins | platform | DI (645), origins (598) | n/s | 1 |
| 166 | store | platform | SETUP database (582-585) | n/s | 86 |
| 169 | ciStamps | checks | DI CIStamps (639) | 3 | no_reach:480, read_class_drive_seed:141, routes_v2_tour_fixtures:94 |
| 172 | mergeWindowRepos | delivery | DI (648) | 6 | issue_link_intent:42, issue_link_window:56,208, merge_bot_shadow_checks:117, merge_bot_shadow:179, read_class_drive_seed:141 |
| 175 | mergeWindowQueueCaps | delivery | DI (692) | 1 | read_class_drive_seed:141 |
| 178 | noMergeBot | delivery | DEPS MergeBot=nil (711-713) | 3 | merge_bot_journal:79, merge_bot_shadow:551, merge_bot_staging:206 |
| 179 | conflictWorker | delivery | DI (649) | 1 | forward_merges:101 |
| 183 | app | github | DI App (650) | 24 | 17 (results_test 7, github_snippet_authority 2, others 1) |
| 184 | githubAPIBase | github | DI (651) | 25 | 18 (app's 17 plus forward_merges:101) |
| 187 | githubOAuth | github | DI (653) | 1 | read_class_drive_seed:141 |
| 194 | settle | documents, direct under R | DOC Settle (571-577; default 20 ms; refused beside documentClock) | 218 | 102: issue_dependencies 14, decision_entries 12, two files with 9 |
| 197 | deferBlockIndexBlocks | documents | DOC (605) | 0 | set only by assignment, as_of_results_test.go:452 |
| 207 | documentClock | documents, direct under R | DOC Clock (604) | 26 | 16: interactions 5, parent_status_rule 3, id_prefix 2, issue_read_cost 2, late_index_publication 2, node_facts 2, ten files with 1 |
| 210 | oidc | identity | DI OIDC (670) | 23 | 12: oidc_actor 6, covered_repositories 3, broker_token 2, node_state_settle 2, project_repositories 2, project_repositories_reader 2, caller_introspection, issue_assignee, live_socket_cutover, reasoning_attribution, routes_v2_tour_fixtures, status_change 1 |
| 216 | brokerTokens | identity | SETUP built on the database (594-597), DI (671) | 3 | live_socket_cutover:120, person_identity:327, routes_v2_tour_fixtures:94 |
| 222 | agentSecretsURL | identity | DI (672) and its token file (627-630) | 5 | acting_agent:560, approve_only_state_routes:95, broker_token_approve:123, routes_v2_tour_fixtures:94, visual_shot_reads:531 |
| 225 | identity | identity, direct under R | DI Identity; default headerIdentity (616-619) | 50 | 41 (8 hold 2, 1 holds 3) |
| 228 | envoyURL | platform (listener client) | DI EnvoyURL (656), EnvoyAccountTokenFile (661) | n/s | 75 |
| 231 | envoyTimeout | platform | DI (657) | n/s | 11 |
| 234 | persistence | documents | DOC Persistence (591-592) | 7 | live_events_horizon 2, rebuild 2, repository_applicability, retire_threads, xid_window 1 |
| 238 | documentSocket | documents | DOC Identity (600-601) | 9 | private_project_document_socket 4, spec_form_reopen 2, answer_node, block_index_owed, spec_form_visible 1 |
| 242 | documentLogger | documents | DOC Logger (605) | 3 | artifact_removal_whole 2, retire_walkers 1 |
| 247 | logger | platform | DI Logger (694) | n/s | 34 |
| 250 | agentStream | agents | DI (674) | 54 | 9: agent_interrupts 20, live_agent 19, agent_stream_history 8, live_socket_shutdown 2, live_agent_replay, lone_cr_identifier_writes, read_class_drive, routes_v2_tour_fixtures, test_hooks_fanout 1 |
| 256 | agentPublisher | posts [J agents] | DI; default recorder (620-626, 675) | 4 | message_queue_publish 4 |
| 257 | noAgentPublisher | posts | DI AgentPublisher=nil (622) | 5 | delivery_queued, message_accept, message_queue_publish, message_unknown_session_no_bus, messages 1 |
| 260 | embedder | search | DI (676) | 119 | 44: search_meaning 19, related_cross_project >= 10, search_meaning_bound >= 8 |
| 264 | answerer | going | DI (677) | 10 | search_record 5, going_routes 2, going_answer, search_project_access, search_records_callers 1 |
| 267 | files | platform | DI (678) | n/s | 11 |
| 273 | lifetime | platform | SETUP register lifetime (578-581, 715) | n/s | 7 |
| 279 | clock | platform | DI Clock (693) | n/s | 64 |
| 283 | pageWaits | delivery | DEPS Attributor.WithPageWaits (708-710) | 1 | results_read_only:1564 |
| 287 | streamHeartbeat | platform | DI (655) | n/s | 2 |
| 291 | takeoverWindow | posts [J platform] | DI ListenerTakeoverWindow; default testTakeoverWindow (662) | 11 | comment_mention_takeover 4, message_queue_publish 4, listener_takeover 3 |
| 293 | defineBound | Rewrite/Define | DI (663) | 1 | rewrite_define:343 |
| 297 | tracer | platform | SETUP traced pool (586-588) | n/s | 54 |
| 300 | liveSocketAge | platform | DEPS (702) | n/s | 1 |
| 305 | liveSocketClock | platform | DEPS (704) | n/s | 7 |
| 309 | liveSocketPingClock | platform | DEPS (705) | n/s | 4 |
| 313 | goingStreamPollClock | going | DEPS (706) | 1 | going_routes:485 |
| 317 | bodyDrainClock | platform | DEPS (707) | n/s | 2 |
| 320 | liveKinds | platform | SRV maps.Copy (716) | n/s | 2 |
| 323 | dashboardEntry | platform | DI (679) | n/s | 1 |
| 326 | rewriteDefine | Rewrite/Define | DI (680) | 6 | define_burst, deleted_document_reads, private_project_documents, rewrite_define, routes_v2_tour_fixtures, test_model 1 |
| 329 | testModels | Rewrite/Define | DI (681) | 1 | test_model:63 |
| 332 | buildCommit | platform | DI (682) | n/s | 5 |
| 336 | dashboardAssets | platform | DI (684) | n/s | 4 |
| 340 | browserPeers | documents | DOC Identity (600-601) | 8 | decision_node 4, block_edits, closed_settlement_run, rank_close_refusal, repository_applicability 1 |
| 344 | duplicateBound | issues | SRV (717) | 7 | near_copy_checks 4, duplicates, issue_cross_project_dependencies, related_check 1 |
| 348 | referencesBound | graph | SRV; default testReferencesClosureBound (718) | 4 | references 2, references_linked_into, v2_references_bound 1 |
| 350 | issueMapWalkLimit | issues | SRV if > 0 (719-721) | 4 | issue_map 4 |
| 354 | inboxStatementBound | posts [J asks] | SRV (722) | 5 | v2_marks_race 4, inbox_read 1 |
| 358 | searchHedgeAfter | search | DI (689) | 3 | search_meaning_bound 2, search_record 1 |
| 363 | slotWait | search | SRV (724) | 6 | search_busy 4, search_meaning_unindexed_kinds 2 |
| 367 | cutStatementBound | search | SRV (723) | 4 | search_as_of_oracle 2, search_as_of_reads 2 |
| 371 | claimWalkStatement | issues | SRV (725) | 3 | issue_claim 3 |
| 376 | claimWalkBound | issues | SRV (726) | 4 | issue_claim 4 |
| 382 | mentionLookupBound | posts | SRV (727) | 1 | comment_delivery_sender:924 |
| 388 | processLiveWindow | checks | SRV (728) | 3 | ci_reconcile_passes 2, routes_v2_tour_misc 1 |
| 392 | afterIssueLoad | issues | SRV (729) | 2 | issue_link_window:208, issue_resolved_events:812 |
| 399 | relatedBound | search | SRV withRelatedBound (735) | 3 | related_routes, related_trees, suggestion_offers 1 |
| 403 | outboxPublishes | posts | DI (685) | 13 | comment_mention_refresh_race 3, comment_mention_lost_refresh 2, comment_mention_role 2, comment_mention_rule_read 2, comment_mention_held, comment_mention_order, comment_mention_takeover, kept_role_mention_order 1 |
| 406 | metrics | platform | DI (686) | n/s | 9 |
| 408 | issueCreateScope | issues | DI (687) | 4 | issue_create_scope 4 |
| 411 | projectRepositoryReaders | projects | DI (688) | 4 | project_repositories 2, project_repositories_reader, routes_v2_tour_fixtures 1 |
| 413 | parentStatusRule | issues | DI ParentStatusRule{on:} (690) | 14 | status_change 6, parent_status_rule 3, own_dismiss, private_project_sweep, private_project_writes, xid_fixture, xid_window 1 |
| 417 | listenerRosterUncached | issues [J agents] | DI (691) | 2 | conditional_reads_v1:147, visual_shot_reads:531 |
| 421 | ciRecords | checks | DI (695) | 2 | check_states_handoff:302, check_states:122 |
| 422 | checkStatesCurrentHeadExpiry | checks | DI (697) | 1 | check_states:122 |
| 425 | questionMapETagKeys | graph | DI; default testSigningKey.Derive (631-634, 683) | 4 | question_map_conditional 4 |
| 429 | questionBlocksCache | graph | SRV if non-nil (730-732) | 1 | question_map_conditional:1029 |
| 431 | questionMapHooks | graph | SRV (733) | 1 | question_map_conditional:1029 |
| 435 | graphExcerptLogs | graph | SRV (734) | 2 | graph_excerpt_comments 2 |

### 1b. Other ways fixtures enter (only keyed literals break under embedding)
- No functional options: no `func(*testServerOptions)`, `[]testServerOptions` or `*testServerOptions` anywhere in D/.
- Helpers that take options and set fields by assignment (promotion keeps them compiling): newBrokerTokenRigOn broker_token_test.go:321 (serving.brokerTokens =), newApproveOnlyRig approve_only_token_test.go:64, newPrivateProjectRig private_project_writes_test.go:75, newPrivateDocumentRig private_project_documents_test.go:116, newControllerAPIRig project_controller_test.go:24, newLiveSocketRig live_socket_test.go:46 (options.lifetime =), newTakeOverWindowServer message_queue_publish_test.go:42 (options.clock =), claimHandlerOn issue_claim_test.go:99 (options.envoyURL =), seedInboxReadOn inbox_read_test.go:171, newIssueMapFixtureWithOptions issue_map_test.go:33, newConditionalQuestionMapServer question_map_conditional_test.go:40, newSearchAtCutWorldWith search_as_of_test.go:101 (options.embedder =), newSpecFormTree spec_form_fixtures_test.go:40, clonedSpecFormTree spec_form_terms_containers_test.go:33 (reads options.specRoots), newStatusChangeRigWith status_change_test.go:61 (options.documentClock =), newXidFixture xid_fixture_test.go:95, newOwedSpecRigOn block_index_owed_test.go:60, linkedRepositoriesGitHubWith results_test.go:1187, newStoppableTestServer server_test.go:544 (options.lifetime =).
- Helpers that return a keyed options literal (each counted above as one literal): architectureAppOptions architecture_source_test.go:213 (app, githubAPIBase), nearCopyVerdictOptions duplicates_test.go:98 (clock, settle, duplicateBound), (*collaboratorsListener).serve issue_collaborators_test.go:105, results_test.go:862 (app, githubAPIBase).
- Module-named helpers in server_test.go: sharedAgentTokens :104 (identity), withDocumentService :118 (documents; wraps a DepsInput), TestNewDepsRefusesAnInputWithNoDocumentService :136 (documents), testTakeoverWindow :444 (posts), testReferencesClosureBound :453 (graph), testServerURL :457 and testOrigins :462 (platform), testSigningKey :465, headerIdentity :468, seedPeople :473 (identity), testEnvoyAccountTokenFile :502 (platform listener). Elsewhere: specFormOn spec_form_test.go:64 (documents), accountTokenFile credential_requests_test.go:39 and stubBrokerTokens broker_token_test.go:332 (identity).
- Per-feature fixture files already in D/api (the naming to follow): spec_form_fixtures_test.go, routes_v2_tour_fixtures_test.go, results_daemon_fixtures_test.go, ask_anchor_fixtures_test.go, approval_reader_fixtures_test.go, priority_fixture_test.go, priority_id_fixture_test.go, xid_fixture_test.go, results_after_merge_rig_test.go, results_head_rule_rig_test.go, read_class_drive_rig_test.go, rank_across_projects_rig_test.go, legion_rig_test.go, search_project_access_helpers_test.go, event_horizon_helpers_test.go. No testhelpers_*_test.go.

## 2. DepsInput (D/api/server.go:434-595, 62 fields): 43 keyed literals

Kept direct: Store, Identity, AgentTokens, ServerURL, ServedOrigins, FormerOrigins, Envoy*, Docs, Events, Files, TestHooksEnabled, StreamHeartbeat, Horizon*, Metrics, Dashboard*, BuildCommit, Clock, Logger, plus the [J] fields WhoamiOrigins, ResolveWriteDestinations, ListenerTakeoverWindow.

| literal | fields set | breaks? (module) |
|---|---|---|
| D/api/server_test.go:635 (buildTestServer) | 54 keys | yes (every module) |
| D/routes/router.go:358 (production) | 58 keys: all but Clock, Logger, StreamHeartbeat, EnvoyTimeout | yes (every module) |
| D/api/issue_ask_repair_test.go:97 | Store, Identity, AgentTokens, Docs, ServerURL, SpecForm | yes (documents) |
| D/api/spec_form_test.go:53 | SpecForm, Docs | yes (documents) |
| D/api/new_issue_settings_test.go:71, :75, :79 | NewIssueSession; NewIssueLabel; both | yes x3 (issues) |
| D/api/document_socket_heartbeat_test.go:85 | shared + BrokerTokens | yes (identity) |
| D/api/contract_test.go:212 | shared + AgentSecretsURL, AgentSecretsTokenFile | yes (identity) |
| D/api/events_identity_test.go:132 | shared + AgentStream | yes (agents) |
| D/api/test_hooks_fanout_test.go:233 | shared + AgentStream | yes (agents) |
| packages/envoy/cmd/listener/dispatch_role_route_test.go:239 | shared + AgentPublisher | yes (posts) |
| D/api/whoami_origins_test.go:53 | shared + WhoamiOrigins | only if WhoamiOrigins moves [J identity] |
| D/api/write_recipients_test.go:116 | shared + ListenerTakeoverWindow, ResolveWriteDestinations | only if either [J] field moves |
| 29 others: D/api approval_carry_newer:94, artifact_version_blocks:550, block_path:374, credential_requests:72, delivery_live_hub:2743, document_read_one_version:131, event_stream_relay:54, events_identity:92 and :333, files:192, :246, :315, iap_socket:339, interactions:57, issue_close_asks:691, search_bench:87, served_origins_readers:76, server_test:139 (empty), :1228, :2579, spec_form:57, subscribers:207; C/settings_test.go:991; packages/envoy/cmd/listener/dispatch_resolution_test.go:382; D/deliveryaudit/deliveryaudit_test.go:181; D/deliveryrank/writers_test.go:146; D/graphcensus/writers_rig_test.go:159; D/outbox/answer_parties_test.go:45; D/outbox/role_undelivered_notes_test.go:41 | shared fields only | no |

Total: 12 of 43 break (14 if the [J] fields move). Assignments after a literal (contract_test.go:218 input.BrokerTokens; credential_requests_test.go:81-82) keep compiling.
Moving Identity and AgentTokens into an identity struct would break 38+ of the 43, since nearly every literal sets them: keep them direct.

### 2a. What NewDeps reads (server.go:599-728) and how DepsInput maps to Deps
NewDeps reads all 62 DepsInput fields.
- 44 copied 1:1 into the same-named Deps field: Store, Identity, AgentTokens, CIStamps, WhoamiOrigins, Docs, Embedder, Answerer, RewriteDefine, TestModels, Events (defaulted 623-625), ResolveWriteDestinations, GitHubOAuth, MergeWindowRepos, MergeWindowQueueCaps, ConflictWorker, OIDC, BrokerTokens, AgentStream, AgentPublisher, IssueCreateScope, ProjectRepositoryReaders, SearchHedgeAfter, SearchItemsWorkerRuns, Files, TestHooksEnabled, RouteRosterTTL, ListenerTakeoverWindow, DefineBound, HorizonStallAfter, HorizonWarnEvery, ListenerRosterUncached, OutboxPublishes, CIRecords, Metrics, AnswersLatency, DashboardEntry, BuildCommit, QuestionMapETagKeys, DashboardAssets, Clock, ParentStatusRule, Logger, CheckStatesCurrentHeadExpiry.
- 4 transformed into the same-named field: NewIssueLabel and NewIssueSession (trimmed and validated, 600-606), SpecForm (*SpecForm to value; NewSpecForm builds one when nil, 614-622), StreamHeartbeat (default, 662-665).
- 14 with no Deps field, combined many-to-one: ServerURL + ServedOrigins + FormerOrigins -> Deps.Origins (613; also feeds the SpecForm build); EnvoyURL + EnvoyToken + EnvoyAccountTokenFile + EnvoyGoogleAudience + EnvoyTimeout (+ Clock) -> Deps.Envoy (626-643); App + GitHubAPIBase + GitHubRate (+ Store) -> Deps.GitHub (647-653); GitHubTokenKeys (+ Store) -> Deps.GitHubConnections (654-657); AgentSecretsURL + AgentSecretsTokenFile -> Deps.AgentSecrets (658-661).
- Built across modules: Architecture = architecture.NewImporter(Store, github, Events) needs github's client; Attributor = delivery.NewAttributor().WithMergeWindow(MergeWindowRepos); MergeBot = mergebotstore.New(Store.Pool) after the literal (724-726).
- 15 Deps-only fields: Origins, Envoy, GitHub, GitHubConnections, Architecture, Attributor, MergeBot, AgentSecrets, ReferenceReadGate, LiveSocketAge, LiveSocketClock, LiveSocketPingClock, GoingStreamPollClock, BodyDrainClock, PollClock.

## Deps (D/api/server.go:104-428): literals that set a module field
Package api: server.go:666 (NewDeps), agent_interrupts_test.go:489 and :1495 (AgentStream), publisher_shutdown_test.go:57 (AgentPublisher), comment_mention_logger_test.go:51 (OutboxPublishes). No qualified api.Deps or dispatchapi.Deps literal outside api sets a module field (grep over packages/envoy). So 5 literals break while Store, Identity, AgentTokens, Docs, Events, Envoy, Clock, PollClock, TestHooksEnabled and LiveSocketAge stay direct.

## 3. bootConfig (C/boot_config.go:20-444, 114 fields): 13 non-empty keyed literals in 7 files
The index counts 100 instantiations in 11 files; the other 87 are `bootConfig{}`.

| literal | fields set | breaks? (module) |
|---|---|---|
| C/boot_config_core.go:35 (resolveBootCore, non-test) | platform: DatabaseURL, NATSDisabled, TestHooksEnabled, WebDist, FileStoreBucket, EnvoyToken, EnvoyAccountTokenFile, EnvoyGoogleAudience; projects: ProjectOwnerFallback; issues: NewIssueLabel, NewIssueSession; documents: SpecRoots; github: GitHubAPIBase; identity: SignInIssuer, SignInClientID, SignInClientSecret, SignInGroup, SignInDomain, DevSignInSharedKey, InsecureCookie; legion: LegionStateTokenDir | yes (6 modules) |
| C/subcommands.go:866 (non-test) | DevSignIn | yes (identity) |
| C/merge_bot_broker_test.go:40 | GitHubAPIBase; MergeBotModes, MergeBotGroupSizes, MergeBotBroker | yes (github, delivery) |
| C/merge_bot_broker_test.go:258 and :558 | MergeBotModes | yes x2 (delivery) |
| C/merge_bot_broker_test.go:299 | MergeWindowRepos, MergeBotModes | yes (delivery) |
| C/merge_bot_test.go:34 | MergeBotModes, MergeBotGroupSizes | yes (delivery) |
| C/merge_window_every_test.go:39 | MergeBotModes | yes (delivery) |
| C/service_token_log_test.go:28, :36, :42 | OIDCIssuers, OIDCAudience | yes x3 (identity) |
| C/settings_test.go:947 | SettleDelay, MarkWait, UnrecordedMarkTTL, EditNoticeQuiet, MaxLiveRooms, MaxDocConnections (documents); TestHooksEnabled | yes (documents) |
| C/settings_test.go:982 | ServedOrigins, FormerOrigins | no (platform) |

Total: 12 of 13 break, 2 of them non-test. Per module: delivery 6, identity 5, documents 2, github 2, issues 1, projects 1, legion 1. Worst files: merge_bot_broker_test.go 4, service_token_log_test.go 3.
Resolver code: resolveBootCore boot_config_core.go:30 (the literal at 35-56, then `boot.X =` assignments), resolveBootTestSettings boot_config_testing.go:19 (a table of {name, &boot.X}; pointers through promotion keep compiling), resolveBootFeatures boot_config_features.go:28. Only the literal at core.go:35 has to be cut up.
No reflect over bootConfig, Deps or DepsInput. The one reflect call is reflect.DeepEqual(deps.SpecForm, form) at spec_form_test.go:54, a field read.

## 5. git share since 2026-12-05: NOT RUN
This agent has no shell, the workspace shows no readable .git, and the GitHub API answers 403. Earlier figures (spec dispatch://INFRA-7486/spec@v27, quoted in local://hubs-go-research.md section 8; 2026-12-04..18; 524 server commits): server.go 55 commits, boot_config.go 30, server_test.go 28. Commands for the main agent (run one at a time):

    for f in packages/envoy/internal/dispatch/api/server.go packages/envoy/cmd/dispatch/boot_config.go packages/envoy/internal/dispatch/api/server_test.go; do
      echo "== $f: $(git log --first-parent main --since=2026-12-05 --format=%h -- "$f" | wc -l) commits"
      git log --first-parent main --since=2026-12-05 -p -U0 --format= -- "$f" | grep '^@@' | sed -E 's/^@@[^@]*@@ ?//' | sort | uniq -c | sort -rn | head -15
    done

.gitattributes sets no Go diff driver, so a hunk header is the nearest earlier line that starts with a letter: `type Deps struct {`, `type DepsInput struct {`, `func NewDeps(input DepsInput) (Deps, error) {`, `type testServerOptions struct {`, `func buildTestServer(...`, `type bootConfig struct {`. Count those lines.
