import sys
take = [p for p in open(sys.argv[1]).read().split("\n") if p]
D = "packages/envoy/internal/dispatch/"
why = [
 (["api/tests/requests/as_of_threads_test.go"], "`message_deliveries` leaves the tables whose rows a read at a past time may not scan. No request of release 1 reads that table."),
 (["inbox/integration/read_test.go"], "`message_block_refs` leaves the list of link tables, and the conversations are listed from `comments`. The case \"a message\" is now \"a moved post\"."),
 (["refs/scope_sources_seed_test.go"], "`messages` leaves the tables that must be read through an index."),
 (["graphcensus/census_roles_test.go"], "the count of rows that name a role no longer adds `messages.target`. The mention and the attempt of the comment name the role."),
 (["refs/refs_one_source_seed_test.go", "refs/testdata/refs_one_source_seed_sample.sql", "refs/testdata/unbatched_one_source_seed.sql"], "the two queries and the test's own count read the comments with `moved` set."),
 (["api/tests/inbox/inbox_dismissed_scale_seed_test.go"], "counts the dismissed conversations in `user_agent_comment_thread_dismissed`."),
 (["api/tests/conversations/broadcasts_test.go"], "reads a recipient's position from `comments`."),
 (["api/tests/conversations/session_copy_protected_projects_test.go"], "one case has a new name, \"a direct post of two projects from the release before\". It asks for the same projects."),
 (["sessionanswers/main_query_test.go", "sessionanswers/answers_by_destination_test.go"], "the plain query that the answers of a session are compared with reads the old posts from `comments`."),
 (["asof/bind_bench_test.go", "asof/testdata/bind-statements.txt"], "the statements that the benchmark rewrites, and their recorded form, read `comments`."),
 (["textversions/reread_bench_test.go"], "the benchmark no longer runs `analyze messages`. It reads no message."),
 (["api/apitest/testserver/direct_post_ownerless_bounds.go"], "drops a check of its own setup, that the trigger gave the post its session. `TestAReplyFarDownAChainStaysInItsConversation`, which stays, proves that of the trigger."),
 (["api/tests/search/search_test.go"], "the page test counts comment nodes where it counted message nodes, because its old posts are comments now."),
 (["api/tests/search/search_meaning_residency_test.go"], "the bound is the one of questions (400 copies) where it was the one of messages (1,000)."),
 (["embedqueue/coverage_counts_test.go"], "the vector whose model changes is that of a comment where it was that of a message."),
 (["store/row_security_lost_copies_test.go"], "the item that stands beside the lost ones is a comment where it was a message."),
 (["store/search_index_config_test.go"], "builds the index of comments where it built the index of messages. The option cases are the same."),
 (["packages/envoy/cmd/dispatch/search_index_vacuum_test.go"], "vacuums the index of asks where it vacuumed the index of messages."),
 (["store/meaning_vectors_graph_build_test.go"], "one size row is of kind `ask` where it was of kind `message`. Its numbers are the same."),
 (["store/row_security_parents_test.go", "store/row_security_stamp_locks_test.go", "store/row_security_policy_form_test.go", "store/migration_lock_forms_test.go"], "the example table of a general rule is `comments` or `asks` where it was `messages`. The expected answers are the same."),
 (["store/key_fill_bound_test.go", "store/key_fill_turn_test.go"], "the fill that is stopped, delayed or refused is that of `comments` where it was that of `messages`. The expected answers are the same."),
]
new = {"refs/block_embedding_states_index_test.go": "new: the read of a document's block vectors takes only that owner's rows from the index."}
mixed = [
 ("store/row_security_metadata_test.go", "the two tests of where a writer places a row use `comments` as their example."),
 ("store/row_security_lock_order_test.go", "the test of a table with fixed keys uses `comments` as its example."),
 ("store/row_security_key_lookups_test.go", "the vectors that are looked up are those of a comment."),
 ("store/row_security_stamp_columns_test.go", "two controls leave a column out of the stamp of `broadcasts` where it was that of `messages`."),
 ("store/migration_locks_test.go", "the control reads `asks` beside the table that it alters."),
 ("store/key_fill_unsourced_test.go", "the count of rows without their source is taken of a comment and its delivery."),
]
comment_only = ["api/tests/conversations/reply_attempt_bounds_test.go", "outbox/targeted_message_role_test.go", "api/tests/search/search_direct_posts_test.go"]
full = lambda p: p if p.startswith("packages/") else D + p
used = {full(p) for files, _ in why for p in files} | {full(p) for p in new} | {full(p) for p in comment_only} | {full(p) for p, _ in mixed}
assert not (used - set(take)) or print("NOT TAKEN", used - set(take), file=sys.stderr) is None
short = lambda p: p[len(D):] if p.startswith(D) else p
seeds = [p for p in take if p not in used]
print("COMMENT ONLY " + ", ".join(f"`{p}`" for p in comment_only if full(p) in take))
print(f"SEEDS {len(seeds)}")
folders = {}
for p in seeds:
    d, f = short(p).rsplit("/", 1)
    folders.setdefault(d, []).append(f)
for d, fs in folders.items(): print(f"  - `{d}`: " + ", ".join(f"`{f}`" for f in fs))
print(f"ASSERTS {len({full(p) for fs, _ in why for p in fs} & set(take))}")
for fs, r in why:
    fs = [f for f in fs if full(f) in take]
    if fs: print("  - " + ", ".join(f"`{f}`" for f in fs) + ": " + r)
print(f"MIXED {sum(full(f) in take for f, _ in mixed)}")
for f, r in mixed:
    if full(f) in take: print(f"  - `{f}`: {r}")
for f, r in new.items():
    if full(f) in take: print(f"NEW\n  - `{f}`: {r}")
