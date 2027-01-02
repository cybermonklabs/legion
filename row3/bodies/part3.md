**Outcome:** One command now shows who hears of it when the conversations of agents cannot be saved outside their pods: nobody after 30 seconds, the architect once after 3 minutes, and only the controller when six agents fail together.

**Why:** INFRA-8609's check `c-save-failure`. The case `save-failure` wanted an executable that exists nowhere, so it never ran, and it had no run for six agents.

**Change:**
- `agent-restart.sh --case save-failure` has two runs on a copy of Legion, `save-fails` and `six-saves-fail`. Both let the door `store` of the pass-through refuse the pods of the issue.
- `save-fails` fails when somebody is told of the 30 seconds, when the architect is not told of the 3 minutes, is told twice, or hears later than 2 minutes after the first refusal, and when the notice lacks the agent or the error of the store.
- `six-saves-fail` makes a second issue and has three implementers in each. It fails when an architect is told, when the controller is not told exactly once, and when the notice lacks one of the six.
- Both say UNKNOWN when the store refused no save for 2 minutes, when fewer agents ran than the run needs, when an agent started again, and when no message about the issue was seen.
- The old judge, its executable and its self-test are gone. `AGENT_RESTART_FAULT` is now only for `--runtime tmux`.

**Proven by:** the self-tests and 17 whole runs of the script on a stand-in for the daemon, the pods, the store and Envoy, each with the exit that it must give.

**Not proven:** no run on real pods yet. `six-saves-fail` needs the daemon's repair of #22349; without it, five architects are told and the run fails.

Checks: `dispatch results --issue INFRA-8609`, head `HEAD_COMMIT`

## Verification

VERIFICATION
