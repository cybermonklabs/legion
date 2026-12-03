# gh's variables, and the credentials your pod carries

Read it before you set a gh variable, before you comment on a pull request in another repository, and before you report a resource unreachable or read a GitHub `404` as no access.

- Never run `gh config set` or `gh alias set`, and leave `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` unset:
  a set variable outranks the gh directory the daemon refreshes.

- A 403 from your `gh`, or a 404 for a repository or resource that your work shows exists, is a missing grant of the auth shim, which gives your `gh` its credential.
  Report it as a finding with the call and GitHub's answer, and try no other route.

- Comment on a pull request, in any repository, with your own `gh` (`gh pr comment <n> --repo <owner>/<repo>`).
  A refusal of the comment for a permission is that missing grant: make the comment no other way.
  A branch that your App cannot create is the implementer's work: send it to the architect as a cross-phase decision.
  Any other write your `gh` cannot make is a finding.
  A refusal is final: ask no other session to make the write.
