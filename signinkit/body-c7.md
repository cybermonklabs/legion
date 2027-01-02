**Outcome:** the login of the new NATS servers can let in a program that follows topics, with the token of the program's own service account and nothing else to set up.

**Why:** `envoy-follow` (INFRA-7057, [the page](https://dispatch.theorem.dev/issues/INFRA-7057/artifacts/programs-follow-md)) needs a way in that is no agent's session. Its name, rights and account came with #22043, which is on `main`. This is the sign-in itself.

**Change:**

- **A program connects as the user `program` with its own token.** The login names it after the issuer and the account that stand in the token, as the program does itself, so both have one name with no setting between them. It gets the program's grant, in the programs' account, for 10 minutes at most.
- **Who gets in is a setting of the login,** `natscallout.Settings.Programs`. It lists no program and gives none a right: it says which Google Cloud projects are ours, and which accounts agents' pods run as. An account of a cluster gets in from each cluster whose tokens the login takes already. An account of Google gets in from the named projects alone, since Google signs a token for an account of anybody's project. A role of AWS, whose tokens the login takes since #22169, never does.
- **The accounts of agents' pods never get in.** Otherwise each agent of such a pod could sign in as one program and read its mail.
- **The login does not start with programs let in** where that could go wrong: without the list of those accounts, with an entry in it that it cannot read, with a Google Cloud project that is no project id, or where it cannot read which pods have ended or has no key for the labels of its connections. Each error names the entry or what is missing.
- **Nothing switches it on yet.** `envoy-login` will read the two lists from its settings once INFRA-9351's part is on `main`. Cipher gets no setting and lets no program in.
- **A session whose id begins with `program_` is refused at its sign-in,** at Cipher too.

**What happens to a session that already has such an id:** it stays connected until its login ends, and its next sign-in is refused with `bad_session_id`: "session id begins with program_, which only a program's name does; sign in as a session with another id". It has to start again with another id. The request for its token is not refused, because the sentence of that refusal stands word for word in clients that are already out.

## Verification

**A program signs in at a server of the new set, started from the rendered file** (`natscallout`, `TestAProgramThatSignsInAtTheNewServersIsAnsweredByTheReadService`): it connects as `program` with its token, stands in `PROGRAMS`, and the read service's login, in another account, answers its call.

**The command itself signs in through this code** (`envoy-follow`'s `follow_live_test`, in place of its stand-in): it follows topics, gets its messages and confirms them, and the account of agents' pods is refused. These servers have one account, so this test does not show the accounts of the layout.

| What | Where | Result |
| --- | --- | --- |
| The name from the token's own issuer, the 10 minutes, both labels of an ended pod and account | `TestAProgramSignsInUnderTheNameThatItsOwnTokenGives` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| 18 refusals: agents' accounts, AWS roles, other projects, shared accounts, an ended pod, an end that nobody can read, a server of the old set and more | `TestWhoeverIsNoProgramOfOursGetsNoProgramsName` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| No start where an agent could be a program: 9 wrong settings, each named in the error | `TestTheServiceStartsWithProgramsOnlyWhereNoAgentCanBeOne` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| A server whose layout has no account for programs | `TestAProgramIsRefusedWhereTheLayoutHasNoAccountForIt` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| The log line of a program's sign-in, let in and refused: its kind, its name and no token | `TestEachAnswerHasItsLine`, `TestNoLineHoldsASecret` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| A session id that begins with `program_` | `TestRefusals` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| `cipherd` refuses a program on the new servers | `cmd/cipherd`, `TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| The command on real servers | `cmd/envoy-follow:follow_live_test` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| 14 stored faults, each against the tests it names | `scripts/airlock-mutants.sh` | each caught, run `20270102T063111Z-f5b42845872a-3cd7` |
| Two layout tests that read past NATS's "no responders", on `main` since #22492 | `infra/core:layoutlive_test` | pass, run `20270102T063226Z-f5b42845872a-d76e` |
| Vets, `//:gazelle_test` and `//:changelog_fragments_test` | build cluster | pass, run `20270102T063226Z-f5b42845872a-d76e` |

## Contract change census

| Contract | Writers | Readers | What they need |
| --- | --- | --- | --- |
| Sign-in as the NATS user `program` (new) | `envoy-follow` | the auth service, `natscallout.Decide` | an older login refuses it with `no_credential`, as before |
| `natscallout.Settings.Programs` (new, nil by default) | nobody yet; `envoy-login` later | `natscallout.Start` | nothing: nil lets no program in. Whoever sets it also sets `Deps.Ended` and `Deps.Label` |
| Session ids that begin with `program_` (refused now) | whoever starts a session | the auth service | another id |
| The log line `natscallout: decided a sign-in` (#22315): `"kind":"program"` (new value) | the auth service | nobody yet; INFRA-9351's comparison of two programs later | nothing: Cipher writes the same line for a program that it refuses, and `envoy-login` lets programs in only once Cipher's part is off |
| Metric `broker_nats_callout_decisions_total`: `kind="program"` and `reason="program_not_admitted"` (new values) | the auth service | dashboards | nothing. The table in `operate.md` names the new kind |

**Order of the rollout:** any.

**Proven by:** the runs above, at the head named below.

**Not proven:** a program that signs in at a deployment's own login, since nothing switches it on yet.

Checks: `dispatch results --issue INFRA-7057`, head `f5b42845872a44526ec449c3ea7459174dd090ed`.
