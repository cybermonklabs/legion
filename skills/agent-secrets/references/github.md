# Use a GitHub credential

## Scope the profile

A GitHub profile is a named broker configuration for a GitHub App credential.
When you use `--target`, give the profile name as the only secret name in the request.
Use `--target ACCOUNT` for one account.
For specific repositories, give one `--target ACCOUNT/REPOSITORY` per repository, all in the same account.

For installation credentials, the profile's `github.value` selects the format the command receives.
`token` gives one token. The default, `installations`, gives a JSON object of installations.
GitHub returns `401` if you send the object as the credential.
Use the example in `agent-secrets --help` to extract one account's token inside the command.

`the profile NAME left out …` names permissions the token lacks.
GitHub returns `403` for calls that need those permissions.

## Call GitHub from a pod

In a pod, `gh` refuses `GH_TOKEN`.
Use `curl` under the profile your instructions name, such as `GITHUB_READ`.
Send the header on standard input as shown in `skill://agent-secrets`.

## Diagnose a `404` from your session's own token

GitHub returns `404` for a repository a token cannot see.
Your session's default token is the one it uses without a profile request for the call.
A `404` from that token does not show whether a broker profile can see the repository.
Request the GitHub profile your instructions name and set `--target` for the call's account or repositories.
Run the call again.

## Read a GitHub Actions store

Your deployment's instructions can name stores that hold GitHub Actions runs and jobs.
For each store, the instructions can name the program that reads it, what the store lacks, and how many calls a read spends from the GitHub App installation's budget.
Every session that uses that installation shares the budget.
A read covers only the days the store holds.
