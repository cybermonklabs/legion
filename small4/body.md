## Outcome

A pod whose end is stored while another pod takes over its work hands nothing on, in every order of the two. And where more ends wait than one look can find, the broker's log says how many.

## Why

INFRA-9351. The reviews of #23032, #22548, #23205 and #23319 approved those changes and left smaller points for a later one. This is that change.

## Change

- **The end of each older pod is read again right before its own hand-over.** A new pod takes over from several older pods of its claim, one after the other, and each can wait for a lock. An end that was stored during the first wait was not seen for the next pod.
- **A backlog of ends shows in the log.** A look finds 20,000 ends at most, the newest first. Where it finds that many, it counts the rest and writes the WARN line `broker: more ends wait than one look can find…` with the number in `ends`. The counter of overdue ends can't show them, since it starts once a look has found an end. The guide of the broker says so.
- **An end is unconfirmed where one of its halves failed,** and no longer where fewer than two are named. The answers stay the same.
- **CI runs the three tests that read the broker's list of refusal texts** when that list alone changes. They stand outside its package, so until now nothing selected them.
- **Tests without a change of behaviour:** the log line of an end where no connection is cut, and ClickHouse's login, which gets no drawn length. In the test of the drawn lengths each row now has its own way to sign in.
- **Comments and the architecture guide** say what the code does: which answers of the ends' routes have which fields, who uses the shared checks of a caller's token, and which end the log has after a restore.

No right at the hub changes, and no route takes or answers anything else.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The log line `broker: more ends wait than one look can find…` with `ends` | new, `cipherd` | operators | nothing |
| The tests that CI selects for `internal/cipher/oauth/testdata/refusal-descriptions.json` | `ci-required.py` | `ci` | nothing |

**The way back:** a revert. Nothing is stored in a new form.

## Left out

- **A gauge for the ends that no look has found:** `broker_nats_cut…` notes of #23156 show it already.
- **Point 2 of the review of #23205** waits for #23110, which is open.

## Verification

@RUNS@
