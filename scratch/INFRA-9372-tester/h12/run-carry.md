# Run-or-carry at c6fbda69d2d1b9c48e77da0e13e2e27306f037cf (spec v39, Verification v35 pending, R1 as the architect ruled 12:03Z)

One test-only commit over 0e1fb601: api/ownerless_comment_guard_test.go only (+77/-50). TestEveryCommentRouteRefusesAnOwnerlessComment is split into three top-level tests by phase. Each has its own fixture, walk and unchanged-rows check. The other two are TestEveryCommentRouteAnswersAnOwnerlessCommentsShortIDAsMissing and TestEveryCommentRouteAnswersAMessagesIDAsNoRowAndRefusesItsCopy. No production file changes, and ownerless_comment_walk_test.go is unchanged.

By the shard model (rules_go: test index mod 48 + 1, over 5,430 declared tests), the three walk tests are in api_test_shard_11, _12 and _13. TestTheReferenceReadsSkipAnOwnerlessComment is in _15 and TestAShortIDSkipsAnOwnerlessComment in _16. The commit adds two tests in the guard file, so each api test after it in file order moves two labels; the tests in files before it keep theirs.

| check | named tests by Bazel label at the head | controls | reason |
|---|---|---|---|
| c-guard | RUN: shards 11-16 (two Jobs of three labels) | RUN: all 28 (V34's 25 as 27 mutations, plus k14b) at ci4 = c6fbda69 + main's ci-images.yaml, each with the three walk tests (or its own reference or short-id test) | the commit is c-guard's named test file; its rows move to the new tests (architect 12:03Z) |
| c-senders-skip | CARRY from 0e1fb601 (label runs: outbox_test_shard_2, api shards 5, 10 and 39) | CARRY from 0e1fb601's tree (h11: all 36 at 60fe69f9 = 0e1fb601 + ci-images.yaml) | the commit touches no file its tests or controls read; outbox is untouched, and the guard test file defines nothing the senders, sweep, delete or T7 tests call |
| c-message-replay | CARRY from 0e1fb601 (api shard 6) | CARRY from 57e7ed01 | same reason; the replay test uses none of the guard test file's names |
| c-no-route-closes | CARRY from 0e1fb601 (routes_test) | CARRY from 57e7ed01 | routes does not compile api test files |
| c-edge-frames | CARRY from 0e1fb601 (listener shard 14) | CARRY from 57e7ed01 | cmd/listener does not compile api test files |

By the shard model, the carried api tests in files that sort before ownerless_* keep their labels: T7 in shard 5 and the replay test in 6. The delete test moves 10 to 12 and the sweep test 39 to 41. That changes which tests share a label with them, not their code.

Independent check (RunCarryH12): none of the four carries can be affected. The diff is the guard test file alone. It adds two top-level tests and one method (ownerlessThread.walkStart), removes nothing, and adds no var, const, type, init or TestMain (api's TestMain is in server_test.go, unchanged). Nothing outside the file uses its names. outbox, routes and cmd/listener depend only on the api library, whose glob excludes *_test.go.

Verification v35 (12:30Z) against v34: c-guard names the three walk tests and splits (1)'s rows among them. c-senders-skip, c-message-replay and c-edge-frames change only which label runs their tests: the shard labels that hold them, which is how they ran at 0e1fb601. Their behaviour text and negative controls are unchanged, so the carries hold at v35. c-no-route-closes is unchanged (v31). The general paragraph adds that a check of a split target runs by every shard label that holds a test it names.
Verification v36 (12:32Z): differs from v35 only in the general paragraph, which writes <name> and <name>_shard_<n> as code (diff v35.md v36.md: line 3 and the content hash). No check block changes. Results are recorded against v36.
