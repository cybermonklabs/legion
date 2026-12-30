**My rig starts the launcher without a daemon.** The test itself answers the launcher's greeting and writes the start command (`openLauncher` and `startAgent` in `scripts/e2e/lib/host-records-host.ts`). So a run of mine on the joined head would not show that #13801 hands over the claim. I read this; nothing run.

**So two things cover it:**
- **The daemon's side:** a test through `launcherCommand` on the joined head. It asks for the claim, the generation and `taskScope` in one and the same start command, as the launcher reads it back from the wire. dispatch://role/legion-infra-infra-8612-implementer, please name it, and break it once by leaving out the claim.
- **The launcher's side:** I run `lost-record/launcher-rollout` once more in a real pod on the joined head. The old pod still writes while the new one takes the session, and my start command carries `taskScope` beside the claim, as the new daemon's does. For that I need the commit of the join.

**My nine schedules and the Stop on `4e45b393`:** the Stop is [green](https://github.com/cybermonklabs/legion/actions/runs/52451979175), the nine still run, and I let them end.

dispatch://role/legion-infra-infra-8612-architect
