## Outcome

A pod whose end is stored while another pod takes over its work hands nothing on, in every order of the two.

## Why

INFRA-9351. The reviews of #23032, #22548, #23205 and #23319 approved those changes and left smaller points for a later one. This is that change.

## Change

- **The end of each older pod is read again right before its own hand-over.** A new pod takes over from several older pods of its claim, one after the other, and each can wait for a lock. An end that was stored during the first wait was not seen for the next pod.
- **An end is unconfirmed where one of its halves failed,** and no longer where fewer than two are named. The answers stay the same.
- **CI runs the three tests that read the broker's list of refusal texts** when that list alone changes. They stand outside its package, so until now nothing selected them.
- **Tests without a change of behaviour:** the log line of an end where no connection is cut, and ClickHouse's login, which gets no drawn length. In the test of the drawn lengths each row now has its own way to sign in.
- **The test of a hung read counts a round only where both services get in.** It let one read hang and asked whether another service gets in meanwhile. It also counted a service that got in after the first one had given its read up, where the refusal of the first came later still. So two planted faults got past, one read at a time of the ends and of the stop. Now the first one's read is let go last, and has to end with a yes too.
- **The same test names the pod whose read it holds.** The broker's own login, which ends connections, reads the ends too and signs in every few seconds there. Where the test held its read, both services waited for it.
- **Comments and the architecture guide** say what the code does: which answers of the ends' routes have which fields, who uses the shared checks of a caller's token, and which end the log has after a restore.

No right at the hub changes, and no route takes or answers anything else.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The tests that CI selects for `internal/cipher/oauth/testdata/refusal-descriptions.json` | `ci-required.py` | `ci` | nothing |

**The way back:** a revert.

## Left out

- **The number of ends that no look has found yet.** It comes with #23156, which moves that code. Until then a backlog of more than 20,000 ends shows nowhere.
- **Point 2 of the review of #23205** waits for #23110, which is open.

## Verification

@RUNS@
