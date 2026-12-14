# lib/repository-head.sh

The issues' repository of the role-profile proofs, a public GitHub repository, read by `git ls-remote`.
[`role-profile-kind.sh`](../role-profile-kind.md#role-profile-kindsh) and [`role-profile-tmux.sh`](../role-profile-tmux.md#role-profile-tmuxsh) source it, each after checking that `LEGION_E2E_REPOSITORY` names `<owner>/<repo>`.

```sh
. "$root/scripts/e2e/lib/repository-head.sh"     # sourced, never run
repository_head "$repository"     # sets default_branch and review_head
```

The caller sets `root`, the repository root, and defines `fail`, which exits.
The file sources `.github/scripts/ci-retry.sh` from `root`.
`repository_head REPOSITORY` sets `default_branch`, the branch `https://github.com/REPOSITORY`'s `HEAD` names, and `review_head`, the commit that `HEAD` is at, from one `git ls-remote --symref`.
The `ls-remote` runs under `retry_fetch`, each attempt bounded at 60 s, because the repository is a dependency of the proof, read from GitHub.
It fails the run when every attempt of `ls-remote` fails, or when its answer names no branch or no full commit id.
