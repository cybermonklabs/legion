**Outcome:** message servers that start with accounts (`accountLayout: native`) have a place for the message log, for each store beside it, and for each program that reads or writes them.

**Why:** the log has to move to these servers before agents can store their own sends there (INFRA-7055). Until now the layout refused the log and had no place for the programs that use it.

**Change:**

- The log stands alone in the account `JETSTREAM`. Each store that moves with it has an account too: 27 stores in all. A store that the new servers do not take is listed as ended, and the layout refuses any other store it does not know.
- Dispatch, the listeners, the daemon, ClickHouse, the operator, the backup and the readers that watch the servers can sign in there. Dispatch and the listeners, the one beside Dispatch among them, get only what they still need without the old way of delivery. Only the listener beside Dispatch hears there what Dispatch asks at its endpoints, and answers it.
- Dispatch's readers of the log get their messages at addresses of their own (`_INBOX.notifications.<id>`), apart from the updates of watched buckets.
- The reader of what becomes of each wake hears each acknowledgement once, from the account of the program that sends it.
- Today's servers and every sign-in on them stay as they are.

**Proven by:** the live tests of `packages/envoy/infra/core`, which start real servers from the rendered file:

- `TestEachProgramReachesItsStoresAtNative`: each of the 23 logins makes its calls at the 27 stores. The question which store keeps a subject is answered by the log's account with the log alone. The file that the servers start with is the rendered one.
- `TestTheListenerBesideDispatchAnswersItAtNative`: Dispatch's login asks the five requests of its endpoints, and the login of the listener beside it answers each. Dispatch itself and the shared listeners are refused when they try to listen there.
- `TestWhatTheStoresDeliverReachesTheClientsAtNative`: Dispatch gets a message of the log and acknowledges it, and the watchers get the updates of the six watched buckets.
- `TestTheWakeAdvisoriesSubscriberHearsEachAcknowledgementOnceAtNative`: on three servers, each acknowledgement arrives once.
- `TestASessionHearsOnlyItsMailAtNative`: no login of the programs' account takes an agent's mail.
- `TestAReportNamesWhoMadeTheChange`: a report on a change to a store names the login that made it.
- `TestProgramsSignInOnBothSets`: each program signs in on both sets of servers, stands in its account on the new ones, and is answered by the stores it may ask there and by no other.
- `TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone`, with the auth service as a program of its own: it lets each login with a place in on the new servers, refuses the other nine kinds there, and lets those in on today's.
- Today's sign-ins: `TestTheNewServersGiveNothingOfTheOldWay` holds what the auth service gives Dispatch and the three shared listeners on today's servers against their whole right there (`natsgrant.ListenerEntry`). This diff changes no golden file of today's servers.

**Not proven:** the calls that the daemon makes to the read service have no way across the accounts yet. Their five routes come in a pull request of their own once their grants are on `main` (#22472). Until then a daemon that asks there gets no answer, and no daemon signs in there before the log has moved. No message has moved. The copy, the switch and a run on staging are separate work. A server that already runs with accounts has not been restarted onto this file.

## Contract change census

- **The layout `native`.** Written by `natslayout`. Read by the renderer (`infra/core`), by the auth service (`internal/cipher/natscallout`) and by the provisioning Job. Search: `git grep StepNative -- packages`. Rollout: the auth service and the servers' file come from one release, and the servers need a restart, since accounts do not change with a reload.
- **The delivery address of Dispatch's two readers of the log.** Made by `bus.NewLogInbox` in `internal/dispatch/delivery/intake.go`, `internal/dispatch/delivery/takeover_start.go` and `internal/dispatch/legion/intake.go`. Read by the readers themselves. Today's servers let Dispatch hear the whole of `_INBOX.`, so no reader needs a change. A durable that an earlier release made keeps its address until Dispatch takes it over. Search: `git grep DeliverSubject -- packages`. No other reader of the log in this repository has one that stays on the new servers.
- **`natslayout.AtNative`.** It changes the grants of the listener, the webhook listener, the listener beside Dispatch, Dispatch and the step-down login, on the new servers alone. Called by `serviceDecision` in `decide.go` and by the layout itself. Search: `git grep 'AtNative(' -- packages/envoy`.

## Verification

| What | Where | Result |
|---|---|---|
| The live tests of today's and the new servers, the verifier, the reviewed tables, the golden files, the auth service's tests and the two sets of servers (36 Bazel targets) | build cluster, run `20270102T075116Z-c8dfa7a13cb2-f9f8` at `c8dfa7a13c` | 34 pass. The other two, `layoutlive_native_test` and `natscallout_test_shard_1`, failed by two mistakes in the tests themselves. The next commit corrects both and changes nothing else |
| The corrected two, with the rest of `natscallout_test` and `cipherd_nats_sets_test` (18 targets) | build cluster, run `20270102T075542Z-8be8489b0682-4e82` at `8be8489b06` | 17 pass, the corrected two among them. `natscallout_level_rolls_test` ran out of its 60 seconds |
| `natscallout_level_rolls_test`, `natscallout_level_judge_moves_test`, `natscallout_login_test` | build cluster, run `20270102T075550Z-8be8489b0682-c5cf` at `8be8489b06`, with these three alone | 3 of 3 pass. All three ran out of time in crowded runs before |
| `layoutlive_native_test`, `natslayout/verify` and `go vet` for both platforms | build cluster, run `20270102T082330Z-dcdf05fffb16-a82a` at the head | all pass. Since `8be8489b06` only these two tests and three texts changed |
| `layoutlive_native_test` and `natslayout/verify` on a trial merge of `3e046c5464` with #22758 and `main` | build cluster, run `20270102T081139Z-04885f35911f-f609` | both pass. Before `3e046c5464`, `TestEachProgramReachesItsStoresAtNative` built one call wrongly there, so the later of the two pull requests would have broken `main` |
| The rest of `cmd/cipherd` (40 targets), `natsgrant`, and `go vet` for both platforms | build cluster, run `20270102T073516Z-da0d9539e245-1bdb` at `da0d9539e2` | all pass. Since then the layout, its verifier, its text and tests changed |
| `natslayout`, which the cluster doesn't run | the issue's pod at `c8dfa7a13c`, `go test -tags natslive ./natslayout/...` | passes |
| `internal/dispatch/delivery`, whose readers get the new address | build cluster, run `20270102T064751Z-7b5d27cbf8a0-0bcf` at `7b5d27cbf8` | 38 of 38 pass. No file there has changed since |
| `internal/dispatch/legion` | build cluster, run `20270102T063415Z-df15149a52ce-5ee6` at `df15149a52` | passes. No file there has changed since |
| The other infrastructure tests that read the layout, `cmd/envoy-admin` and `internal/bus` | build cluster, run `20270102T065613Z-7b5d27cbf8a0-825d` at `7b5d27cbf8` | 78 pass. `infra/gcp:gcp_hubkind_test` is `manual` and didn't run |
| The faults of this layout (`packages/envoy/scripts/airlock-mutants.sh`), 17 in all | build cluster at `df15149a52` for 16, and the issue's pod at `d58c512016` for `nats-sets-store-logins-change-places`, which needs a database | 17 of 17 caught, each by the test that it names. Each of them still applies at the head |

Checks: dispatch results --issue INFRA-7055; dcdf05fffb16f61a502f9857d73d22947622d623

