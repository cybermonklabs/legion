package textreaders

// Class is why a raw read stays.
type Class int

const (
	// ChangesWithTheFormat is a read that changes in the change that makes the server write the
	// Cloud form: one that main added after a159b46f, or a writer test that asserts the text form.
	ChangesWithTheFormat Class = iota + 1
	// OlderBuilds is a reader of older builds' logs, which hold text lines.
	OlderBuilds
	// OwnLogger is a test's read of a logger it builds itself, which writes the form the test
	// chose, or a parser's text fixtures.
	OwnLogger
)

// Entry is why the raw reads of one text stay in one file: their class, the evidence of it, which
// is prose nothing reads, and their count, the number of places in the file where the text stands
// over a raw read's key, which the entry admits and no more.
type Entry struct {
	Class    Class
	Evidence string
	Reads    int
}

func (e Entry) admitting(reads int) Entry {
	e.Reads = reads
	return e
}

// TextReaders is the census of the raw reads the rule admits: each file, by its path within
// packages/envoy, and the text of the reads it admits there, with their class, their evidence and
// their count. A raw read is admitted where the text stands over its key, up to the entry's count
// of such places in the file. An entry that admits fewer reads than its count, or whose file is
// gone, fails no check: the analyzer's flag stale reports it (the package comment says how to run
// it), so whoever converts a read takes its entry out, or whoever merges main next does.
var TextReaders = map[string]map[string]Entry{
	"cmd/dispatch-write-counts-test/main.go": {
		`msg="dispatch: listening"`: mainAddedInWriteCounts,
	},
	"cmd/dispatch/boot_repairs_multiprocess_test.go": {
		`msg="dispatch: parent status repair finished"`: mainAddedInMigrateStep,
	},
	"cmd/dispatch/ci_reads_at_boot_e2e_test.go": {
		`msg="dispatch ci intake: messages left the stream before Dispatch read them"`: mainAddedInEventFedCI.admitting(3),
		`msg="dispatch delivery: delivery is not configured`:                           mainAddedInEventFedCI,
		`msg="dispatch: CI-results repair pass"`:                                       mainAddedInEventFedCI,
		`msg="dispatch: merge group cancel on"`:                                        mainAddedInEventFedCI,
		`msg="dispatch: merge window pass"`:                                            mainAddedInEventFedCI,
		`msg="dispatch: merge window reconcile pass"`:                                  mainAddedInEventFedCI,
		`msg="webhook redelivery sweep"`:                                               mainAddedInEventFedCI,
	},
	"cmd/dispatch/ci_reads_at_boot_lane_e2e_test.go": {
		`msg="dispatch ci `: mainAddedInEventFedCI,
	},
	"cmd/dispatch/connection_budget_start_test.go": {
		`msg="dispatch: connection budget"`:           mainAddedConnectionBudget.admitting(8),
		`msg="dispatch: listening"`:                   mainAddedConnectionBudget,
		`msg="dispatch: no connection budget is set"`: mainAddedConnectionBudget.admitting(3),
		`msg="dispatch: resolve boot config"`:         mainAddedConnectionBudget,
	},
	"cmd/dispatch/connection_budget_test.go": {
		`msg="dispatch: register this server process"`: {OwnLogger, "rows of outOfConnections, which reads Postgres's refusal by its SQLSTATE in any form of the line; the text rows are its fixtures", 2},
	},
	"cmd/dispatch/decision_test.go": {
		`msg="dispatch: no decision model configured, so the command bar decides nothing"`: ownDefaultLogger,
	},
	"cmd/dispatch/decisions_step_test.go": {
		`msg="dispatch: decisions step counted what it owes"`: {OwnLogger, "the decision step logs through slog's text handler on the test's own buffer (slog.NewTextHandler)", 1},
	},
	"cmd/dispatch/embedder_test.go": {
		`msg="dispatch: meaning search embeds through Azure AI Foundry"`: ownDefaultLogger,
		`msg="dispatch: meaning search unavailable"`:                     ownDefaultLogger,
	},
	"cmd/dispatch/envoy_config_move_test.go": {
		`level=WARN msg="dispatch: a checkout's .opencode/envoy.json is not read"`: mainAddedConfigMove,
		`level=ERROR msg="dispatch: load envoy config"`:                            mainAddedConfigMove,
	},
	"cmd/dispatch/migrate_test.go": {
		`msg="dispatch: parent status repair finished"`: mainAddedInMigrateStep,
	},
	"cmd/dispatch/roles_multiprocess_test.go": {
		`path=/auth/logout`:  mainAddedServerRoles,
		`route=/auth/logout`: mainAddedServerRoles,
	},
	"cmd/dispatch/shutdown_test.go": {
		`msg="dispatch duty: leased pass cut short by shutdown"`:         exitReportFixture,
		`msg="dispatch: register this server process"`:                   exitReportFixture,
		`msg="dispatch: settle documents with requests still in flight"`: ownDefaultLogger,
		`msg="dispatch: starting"`:                                       exitReportFixture,
		`msg="dispatch: step %d"`:                                        exitReportFixture,
	},
	"cmd/dispatch/step_boot_test.go": {
		`msg="dispatch: building a meaning vector index"`:         mainAddedInMigrateStep,
		`msg="dispatch: parent status repair finished"`:           mainAddedInMigrateStep.admitting(2),
		`msg="dispatch: readiness gate opened"`:                   mainAddedInMigrateStep,
		`msg="dispatch: starting the event store migrations"`:     mainAddedInMigrateStep,
		`msg="dispatch: starting the meaning vector index build"`: mainAddedInMigrateStep,
	},
	"cmd/dispatch/text_tree_partition_boot_test.go": {
		`msg="dispatch: starting the display tree fill"`: mainAddedInMigrateStep,
	},
	"cmd/dispatch/twobuild_migrate_step_test.go": {
		`msg="dispatch: ask backfill committed a batch"`:                                      mainAddedInMigrateStep,
		`msg="dispatch: ask backfill read a batch"`:                                           mainAddedInMigrateStep,
		`msg="dispatch: decisions step finished tick"`:                                        mainAddedInMigrateStep,
		`msg="dispatch: decisions step stated rows written before this release on the store"`: mainAddedInMigrateStep,
	},
	"internal/dispatch/accesslog/accesslog_test.go": {
		`path=/api/v1/issues`: accesslogTestLogger.admitting(2),
		`route=refused`:       accesslogTestLogger,
	},
	"internal/dispatch/accesslog/accesslogtest/accesslogtest.go": {
		`msg="dispatch: caller share"`: {OwnLogger, "ShareLine, a helper of the access log's tests, which writes the share line a test expects of a log each caller writes through slog's text handler on its own buffer (the tests of accesslog and api), never a server process's output", 1},
	},
	"internal/dispatch/accesslog/shares_test.go": {
		`route=refused`: accesslogTestLogger,
	},
	"internal/dispatch/api/access_log_test.go": {
		`path=/api/v1/agents/`:               apiTestLogger,
		`path=/api/v1/issues`:                apiTestLogger,
		`route=/api/v1/agents/{session_id}/`: apiTestLogger.admitting(2),
		`route=/api/v1/issues`:               apiTestLogger.admitting(2),
	},
	"internal/dispatch/api/credential_requests_test.go": {
		`msg="dispatch: request"`: apiTestLogger,
	},
	"internal/dispatch/api/document_socket_test.go": {
		`path=/ws/doc/`: apiTestLogger,
	},
	"internal/dispatch/api/handler_errors_test.go": {
		`msg="dispatch: API handler failed"`:           ownDefaultLogger,
		`msg="dispatch: request closed by its client"`: ownDefaultLogger,
		`route=/api/v1/projects`:                       ownDefaultLogger,
	},
	"internal/dispatch/api/new_issue_settings_test.go": {
		`method=`: ownDefaultLogger,
		`route=`:  ownDefaultLogger,
	},
	"internal/dispatch/api/private_project_document_socket_test.go": {
		`path=/ws/doc/`: apiTestLogger,
	},
	"internal/dispatch/api/reference_reads_test.go": {
		`path=/api/v1/comments/busy`:    apiTestLogger,
		`route=/api/v1/comments/{id}`:   apiTestLogger,
		`route=/api/v2/reference-reads`: apiTestLogger,
	},
	"internal/dispatch/api/rewrite_define_test.go": {
		`msg="dispatch: model aid run"`: {OwnLogger, "the test reads the run record from its own recorder of the default logger (logtest.Recorder)", 1},
	},
	"internal/dispatch/api/write_advice_nested_reads_test.go": {
		`msg="dispatch: write advice omitted"`: apiTestLogger.admitting(2),
	},
	"internal/dispatch/docs/default_logger_test.go": {
		`msg="dispatch: a document room failed"`:                                                 ownDefaultLogger,
		`msg="dispatch: review recorded with no content hash: the version names no stored text"`: ownDefaultLogger,
	},
	"internal/dispatch/docs/reference_excerpt_version_test.go": {
		`msg="dispatch duty: leased pass ran"`:                 docsTestLogger,
		`msg="dispatch: marked stale reference excerpts owed"`: docsTestLogger,
		`msg="dispatch: reconciled reference excerpts"`:        docsTestLogger,
	},
	"internal/dispatch/docs/room_load_diagnostic_test.go": {
		`msg="dispatch: a document room failed"`:        docsTestLogger.admitting(2),
		`msg="dispatch: a document room's load failed"`: docsTestLogger.admitting(2),
	},
	"internal/dispatch/docs/room_recovery_test.go": {
		`msg="dispatch: a document room failed"`:                                     docsTestLogger.admitting(2),
		`msg="dispatch: refuse a transaction's operation on a failed document room"`: docsTestLogger.admitting(2),
	},
	"internal/dispatch/docs/shutdown_test.go": {
		`msg="dispatch: settle document"`: docsTestLogger,
		`msg="dispatch: skip shutdown document settlement that has to write into its room"`: docsTestLogger,
	},
	"internal/dispatch/docs/unobserved_commit_test.go": {
		`msg="dispatch: a document room failed"`: docsTestLogger.admitting(2),
	},
	"internal/dispatch/duty/exclusive_test.go": {
		`msg="dispatch duty: free the lease"`:      dutyTestLogger,
		`msg="dispatch duty: leased pass ran"`:     dutyTestLogger,
		`msg="dispatch duty: leased pass skipped"`: dutyTestLogger,
	},
	"internal/dispatch/duty/hold_test.go": {
		`msg="hold lost: its row has lapsed, names another holder or is gone"`: dutyTestLogger,
	},
	"internal/dispatch/duty/run_leased_fired_test.go": {
		`msg="dispatch duty: leased pass (ran|skipped)"`: dutyTestLogger,
	},
	"internal/dispatch/githubapi/proxy_no_answer_test.go": {
		`msg="dispatch: GitHub proxy read failed"`:          githubapiTestLogger,
		`msg="dispatch: GitHub proxy served a kept answer"`: githubapiTestLogger,
	},
	"internal/dispatch/githubapi/proxy_test.go": {
		`msg="dispatch: GitHub proxy could not mint an installation token"`: githubapiTestLogger,
		`msg="dispatch: GitHub proxy read failed"`:                          githubapiTestLogger.admitting(2),
		`msg="dispatch: request closed by its client"`:                      githubapiTestLogger,
	},
	"internal/dispatch/githubapi/proxy_upstream_test.go": {
		`msg="dispatch: GitHub proxy `: githubapiTestLogger,
	},
	"internal/dispatch/hnswfreeze/freeze_test.go": {
		`msg="dispatch: HNSW freeze inventory"`: {OwnLogger, "the freeze logs through slog's text handler on the test's own buffer (slog.NewTextHandler)", 2},
		`msg="dispatch: HNSW freeze"`:           {OwnLogger, "the freeze logs through slog's text handler on the test's own buffer (slog.NewTextHandler)", 1},
	},
	"internal/dispatch/identity/membership_test.go": {
		`msg="dispatch: the sign-in issuer could not confirm a lapsed membership`: ownDefaultLogger,
	},
	"internal/dispatch/mergebot/landing_stops_test.go": {
		`msg="dispatch: merge bot: a settled merge is confirmed with its trailers unjudged`: mergebotTestLogger,
	},
	"internal/dispatch/mergebot/landing_test.go": {
		`msg="dispatch: merge bot: a pull request landed with no Train-Run or Train-Member trailer"`: mergebotTestLogger,
		`msg="dispatch: merge bot: a squash merge is sent with no Train-Run or Train-Member trailer`: mergebotTestLogger,
		`msg="dispatch: merge bot: a stack's layers are sent to merge-async with no Train-Run`:       mergebotTestLogger,
	},
	"internal/dispatch/outbox/attempt_test.go": {
		`msg="dispatch outbox: invalid direct session destination"`: outboxTestLogger.admitting(2),
	},
	"internal/dispatch/outbox/core_denied_test.go": {
		`msg="dispatch outbox: publish event"`: outboxTestLogger,
	},
	"internal/dispatch/outbox/event_share_nats_test.go": {
		`msg="dispatch outbox: invalid direct session destination"`: outboxTestLogger,
	},
	"internal/dispatch/outbox/mention_copy_order_test.go": {
		`msg="dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner"`: outboxTestLogger,
	},
	"internal/dispatch/outbox/publisher_mentions_test.go": {
		`msg="dispatch outbox: fallback copy reached dead-letter threshold"`: outboxTestLogger.admitting(2),
		`msg="dispatch outbox: invalid direct session fallback"`:             outboxTestLogger.admitting(2),
	},
	"internal/dispatch/outbox/role_test.go": {
		`msg="dispatch outbox: event waits for its role's holder"`: outboxTestLogger,
	},
	"internal/dispatch/redeliver/sweep_lease_test.go": {
		`msg="webhook redelivery sweep"`: {OwnLogger, "the sweep logs through slog's text handler on the test's own writer (slog.NewTextHandler)", 1},
	},
	"internal/dispatch/redeliver/webhook_redelivery_sweep_test.go": {
		`msg="webhook delivery recovered"`: {OwnLogger, "the sweep logs through slog's text handler on the test's own buffer (slog.NewTextHandler)", 1},
	},
	"internal/dispatch/routes/access_log_test.go": {
		`msg="dispatch: request"`: ownDefaultLogger,
		`path=/auth/whoami`:       ownDefaultLogger,
		`route=`:                  ownDefaultLogger,
	},
	"internal/dispatch/routes/github_proxy_signin_test.go": {
		`level=DEBUG msg="dispatch: request closed by its client"`:                                  ownDefaultLogger,
		`msg="dispatch: caller lookup failed"`:                                                      ownDefaultLogger,
		`msg="dispatch: the GitHub proxy could not read whether its caller is a restricted member"`: ownDefaultLogger,
	},
	"internal/session/known_chunks_test.go": {
		`msg="known session store skipped chunk collection`: {OwnLogger, "the known-session store logs through slog's text handler on the test's own buffer (slog.NewTextHandler)", 1},
	},
	"internal/store/kv_test.go": {
		`msg="registry left an interest record it cannot decode unchanged"`: storeTestLogger,
		`msg="registry read an interest record it cannot decode"`:           storeTestLogger,
		`msg="registry replaced an interest record it cannot decode"`:       storeTestLogger,
		`msg="restored role claims"`:                                        storeTestLogger,
	},
	"internal/store/role_claim_repair_test.go": {
		`msg="role claim repair`: storeTestLogger.admitting(4),
	},
	"internal/store/stopped_interest_test.go": {
		`msg="reaper deleted an interest it could not stop"`: storeTestLogger,
	},
	"loadtest/accesslog.go": {
		`msg="dispatch: request"`: mainAddedIssueListLoadTest,
	},
	"loadtest/accesslog_issuelist_test.go": {
		`msg="dispatch: request"`: mainAddedIssueListLoadTest,
	},
	"loadtest/accesslog_test.go": {
		`msg="dispatch: request"`: mainAddedIssueListLoadTest,
	},
	"loadtest/issuelist_test.go": {
		`msg="dispatch: request" method=GET`: mainAddedIssueListLoadTest,
	},
	"loadtest/opendocs_logging.go": {
		`textPayload:"route=/ws/doc/{room}"`: {OlderBuilds, "openDocsLogFilter, the Cloud Logging filter of the open-docs series, which reads the request lines of the load test's " +
			"Dispatch container log in either form, a build that writes text lines among them; it names the Cloud form beside the text form", 1},
	},
	"loadtest/opendocs_series_test.go": {
		`textPayload:"route=/ws/doc/{room}"`: {OlderBuilds, "the series' test asserts that its Cloud Logging read names openDocsLogFilter's text term (opendocs_logging.go, this class), " +
			"the filter of both forms; main restored the file after a159b46f (7c072035b7, #12347)", 1},
	},
	"loadtest/request_line_test.go": {
		`msg="dispatch: request"`: {OwnLogger, "a row of readServerLine's refusals, which changes one field of a captured text line of testdata/request-lines-forms.txt; the parser's text fixture", 2},
	},
	"loadtest/routecost_test.go": {
		`route=/api/v1/inbox`:    routeCostFixture.admitting(2),
		`route=/api/v1/whoami`:   routeCostFixture,
		`method=`:                routeCostFixture,
		`msg="dispatch: request`: routeCostFixture.admitting(9),
	},
	"loadtest/server_latency_test.go": {
		`msg="dispatch: request"`:                      serverLatencyFixture.admitting(3),
		`msg="dispatch: request closed by its client"`: serverLatencyFixture.admitting(2),
	},
}

var (
	mainAddedInEventFedCI = Entry{ChangesWithTheFormat, "main added it after a159b46f: git grep of the text at a159b46f prints nothing in the file, " +
		"and git log -S of it over a159b46f..e4fb3175 names 278819222e, stage the switch to event-fed CI results (#12616), which git merge-base --is-ancestor finds on origin/main", 1}
	mainAddedConnectionBudget = Entry{ChangesWithTheFormat, "main added it after 50af8e62: the file is not in 50af8e62's tree, " +
		"and git log -S of the text names f87a4fd104, a checked connection budget (#6859), which git merge-base --is-ancestor finds on origin/main", 1}
	mainAddedInWriteCounts = Entry{ChangesWithTheFormat, "main added it after e4fb3175: the file is not in e4fb3175's tree, " +
		"and git log -S of the text names 2c7b60f572, count committed writes to embeddings by class and hour (#9972), which git merge-base --is-ancestor finds on origin/main", 1}
	mainAddedInMigrateStep = Entry{ChangesWithTheFormat, "main added it after a159b46f: git grep of the text at a159b46f prints nothing in the file, " +
		"and git log -S of it over a159b46f..5b70d2ad1add names de27144a9d, the migrate step before rollout, which git merge-base --is-ancestor finds on origin/main", 1}
	mainAddedConfigMove = Entry{ChangesWithTheFormat, "main added it after a159b46f: the file is not in a159b46f's tree, " +
		"and git log -S of the text over a159b46f..2367c40699b4 names 78c0322204, share POSIX shellQuote across Go and TS and quote executable paths (#8402), which git merge-base --is-ancestor finds on origin/main", 1}
	mainAddedIssueListLoadTest = Entry{ChangesWithTheFormat, "main added it after a159b46f: the file is not in a159b46f's tree, " +
		"and git log -S of the text over a159b46f..1a701dfbe2 names bd6b125e9f, the issue list within its read limits at ten times (#6938), which git merge-base --is-ancestor finds on origin/main", 1}
	mainAddedServerRoles = Entry{ChangesWithTheFormat, "main added it after a159b46f: the file is not in a159b46f's tree, " +
		"and git log -S of the text over a159b46f..6fa4814c97a8 names 6fa4814c97, the server runs as roles api, rooms and worker (#6931), which git merge-base --is-ancestor finds on origin/main", 1}
	serverLatencyFixture = Entry{OwnLogger, "a parser's text fixtures: the test writes the request lines it feeds readLatencyLog and the serverLatency command (line, writeLatencyRequestLine) " +
		"and changes one field of them (strings.Replace); it reads no server's output", 1}
	routeCostFixture    = Entry{OwnLogger, "selects captured access lines in testdata/route-cost/dispatch.log and mutates text fields to exercise the report's accepted records and refusals; testdata/route-cost/README.md records the capture and selection", 1}
	mergebotTestLogger  = Entry{OwnLogger, "the merge bot's test rig logs through slog's text handler on the test's own buffer (the rig's Bot.Log), and starts no server process", 1}
	accesslogTestLogger = Entry{OwnLogger, "the access log's own test, which writes the request line through a slog text handler on its own buffer", 1}
	ownDefaultLogger    = Entry{OwnLogger, "the test installs slog's text handler on its own buffer as the default logger (logtest.SetDefault) and reads that buffer", 1}
	exitReportFixture   = Entry{OwnLogger, "a line the test writes into a stand-in process's output, which the harness's exit report quotes in whatever form it holds: a text fixture of that report", 1}
	apiTestLogger       = Entry{OwnLogger, "the test reads the logger its package's helpers build on the test's own buffer, a slog text handler, and starts no server process", 1}
	docsTestLogger      = Entry{OwnLogger, "the test reads the logger its package's helpers build on the test's own buffer (a slog text handler, or logtest.Recorder), and starts no server process", 1}
	dutyTestLogger      = Entry{OwnLogger, "the duty logs through slog's text handler on the test's own buffer (slog.NewTextHandler)", 1}
	githubapiTestLogger = Entry{OwnLogger, "the proxy logs through slog's text handler on the test's own buffer (captureProxyLog, slog.NewTextHandler, logtest.SetDefault)", 1}
	outboxTestLogger    = Entry{OwnLogger, "the publisher logs through slog's text handler on the test's own buffer (slog.NewTextHandler, logtest.SetDefault)", 1}
	storeTestLogger     = Entry{OwnLogger, "the registry logs through a slog text handler on the test's own buffer, which the test builds", 1}
)
