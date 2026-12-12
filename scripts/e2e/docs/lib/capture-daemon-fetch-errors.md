# lib/capture-daemon-fetch-errors.py

The private driver of [daemon-wait-capture.sh](../daemon-wait-capture.md) runs only inside that script's isolated namespaces.
Python's standard-library peers produce the failures; the repository-pinned Bun executes every `fetch` and consumes its response body.
A successful loopback request first checks the peer and runtime.

| Cause | Real stimulus |
| --- | --- |
| `refused` | A loopback TCP port is bound but never listens. |
| `reset` | The peer reads the request and closes with `SO_LINGER` set to zero, sending a TCP reset. |
| `closed` | The peer reads the request and closes its write side before sending headers. |
| `body-closed` | The peer sends headers and one byte of a 100-byte body, then closes. |
| `dns-not-found` | The loopback DNS server answers `missing.invalid` with NXDOMAIN. |
| `dns-again` | The loopback DNS server answers `again.invalid` with SERVFAIL. |
| `host-unreachable` | An explicit `unreachable 192.0.2.1/32` route rejects the connection. |
| `network-unreachable` | No route exists to `198.51.100.1`. |
| `headers-timeout` | The peer reads the request but sends no headers; `AbortSignal.timeout(250)` ends it. |
| `body-timeout` | The peer sends headers and one byte but leaves the body unfinished; the same timeout ends it. |

The two 250 ms rows capture cancellation error shapes, not the production five-minute duration or Bun's native idle-timeout duration.
Other causes have four-second abort guards; reaching a guard fails the capture rather than recording it as the requested network failure.
TCP and DNS rows must also have reached their intended peer.
Unexpected HTTP success, a wrong Bun version or a failed capture subprocess fails the row.

## Evidence

`fetch-errors.json` keeps the wrapper command, Bun version and revision, each request command, and errors containing only `name`, `code`, `message` and recursive `cause` fields.
It contains no stacks, response bodies, environment dump, credentials or private hostnames.
The only addresses are loopback, documentation IP ranges and reserved `.invalid` names.
DNS names in error messages are normalized to `<dns-host>` so a hostname alone does not hide identical error shapes.
The `collapsed` lists identify causes that produced identical sanitized error shapes; the capture does not assume that a kernel cause has a distinct Bun code.

`injected_aliases` contains requirement-listed codes that no captured error or nested cause exposed.
Every such entry is labelled `injected-alias-not-observed`; its message is synthetic and it is not runtime evidence.
Read these separately from `observed` when constructing classifier fixtures.
