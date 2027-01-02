**Outcome:** An operator can give `envoy-infra log-move` the rights that it needs for the time of the move, in two lines of `BROKER_NATS_SERVICES`, and take them back by deleting the lines.

**Why:** The command that moves the message log to other servers ([#23309](https://github.com/cybermonklabs/legion/pull/23309)) needs rights that no login has: it makes, changes, empties and deletes the log and the stores beside it. INFRA-7055 moves production's log on 7 January. Giving these rights to the operator's login would leave them there for good.

**Change:**

- `BROKER_NATS_SERVICES` takes an entry `log-move/-/*=<account>`. It names one Kubernetes service account, no machine and no project.
- On the servers that the log leaves, that account may read each of the nine moved stores and change its settings. It can't delete a store, a message or another program's reader there.
- On the new servers it signs in once for each of three accounts, and may make, change, empty and delete the moved stores of that account, and make, place and delete the readers on them. It can't read as another program, and it reaches no store that doesn't move.
- The command and the auth service read one list of the moved stores (`natslayout.LogMoveStores`).
- No other login gains a right. The rules that check the layout of the new servers still refuse an emptying of the log by anyone else.

**Three rules and one promise make an exception for this login.** On the new servers, and only in an account that gets a store of the move:

- `storeOccupant` takes it in an account with stores, which otherwise holds the operator's login and the backup's alone.
- `creators`, the list of who can make a reader on a stream, leaves it out.
- `fiveTokenCreate` lets it make a reader by the short subject, which doesn't name the reader.
- The login level (`natslevel`) says which calls on readers each kind of login can make. It doesn't cover this login, and its text says so. An operator takes no answer of `barrier-read` about such a call as proof while the entry stands.

**Proven by:**

- `TestTheCommandMovesTheDeclaredStores` runs the real command between two sets of three real servers. Each set asks the real auth service who the command is, by the Job's token and its entry in the list. The command copies, compares, switches, goes back, copies again and switches again, and each of the nine stores arrives.
- `TestTheLoginThatMovesTheLogReachesTheMovedStoresAlone` asks the auth service's answer call by call: what the move needs is in it. On the old servers, a delete, an emptying and another program's reader are not. On the new ones, the other accounts' stores and reading as another program are not.
- `TestAServiceThatMakesStreamsKeepsItsStreamCallsWhenStreamsAreOperatorMade`: with the setting that takes stream calls out of each answer, this login and the topology service keep theirs, and no other login does.
- `TestProgramsSignInOnBothSets`, with a real broker: the login gets in under its three names on the new servers, and as `service` on today's servers alone.
- `TestTheVerifierRefusesEachHoleAtNative`: the login in an account that gets no store of the move is refused.
- Five deliberate faults, one at a time. Each one fails the test that its file names, which passes without the fault.

**Not proven:** No stack has the entry yet, and no log on staging or production has moved. The Kubernetes Job that holds the service account is INFRA-5865's.

**Chain:** on [#22784](https://github.com/cybermonklabs/legion/pull/22784) (the accounts on the new servers) and [#23309](https://github.com/cybermonklabs/legion/pull/23309) (the command). The base branch `INFRA-7055/log-move-login-base`, at `ef6f2b2b3432e4fce24ee8b652a9eb472083a7df`, holds exactly those two: #22784 joined with `main` (`079b0e1722`) and #23309 at `52129685ae`. So the diff here is this change alone. It merges after both, and its base becomes `main` then. Don't merge it into the base branch.

## Before you list the entry

CIPHER looks at the full list of rights before production lists the entry. INFRA-7055's architect decided that the merge doesn't wait for that look, as with the login `backup`.

Every program that reads the list, the broker and `envoy-login`, must run a release that knows `log-move`: an older one refuses the whole list and doesn't start. Take the entry out after the move, or when the move is given up.

## Contract change census

- **The entry `log-move`:** read by `internal/cipher/config` alone, for the broker and `envoy-login`. Nothing writes it in this repository; theorem-labs/infra writes it with the Job. An older reader refuses it, so the order above matters.
- **`natslayout.LogMoveStores`:** read by `infra/logmove` and the auth service. It holds the same nine stores as the command's own list did.
- **The test program `calloutd`:** new flag `-native`; without it nothing changes.

Searched: `git grep -n "KindSessionMove\|session-move"` over the repository for each place that lists the kinds of a login.

## Verification

| What | Where | Result |
|---|---|---|
| The command: its tests, the move between real servers, and the move whose command dies at each point | build cluster at `2f8c8005e0`, run `20270102T113435Z-2f8c8005e039-ea4e` | all 4 targets pass |
| The auth service, the broker, the layout and its checks, the rights, and Gazelle | build cluster at `2f8c8005e0`, runs `20270102T113435Z-2f8c8005e039-b2f2` and `20270102T113438Z-2f8c8005e039-079b`; the four that failed again at `7bdf9d938c`, run `20270102T115800Z-7bdf9d938c90-f707` | 118 of 122 pass. The other four were real: one test asks each login for its first request on today's servers and had no case for this one, and three older fault patches no longer fitted the changed lines. All four pass after the repair, which changes no program code |
| `natslayout`, `natsgrant` and `natslevel`, which hold the layout's own rules | the issue's pod | all packages pass |
| The five deliberate faults, and the three older ones whose lines this change moved | the issue's pod, `go test -overlay` with one fault at a time | each one fails its named test |

Checks: dispatch results --issue INFRA-7055; 7bdf9d938c9015210a3788ea0fc228ebdf9bb410
