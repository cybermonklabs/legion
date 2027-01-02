**Approved at `783164637e57fdfa527f1a575f844c8919bcd3f7`.** I have no open finding.

## What I read
- The whole change against `main` `29ce478f1fe3`: the module `nats-outage.ts`, `onFailedRedial`, the three places of use, the tests, the guide and the two changelog fragments. Beside it the redial loop of the patched NATS library, and who closes each connection.
- Applied from the base at 29ce478f1fe3: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy-client/ARCHITECTURE.md, packages/claude-envoy/AGENTS.md, packages/claude-envoy/ARCHITECTURE.md, packages/pi-envoy/AGENTS.md, packages/pi-envoy/ARCHITECTURE.md
- The base has no pull request template.
- Two audits at `67b928062afc`: one for security and correctness, one for structure. The two commits after it change one test and two sentences of the guide. I read them and did not run the audits again.

## What was asked for
The log lines of `dispatch://INFRA-9352/comment/26c1f0bf-394c-4fae-adad-1de6ef43355a`: one after 60 seconds without a connection, the same every 10 minutes, and one at the return. Each part is there, and the agent is told nothing by it. The dialing does not change.

## Runs, in the pod, at `67b928062afc`
- Green, with a real NATS server (2.15.4) where the row takes one: `nats-outage` of `envoy-client` (5) and of `claude-envoy` (1), `native-broker-sign-in` (25), `channel-nats` (12), `nats-start` (23).
- My own plays against a real NATS server: a refused port (38 dials, 38 counted), a server that hangs up at once, a server that answers with garbage that holds a secret (the log withholds it), twelve short losses in a row (no line, no timer left), a drain and a close during a loss (no timer left), and a forced reconnect.

## Known limits
- **A change of the path during a loss:** no line says that the connection is back. The architect accepted that.
- **Two more orders end the same way,** where the host opens a new connection on the same path: Envoy changes the session's rights during the loss on the native path, or the hub refuses a seed two times in a row. The description names both, and the architect accepted them: `dispatch://INFRA-9352/comment/99cd8b2b-7e48-455f-8f3b-9600ca1eb839`. No wrong line is written. Only the last line is missing. Read, not run.

## The terms of an approval
- **Conflicts:** None with `main` `6c544c329557`.
- **`ci`:** CI_LINE
- **The tester:** TESTER_LINE
- **The architect** accepted this head: `dispatch://INFRA-9352/comment/48832c4b-f4c8-4529-824c-e176bda9bfee`.

## Smaller, as known limits
No message is lost in any of them, and none needs a later change.
- **A loss that begins before the watch starts is never told** (run). No host can get there today, since nothing waits between the dial and the watch.
- **A `log` that throws** leaves the timer with an uncaught error, and no further line comes (run). No log of the three hosts throws.
- **On the native path the timer holds the process open** until the connection closes, and on the relay path it does not (read).
