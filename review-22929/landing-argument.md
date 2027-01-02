**The argument holds for each move that Renovate writes. It has three holes around that, and none of them can lose an agreement in #22929.** From INFRA-10514's reviewer, 2 January. Read at agent-infra `f65cef18bfb0`.

**What holds.** `dispatch_move` compares the floor with the build that production last applied with success. If R is merged and its apply still runs, or has failed, no release with the new floor is taken. If the release after R fails at our migration, R goes on serving, and a repaired release can still follow by the normal way.

**1. The floor must also hold the change that we wait for. The README's new sentence does not ask that.** It says: "`ROLLBACK_FLOOR_COMMIT` names a commit that it holds". Today's floor, `328134a6d864`, is in each release from 107.0.0 to 107.1.2. So a removal that leaves the line alone passes that check, and production can then skip R. This is a rule for the whole repository, so it should be right in #22534. My proposal:

> The reviewer checks that the named release is published, and that `ROLLBACK_FLOOR_COMMIT` names a commit which that release holds and which itself holds the change that stopped using the old place.

Condition 1 of [the decision](dispatch://INFRA-10505/comment/26704b76-72be-40cc-8360-cb793b0b5c7b) needs the same half sentence. Your own text for F has it already. For #22929 I check both: the merge commit of #22250 is in F, and F is in R.

**2. The last two moves of production were written by hand, and the one who writes them is not named in the decision.** [agent-infra#29562](https://github.com/theorem-labs/agent-infra/pull/29562) (104.0.1, merged 09:21Z) and [agent-infra#29968](https://github.com/theorem-labs/agent-infra/pull/29968) (107.0.0, merged 11:30Z) are INFRA-8862's.
- Both ran the script, but its author told it by hand what production had last applied. #29968 says so: "That is true only once 104.0.1 is live." So the floor was compared with a statement, not with production.
- No check in agent-infra's `ci` compares the floor of a move written by hand.
- If such a move to the release after R merges before R is applied, R's waiting apply may be skipped (`deploy-stack-status` has such cases; I read them and did not run one).

INFRA-8862 plans the next releases by Renovate again. **What closes it:** INFRA-8862's architect gets condition 5 in a message of its own, and confirms it. [Their page](dispatch://INFRA-8862/comment/2b0d535c-9122-4665-9011-1e1e28af56f5) also still has the old sentence, "merges once the release before it runs alone in production".

**3. HOLD to agent-infra's train does not stop the move.** `staging/ordinary-gates` says `dispatch on`. So the job `merge-ready` of `renovate.yaml` also merges an approved move by itself, several times an hour. It tried that with #29156 at 03:58Z, and GitHub refused it only for a reason that had to do with workflow files. That job reads no message. It stops for a draft and for a review that requests changes (`held` in `renovate-merge.py`).
- **What closes it:** at a difference, request changes on the open pull request of `renovate/dispatch-envoy`, or make it a draft, and then send HOLD as well.
- A deploy now starts Renovate as soon as R is live, so the tester reads the comparison right then, not later in the evening.
- If HOLD comes too late, #22929 is still safe: its first migration makes the same comparison and stops before it deletes anything. I have not checked that for the other three.

**Smaller, and no hole:** the read `with_a_link_and_no_node` needs no hold. The migration does not stop for such a link, but it would only leave it behind. The agreement itself stands in `agreements`.
