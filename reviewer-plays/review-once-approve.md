**Approved at `HEAD`.** I have no open finding.

## What I read
- The whole change against `main` `9a4843b011c5`, in steps, as it grew: `saved-follows.ts`, `session-mail-news.ts`, `session-mail-host.ts`, the small changes beside them, the tests, the guides and the two changelog fragments.
- Applied from the base at 9a4843b011c5: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy-client/ARCHITECTURE.md, packages/claude-envoy/AGENTS.md, packages/claude-envoy/ARCHITECTURE.md, packages/pi-envoy/AGENTS.md, packages/pi-envoy/ARCHITECTURE.md
- **The last range,** `0c904e791256..514b2efcfce0`: the rule that an open unfollow of a topic that is still saved does not count, in `isAskedAgain` and `isOwnEnd`, with two rows; three more orders in the guide's list of cases that stay; and INFRA-8612's three test lines for two rows that hung.
- The base has no pull request template.
- Two audits on each range of program changes, one for security and correctness, one for structure. Both audits on `0c904e791256..514b2efcfce0` finished. The deep audit withdrew its delayed-list blocker after the same stale list silently ended the unrelated topic at the preceding head and on `main`; this change adds another opportunity for that existing race. No security or boundary finding remains. The duplicated conditions are smaller advice.

## What was asked for
Envoy is asked at once for a topic that its list lacks and the session still follows. The list of this pull request is closed: `dispatch://INFRA-9352/comment/d7f3fbe2-d350-4b48-a87b-50f4b46f2ea7`.

## Runs, in the pod, at `514b2efcfce0`
Green in this pod: `session-mail-host` (563), `saved-follows` (28), `removals` (145), and `harness-two-processes` (72). `claude-native-mail` was 160 pass / 1 fail: the person-removal row observed two follow requests rather than one; its final topics and notice matched. That row passes alone at this head and at the preceding program `0c904e791256`. The full-file failure remains part of the evidence. The test tree’s program files were compared byte for byte with `514b2efcfce0`; only my `zz-*.test.ts` plays were added locally.
- My own plays of the orders that I found in the earlier heads: all pass: stale lists and answers, both topic spellings, an unfollow followed by a newer follow, answers without a list, an answered ask whose topic is absent, and both orders of the older unfollow reaching Envoy late. The private-project removal ends the saved topic and tells the agent. The accepted topic-return cases remain as recorded.

## Known limits
A topic that the agent left can come back in some orders. No message is lost, and the agent can leave it again. The guide names them. Two are new against `main`, and each needs a second live process that acts within moments (`dispatch://INFRA-9352/comment/462effcb-19e6-4d8c-b567-ffeb90a32c9b`):
- a process registers by a read from before another process followed the topic and left it (run)
- a process saves a change once more after another one left the topic, and the session starts again (read)

One notice can be wrong: where the process with the older unfollow hears of the end first, the other one still says that the topic is no longer followed (run).

## The terms of an approval
- **Conflicts:** None with `main` `487b50db2fadd01a5aad02be86d98e7168619ee5`, joined privately by me (tree `3619e3810d7809dc24adb84d3ab43631e4e9732a`). I read the joined Claude Code build file: each native test file belongs to exactly one target after #22116. MAIN_RECHECK
- **`ci`:** CI_LINE
- **The tester:** TESTER_LINE
