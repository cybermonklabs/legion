**Outcome:** Dispatch runs on message servers that no longer have the listeners' old role and session stores, `envoy_roles` and `envoy_sessions`.

**Why:** the new servers don't get these two stores (INFRA-7055). With the roles at the role service (`DISPATCH_ROLE_DELIVERY=service`) and the sessions at Envoy's endpoints (`DISPATCH_SESSION_DELIVERY=envoy`), Dispatch needs neither, but it still watched `envoy_roles`. There the servers refused that watch, and it started again without end.

**Change:**

- At `service`, Dispatch no longer watches `envoy_roles`, and no longer warns that no such watch runs. At `listener` nothing changes.
- So at `service` a new claim no longer wakes the controllers' feed early. An event that waits for a controller goes with its next try, at most 5 minutes after the claim. That's so on today's servers too, for a role that a listener still serves.
- `docs/architecture.md` now says that the feed's tries for a role nobody holds are counted. It said the opposite.

**Proven by:**

- `TestDispatchSendsToRolesWithoutTheOldStores`: Dispatch's own process, the real role service and the auth service's own decisions, on a server with the accounts and stores of the new servers' file and without the two old stores. For a held role and for one that nobody holds, a person's comment, an agent's comment that mentions the role, and a message to it are each stored once, at the first try. The API names the holder. With the watch back in, the test fails: `Permissions Violation for Publish to "$JS.API.STREAM.INFO.KV_envoy_roles"`.
- `TestNoControllerClaimIsWatchedAtTheRoleService` and the new row of `TestATurnWarnsWhenItReadsRoleClaimsAndNoClaimWatchIsWired`. Each fails with its part of the change taken out.
- `TestAFeedAtTheRoleServiceGoesWithItsNextTimedTry`: an event waits for a role that nobody holds, its next try is at most 5 minutes away, and it goes with that try once somebody holds the role.
- Who reads the two stores: `git grep -nE 'RolesBucket|SessionsBucket|envoy_roles|envoy_sessions' -- packages/envoy/internal/roles packages/envoy/internal/dispatch packages/envoy/cmd/dispatch`. Every read of Dispatch's goes through `internal/roles/buckets.go`. At these two settings the role's holder comes from the role service and the session from Envoy's endpoint.

**Not proven:** the role service on the new servers' four role mail stores. On `main` it still opens the one `ENVOY_ROLE_MAILBOXES`, so in the test its stores are on a second server. One server ran, not three, and no listener, so the test makes no claim about the sessions that the API lists. `cmd/outbox-oldest-sampler` reads both stores too and isn't changed here. No stack runs Dispatch this way yet.

## Contract change census

- **`outbox.Deps.WatchControllerClaims`** is nil at `service`. Its only producer is `cmd/dispatch/startup_outbox.go`, its only reader `internal/dispatch/outbox/controller_wake.go`. Search: `git grep -n WatchControllerClaims -- packages/envoy`.
- No setting, endpoint, message or table changes. Rollout: in any order.

## Verification

| What | Where | Result |
|---|---|---|
| @@WHAT@@ | build cluster, run `@@RUN@@` at the head | @@RESULT@@ |
| The live test and both controls | the issue's pod, `go test -tags natslive,multiprocess,testhooks` | passes in 30 s, and fails without either part |

Checks: dispatch results --issue INFRA-7055; @@HEAD@@
