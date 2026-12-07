package oidc

// GitHubActionsIssuer is the issuer of the OIDC token GitHub Actions mints for a job of a run on
// GitHub's own hosts, the token a job with `permissions: id-token: write` asks GitHub for. Its
// discovery document names the key set the token is signed with. Dispatch's results route takes a
// CI job's own token of this issuer, for the audience DISPATCH_RESULTS_OIDC_AUDIENCE names
// (cmd/dispatch's actionsTokenVerifier).
const GitHubActionsIssuer = "https://token.actions.githubusercontent.com"
