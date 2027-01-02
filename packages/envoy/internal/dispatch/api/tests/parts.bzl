"""The parts of a test package of this folder: the targets that run a group of its tests by name.

Each package has one go_test, `<package>_test`. A test joins a group by an empty file that has its
name, in the package's no_database_tests/ or in its test_membership/<group>/, and test_parts()
declares a target for each group that has such a file in the package. So a new test, in a group or in
none, needs no edit of a BUILD file.

A part runs the binary of its package's go_test, which the race detector instruments. The parts that
hold a test to a plan, a count or a time that the race detector changes run one plain build of the
package, which they share. So does each part that _PARTS lists after the package's first plain part: a
part whose tests need the race detector comes before it. The parts caller_writes_N,
document_refusals_N, held_refusals_N, keyed_writes_N, sight_walk_N and limited_walk_N run plain
because the race detector makes them too slow, and no other target runs their tests.
"""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/tools:defs.bzl", "merge_data")

_ENV = {"GIT_CONFIG_NOSYSTEM": "1"}

_SKIPS_CHECK = "//packages/envoy/scripts:database_skips_check"

_CASES_CHECK = "//packages/envoy/scripts:required_cases_check"

_MEMORY = ["resources:memory:2500"]

_ALONE = [
    "cpu:16",
    "exclusive-if-local",
]

# What a test of these packages may read beside its own package's files.
API_DATA = [
    "//packages/contracts:files_schemas_dispatch_openapiany_all",
    "//packages/dispatch:e2e/fixtures/acme-1098-premortem.json",
    "//packages/envoy/cmd/cipher-refgen:testdata/refusals.json",
    "//packages/envoy/cmd/listener:testdata/stalled-session-read-answer.json",
    "//packages/envoy/internal/dispatch/api:testdata",
    "//packages/envoy/internal/dispatch/delivery:testdata/dev-only-run-jobs.json",
    "//packages/envoy/internal/dispatch/model:event_payload_recordings",
    "//packages/envoy/internal/dispatch/model:testdata/cases/ask-answer-lines.json",
    "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
    "//packages/envoy/internal/dispatch/pmdoc:testdata/ask-block-scanner.json",
    "//packages/envoy/internal/dispatch/store:files_migrations_any",
    "//packages/envoy/internal/dispatch/text:testdata/cases/fences.json",
    "//packages/envoy/internal/dispatch/text:testdata/cases/keys.json",
    "//packages/envoy/internal/dispatch/text:testdata/cases/units16.json",
]

# The fixtures and sources of //packages/contracts that the "contracts" and "no_database" tests read.
# They are not in API_DATA, so an edit of one of them runs those parts and no shard. The OpenAPI
# documents are in API_DATA: an edit of them edits package api too.
_CONTRACTS_DATA = [
    "//packages/contracts:files_fixtures_dispatch_api_all",
    "//packages/contracts:files_fixtures_dispatch_results_any",
    "//packages/contracts:files_fixtures_dispatch_version_blocks_any",
    "//packages/contracts:files_fixtures_historical_tree_any",
    "//packages/contracts:files_fixtures_live_any",
    "//packages/contracts:files_src_dispatch_apiany_ts",
    "//packages/contracts:fixtures/agent-interrupt-no-answer.json",
    "//packages/contracts:fixtures/agent-stream-stop.json",
    "//packages/contracts:fixtures/approval-readers/events.json",
    "//packages/contracts:fixtures/approval-readers/v1-artifact.json",
    "//packages/contracts:fixtures/approval-readers/v1-artifact-trees.json",
    "//packages/contracts:fixtures/approval-readers/v1-reviews.json",
    "//packages/contracts:fixtures/approval-readers/v1-reviews-trees.json",
    "//packages/contracts:fixtures/approval-readers/v2-artifact.json",
    "//packages/contracts:fixtures/approval-readers/v2-reviews.json",
    "//packages/contracts:fixtures/approval-readers/write-answers.json",
    "//packages/contracts:fixtures/ask-reply-recipients.json",
    "//packages/contracts:fixtures/checks-settlement/listener-rules.json",
    "//packages/contracts:fixtures/daemon-api/state.json",
    "//packages/contracts:fixtures/dispatch-openapi-v2-cli-members.json",
    "//packages/contracts:fixtures/live/event.json",
    "//packages/contracts:fixtures/priority-ids.json",
    "//packages/contracts:fixtures/references-sections.json",
    "//packages/contracts:fixtures/session-delivery-modes.json",
    "//packages/contracts:srcs",
]

# No server listens on port 1, so a test that opens a database fails.
_NO_DATABASE_URL = "postgres://postgres@127.0.0.1:1/postgres?sslmode=disable"

_DISPATCH_BINARY = {
    "binaries": [{
        "flags": [
            "-tags",
            "testhooks",
        ],
        "path": "$(rlocationpath //packages/envoy/cmd/dispatch:dispatch_test_plain)",
    }],
    "command": "envoy-dispatch",
}

_LISTENER_BINARY = {
    "binaries": [{
        "flags": [],
        "path": "$(rlocationpath //packages/envoy/cmd/listener:listener_test_plain)",
    }],
    "command": "envoy-listener",
}

def _limit(size, timeout, deadline):
    return struct(size = size, timeout = timeout, deadline = deadline)

_SHORT = _limit("small", "short", 60)

_LONG = _limit("medium", "moderate", 300)

def _part(
        groups,
        limit = _LONG,
        check = None,
        data = [],
        env = {},
        env_inherit = [],
        files = None,
        parallel = None,
        pattern = None,
        plain = False,
        services = ["postgres_dispatch"],
        tags = _MEMORY,
        tools = []):
    return struct(
        groups = groups,
        limit = limit,
        check = check,
        data = data,
        env = dict(_ENV, **env),
        env_inherit = env_inherit,
        files = files,
        parallel = parallel,
        pattern = pattern,
        plain = plain,
        services = services,
        tags = tags,
        tools = tools,
    )

_NO_DATABASE = {
    "check": "//packages/envoy/scripts:api_no_database_skips_check",
    "data": _CONTRACTS_DATA,
    "env": {
        "BROKER_TEST_DATABASE_URL": _NO_DATABASE_URL,
        "DISPATCH_TEST_DATABASE_URL": _NO_DATABASE_URL,
        "GO_TEST_WRAP_TESTV": "1",
    },
    "services": [],
    "tags": ["resources:memory:4000"],
}

# The tests of release 1 of the move of the messages to the comments. //packages/envoy/internal/dispatch/api/tests:api_release_one_test
# runs them all, and release 2 deletes them by these groups.
_MOVED_POST_GROUPS = [
    "release_one_acceptances_and_answer_routes",
    "release_one_agent_lists",
    "release_one_answer_gate",
    "release_one_answer_gate_refusals",
    "release_one_comment_routes",
    "release_one_direct_post_attempts",
    "release_one_direct_post_creates",
    "release_one_direct_post_delivery",
    "release_one_direct_post_search",
    "release_one_direct_reply_credentials",
    "release_one_direct_thread_writes",
    "release_one_inbox_marks",
    "release_one_legacy_reply_delivery",
    "release_one_message_reply_routes",
    "release_one_message_writes_and_takes",
    "release_one_moved_post_carries",
    "release_one_moved_post_readers_and_owners",
    "release_one_moved_post_writes_and_attempts",
    "release_one_route_inventory",
    "release_one_session_reads",
    "release_one_side_questions_and_capture",
]

# Each part by its target's name. `limit` is for a package that names the part in long_parts; in every
# other package the part ends at 60 s.
_PARTS = {
    group + "_test": _part(
        [group],
        check = _SKIPS_CHECK,
        tags = [
            "cpu:4",
            "resources:memory:5000",
        ],
    )
    for group in ["answers_at_a_cut_%d" % part for part in range(1, 5)] + ["caller_reads_%d" % part for part in range(1, 11)] + ["check_ins_%d" % part for part in range(1, 5)] + ["first_commits_%d" % part for part in range(1, 7)] + ["issue_dependencies_%d" % part for part in range(1, 3)] + ["issue_keys_%d" % part for part in range(1, 4)] + ["issue_trees_%d" % part for part in range(1, 4)] + ["open_head_states_%d" % part for part in range(1, 3)] + ["route_inventory_%d" % part for part in range(1, 3)] + [
        "other_project_walk_%d" % part
        for part in range(1, 5)
    ] + [
        "branch_discovery",
        "carried_results",
        "defined_terms",
        "gate_answers",
        "listener_results",
        "longer_logs",
        "published_states",
        "read_class_drive",
        "read_only_results",
        "settle_stops",
        "settler_ci_record",
        "spec_form_carries",
        "spec_form_documents",
        "spec_form_versions",
        "state_marks",
    ]
} | {
    "failed_discovery_%d_test" % part: _part(
        ["failed_discovery_%d" % part],
        check = _SKIPS_CHECK,
        tags = ["resources:memory:5000"],
    )
    for part in range(1, 6)
} | {
    "second_addresses_%d_test" % part: _part(
        ["second_addresses_%d" % part],
        check = _SKIPS_CHECK,
        parallel = 4,
        services = ["postgres_dispatch_large"],
        tags = [
            "cpu:4",
            "resources:memory:5000",
        ],
    )
    for part in range(1, 7)
} | {
    group + "_test": _part(
        [group],
        check = _SKIPS_CHECK,
    )
    for group in [
        "condition_words",
        "cut_asks_messages",
        "cut_candidate_reads",
        "cut_document_asks",
        "cut_task_comments",
        "hidden_direct_messages",
        "hidden_keyword_answers",
        "hidden_keyword_stopped",
        "hidden_mark_rows",
        "hidden_meaning_stopped",
        "hidden_token_answers",
        "index_builds",
        "index_missing",
        "joined_meaning_plans",
        "moving_vectors",
        "one_list_depth",
        "one_list_depth_counts",
        "one_list_equal_scores",
        "one_list_hidden_meaning",
        "one_list_index_builds",
        "one_list_indexes",
        "one_list_kind_scan_ends",
        "one_list_kind_scans",
        "one_list_live_mean",
        "one_list_long_texts",
        "one_list_lookup",
        "one_list_main_asks",
        "one_list_main_comments",
        "one_list_main_documents",
        "one_list_main_issues",
        "one_list_main_keywords",
        "one_list_main_messages",
        "one_list_order",
        "one_list_pages",
        "one_list_private_full",
        "one_list_private_full_routes",
        "one_list_private_full_stopped",
        "one_list_private_keyword_routes",
        "one_list_private_keywords",
        "one_list_reader_cost",
        "one_list_scan_counts",
        "one_list_scores",
        "one_list_settings",
        "one_list_ties",
        "one_list_totals",
        "one_list_twins",
        "one_list_upkeep",
        "one_list_ways",
        "one_list_word_index_twins",
        "project_items",
        "word_counts",
    ]
} | {
    "access_cases_test": _part(
        ["access_cases"],
        limit = _limit("medium", "long", 900),
        check = _SKIPS_CHECK,
        parallel = 4,
        tags = ["resources:memory:9600"],
    ),
    "architecture_notes_test": _part(
        ["architecture_notes"],
        check = _SKIPS_CHECK,
        data = ["//:dispatch_architecture"],
    ),
    "board_telemetry_containers_test": _part(
        ["board_telemetry"],
        limit = _limit("medium", "moderate", 150),
        check = _SKIPS_CHECK,
        services = [
            "clickhouse",
            "nats_event_store",
            "postgres_dispatch",
        ],
        tags = ["resources:memory:5500"],
    ),
    "board_visibility_test": _part(
        ["board_visibility"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "ci_failures_test": _part(
        ["ci_failures"],
        check = _SKIPS_CHECK,
    ),
    "child_views_test": _part(
        ["child_views"],
        check = _SKIPS_CHECK,
    ),
    "contracts_test": _part(
        ["contracts"],
        check = _SKIPS_CHECK,
        data = _CONTRACTS_DATA,
        tags = ["resources:memory:9600"],
        tools = [
            "bun",
            "bun_checkout_lazy",
            "git",
            "postgresql",
            "source_tree",
        ],
    ),
    "cut_bounds_test": _part(
        ["cut_bounds"],
        check = _SKIPS_CHECK,
        tags = ["resources:memory:1400"],
    ),
    "cut_copies_answers_test": _part(
        ["cut_copies_answers"],
        check = _SKIPS_CHECK,
        parallel = 1,
        services = ["postgres_dispatch_large"],
    ),
    "cut_copies_reads_test": _part(
        ["cut_copies_reads"],
        check = _SKIPS_CHECK,
        parallel = 1,
        services = ["postgres_dispatch_large"],
    ),
    "cut_few_items_test": _part(
        ["cut_few_items"],
        check = _SKIPS_CHECK,
        services = ["postgres_dispatch_large"],
    ),
    "cut_nearest_items_test": _part(
        ["cut_nearest_items"],
        check = _SKIPS_CHECK,
        services = ["postgres_dispatch_large"],
    ),
    "dependency_deadlocks_test": _part(
        ["dependency_deadlocks"],
        check = _SKIPS_CHECK,
    ),
    "dependency_kinds_test": _part(
        ["dependency_kinds"],
        check = _SKIPS_CHECK,
    ),
    "dependency_private_issue_test": _part(
        ["dependency_private_issue"],
        check = _SKIPS_CHECK,
    ),
    "dependency_private_links_and_imports_test": _part(
        ["dependency_private_links_and_imports"],
        check = _SKIPS_CHECK,
    ),
    "dependency_races_test": _part(
        ["dependency_races"],
        check = _SKIPS_CHECK,
    ),
    "dependency_random_writes_test": _part(
        ["dependency_random_writes"],
        check = _SKIPS_CHECK,
    ),
    "dependency_repeats_test": _part(
        ["dependency_repeats"],
        check = _SKIPS_CHECK,
    ),
    "dependency_status_races_test": _part(
        ["dependency_status_races"],
        check = _SKIPS_CHECK,
    ),
    "dependency_tree_limit_test": _part(
        ["dependency_tree_limit"],
        check = _SKIPS_CHECK,
    ),
    "dependency_unrelated_trees_test": _part(
        ["dependency_unrelated_trees"],
        check = _SKIPS_CHECK,
    ),
    "dependency_unrelated_writes_test": _part(
        ["dependency_unrelated_writes"],
        check = _SKIPS_CHECK,
    ),
    "dispatch_cli_test": _part(
        ["dispatch_cli"],
        limit = _limit("small", "moderate", 60),
        check = _SKIPS_CHECK,
        data = ["//packages/dispatch-client:dispatch_cli_bundle"],
        env = {"DISPATCH_TEST_CLI": "$(rlocationpath //packages/dispatch-client:dispatch_cli_bundle)"},
        tools = [
            "bun",
            "git",
        ],
    ),
    "hidden_full_answers_test": _part(
        ["hidden_full_answers"],
        check = _SKIPS_CHECK,
    ),
    "hidden_full_route_answers_test": _part(
        ["hidden_full_route_answers"],
        check = _SKIPS_CHECK,
    ),
    "hidden_full_worker_stopped_test": _part(
        ["hidden_full_worker_stopped"],
        check = _SKIPS_CHECK,
    ),
    "hidden_meaning_answers_test": _part(
        ["hidden_meaning_answers"],
        check = _SKIPS_CHECK,
    ),
    "hidden_other_answers_test": _part(
        ["hidden_other_answers"],
        check = _SKIPS_CHECK,
    ),
    "hidden_targets_test": _part(
        ["hidden_targets"],
        check = _SKIPS_CHECK,
        tags = [
            "cpu:4",
            "resources:memory:9600",
        ],
    ),
    "walk_templates_test": _part(
        ["walk_templates"],
        check = _SKIPS_CHECK,
        parallel = 4,
        tags = [
            "cpu:4",
            "resources:memory:9600",
        ],
    ),
    "issue_key_census_test": _part(
        ["issue_key_census"],
        check = _CASES_CHECK,
        env = {"REQUIRED_CASES": "TestTheIssueKeyCensusPartsHoldEveryRow"},
    ),
    "issue_create_scope_test": _part(
        ["issue_create_scope"],
        check = _SKIPS_CHECK,
    ),
    "independent_attestation_test": _part(
        ["independent_attestation"],
        check = _SKIPS_CHECK,
    ),
    "kept_document_test": _part(
        ["kept_document"],
        check = _SKIPS_CHECK,
    ),
    "kept_documents_stop_test": _part(
        ["kept_documents_stop"],
        check = _SKIPS_CHECK,
    ),
    "kept_items_test": _part(
        ["kept_items"],
        check = _SKIPS_CHECK,
        tags = [
            "cpu:4",
            "resources:memory:5000",
        ],
    ),
    # A change of cmd/listener runs this part and no shard.
    "listener_sends_test": _part(
        ["listener_sends"],
        check = _SKIPS_CHECK,
        data = ["//packages/envoy/cmd/listener:listener_test_plain"],
        env = {"ENVOY_TEST_BINARIES": json.encode(_LISTENER_BINARY)},
    ),
    # These tests count the shared buffer blocks that a listing reads. Beside another test on their
    # PostgreSQL server a listing reads more.
    "listing_blocks_test": _part(
        ["listing_blocks"],
        check = _SKIPS_CHECK,
        tags = ["resources:memory:4000"],
    ),
    # Each of these tests holds a live view to 1 s from a commit. Beside the package's other tests on
    # their PostgreSQL server the view can be later than that.
    "live_on_time_test": _part(
        ["live_on_time"],
        check = _SKIPS_CHECK,
        tags = _MEMORY + ["cpu:4"],
    ),
    "live_visibility_test": _part(
        ["live_visibility"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "long_queue_test": _part(
        ["long_queue"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "managing_close_test": _part(
        ["managing_close"],
        check = _SKIPS_CHECK,
    ),
    "no_database_test": _part(["no_database"], **_NO_DATABASE),
    "one_list_counted_test": _part(
        ["one_list_counted"],
        check = _SKIPS_CHECK,
    ),
    "one_source_columns_1_test": _part(
        ["one_source_columns_1"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_columns_2_test": _part(
        ["one_source_columns_2"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_columns_3_test": _part(
        ["one_source_columns_3"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_followers_test": _part(
        ["one_source_followers"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_test": _part(
        ["one_source"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_answers_test": _part(
        ["one_source_answers"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_past_test": _part(
        ["one_source_past"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_reads_1_test": _part(
        ["one_source_reads_1"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "one_source_reads_2_test": _part(
        ["one_source_reads_2"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    # Package routes' tests that render the OpenAPI documents themselves, in two parts: most of the time
    # of its tests that use no database, which cannot all run inside 60 s beside the other tests of a CI
    # run.
    "openapi_documents_test": _part(["openapi_documents"], **_NO_DATABASE),
    "openapi_invocations_test": _part(["openapi_invocations"], **_NO_DATABASE),
    "personal_tokens_test": _part(
        ["personal_tokens"],
        check = _SKIPS_CHECK,
    ),
    "plan_deliveries_test": _part(
        ["plan_deliveries"],
        check = _SKIPS_CHECK,
    ),
    "private_projects_lists_test": _part(
        ["private_projects_lists"],
        check = _SKIPS_CHECK,
    ),
    "phrase_bound_test": _part(
        ["phrase_bound"],
        check = _SKIPS_CHECK,
    ),
    "reader_cost_test": _part(
        ["reader_cost"],
        check = _SKIPS_CHECK,
    ),
    "reads_rest_on_test": _part(
        ["reads_rest_on"],
        check = _SKIPS_CHECK,
    ),
    "reference_guards_test": _part(
        ["reference_guards"],
        check = _SKIPS_CHECK,
    ),
    "references_access_test": _part(
        ["references_access"],
        check = _SKIPS_CHECK,
    ),
    "references_access_backlinks_test": _part(
        ["references_access_backlinks"],
        check = _SKIPS_CHECK,
    ),
    "references_access_hidden_nodes_test": _part(
        ["references_access_hidden_nodes"],
        check = _SKIPS_CHECK,
    ),
    "references_access_reserved_test": _part(
        ["references_access_reserved"],
        check = _SKIPS_CHECK,
    ),
    "removal_request_test": _part(
        ["removal_request"],
        check = _SKIPS_CHECK,
        data = [
            "//packages/envoy/cmd/dispatch:dispatch_test_plain",
            "//packages/envoy/cmd/listener:listener_test_plain",
        ],
        env = {"ENVOY_TEST_BINARIES": json.encode([_DISPATCH_BINARY, _LISTENER_BINARY])},
    ),
    "report_authority_test": _part(
        ["report_authority"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "round_trips_test": _part(
        ["round_trips"],
        check = _SKIPS_CHECK,
    ),
    "round_trips_threads_test": _part(
        ["round_trips_threads"],
        check = _SKIPS_CHECK,
    ),
    # Its test reads a skill: an edit under skills/ runs this part and no other.
    "route_index_test": _part(["route_index"], **dict(_NO_DATABASE, data = ["//skills:tree"])),
    "route_tour_test": _part(
        ["route_tour"],
        check = _SKIPS_CHECK,
        tags = [
            "cpu:6",
            "resources:memory:9600",
        ],
        tools = [
            "git",
            "postgresql",
            "source_tree",
        ],
    ),
    "search_rerank_test": _part(
        ["search_rerank"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "search_rerank_routes_test": _part(
        ["search_rerank_routes"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "search_rerank_callers_test": _part(
        ["search_rerank_callers"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "search_rerank_timeouts_test": _part(
        ["search_rerank_timeouts"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
    "session_answers_attempts_test": _part(
        ["session_answers_attempts"],
        check = _SKIPS_CHECK,
    ),
    "session_answers_writers_test": _part(
        ["session_answers_writers"],
        check = _SKIPS_CHECK,
    ),
    "task_take_races_test": _part(
        ["task_take_races"],
        check = _SKIPS_CHECK,
    ),
    "task_custody_test": _part(
        ["task_custody"],
        check = _SKIPS_CHECK,
    ),
    "unreadable_rows_test": _part(
        ["unreadable_rows"],
        check = _SKIPS_CHECK,
    ),
    "alone_test": _part(
        ["alone"],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _ALONE,
    ),
    "bm25_ranker_test": _part(
        [
            "either_ranker",
            "bm25_ranker",
        ],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    ),
    "bm25_project_access_test": _part(
        [
            "project_access",
            "bm25_project_access",
        ],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    ),
    "bm25_snapshot_grants_test": _part(
        ["snapshot_grants"],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    ),
    "builtin_hidden_rows_test": _part(
        ["builtin_hidden_rows"],
        check = _SKIPS_CHECK,
        plain = True,
        services = ["postgres17"],
        tags = _MEMORY + ["cpu:4"],
    ),
    "builtin_ranker_test": _part(
        [
            "either_ranker",
            "builtin_ranker",
        ],
        check = _SKIPS_CHECK,
        plain = True,
        services = ["postgres17"],
        tags = _MEMORY + ["cpu:4"],
    ),
    "builtin_project_access_test": _part(
        ["project_access"],
        check = _SKIPS_CHECK,
        plain = True,
        services = ["postgres17"],
        tags = _MEMORY + ["cpu:4"],
    ),
    "builtin_snapshot_grants_test": _part(
        ["snapshot_grants"],
        check = _SKIPS_CHECK,
        plain = True,
        services = ["postgres17"],
        tags = _MEMORY + ["cpu:4"],
    ),
    "continued_walk_postgres17_test": _part(
        groups = ["continued_walk"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
        plain = True,
        services = ["postgres17"],
        tags = _MEMORY + ["cpu:4"],
    ),
    "edit_time_rig_test": _part(
        ["edit_time_rig"],
        check = _CASES_CHECK,
        plain = True,
    ),
    "edit_time_rows_test": _part(
        ["edit_time_rows"],
        check = _CASES_CHECK,
        plain = True,
    ),
    "edit_time_test": _part(
        ["edit_time"],
        check = _CASES_CHECK,
        plain = True,
    ),
    "issue_list_test": _part(
        ["issue_list_gathering"],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_ancestors_test": _part(
        ["issue_list_ancestors"],
        check = _CASES_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_filters_test": _part(
        ["issue_list_filters"],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    ),
    "issue_list_in_one_project_test": _part(
        ["issue_list_gathering_in_one_project"],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_key_sets_test": _part(
        ["issue_list_key_sets"],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_native_steps_test": _part(
        ["issue_list_native_steps"],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    ),
    "issue_list_reads_test": _part(
        ["issue_list_reads"],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_statements_test": _part(
        ["issue_list_statements"],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_stream_test": _part(
        ["issue_list_stream"],
        check = _SKIPS_CHECK,
        env = {
            "DISPATCH_API_ISSUE_LIST_CORPORA": "scale",
            "DISPATCH_ISSUE_LIST_LARGE_SCALE": "30000",
            "DISPATCH_ISSUE_LIST_SCALE_TESTS": "1",
        },
        plain = True,
        tags = _ALONE,
    ),
    "issue_list_totals_test": _part(
        ["issue_list_totals"],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_API_ISSUE_LIST_CORPORA": "access-tree"},
        plain = True,
    ),
    "issue_list_scale_test": _part(
        ["issue_list_scale"],
        check = _SKIPS_CHECK,
        env = {
            "DISPATCH_API_ISSUE_LIST_CORPORA": "production",
            "DISPATCH_ISSUE_LIST_SCALE_TESTS": "1",
        },
        plain = True,
        tags = _ALONE,
    ),
    "norace_test": _part(
        ["norace"],
        check = _SKIPS_CHECK,
        plain = True,
    ),
    "on_request_test": _part(
        ["on_request"],
        env_inherit = [
            "DISPATCH_APPEND_COST",
            "DISPATCH_BENCH_DATABASE_URL",
            "DISPATCH_BENCH_TIMING",
            "DISPATCH_MARK_COST_MEASURE",
            "DISPATCH_PRIORITIES_ANSWER_FILE",
            "DISPATCH_PRIORITIES_CORPUS_URL",
            "DISPATCH_PRIORITIES_HEAVY",
            "DISPATCH_READS_ANALYZED",
            "DISPATCH_READS_QUERY_SALT",
            "DISPATCH_SEARCH_BACKLOG_MEASURE",
            "DISPATCH_SEARCH_WORKERS_MEASURE",
            "LEGION_TEST_FAILED_HISTORY_ARTIFACTS",
            "LEGION_TEST_FAILED_HISTORY_PRODUCER",
            "V1_ANSWERS_CHANGE_REPLY",
            "V1_ANSWERS_DATABASE_URL",
            "V1_ANSWERS_OUT",
            "V1_ANSWERS_SEED",
            "V1_ANSWERS_STATE",
        ],
        plain = True,
        tags = _MEMORY + [
            "ci-excluded",
            "manual",
        ],
    ),
    "pg_stat_test": _part(
        ["pg_stat"],
        check = _SKIPS_CHECK,
        plain = True,
        services = ["postgres_pg_stat"],
    ),
    "round_trips_at_a_cut_test": _part(
        ["round_trips_at_a_cut"],
        check = _SKIPS_CHECK,
        plain = True,
    ),
    "source_guards_test": _part(
        ["source_guards"],
        data = ["//packages/envoy/internal/dispatch/store:files_migrations_any"],
        plain = True,
        services = [],
        tags = [],
    ),
    "term_list_walks_test": _part(
        ["term_list_walks"],
        plain = True,
        services = [],
        tags = ["resources:memory:1500"],
    ),
    # Its tests are those of the files with this ending, so a new one needs no marker file.
    "xid_window_test": _part(
        [],
        env = {"DISPATCH_XID_REQUIRE_GAP_JUDGMENT": "1"},
        files = "*xid_window_test.go",
        pattern = "^TestXidWindow.*$$",
        plain = True,
        tags = _ALONE,
    ),
    "write_matrix_test": _part(
        ["write_matrix"],
        check = _SKIPS_CHECK,
        tags = ["resources:memory:9600"],
    ),
    "write_rows_test": _part(
        ["write_rows"],
        check = _SKIPS_CHECK,
        tags = ["resources:memory:9600"],
    ),
} | {
    group + "_test": _part(
        [group],
        check = _SKIPS_CHECK,
        env = {"DISPATCH_TEST_TEMPLATES_ON_DEMAND": "1"},
    )
    for group in _MOVED_POST_GROUPS
} | {
    group + "_test": _part(
        [group],
        check = _SKIPS_CHECK,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    )
    for group in ["caller_writes_%d" % part for part in range(1, 19)] + ["document_refusals_%d" % part for part in range(1, 5)] + ["held_refusals_%d" % part for part in range(1, 5)] + ["sight_walk_%d" % part for part in range(1, 17)] + ["limited_walk_%d" % part for part in range(1, 17)]
} | {
    # Each test keeps three servers and their databases until it ends, so two run at one time: four
    # fill the room that a small test's PostgreSQL has in /dev/shm.
    "keyed_writes_%d_test" % part: _part(
        ["keyed_writes_%d" % part],
        check = _SKIPS_CHECK,
        parallel = 2,
        plain = True,
        tags = _MEMORY + ["cpu:4"],
    )
    for part in range(1, 25)
}

# These parts add a build, a server or a setting to a test, hold one that the race build leaves
# out, or hold a small part's test that Full CI's larger selection must run too, so the package's
# go_test keeps the test. A test of every other group leaves it.
_KEPT_BY_THE_GO_TEST = [
    "alone",
    "bm25_project_access",
    "bm25_ranker",
    "continued_walk",
    "edit_time",
    "edit_time_rig",
    "edit_time_rows",
    "either_ranker",
    "issue_key_census",
    "norace",
    "pg_stat",
    "project_access",
    "snapshot_grants",
    "source_guards",
    "term_list_walks",
]

def _go_test_name():
    return native.package_name().rpartition("/")[2] + "_test"

def _groups():
    """The names of the package's tests, by the group that their files put them in."""
    known = [group for part in _PARTS.values() for group in part.groups]
    groups = {}
    for file in native.glob(
        [
            "no_database_tests/*",
            "test_membership/*/*",
        ],
        allow_empty = True,
    ):
        folder, _, test = file.rpartition("/")
        group = "no_database" if folder == "no_database_tests" else folder.removeprefix("test_membership/")
        if group not in known:
            fail("//%s: no part of %s runs the group %s of %s" % (native.package_name(), "api/tests/parts.bzl", group, test))
        groups.setdefault(group, []).append(test)
    return groups

def skipped_tests():
    """The args that make the package's go_test leave to its parts the tests that only they run."""
    left = [test for group, tests in _groups().items() if group not in _KEPT_BY_THE_GO_TEST for test in tests]
    return ["-test.skip", anchored(left)] if left else []

def _declare(name, part, pattern, plain, long, capped, extra_tools):
    """Declares one part. `plain` names the plain part that the package already has, if any."""
    limit = part.limit if long else _SHORT
    own_build = part.plain and not plain
    data = part.data
    if own_build and data:
        # A part with its own build replaces the go_test's data.
        data = merge_data(native.existing_rule(_go_test_name() + "_inner")["data"], data)
    go_test_part(
        name = name,
        size = limit.size,
        timeout = limit.timeout,
        of = plain or _go_test_name(),
        args = [
            "-test.run",
            pattern,
        ] + (["-test.parallel=%d" % part.parallel] if part.parallel else []),
        case_caps = "//bazel/casecap/fragments:%s/%s.tsv" % (native.package_name(), name) if capped else None,
        check = part.check,
        data = data or None,
        deadline = limit.deadline,
        env = part.env,
        env_inherit = part.env_inherit,
        services = part.services,
        shared = not own_build,
        shared_inner = own_build,
        tags = part.tags,
        tools = part.tools + extra_tools,
    )

def test_parts(long_parts = [], capped_parts = [], part_tools = {}):
    """Declares the package's parts, after its go_test.

    Args:
      long_parts: the parts that keep the longer limit of _PARTS; bazel/test-size-exceptions.tsv
        has a row for each.
      capped_parts: the parts that have rows in bazel/test-case-exceptions.tsv.
      part_tools: additional tools by part target name.
    """
    groups = _groups()
    plain = None
    declared = []
    for name, part in _PARTS.items():
        tests = [test for group in part.groups for test in groups.get(group, [])]
        if part.files and native.glob([part.files], allow_empty = True):
            tests = [part.pattern]
        if not tests:
            continue
        _declare(
            name,
            part,
            part.pattern or anchored(tests),
            plain,
            name in long_parts,
            name in capped_parts,
            part_tools.get(name, []),
        )
        declared.append(name)
        if part.plain and not plain:
            plain = name
    unknown = [name for name in long_parts + capped_parts + part_tools.keys() if name not in declared]
    if unknown:
        fail("//%s: test_parts names %s, which has no test in this package" % (native.package_name(), ", ".join(unknown)))
