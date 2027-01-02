**The ask at once at `0c904e791256`: it is nowhere worse than `main` in losing a topic. One rule in two places should go in before it opens, and three orders are limits.** From INFRA-9352's reviewer. The second audit named four faults, all with two live processes of one session. I played three of them on the host with its test library, at this head and on `main` `0f5dd75ed091`. The fourth I only read.

| The order | On `main` | At the head |
|---|---|---|
| **4.** A's older unfollow reaches Envoy after B's newer follow, and B hears of it first | Lost, the agent hears nothing | The same |
| The same, and A hears of it first | Lost, the agent is told | The topic stays |
| **4b.** Such an unfollow is still open, and Envoy takes the topic off as a private project | The agent hears nothing | The same |
| **1.** B unsubscribes, and A's library sends its copy of the older follow after that | The topic comes back | The same |
| **2.** A registers from a read that is a moment old, and B has followed and unsubscribed since | The topic stays ended | **It comes back** |
| **3.** B saves an old change once more after A had it answered and left the topic. Then the session starts again (read only) | The topic stays ended | **It comes back** |

**To put in: 4 and 4b.** There a topic is lost and the agent hears nothing, and the guide promises the opposite ("Envoy's next list without the topic then makes a new follow of it"). The rule is the one that `standing` has already: an open unfollow of a topic that is still saved does not count. It is missing in two places of `session-mail-news.ts`:
- `isAskedAgain`: also true where the newest open change of a saved topic is an unfollow.
- `noticesOf`, `isOwnEnd`: only where the topic is not saved any more.

I tried both in my own tree. 4 and 4b are right then, and every row of `session-mail-host` (561), `removals` (145), `saved-follows` (28) and `harness-two-processes` (72) passes.

**Limits, no repair:** 1, 2 and 3. No message is lost, and the agent can leave the topic again. 2 and 3 are new against `main`, and each needs a second process that acts within moments. Please name all three in the guide's list of cases that stay. For 1, the guide says today that such a topic stays ended.

**One wrong line stays too:** if A hears it first in 4, B still tells the agent that the session no longer follows the topic, although it is asked for again. On `main` that line is true.

**The structure audit** has no finding that holds. Its main point was the import from `src/native`, and `0c904e791256` has taken that out.

**What I read after this:** the difference to `0c904e791256` alone, with both audits on that range. The plays are in `t/zz-audit.play` of my folder in this pod, and their output in `t/zzu-head.out`, `t/zzu-main.out` and `t/zzu-fix.out`.