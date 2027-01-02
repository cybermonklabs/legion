**Outcome:** the login of the new NATS servers can let in a program that follows topics, with the token of the program's own service account and nothing else to set up.

**Why:** `envoy-follow` (INFRA-7057, [the page](https://dispatch.theorem.dev/issues/INFRA-7057/artifacts/programs-follow-md)) needs a way in that is no agent's session. Its name, rights and account came with #22043, which is on `main`. This is the sign-in itself.

**Change:**

- **A program connects as the user `program` with its own token.** The login names it after the issuer and the account that stand in the token, as the program does itself, so both have one name with no setting between them. It gets the program's grant, in the programs' account, for 10 minutes at most.
- **Who gets in is a setting of the login,** `natscallout.Settings.Programs`. An account of a cluster gets in from each cluster whose tokens the login takes already. An account of Google gets in from the named projects alone, since Google signs a token for an account of anybody's project.
- **The accounts of agents' pods never get in,** and the login does not start without their list. Otherwise each agent of such a pod could sign in as one program and read its mail.
- **Nothing switches it on yet.** `envoy-login` will read the two lists from its settings once INFRA-9351's part is on `main`. Cipher gets no setting and lets no program in.
- **A session whose id begins with `program_` is refused at its sign-in,** at Cipher too.

**Chain:** #22109, then this. Until #22109 lands, its branch is the base of this pull request.

**What happens to a session that already has such an id:** it stays connected until its login ends, and its next sign-in is refused with `bad_session_id`: "session id begins with program_, which only a program's name does; sign in as a session with another id". It has to start again with another id. The request for its token is not refused, because the sentence of that refusal stands word for word in clients that are already out.

## Verification

**A program signs in at a server of the new set, started from the rendered file** (`natscallout`, `TestAProgramThatSignsInAtTheNewServersIsAnsweredByTheReadService`): it connects as `program` with its token, stands in `PROGRAMS`, and the read service's login, in another account, answers its call.

**The command itself signs in through this code** (`envoy-follow`'s `follow_live_test`, in place of its stand-in): it follows topics, gets its messages and confirms them, and the account of agents' pods is refused. These servers have one account, so this test does not show the accounts of the layout.

| What | Where | Result |
| --- | --- | --- |
| The name from the token's own issuer, both spellings of Google's, the 10 minutes, both labels of an ended pod and account | `TestAProgramSignsInUnderTheNameThatItsOwnTokenGives` | pass, run `20270102T043613Z-b587fb91f336-6f27` |
| 16 refusals: agents' accounts, other projects, shared accounts, an ended pod, an end that nobody can read, a server of the old set and more | `TestWhoeverIsNoProgramOfOursGetsNoProgramsName` | pass, run `20270102T043613Z-b587fb91f336-6f27` |
| No start without the accounts of agents' pods | `TestProgramsSignInOnlyWhereTheAccountsOfAgentsAreNamed` | pass, run `20270102T043613Z-b587fb91f336-6f27` |
| A session id that begins with `program_` | `TestRefusals` | pass, run `20270102T043613Z-b587fb91f336-6f27` |
| `cipherd` refuses a program on the new servers | `cmd/cipherd`, `TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone` | pass, run `20270102T043613Z-b587fb91f336-6f27` |
| The command on real servers | `cmd/envoy-follow:follow_live_test` | pass, run `20270102T043613Z-b587fb91f336-6f27` |
| Nine stored faults, each against the tests it names | `scripts/airlock-mutants.sh` | each caught, run `20270102T041329Z-43adc9021de3-63b4`. Since then only tests outside that package changed, and the head of #22109 was merged |
| Vets and `//:gazelle_test` | build cluster | 8 of 8 at `c575fa2b0984`, run `20270102T042315Z-c575fa2b0984-b84d`; `//:gazelle_test` at the head too |

## Contract change census

| Contract | Writers | Readers | What they need |
| --- | --- | --- | --- |
| Sign-in as the NATS user `program` (new) | `envoy-follow` | the auth service, `natscallout.Decide` | an older login refuses it with `no_credential`, as before |
| `natscallout.Settings.Programs` (new, nil by default) | nobody yet; `envoy-login` later | `natscallout.Start` | nothing: nil lets no program in |
| Session ids that begin with `program_` (refused now) | whoever starts a session | the auth service | another id |
| Metric `broker_nats_callout_decisions_total`: `kind="program"` and `reason="program_not_admitted"` (new values) | the auth service | dashboards | nothing. The table in `operate.md` names the new kind |

**Order of the rollout:** any. #22109 is under this one and lands first.

**Proven by:** the runs above, at the head named below.

**Not proven:** a program that signs in at a deployment's own login, since nothing switches it on yet.

Checks: `dispatch results --issue INFRA-7057`, head `b587fb91f3369b533dd46ee78dce5d128a686313`.
