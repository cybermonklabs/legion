# lib/host-records-pi-doors.ts

HTTP observation and hold points around real dependencies in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
They do not replace Oh My Pi, its packed plugin or the listener's decisions.

`PiModelDoor(model, evidence, hostname)` stands before the scripted Messages backend and listens on that address alone.
It supplies explicitly requested offered tools.
`counted(mark)` gives the words that ask the agent for one `bash` call, which adds one to the count of that mark.
The door makes the call only when the message does not say that it may be a repeat, as an agent does that checks first.
`requests` gives the provider's calls that hold a marker, and `command` and `ran` give the `!` command of the [scripted model](host-records-model.md) and its count.

`PiHttpGate(target, evidence)` is a loopback proxy before the listener or Dispatch, used by the local role-claim and picture schedules.
`hold(path)` delays calls under that path, or calls whose path matches that expression, until `release()`.
It retains method, path, status and timing, and does not forward a held request whose caller has already aborted, since that caller asks again and its old claim must not arrive after another session's.
Headers and response bodies otherwise pass to and from the real service.
Both servers are unreferenced so they do not keep the runner alive; callers must release their deliberate holds.
