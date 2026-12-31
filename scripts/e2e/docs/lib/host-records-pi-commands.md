# lib/host-records-pi-commands.ts

`shellCommand(scenarios, dir)` drives a real person's `!` command through scratch Dispatch and Oh My Pi in the [relay proof](../host-records-relay.md) or [pod proof](../host-records-pod-kind.md).
The supplied `PiScenarios` owns the host, scripted model and HTTP command-counting door.

The schedule checks a finished command, a durable started reservation before spawn, a command killed while running, and a result already stored by Dispatch before its completion record.
The reservation must be durable before the shell is allowed to start.
A kill before a known result must not cause re-execution or a claim that the command ran; Dispatch must say its result is not known.
A known result must remain known after restart, without a second command run or answer.
After its restart and its repeat each of the four commands must have exactly one answer in Dispatch, so a second one fails the schedule whatever it says.

Execution is counted at the scripted model's real HTTP shell endpoint, separately from the plugin's records.
Production seam holds choose the kill boundary, and direct ordinary repeats exercise the host's own suppression.
Captures and scratch Dispatch state provide the evidence.
The command runs a real curl process against the [scripted model](host-records-model.md), whose response is `HOST-RECORDS-SHELL-RAN` and the command's UUID.
