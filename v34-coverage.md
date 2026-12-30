# Verification v37: remaining real-host coverage

This map uses [spec v38 and Verification v37](dispatch://INFRA-8612/comment/fc7fecce-e640-4864-ba3c-83f500e7438e). C, D and E need final candidates. D `dec5ec71` is not final after the review and the observed dropped-hook failure. Earlier trials and static driver qualification do not pass later product heads.

| Requirement | Existing proof | Remaining work |
| --- | --- | --- |
| Accepted command, killed for two minutes | `handled/command-delay-restart`; the two Claude short restart controls instead became cards in the original trial, [finding](dispatch://INFRA-8612/comment/4a93e0a4-d591-4067-a6fd-d70134ec9a40) | Tester: final E short positive control must execute; then 120 real seconds down, zero effects, Dispatch `not_sent`, no card, including after replay |
| Accepted command, record store silent two minutes | New `handled/command-delay-store`; the same result-lookup fault stopped its short control | Tester: short lock control, then a physical database or keeper-file lock for 120 real seconds; same outcome as the kill. On Pi with the session database only: its local file writer is done before the call returns and its drain does nothing (`session-storage.ts:1223` and `:2682` of the pin), so a silent store beside a running program does not exist there. The architect settled this under decision `ba79a1aa`; with local files the kill runs in its place |
| Command waits ten minutes only for active turn | Claude Code's short control counted the shell only after its busy turn was released; no ten-minute result yet | Tester: prove ten real minutes of the host's own command deferral on final E; no self-waiting command |
| Late mail, counted command and `/compact`, 150 seconds | [Claude trial 52481302378](https://github.com/cybermonklabs/legion/actions/runs/52481302378) passed the bridge route and failed the known terminal card requirement on `ca108716` | Tester: final candidates, all of `401`, `503` and silence, with real Dispatch `/compact` positive control and one card for each command never accepted in time |
| Pi save recovery and kill beyond actual host timeout | Immutable driver `5d076d3b` observes the actual save-wait limit, then holds for that limit plus 35 seconds | Tester drives both recovery and kill schedules on final C |
| Kill during Pi commit | Immutable driver `5d076d3b` repairs lock cleanup and commit window | Tester drives `outage/killed-in-the-save` on final C |
| Kill while picture loads | New `repeat/killed-while-a-picture-loads`, real crash/restart, later mail and repeat line | Tester drives final C; `repeat-line-never` control must reject |
| Missing save-confirmation function at startup | New `handled/cannot-tell-saves`, plus pinned capability assertion | Tester drives final C, no source-word assertion substitutes |
| Pi relay `c-repeat` counted tool, later mail and warnings | New `repeat/killed-before-the-note` and `repeat/killed-after-the-note`, SQL store | Tester drives final C and the note/line mutations |
| Hidden cross-mode Retry: exactly one sender notice | Immutable driver `upgrade/legacy-takeover` asserts exact notice and resend-as-new guidance | Tester drives both state forms; no-notice control and explicit count remain required |

`MapClosedRelay` independently compared the v36 text with the current driver, lists and tester overlays. The review found missing selections and unidentified fixtures, recorded with source anchors in [the coverage finding](dispatch://INFRA-8612/comment/fb7599a1-9113-471a-aa61-ec6bf4b6a6d2). Its first SQL inventory omitted the SQL-backed command-delay and corrected-Stop overlays; the corrected inventory below includes them. This source review is no runtime result.

## Commands: two distinct cases

The [recorded command decision](dispatch://INFRA-8612/comment/968231fb-9cca-4cd8-ab5c-cfe54503eb39) distinguishes a command that Dispatch accepted in time from one that never reached acceptance in time.

- Accepted in time, but a kill or silent record store prevents its start within a minute: zero effects, `not_sent` on Dispatch, no card.
- Late before acceptance, or refused by Dispatch as too old: zero effects and one card.
- A command with output must give Dispatch that output. A silent command is proved by its counted effect and true outcome, not a manufactured result.

On the observed Pi pin, registered handlers start during a running turn. The self-waiting fixture is removed; it would not prove that the host defers a command. The ten-minute case therefore does not apply to Pi. Claude Code's short control deferred the counted shell until its active turn ended; the full ten-minute run remains required.

## Closed-list selections

The first-merge list is the opening of Verification v37 and the plan's closed-list decision. Per-host observations and assessments of implementer rows belong in [first-merge evidence](dispatch://INFRA-8612/artifact/first-merge-evidence-md); no whole-check pass replaces its unfinished native rows.

| Part | Required surfaces | Selection status |
| --- | --- | --- |
| C, Pi | Packed host with local files and exclusive SQL state, plus actual replacement pods and relay `c-repeat` | Final candidate not ready. Current local selectors: file 43 plain/13 held; SQL 50 plain/12 held. Answer-outage, downgrade-command and gap-on-return rows are now selected. All held rows need fresh proof-patch qualification. Fork and independent-container old-host fixtures are being prepared |
| D, Codex | Packed host with local state, actual replacement containers, thread transitions, upgrade kills and cut-off turns | `dec5ec71` results do not carry to repaired D. Current local selectors: 47 plain/33 held, plus real-container, eleven unchanged MAIN Claude suites and both-version first-half upgrade proofs. Six dropped-hook rows cover Escape, child-hook death and control in both code modes. Three more code-mode cases cover outer output/turn end while the inner hook lives. The genuine two-starter cut-off case and pinned Claude compatibility case are separate from the four mail-after-Escape rows |
| E, Claude Code | Both local versions, terminal and bridge; actual pods on pinned 2.1.311; cut-off turns | Pinned 2.1.311: 2 deciding/51 other plain/17 held schedules. Diagnostic 2.1.358: 2 deciding/54 other plain/17 held, including its newer held-card/waiting-message/card-in-turn rows. These lists are disjoint. The accepted-slash short-restart repair must run on final E. Measured receipt schedules use only the private heavy route |
| Receipt times | Pi and Claude Code with local state and SQL, exact measured workload and failing limit control | Immutable `7ec8f0b5` input recovered; separate machines, 12,536-copy replay plus qualifying quiet continuation. No added production query or scaling |
| Expired mail | Each host, listener of #14615 built separately where needed | Final host plugin with the named listener; extra listener schedules hold no plugin merge |

Exclude INFRA-9217's bound and native-only runs. Cut-off-turn runs are required for final D and E because #15454 is on `main`. The [clarified Codex rule](dispatch://INFRA-8612/comment/cf9e622c-2388-43e8-8e03-329a9703dfd6) reads the saved line at interruption: a saved target must be in the literal first request after the next prompt; an unsaved one may arrive in a later request of its own. Run once with an agent message starting the cut turn, once with a person's. Claude's cut-off case runs pinned on D sources for shared-file compatibility and on both E versions for E. Each deciding host case needs a behavior-removing control. Local Claude lists start together on separate machines; pod lists stay pinned. Under [the timing decision](dispatch://INFRA-8612/comment/147a5253-1377-4e37-8655-08a313ded9ea), only pinned results decide E's verdict, acceptance and merge. Nobody waits for 2.1.358, but a defect observed before merge is repaired in E; one found later is repaired in the next change.

Seven mixed relay/native checks receive no `pass` at this merge: `c-handled`, `c-receipt-time`, `c-origin`, `c-follows`, `c-gaps`, `c-take-back` and `c-lost-record`. Their per-host runs and the assessment of implementer rows belong in [first-merge evidence](dispatch://INFRA-8612/artifact/first-merge-evidence-md).

## Settled fixture gaps and state variants

The [architect's answer](dispatch://INFRA-8612/comment/ba79a1aa-92bc-4a48-b748-e01ce746cc35) settles the [coverage finding](dispatch://INFRA-8612/comment/fb7599a1-9113-471a-aa61-ec6bf4b6a6d2). The tester supplies the one-event/two-Pi-session schedule, Stop while the message is still only in Envoy, and the live old-Pi SQL-host fence. DueProofs supplies the intermediate build without save confirmation and the 73-hour start. The move of profile means relay to native and back, so it needs no relay fixture.

The existing quick old-Pi fixture runs two real exclusive-SQL programs on one machine and exercises lapsed-lease refusal. The [placement decision](dispatch://INFRA-8612/comment/471a0031-aae4-48f0-9a0a-82cad9c2f641) additionally requires two independent containers, distinct disks and host names, sharing only the isolated test database, with `docker pause` freezing the old one. That fixture is being prepared; the local result will not substitute. The old program must save no line, confirm no message and exit, while the replacement shows the message once with R10's line.

The same decision requires Pi's actual fork on file and SQL storage. It gets its own mail, repeats no copied conversation message and holds none of the original session's mail. The original continues. Topics compare with a fork on `main`; they are not required to be empty. Claude/Codex side questions while another session is open belong wholly to the following relay change; Pi's case remains in C.


| Pi placement | Existing coverage source | Limit |
| --- | --- | --- |
| Local file journal | Ordinary selectors plus unavailable contract-boundary `records-silent` and real kill/restart | A synchronous file append has no pending SQL-style save; no physical silent-file-store claim |
| Session database | Both storage matrices, real save recovery, kill during commit, command-start save delay and old-host lease loss | Cached conversation reads cannot be made silent by a SQL write lock; the architect assigned the unavailable contract row to local files only |
| Actual replacement pod | Explicit Pi and Claude kind selectors; Codex fresh-container controller | Codex inherits only `/legion`, with fresh HOME/runtime/processes and copied inodes. Same-directory `podSession` tests are not new-pod evidence |

The old `HOST_RECORDS_PI_UNCONFIRMED=1` flag is absent from the current driver and conflicts with an older one. Final selections omit it. Proof-hook cases need the current control patch, not `review17`'s patch. Duplicate selectors that call the same scenario are selected once.

The [SQL interpretation decision](dispatch://INFRA-8612/comment/bfe57643-1228-44a3-ae6a-8878c5fb4906) leaves all three physical SQL-save silence cases selected. The [busy-unload decision](dispatch://INFRA-8612/comment/bfa8815c-385a-4f02-a7df-5739c586af54) requires an interrupted older thread with named queued messages before its unload; steady mail legitimately keeps a thread busy.
