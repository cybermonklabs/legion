# lib/host-records-pi-doors.ts

HTTP observation and hold points around real dependencies in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
They do not replace Oh My Pi, its packed plugin or the listener's decisions.

`PiModelDoor(model, evidence, hostname, advertise)` stands before the scripted Messages backend.
It supplies explicitly requested offered tools.
`requests` gives the provider's calls that hold a marker, and `command` and `ran` give the `!` command of the [scripted model](host-records-model.md) and its count.

`PiListenerGate(listener, evidence)` is a loopback proxy used by local role-claim schedules.
`hold(path)` delays calls under that path until `release()`.
It retains method, path, status and timing, and does not forward a held request whose caller has already aborted, since that caller asks again and its old claim must not arrive after another session's.
Headers and response bodies otherwise pass to and from the real listener.
Both servers are unreferenced so they do not keep the runner alive; callers must release their deliberate holds.
