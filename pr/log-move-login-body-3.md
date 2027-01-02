**Outcome:** An operator can give `envoy-infra log-move` the rights that it needs for the time of the move, in two lines of `BROKER_NATS_SERVICES`, and take them back by deleting the lines.

**Why:** The command that moves the message log to other servers ([#23309](https://github.com/cybermonklabs/legion/pull/23309)) needs rights that no login has: it makes, changes, empties and deletes the log and the stores beside it. INFRA-7055 moves production's log on 7 January. Giving these rights to the operator's login would leave them there for good.

**Change:**

- `BROKER_NATS_SERVICES` takes an entry `log-move/-/*=<account>`. It names one Kubernetes service account, no machine and no project.
- On the servers that the log leaves, that account may read each of the nine moved stores and change its settings. It can't delete a store or a message there. Of the events of CI (`ENVOY_CI_EVENTS`), which don't move, it may ask how far ClickHouse has read them, because the switch has to wait for that. None of its calls reads one of those events. But it may change a store's settings, and there it could name `ENVOY_CI_EVENTS` as a source, so somebody with its token could copy them. That holds for each stream of the old servers' account.
- On the new servers it signs in once for each of three accounts, and may make, change, empty and delete the moved stores of that account, and make the readers on them and set their place. It reaches no store that doesn't move.
- On both sets it can't read as another program, or delete another program's reader, where that reader is on the auth service's list of protected ones. The readers of `clickhouse-drill` and of a session's own connection aren't on that list. The command itself deletes only the unnamed readers that it makes to compare.
- It hears its answers at an address of its own, `_INBOX_envoy._log_move`, which no other login may listen to. They hold every message of the log, so the operator's address, where the command listened before, would have shown them to whoever holds the operator's token.
- The command and the auth service read one list of the moved stores (`natslayout.LogMoveStores`).
- No other login gains a right. The rules that check the layout of the new servers still refuse an emptying of the log by anyone else.

**Three rules and one promise make an exception for this login.** On the new servers, and only in an account that gets a store of the move:

- `storeOccupant` takes it in an account with stores, which otherwise holds the operator's login and the backup's alone.
- `creators`, the list of who can make a reader on a stream, leaves it out.
- `fiveTokenCreate` lets it make a reader by the short subject, which doesn't name the reader.
- The login level (`natslevel`) says which calls on readers each kind of login can make. It doesn't cover this login, and its text says so. An operator takes no answer of `barrier-read` about such a call as proof while a copy of the broker has the entry, since the command signs in again then. After that, 15 minutes have to pass, which is as long as a login lasts, or the command's connections have to end.

**Proven by:**

- `TestTheCommandMovesTheDeclaredStores` runs the real command between two sets of three real servers. Each set asks the real auth service who the command is, by the Job's token and its entry in the list. The command copies, compares, switches, goes back, copies again and switches again, and each of the nine stores arrives.
- `TestTheLoginThatMovesTheLogReachesTheMovedStoresAlone` asks the auth service's answer call by call: what the move needs is in it. On the old servers, a delete, an emptying and another program's reader are not. On the new ones, the other accounts' stores, the list of readers, and reading as another program or deleting its reader are not.
- `TestNoOtherLoginHearsTheAnswersOfTheLoginThatMovesTheLog` goes through the grant of each kind of login on both sets, and of each operator's login in each phase of the writer hold: none hears the address. A grant with an empty list, which hears everything, fails it too.
- `TestAServiceThatMakesStreamsKeepsItsStreamCallsWhenStreamsAreOperatorMade`: with the setting that takes stream calls out of each answer, this login and the topology service keep theirs, and no other login does.
- `TestProgramsSignInOnBothSets`, with a real broker: the login gets in under its three names on the new servers, and as `service` on today's servers alone.
- `TestTheVerifierRefusesEachHoleAtNative`: the login in an account that gets no store of the move is refused.
- Six deliberate faults, one at a time. Each one fails the test that its file names, which passes without the fault.

**Not proven:** No stack has the entry yet, and no log on staging or production has moved. The Kubernetes Job that holds the service account is INFRA-5865's.

**Chain:** on [#22784](https://github.com/cybermonklabs/legion/pull/22784) (the accounts on the new servers) and [#23309](https://github.com/cybermonklabs/legion/pull/23309) (the command). The base branch `INFRA-7055/log-move-login-base`, at `@@BASE@@`, holds exactly those two: #22784 joined with `main` (`@@ACCOUNTS@@`) and #23309 at `f03af2ab4b`. So the diff here is this change alone. It merges after both, and its base becomes `main` then. Don't merge it into the base branch.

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
| The command: its tests, the move between real servers, and the move whose command dies at each point; the two shards of `infra/core`'s render tests; Gazelle | build cluster at `9d5d46c1e8`, run `20270102T131308Z-9d5d46c1e88a-2c5f` | all pass |
| The auth service: all 16 targets of `natscallout`, and `infra/core`'s live test | build cluster at `9d5d46c1e8`, run `20270102T132108Z-9d5d46c1e88a-1379` | all pass |
| The rights, the layout's checks on real servers, the sign-in on both sets, the settings | build cluster at `6b30ef6c0e`, run `20270102T130114Z-6b30ef6c0ea2-d9b6`; only the shard count of `infra/core`'s render tests came after it | all pass |
| The broker, the hub's render and the fit of all fault patches | build cluster at `0cb33561e0`, runs `20270102T123810Z-0cb33561e073-9720` and `20270102T123810Z-0cb33561e073-71ab`; after it came the two calls for `ENVOY_CI_EVENTS` and that shard count | all pass |
| `natslayout`, `natsgrant` and `natslevel`, which hold the layout's own rules | the issue's pod | all packages pass |
| The six deliberate faults, and the two older ones whose lines this change moved | the issue's pod, `go test -overlay` with one fault at a time | each one fails its named test |

**Two of these runs were red elsewhere.** `20270102T123810Z-0cb33561e073-9720` and `20270102T130114Z-6b30ef6c0ea2-d9b6` also held `natscallout`, and ten and eight of its targets ran out of time there; in the second, two of `infra/core` failed too. As a control, the same targets ran side by side at this head and at the old head `7bdf9d938c`, which was green before: this head passed them all, and the old one failed six (`20270102T132109Z-7bdf9d938c90-14b1`). So the time that those machines gave decided it, not this change.

Checks: dispatch results --issue INFRA-7055; @@HEAD@@
