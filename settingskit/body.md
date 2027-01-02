**Outcome:** an operator can let programs that follow topics sign in at `envoy-login`, with two settings.

**Why:** #22411 lets such a program in with its own service account's token, and nothing switches that on. INFRA-9590 needs it on for `envoy-follow` ([the page](https://dispatch.theorem.dev/issues/INFRA-7057/artifacts/programs-follow-md)).

**Change:**

- **`ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS`** names the Google Cloud projects whose service accounts may sign in as programs. An account of a cluster needs no entry.
- **`ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS`** names the accounts that agents' pods run as, of Kubernetes and of Google. None of them signs in as a program.
- **Neither goes without the other, nor without the cut** (`BROKER_NATS_SERVER_NAMES`). `envoy-login` doesn't start then, nor with an entry that it cannot read. The error names the setting and the entry.
- **With neither set, nothing changes.** Cipher has no such setting and lets no program in.
- **When to set them:** only once Cipher's own part of the login is off at each copy. The guide says so beside the two.

**Chain:** on #22411 (`f5b42845872a`) and on INFRA-9351's `legion/INFRA-9351.login-judge-program`. It is a draft until both are on `main`.

Two smaller things from the review of #22492: an older loop of a layout test now calls `drain`. And "no responders" cannot cross to another login, so no test counts it: the server sends it to a subscription of the connection that asked and to no other (`subForReply` in nats-server's `client.go`).
