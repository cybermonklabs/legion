# lib/single-node-dispatch-github.ts

Gives scratch Dispatch's normal delivery intake an App endpoint for the [`two-merges` acceptance run](../single-node-acceptance.md), without requiring a live GitHub App private key on the runner.
Only the local App identity, installation lookup and token exchanges are fixtures.
The GitHub repository, pull requests, merge commits, check results and agent writes are real.

The driver creates a disposable App key, points scratch Dispatch's documented `DISPATCH_GITHUB_API_BASE` at the adapter on loopback and gives the adapter the public key.
The adapter verifies the App signature for local installation calls and returns a run-only bearer to Dispatch.
It does not return the real GitHub token to Dispatch or to the driver.

The adapter obtains a direct GitHub installation token from the implement App's agent-tier read profile, narrowed to the exact fixture repository.
The token is opaque: the adapter rejects empty values, whitespace, control characters and broker proxy placeholders, but does not require a GitHub token prefix.
Before serving it verifies GitHub lists exactly that one repository under the token.
The adapter accepts authenticated GET requests under that repository and the token's repository list endpoint only.
Requests to change GitHub state, requests outside the repository and redirects are not forwarded.
Authenticated reads forward the provider's status and body, with pagination links for the same repository routed back through the adapter.
The relay still reads GitHub independently and transmits the observed pull request/check records to the real listener.
The judge reads independently of both transports.

`bun test scripts/e2e/lib/single-node-dispatch-github.test.ts` checks startup with an opaque broker token and controls for rejected broker credentials, wrong signatures, write grants, foreign repositories, writes and unknown local tokens without contacting the provider.
