**Outcome:** an operator can let programs that follow topics sign in at `envoy-login`, with two settings.

**Why:** #22411 lets such a program in with its own service account's token, and nothing switches that on. INFRA-9590 needs it on for `envoy-follow` ([the page](https://dispatch.theorem.dev/issues/INFRA-7057/artifacts/programs-follow-md)).

**Change:**

- **`ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS`** names the Google Cloud projects whose service accounts may sign in as programs. An account of a cluster needs no entry.
- **`ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS`** names the accounts that agents' pods run as: `system:serviceaccount:<namespace>:<account>`, and `google:<email>` for a Google account that such a pod can get a token for. None of them signs in as a program.
- **Neither goes without the other, nor without the cut** (`BROKER_NATS_SERVER_NAMES`). `envoy-login` doesn't start then, nor with an entry that it cannot read. The error names the setting and the entry.
- **With neither set, nothing changes.** Cipher has no such setting and lets no program in.
- **When to set them:** only once Cipher's own part of the login is off at each copy. The guide says so beside the two.

**Chain:** it holds #22411 (`f5b42845872a`) and INFRA-9351's `legion/INFRA-9351.login-judge-program` (`832678b1ff78`, with part 5 below it). It is a draft until both are on `main`, and the commits of its own are the ones after the merge `66f5c6c4358`. `envoy-login` opens no login yet, so the settings are read and handed on, and nobody signs in by them before INFRA-9351's next parts.

**Proven by:** `TestTheProgramsOfTheSettingsReachTheLogin` in `internal/envoylogin`, which reads both settings as the command does and looks at what the login gets, and `TestAWrongSettingOfTheProgramsStopsTheStart` beside it, with a row for each refusal. All 62 test targets of the sign-in, the two programs and the layout pass on the build cluster at `36a3b6fee988` (run `20270102T073912Z-36a3b6fee988-fdd8`). Each of the 15 stored faults of this part is caught at the same head: 14 `nats-program…` ones (run `20270102T075905Z-36a3b6fee988-9356`) and `nats-sets-start-waits-for-the-new-servers` (run `20270102T073648Z-36a3b6fee988-45b0`).

**Not proven:** a program that signs in at a running `envoy-login`, since that program opens no login yet.

Also here, from the reviews of #22411 and #22492:

- A cluster's token that names a Google address is refused, and so is a Google token that names a cluster's account. Each issuer signs in only accounts of its own form.
- A new test holds that a program is refused while the login can't read whom it holds.
- An older loop of a layout test now calls `drain`.
- No test counts a "no responders" that crosses to another login, because none can: the server sends it only to a subscription of the connection that asked (`subForReply` in nats-server's `client.go`).

Checks: `dispatch results --issue INFRA-9590`, head `36a3b6fee98832fd84c14b6a22aaebda461d1010`.
