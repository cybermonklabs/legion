# Use a GitHub credential

`the profile NAME left out …` names permissions the token lacks.
GitHub returns `403` for calls that need those permissions.

## Send the credential to a public repository too

GitHub answers a call to a public repository that has no `Authorization` header, but it counts the call against its limit for calls with no credential: 60 an hour for each network address.
Every pod behind the cluster's network address shares those 60 calls, so one session's calls without a credential can make GitHub refuse the calls of other sessions.
Send the header on every call to `api.github.com`, as `skill://agent-secrets` shows.

## Call GitHub from a pod

In a pod, `gh` refuses `GH_TOKEN`.
Use `curl` under the profile your instructions name, such as `GITHUB_READ`.
Send the header on standard input as shown in `skill://agent-secrets`.

## Diagnose a `404` from your session's own token

GitHub returns `404` for a repository a token cannot see.
Your session's default token is the one it uses without a profile request for the call.
Request the GitHub profile your instructions name and set `--target` for the call's account or repositories.
Run the call again.

## Read a GitHub Actions store

Your deployment's instructions can name stores that hold GitHub Actions runs and jobs.
For each store, the instructions can name the program that reads it, what the store lacks, and how many calls a read spends from the GitHub App installation's budget.
Every session that uses that installation shares the budget.
A read covers only the days the store holds.
