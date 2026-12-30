# lib/host-records-dispatch-gate.ts

`DispatchGate` is one host's own HTTP route to the scratch Dispatch.
The [answer schedules](host-records-answers.md) give it to a host with `reachDispatchBy`, before the host starts.
Everything passes unchanged until `become` names another state:

- `holds` keeps the answer to a message, and lets the rest pass.
  The next state decides what happens to a held answer.

- `refuses` answers `403 REPLY_FORBIDDEN` to the answer to a message.

- `may-have-stored` passes the answer on, and then says only `409 KEY_COMMITTED`.

- `silent` answers no request at all, and drops each one when the state changes.

- `signed-out` answers `401 UNAUTHORIZED` to every request.

- `proxy-refuses` answers `403` to every request as the secrets broker's proxy does when it sends nothing on.

- `tunnel-refused` refuses each `CONNECT`, and closes the tunnels that are open.

Each answer names the request's `Idempotency-Key` back where Dispatch does.
`tries` holds every answer that the host sent, and `dispatch-gate.jsonl` also holds what the route did with it.

`openDispatchGate` opens a route for one host of the run:

- Locally it listens on Dispatch's own port at a loopback address of its own, from `127.0.0.2` up to `LAST_GATE_ADDRESS`.
  The [stack](host-records-stack.md) names those origins to Dispatch, because Codex signs each call for the address that it uses.

- For a pod it listens on a free port of the address that the pod reaches, and on no other address.

- `asProxy` makes it an HTTP proxy with a TLS server for `dispatch.host-records.test` behind it.
  `openssl` makes that server's certificate for the run, and `reachDispatchBy` gives the host `HTTPS_PROXY` and `NODE_EXTRA_CA_CERTS`.
  `NO_PROXY` names the scripted model's address and port, because Claude Code would ask the proxy for its model too.

The caller closes the route, which also ends the connections through it.
