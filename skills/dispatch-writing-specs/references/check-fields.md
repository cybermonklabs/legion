# Fields of a check block

- Dispatch requires a `negative_control` on a `ci_check` block and on a recorded pass. It says what the reading shows.

- When an issue has several pull requests, set `branches="<owner>/<repo>:<branch>"` on every `before_merge` check in one version.
  Within its repository scope, a check without `branches` applies to each pull request whose branch no check names, and if any check names a branch, the merge bot requires a pass at each of those pull requests' heads.

- **Keep `ci_check` job-specific.**
  Put one pull-request job name in `ci_check`, not `ci-ok`. Omit `run`.
