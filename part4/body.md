## Outcome

An operator can see from two logs whether two programs decide the sign-ins at the NATS hub alike, and whether everybody was seen: `envoy-admin hub compare`.

## Why

INFRA-9351. The NATS hub's login moves from the broker into a program of its own. That program first judges each sign-in beside the broker without answering any. Before it may answer, somebody has to see that it decides as the broker does.

## Change

- **`envoy-admin hub compare` reads both logs and pairs the lines of each connection,** during the time that both logs cover, less 30 seconds at each end. It calls no server and needs no token.
- **A different answer, name, user, account, path, right or label is a difference.** So is a login that lasts over 40 seconds longer in one of them.
- **What is no comparison never counts as agreement.** A sign-in that one program could not decide is counted as undecided, and one that only one program saw as missing. So is one where neither had read the labels' key, since then neither line has the rights, and one that a program both refused and let in without having read the ends.
- **One thing is excused, and the output says how often.** The broker can store a session's path or list during the very sign-in that both judge. So a link or list that the broker first had at most five seconds before is no difference, where the other program has none yet or the one that the session had before. A path counts as compared only after one sign-in at which nothing was excused.
- **Sessions that were never compared are named,** the first three with the number of all. They don't change the exit code, since one lost line can do that.
- **The exit code is the result:** 0 for no difference, 1 for a difference, 2 for wrong input or a log line without what the comparison needs, and 3 where too little was compared. That is where an expected name is absent, or over 1% of the sign-ins are missing, undecided or without a line.
- **`--paths` says on which paths the stack lets sessions in:** `legacy`, `native` or both, which is the default. The guide says which value belongs to which stack.
- **The broker's guide has the calls,** both log filters and the meaning of each code.

Three points make the broker's log line exact where two programs could differ for no reason, and close the review of #22315:

- `rights` is empty where the labels' key was not read for the decision, even if the key arrives before the line is made.
- While the writer hold cannot be read, an operator's user that the hold would not let in either counts as decided. The reason stays in the line `refused NATS connections`.
- A test holds the hashes of the rights and the labels to fixed values. Else two releases could hash one answer in two ways and differ on every line.

No answer at the hub changes.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The command `envoy-admin hub compare`, its flags and its exit codes | new | operators | nothing |
| The log line `natscallout: decided a sign-in` | the broker, `cipherd` | this command | nothing. No member is new, and `rights` and `undecided` differ only in the two cases above |

**The way back:** a revert. Nothing is stored.

## Not proven

- **No second program writes this log yet.** The tests make the lines of both sides themselves.
- **No log of production was compared.**

## Verification

Every test ran on the build machines.

- **With the change, everything** (run `20270102T113408Z-7f657f448aaa-4322`, one step before the head): every label passes. They are the whole packages `natscallout`, `signinlog` and `cmd/envoy-admin`, all of `cmd/cipherd`, both tests of the broker's reference, dead and unused code, the vets, Gazelle and the change entries. Each stored fault of `packages/envoy` still applies.
- **At the head** (run `20270102T121509Z-cba6f0ea2db9-ce34`): `signinlog`, `cmd/envoy-admin`, Gazelle, the change entries, the checks of the guides, dead and unused code and two vets pass. What came after the run above is the value `native` of `--paths` with its tests and its lines in the guide, and one corrected row of a test.
- **Red first, the review's points** (runs `20270102T114918Z-06ee2aaea86f-30ca` and `20270102T121802Z-8930e191a69a-a68a`): with the comparison as it was before them, each new test fails at its own check. Among them are a link that the broker never stored, rights that neither hashed, an empty `--expect`, a stack with sessions on `native` alone, a count under another name, which a planted name in the broker's code gives, and the cause of an unread hold.
- **Red first, the command** (run `20270102T042355Z-58bf46d72fe6-0116`): with the code stubbed out, its tests fail at their own checks.
- **Planted faults** (run `20270102T042611Z-aa1791a7d9f6-58af`, on an earlier form of this change): 4 of 4 are found. What is undecided counts as compared, a missing line counts as agreement, the length of a login is ignored, and the lines are taken in the order of the file.
- **The three points on the log line, red first** (run `20270102T065908Z-7069aa741fa0-6de6`): each fails at its own check, and a planted change of the hash fails at the fixed value of the rights.

Chain: none, this stands on `main` (`@MAIN@`).
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
