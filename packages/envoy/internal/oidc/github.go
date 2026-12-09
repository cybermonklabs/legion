package oidc

// GitHubActionsIssuer is the issuer of the OIDC token GitHub Actions mints for a job of a run on
// GitHub's own hosts, the token a job with `permissions: id-token: write` asks GitHub for. Its
// discovery document names the key set the token is signed with. Dispatch's results route takes a
// CI job's own token of this issuer, for its canonical URL or a currently served origin
// (cmd/dispatch's resultsAudiences and actionsTokenVerifier), never a former origin.
const GitHubActionsIssuer = "https://token.actions.githubusercontent.com"
