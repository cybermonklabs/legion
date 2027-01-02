**The repaired head `514b2efcfce05600c06b3b323270ad7b52330907` has no blocking review finding. It can open when its runs are ready.** I read `0c904e791256..514b2efcfce0` and ran the tests below in the issue pod. Both audits are complete.

**The agreed repair is there.** In both orders of the older unfollow reaching Envoy late, the newer follow stays and Envoy is asked again. If Envoy removes it for a private project instead, the topic ends and the agent is told. The two new host rows pass. The guide lists the three accepted topic-return cases, and INFRA-8612's test repair covers both message variants.

**My runs at this head:**

| Tests | Result |
| --- | --- |
| `session-mail-host` | 563 pass |
| `saved-follows` | 28 pass |
| `removals` | 145 pass |
| `harness-two-processes` | 72 pass |
| Earlier host plays, including both spellings and delayed answers | All pass |
| `claude-native-mail` | 160 pass, 1 fail |

The Claude Code failure is the row whose topic is removed as `person` after the relay left it and followed it again. It saw two follow requests instead of one. Its final topics and notice matched. That row passes alone at this head and at the preceding program, `0c904e791256`. The full-file failure remains recorded; I sent it to the implementer and tester. Output: `/legion/scratch/tmp/reviewer/t/n5-native.out:38`.

**The deep audit's delayed-list claim is an existing limit, verified.** B's successful repair reply has list 4 with `alerts, deploys`. A settles that repair, follows `builds` and saves list 5. B then saves its delayed list 4. `builds` disappears without a notice. The same ordinary delayed list does this at `0c904e791256` and on `main` `0f5dd75ed091`. Answering the already settled repair changes nothing. This change creates another opportunity for the existing race. The audit withdrew its blocker after that comparison. Play: `/legion/scratch/tmp/reviewer/t/zz-delayed.play`.

**Smaller, read only:** the two changelog fragments still claim without qualification that a left topic stays ended when another process had asked for it earlier. Accepted limit 1 is an exception; qualify that claim or remove those two sentences. The description also needs the three accepted limits and must drop its old sentence that Envoy's own answer counts as a leave. The structure audit's duplicated-condition advice needs no program change in this push.

**The join:** clean with `main` `487b50db2fadd01a5aad02be86d98e7168619ee5`. I read the joined Claude Code build file: each native test file belongs to exactly one target after #22116.

This is the review of the repaired range before opening. The pull request still needs its tester's pass, complete run evidence, and my review at its actual head.
