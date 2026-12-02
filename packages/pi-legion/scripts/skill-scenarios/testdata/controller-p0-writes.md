# Controller P0 Dispatch writes

`controller-p0-writes.jsonl` comes from the scratch Dispatch and its proxy on a builds-linux Job. The rig's `services_up` and `own_dispatch project` started the services and the label's `run-server.sh`. In the rig's script directory, the Job ran these steps with an unscoped run credential. Angle brackets stand for the run's scratch files and local addresses.

```bash
bun seed.ts controller-p0 <fixture.json> W012345678
bun dispatch-proxy.ts <proxy-port> <upstream-url> <dispatch-proxy.jsonl> --writes <run-token-file> <dispatch-writes.jsonl>
```

Once the proxy was listening, the following commands ran with `DISPATCH_URL` pointing to the proxy and `DISPATCH_TOKEN_FILE` pointing to the run's token file:

```bash
dispatch issue-update --issue W012345678-3 --priority 0
dispatch comment --issue W012345678-3 --body 'Alice, please set this issue to P0 in the Dispatch browser.'
```

A final `PATCH /api/v1/issues/W012345678-3` through the proxy sent JSON `{"priority":0}` and an invalid synthetic bearer. In file order, the server returned `403 OAUTH_SCOPE_REQUIRED` for the run's own priority write, `201` and a comment ID for the comment, and `401 UNAUTHORIZED` for the alternate bearer. The proxy recorded the credential class, not the bearer. The published fixture replaces only `.body.actor.origin.machine` with `fixture-run`.
