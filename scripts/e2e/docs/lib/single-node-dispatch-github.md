# lib/single-node-dispatch-github.ts

Gives scratch Dispatch's normal delivery intake an App endpoint for the `two-merges` acceptance run and for [`multi-task-release.sh`](../multi-task-release.md), without requiring a live GitHub App private key on the runner.
Only the local App identity, installation lookup and token exchanges are fixtures.
The GitHub repository, pull requests, merge commits, check results and agent writes are real.

The driver creates a disposable App key, points scratch Dispatch's documented `DISPATCH_GITHUB_API_BASE` at the adapter on loopback and gives the adapter the public key.
The adapter verifies the App signature for local installation calls and returns a run-only bearer to Dispatch.
It does not return the real GitHub token to Dispatch or to the driver.

On the broker route the adapter obtains a direct GitHub installation token from the implement App's agent-tier read profile, narrowed to the exact fixture repository.
The token is opaque: the adapter rejects empty values, whitespace, control characters and broker proxy placeholders, but does not require a GitHub token prefix.
On the proxy route the driver starts the adapter with `--airlock` inside an `agent-secrets GITHUB_READ --target <repository>` run, and the adapter asks the broker for nothing.
It reads the profile's variable, which must hold an airlock placeholder (`agent-secrets-placeholder-` and its tail), and requires `HTTPS_PROXY` or `https_proxy`, so its GitHub calls go through the broker's airlock proxy, which swaps the placeholder for the installation token.
The run asks for a grant of just under six hours (`airlock_ttl`, [`lib/airlock.sh`](airlock.md)), the adapter renews nothing, and it reports installation 1 to Dispatch.
Before serving, on either route, it verifies GitHub lists exactly that one repository under the token.
The adapter accepts authenticated GET requests under that repository and the token's repository list endpoint only.
Requests to change GitHub state, requests outside the repository and redirects are not forwarded.
Authenticated reads forward the provider's status and body, with pagination links for the same repository routed back through the adapter.
The relay still reads GitHub independently and transmits the observed pull request/check records to the real listener.
The judge reads independently of both transports.

`bun test scripts/e2e/lib/single-node-dispatch-github.test.ts` checks startup with an opaque broker token and controls for rejected broker credentials, wrong signatures, write grants, foreign repositories, writes and unknown local tokens without contacting the provider.
Its airlock cases check startup with a placeholder and no broker call, and refuse an opaque, empty or missing value, a run with neither proxy variable and a placeholder that reaches another repository.
