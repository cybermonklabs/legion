**Test of `988ba579`: fail.** This list and the reviewer's two lists ([first](https://github.com/cybermonklabs/legion/pull/14750#issuecomment-8145879944), [second](https://github.com/cybermonklabs/legion/pull/14750#issuecomment-8146110284)) are one return. I do not repeat their points. The faults of the product that make this a fail are in those two lists. My own runs of the packed hosts, which do not cover the whole list of this merge, showed no other one. What I add is in the tests, the proof scripts and `ci`.

"Run" means that I ran it at this head. "Read" means that I followed the code and ran nothing.

### To repair

1. **31 of 32 deliberate breaks passed the tests that I chose for them (run).** I broke one rule at a time and ran up to four test files that should catch it. I ran no packed host against a break, so a schedule can still catch some. The list with each break, its exact edit and the tests is `missed-breaks-988ba579.md` on INFRA-8612 (`dispatch://INFRA-8612/artifact/missed-breaks-988ba579-md`). The ones that cost an agent or a person most:
   - A pod's agent never learns the path of the save socket, so it takes no mail (`go-save-socket-variable-renamed`).
   - The pod saves the records before the conversation (`go-records-saved-before-transcript`), or a new pod starts without the saved records (`go-new-pod-lacks-record-file`).
   - A record file cut to zero bytes reads as a new one (`emptied-record-file-reads-as-new`).
   - A Stop names a message that the agent was shown (`claude-stop-names-shown-message`).
   - A copy does not wait for the message that is still being handled (`pending-copy-wait`), and a later message overtakes an earlier one (`lane-order`).
   - A corrected text on the same attempt is taken for a repeat (`edited-time-lost`).
   - What an older build recorded after a rollback is not taken over (`rollback-not-read`, `claude-pod-rollback-keeps-old-follows`).
2. **No test of the host layer protects the rule that a key counts only inside its source (run).** Without `identity.source` in `identity.ts:43`, all 58 tests in `packages/envoy-client/src/host` pass. I did not run the plugins' tests against this break.
3. **Tests that cannot fail, or that race a clock (read).**
   - `claude-record-delivery.test.ts:90` waits one `setImmediate` and then expects no card. A delivery needs longer than that in any case.
   - The outage and rebind cases of the conformance suite are answered by the test's own wrapper on Claude Code (`claude-host-records.test.ts:612-634`) and Codex (`codex-host-records.test.ts:388-405`), so they never reach the adapter.
   - `host-records.test.ts:911` in `pi-envoy` has to finish a save within the real 1.5 s of the Stop. `:723-757` takes 100 ms without a file as proof that a shell did not start.
   - By count, 20 cases of that file wait through the real 1.5 s, about 30 s in a target with a 60 s limit.
4. **`follows/role-released` on Oh My Pi failed once (run).** `host-records-pi-follows.ts:220` reads the old role's holder once, right after the session took another role, and found the session still there. I read that as the schedule being too early, and have not proved it. The schedule stopped there, so its later steps did not run. My repair waits for the change; it has not run yet.
5. **`upgrade/return-and-back` can fail with today's release (`442ad5d6`) as the base (run).** It failed once on Claude Code: the older plugin itself showed a message again, which the spec allows, and the schedule expects one row in all. It has to compare with the rows that stood before the second upgrade. With that change it passed, but the older plugin repeated nothing in that run, so the new comparison is not yet tried. On Codex it passed unchanged.
6. **`host-records-pod-kind.sh` gave up on its own PostgreSQL after 90 s (run),** so `conformance` in a pod did not run at this head. The script prints no log of that container, so the cause is unknown. Let it print the log before it cleans up.
7. **`ci` of this pull request is red** ([job](https://github.com/cybermonklabs/legion/actions/runs/52254305414/job/161592651404), on the merge commit `0d34b3c5`). Its test step ran into its own limit of 3,590 s: 239 of 491 tests passed, 252 never ran, none failed.
8. **The three `expiry` schedules cannot pass on Oh My Pi 18.18.6 (run, joined with #14615).** They wait for a `gap` record, and the plugin writes none on a release that confirms no save. The conversations show that the plugin did its work: one notice "messages may be missing" for the first loss in each. This merge holds "a gap notice" on Oh My Pi, and the evidence document has no row for it. Let the schedule read the notice on this release. Whether a second loss is told, and whether a restart repeats the notice, is not shown.

### Not a failed requirement, but known

- **A slow takeover under gVisor (run, in this issue's pod).** It confirms each old card by itself. I called the takeover from the source on made-up cards, with no packed host: 5.7 s for 100 cards on Claude Code, 22.6 s for 500 and 100.9 s for 1,500. On Codex it took 10.6 s for 200 cards, and 76 s with 2,000 other sessions on the machine. On a native machine the packed hosts showed a new message as fast as today's release with 2,000 old cards on Codex, and after 1.5 s against 0.9 s on Claude Code. I did not try many other Codex sessions there.
- **A session whose records cannot be read says nothing to its agent (run, Claude Code and Codex).** For 150 s its mail came again and again and stayed open, and the agent got no notice. The listener still answered for the session, but that can be the row of the process before. Once the file was whole again, the mail showed. The spec promises no notice for this on the relay, so the architect decides whether one is wanted.

### What passed at this head

| Where | What ran |
| --- | --- |
| Claude Code and Codex, base `442ad5d6` | The kill between line and record, a restart with waiting mail, a role's message, and the takeover from today's release. On Claude Code also the Stop with a Retry |
| Claude Code in a pod ([run](https://github.com/cybermonklabs/legion/actions/runs/52259031594)) | Ten schedules of `handled`, `upgrade`, `lost-record`, `follows` and `rollback` |
| Oh My Pi 18.18.6 | 29 of the driver's 30 schedules that I ran, all but `role-released`. That release confirms no save, so they prove what the messages do and no durable write |
| Joined with #14615 at `2a0db63f` ([run](https://github.com/cybermonklabs/legion/actions/runs/52267451462)) | The three expiry schedules, on Claude Code and Codex. The kill, a restart with waiting mail and the takeover, on all three hosts. On Oh My Pi each agent was told once of a lost message, though the schedules themselves failed (point 8) |
| My own attacks on Claude Code | Kills at random moments under mixed mail (through the bridge and in a terminal), twelve copies at once, damaged record files, forged cards, one session in two terminals, `/clear` and resume, and seven Stops at five delays before Claude Code echoed the message. No Stop called the message withdrawn, and it stood once each time |
| My own attacks on Codex | Twelve copies at once to an idle session, damaged record files and forged cards |
| My own attacks on Oh My Pi | Kills at random moments under mixed mail, and twelve copies at once to an idle session |

- **A message taken behind the bridge does stand in a later subagent's list,** also after a restart ([job](https://github.com/cybermonklabs/legion/actions/runs/52267451462/job/161635845188)). The implementer's handoff had this as shown nowhere. My earlier runs of that schedule, of `/clear` ([job](https://github.com/cybermonklabs/legion/actions/runs/52267451462/job/161635845310)) and of the forged cards failed on faults of the schedules, which I repaired.
- **Two red runs are no fault.** On Codex, four messages showed twice after a kill, and none had a saved line at the kill, which Verification v23 allows for `c-handled`. The schedule stopped there, at the third of six kills. In a pod, all eight messages of a person that the old image had shown came once more, as cards, when I sent them again, and not a third time after the next start. That image leaves neither a record nor a line that names them, and R2 lets such a message show once more at the upgrade.

**Not shown by me at this head:**

- the rest of the merge's list on Claude Code and Codex outside a pod: `conformance`, `outage`, `lost-record`, `origin`, and the other schedules of `handled`, `follows` and `stop`. I stopped there, since a new head is coming, and run them on it
- the ten minutes of `c-receipt-time`: its job has given no result
- `conformance` in a pod, a Stop there, an old pod that saves while it is replaced, and the first start of a long conversation in a pod
- all six random kills on Codex
- twelve copies at once to a busy session, on Codex and Oh My Pi

**For the proofs that the reviewer misses:** my schedules are on `scratch/INFRA-8612-tester-attacks`, in `scripts/e2e/lib/host-records-tester.ts`. `cleared` drives `/clear`, `stopUnechoed` the late Stop through the bridge with assertions, and `savesDuringReplacement` a pod that saves while it is replaced. The last one has not run yet.
