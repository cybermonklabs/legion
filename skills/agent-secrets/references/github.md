# Use a GitHub credential

## Scope the profile

A GitHub App credential is a profile.
To narrow it, run that name alone with `--target ACCOUNT` for one account or `--target ACCOUNT/REPOSITORY` for each repository in one account.

A profile of value `token` puts one token in the name.
Any other profile value holds the JSON object of installations.
GitHub returns `401` if you send the object as the credential.
Use the example in `agent-secrets --help` to extract one account's token inside the command.

`the profile NAME left out …` names permissions the token lacks.
GitHub returns `403` for calls that need those permissions.

## Call GitHub from a pod

In a pod, `gh` refuses `GH_TOKEN`.
Use `curl` under a GitHub profile such as `GITHUB_READ`, with the header on standard input as shown in `skill://agent-secrets`.

## Diagnose a `404` from your session's own token

GitHub returns `404` for a repository a token cannot see.
A `404` under your session's own token shows that token's reach, not your access.
Request the GitHub profile your instructions name and set `--target` for the call's account or repositories.
Run the call again.

## Read a GitHub Actions store

Your deployment's instructions can name stores that hold GitHub Actions runs and jobs.
For each store, the instructions can name the program that reads it, what the store lacks, and how many calls a read spends from the GitHub App installation's budget.
Every session that uses that installation shares the budget.
A read covers only the days the store holds.
