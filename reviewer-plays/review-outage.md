**Approved at `19aa71f57bd366d033912760db67198d58724dad`.** I have no open finding.

## What I read
- The whole change against `main` `29ce478f1fe3`: the module `nats-outage.ts`, `onFailedRedial`, the three places of use, the tests, the guide and the two changelog fragments. Beside it the redial loop of the patched NATS library, and who closes each connection.
- Applied from the base at 29ce478f1fe3: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy-client/ARCHITECTURE.md, packages/claude-envoy/AGENTS.md, packages/claude-envoy/ARCHITECTURE.md, packages/pi-envoy/AGENTS.md, packages/pi-envoy/ARCHITECTURE.md
- **The join:** `78e15b67cc17` joins `783164637e57` with `main` `2e1c8059f6b4`. The join was clean, and the change has the same added and removed lines as before it.
- **The last commit** (`19aa71f57bd3`) changes `packages/claude-envoy/BUILD.bazel` alone. `claude-native-mail.test.ts` gets a target of its own, `bun_test_native_mail`, and the two other files stay in `bun_test_native`. Each of the three files is still in exactly one target. It is there because `bun_test_native` ran out of its 55 seconds in `ci` at `78e15b67cc17`. That target took 39.6 and 48.4 seconds in two pull requests without this change, so it was close to its limit on `main` too.
- The base has no pull request template.
- Two audits at `67b928062afc`: one for security and correctness, one for structure. The two commits after it change one test and two sentences of the guide, the join brings only `main`, and the last commit changes one build file. I read them and did not run the audits again.

## What was asked for
The log lines of `dispatch://INFRA-9352/comment/26c1f0bf-394c-4fae-adad-1de6ef43355a`: one after 60 seconds without a connection, the same every 10 minutes, and one at the return. Each part is there, and the agent is told nothing by it. The dialing does not change.

## Runs, in the pod, at `67b928062afc`
- Green, with a real NATS server (2.15.4) where the row takes one: `nats-outage` of `envoy-client` (5) and of `claude-envoy` (1), `native-broker-sign-in` (25), `channel-nats` (12), `nats-start` (23).
- My own plays against a real NATS server: a refused port (38 dials, 38 counted), a server that hangs up at once, a server that answers with garbage that holds a secret (the log withholds it), twelve short losses in a row (no line, no timer left), a drain and a close during a loss (no timer left), and a forced reconnect.

## Known limits
- **A change of the path during a loss:** no line says that the connection is back. The architect accepted that.
- **Two more orders end the same way,** where the host opens a new connection on the same path: Envoy changes the session's rights during the loss on the native path, or the hub refuses a seed two times in a row. The description names both, and the architect accepted them: `dispatch://INFRA-9352/comment/99cd8b2b-7e48-455f-8f3b-9600ca1eb839`. No wrong line is written. Only the last line is missing. Read, not run.

## The terms of an approval
- **Conflicts:** None with `main` `0f5dd75ed091`, joined by me. #22150 changed `packages/claude-envoy/BUILD.bazel` there too. I read the joined file: each native test file is in exactly one target. Two earlier pull requests touch the same packages. #22253 removed helpers from `envoy-client`, also from `nats-connection.ts`, and this change uses none of them. #15742 changed the notice about expired messages. It does not touch the connection or its log lines.
- **`ci`:** Green at this head, 572 of 572 tests, with `main` `a453007f6914` ([job](https://github.com/cybermonklabs/legion/actions/runs/53249171043/job/164902196617)).
- **One row of `claude-native-mail.test.ts` hangs now and then,** and this change is not the cause: "another agent's card names the session that it came for where the process already serves the next one". It waited 28.5 s here in the implementer's run `20270102T044505Z-19aa71f57bd3-b2a7`. In my pod it waited 29.2 s at `461326242e10`, which holds no line of this change. Alone it passed three times of three. The architect says that the row is wrong and that its repair goes in with another pull request of this issue.
- **Seen before:** One live-view test of Oh My Pi was red once at `67b928062afc`. Nobody could bring that back, and this change does not touch its way ([the implementer's runs](https://github.com/cybermonklabs/legion/pull/22116#issuecomment-8298575608)).
- **The tester:** Passed, and carried to this head: `dispatch://INFRA-9352/comment/cf44e2fe-6e65-4546-8a70-06d8c1c2cb51`. The scenes ran at earlier states of this branch, `67b928062afc` and `783164637e57`. What came after them is one test, the guide, `main` and the build file.
- **The architect** accepted the change: `dispatch://INFRA-9352/comment/48832c4b-f4c8-4529-824c-e176bda9bfee`.

## Smaller, as known limits
No message is lost in any of them, and none needs a later change.
- **A loss that begins before the watch starts is never told** (run). No host can get there today, since nothing waits between the dial and the watch.
- **A `log` that throws** leaves the timer with an uncaught error, and no further line comes (run). No log of the three hosts throws.
- **On the native path the timer holds the process open** until the connection closes, and on the relay path it does not (read).
