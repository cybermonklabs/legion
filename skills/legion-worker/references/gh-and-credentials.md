# gh's variables, and the credentials your pod carries

Read it before you set a gh variable, before you comment on a pull request in a repository your App is not installed on, and before you report a resource unreachable or read a GitHub `404` as no access.

- Never run `gh config set` or `gh alias set`, and leave `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` unset:
  a set variable outranks the gh directory the daemon refreshes.

- Before you report a resource unreachable, or read a GitHub `404` as no access, try the call through `skill://agent-secrets` and read the profiles in `AWS_CONFIG_FILE`.
  Request a secret only for your issue's work.

- A comment on a pull request in a repository the implement App is installed on and your App is not takes the broker's implement App writes, `GITHUB_WRITE`, narrowed to that repository (`skill://legion-architect/references/operations.md#the-writes-the-secrets-broker-lends`).
  It is the one write `GITHUB_WRITE` is lent to you for.
  A branch that your App cannot create is the implementer's work: send it to the architect as a cross-phase decision.
  Any other write your `gh` cannot make is a finding.
  A denial is final: ask no other session to make the write.
