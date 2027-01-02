- **Outcome:** When the conversations of more than five agents stop being saved for one common reason, only the project's controller hears of it, once.
- **Why:** INFRA-8609's requirement R15 says that no architect hears of a common failure. The daemon told the first five architects at once, before it could see that a sixth agent failed too. So six agents that fail together gave five notices to architects and one to the controller.
- **Change:**
  - The daemon records a failure at once, as before, and decides who hears of it 100 seconds after the first failed save. By then it knows the other agents that fail for the same reason.
  - One agent alone: its architect hears once, 100 seconds after the first failed save. The launcher itself reports after about a minute, and the promise is two minutes, so the notice stays in time.
  - An agent whose saves succeed again within these 100 seconds is told to nobody.
  - The alert for the controller's own conversation is raised at once, as before. So is a failure whose 100 seconds passed while the daemon was down.
- **Limit:** When the sixth agent is reported later than 100 seconds after the first one began to fail, the first architects have heard already.
- **Proven by:** the daemon's tests below. The case `save-failure` of `agent-restart.sh` shows it on a whole Legion in a later pull request.
- **Not proven:** no run on a whole Legion yet.

## Verification

On the build cluster, with the repair, at `b986fad846497402709073312dcd7f6a95053add`, the head of this pull request:

```
"$LEGION_REMOTE_TEST" --ref b986fad846497402709073312dcd7f6a95053add --bazel //packages/daemon/internal/daemon:daemon_test_shard_1 --test-arg '-test.run=Unsaved|TestNoArchitectHears|TestNobodyHears|TestTheControllerHears|TestTheArchitectOfEach|TestFailuresThatTheStore|TestAFailureHeldBack|TestAConversationSaved|TestOnlyTheRunOfNow|TestRecoveredConversations|CancelledCall|Alert' --test-arg '-test.v'
```

It answers `//packages/daemon/internal/daemon:daemon_test_shard_1 PASSED in 9.9s`.

The control is the same target at `76dddde5ee1e041717825fe64497eb1709abc2f3`, which has the new test of six agents and not the repair. It fails with `unsaved_conversation_test.go:230: the architect of LEGION-209 has 3 notices, want 0`.

These runs have the tests of the unsaved conversations and of the alerts. The other tests of the daemon are left to CI.
