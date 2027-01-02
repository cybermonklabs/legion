**Outcome:** An operator can give `envoy-infra log-move` the rights that it needs for the time of the move, in two lines of `BROKER_NATS_SERVICES`, and take them back by deleting the lines.

**Why:** The command that moves the message log to other servers ([#23309](https://github.com/cybermonklabs/legion/pull/23309)) needs rights that no login has: it makes, changes, empties and deletes the log and the stores beside it. INFRA-7055 moves production's log on 7 January. Giving these rights to the operator's login would leave them there for good.

**Change:**

- `BROKER_NATS_SERVICES` takes an entry `log-move/-/*=<account>`. It names one Kubernetes service account, no machine and no project.
- On the servers that the log leaves, that account may read each of the nine moved stores and change its settings. It can't delete a store, a message or another program's reader there.
- On the new servers it signs in once for each of three accounts, and may make, change, empty and delete the moved stores of that account, and make, place and delete the readers on them. It can't read as another program, and it reaches no store that doesn't move.
- The command and the auth service read one list of the moved stores (`natslayout.LogMoveStores`).
- No other login gains a right. The rules that check the layout of the new servers still refuse an emptying of the log by anyone else.

**Proven by:** @@PROOF@@

**Not proven:** No stack has the entry yet, and no log on staging or production has moved. The Kubernetes Job that holds the service account is INFRA-5865's.

## Before you list the entry

Every program that reads the list, the broker and `envoy-login`, must run a release that knows `log-move`: an older one refuses the whole list and doesn't start. Take the entry out after the move, or when the move is given up.

## Contract change census

- **The entry `log-move`:** read by `internal/cipher/config` alone, for the broker and `envoy-login`. Nothing writes it in this repository; theorem-labs/infra writes it with the Job. An older reader refuses it, so the order above matters.
- **`natslayout.LogMoveStores`:** read by `infra/logmove` and the auth service. It holds the same nine stores as the command's own list did.
- **The test program `calloutd`:** new flag `-native`; without it nothing changes.

Searched: `git grep -n "KindSessionMove\|session-move"` over the repository for each place that lists the kinds of a login.

## Verification

@@CHECKS@@

Checks: dispatch results --issue INFRA-7055; @@HEAD@@
