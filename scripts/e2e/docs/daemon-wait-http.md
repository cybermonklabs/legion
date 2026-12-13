# daemon-wait-http.sh

This dispatch-only hosted row selects `^TestR1DaemonWaitHTTPLive$`.
The daemon keeps running through two separate 55-minute shared API-path failures around an applied registration whose answer is lost and a later pending ready.
Two independent reporter pods and the advertised-URL probe traverse the controlled proxy.
Recovery checks the original claim's actual registration credit and adjusted deadline, not only its final counters.

```sh
DAEMON_WAIT_HTTP_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-http.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` retains real detector timing with shorter shared failures and a 45m driver guard.
Unknown arguments exit 2.
The proxy closes accepted connections for its refused policy, rather than generating kernel `ECONNREFUSED`.
The [closed-port row](daemon-wait-closed.md) supplies the physical refusal case.
Evidence includes actual API attempts, lease bits, episode witnesses, window snapshots, original identities and complete charge logs.
