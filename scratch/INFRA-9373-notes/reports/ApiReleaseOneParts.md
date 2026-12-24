# api_release_one parts: deadline misses on Jobs (INFRA-9373)

Status: in progress (see "Final runs").

## Cause

Each part's Bazel test time is four costs added up: the part's setup, Open's template, any further template its tests build, and the tests themselves.
- **Setup**: about 5.5 s on a quiet node. Part of it is I/O-heavy:
  - `with-tools.sh` copies the whole runfiles tree (`cp -RL`) for the `source_tree` tool.
  - `bun-checkout.sh` unpacks the Bun install ("published 16 of 16 member(s)") for `bun_checkout`.
  - No test in any release-one part uses either tool. Only check_states_publish_test.go and decision_entries_test.go use bun, and testcheckout falls back to the runfiles when LEGION_TEST_CHECKOUT is unset. No release-one test reads PGBIN or runs a PostgreSQL client either.
  - The parts copied these tools from `api_test`.
- **Open's template**: built from every migration, 6.4–7.4 s on a quiet node.
- **Further templates**: some tests build another template inside their own time: baseStoreThenReleaseOne's base-schema template, or ciphertest's broker store.
- **Tests**: the rest.

On a slow node every cost grows, and the copy grows most:
- In run 20261224T122949Z-73716c980e11-ae46 (73716c98, no patch), acceptances_and_answer_routes spent about 34 s before its template began: 12:48:09 "Executing test", template failed after 17.16 s, test duration 52.3 s. Go's alarm was then set to 3.165 s, and the tests panicked.
- On the quiet node of run …-7e21, the same setup took about 5.5 s.

## Runs (a775b26e plus the working copy's api/BUILD.bazel; every part, no filter, one test at a time)

`duration` is Bazel's "Test duration". `other` is duration minus Open's template minus the tests' wall time (storetest's `tests_s`).

### Before (run 20261224T142851Z-a775b26efe64-7e21, quiet node)

| part | duration | template | tests wall | other |
|---|---|---|---|---|
| agent_lists_and_side_questions | 16.5 | 7.3 | 4.1 | 5.1 |
| legacy_reply_delivery | 15.5 | 6.7 | 2.5 | 6.3 |
| comment_arms_and_route_inventory | 16.7 | 6.5 | 4.5 | 5.7 |
| inbox_marks_and_replies | 26.0 | 6.6 | 13.2 | 6.2 |
| moved_index_and_session_reads | 15.8 | 6.4 | 3.4 | 6.0 |
| direct_post_delivery (with TestADirectPostCountsTowardNoReferencedByCount) | 21.4 | 6.5 | 11.3 | 3.6 |
| moved_post_meaning | 25.8 | 7.4 | 12.4 | 6.0 |
| direct_reply_credentials | 25.1 | 6.6 | 12.6 | 5.9 |
| direct_thread_writes | 14.6 | 6.9 | 2.2 | 5.5 |
| acceptances_and_answer_routes | 19.8 | 6.7 | 7.7 | 5.5 |
| direct_post_search | 29.7 | 7.0 | 17.4 | 5.4 |
| moved_post_readers_and_owners | 16.6 | 6.6 | 4.3 | 5.7 |
| moved_post_writes_and_attempts | 21.6 | 6.7 | 9.3 | 5.7 |

The failures in this run:
- TestABaseSenderTakesNoReleaseOneAttempt and TestReleaseOneTakesWhatEachGuardSkipLeaves fail by design while the pinned base carries no guard (release_one_base_senders_test.go:89).
- TestADirectPostCountsTowardNoReferencedByCount needs BacklinkCountsFix's production change, which these patches do not carry.

### Tools dropped (run 20261224T144751Z-a775b26efe64-7177, a noisier node)

`other` fell to 0.8–3.2 s (mean about 2.8), against about 5.5 s before. Templates on this node took 6.4–22.0 s, and inbox_marks_and_replies took 47.2 s, past the 45 s split rule: Open's template 15.2 s, and its slowest test, TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule, 28.7 s.

### Tools dropped and the backlink test moved (run 20261224T145017Z-a775b26efe64-676f, a noisier node still)

Templates took 6.4–21.6 s. direct_post_search took 52.7 s and moved_post_meaning 47.4 s. Each holds one test, and that test took 30.2 s and 31.5 s here, against 17.4 s and 12.4 s on the quiet node.
