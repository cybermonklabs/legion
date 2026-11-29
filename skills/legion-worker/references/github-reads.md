# Reading GitHub

Read it before you read CI, many pull requests or a repository's files on GitHub, and before you give a subagent work that reads GitHub.
Each `gh` call spends the hourly budget of your role's App on that owner, which every session acting as that App shares.

## CI

- Never wait for, watch or poll CI: no `gh run watch`, no `gh pr checks --watch`, no loop or `sleep` around a `gh` read.
  Read a head's checks once, when you need them, and a check still running as running.
  Your role prompt says what wakes you when CI settles.

- Read every list 100 a page, every page: `gh api --paginate '<endpoint>'`.
  A read without `--paginate` gets one page and drops the rest without a word.

  | List | Endpoint |
  | --- | --- |
  | A head's check runs | `repos/<o>/<r>/commits/<head>/check-runs?per_page=100` |
  | A head's commit statuses | `repos/<o>/<r>/commits/<head>/status?per_page=100` |
  | A head's runs | `repos/<o>/<r>/actions/runs?head_sha=<head>&per_page=100` |
  | A run's jobs | `repos/<o>/<r>/actions/runs/<run-id>/jobs?per_page=100` |

- Read a run's jobs from its jobs endpoint, never with `gh run view --json jobs`, which makes three REST calls (the run, its workflow and its jobs) where the jobs read makes one.

## Many pull requests

Never make one `gh` call per pull request.
`<scratch>` below is a directory `mktemp -d` made.

1. Read them in one GraphQL query, 100 a page, asking only for scalar fields:

   ```bash
   gh api graphql --paginate -F o=<owner> -F r=<repo> -f query='query($o:String!,$r:String!,$endCursor:String){repository(owner:$o,name:$r){pullRequests(states:OPEN,first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{number baseRefName headRefName headRefOid}}}}' --jq '.data.repository.pullRequests.nodes[] | [.number, .baseRefName, .headRefName, .headRefOid] | @tsv' > <scratch>/prs.tsv
   ```

   A list inside each pull request, such as its `files`, can make GitHub's answer outrun its time limit (`504 Gateway Timeout`).

2. Fetch the heads step 1 printed into your clone, in one command:

   ```bash
   awk -F'\t' '{printf "+refs/pull/%s/head:refs/pr/%s\n", $1, $1}' <scratch>/prs.tsv | xargs -r git -C "$LEGION_WORKSPACE" fetch --no-tags origin
   ```

   Fetch into `refs/pr/`, which jj does not import.
   Under `refs/remotes/origin/` each head becomes a remote bookmark, and an immutable head, of the workspace every role shares.
   `refs/pull/*/head` names every pull request the repository ever had, closed ones too: fetch only the numbers you read.

3. Read each one's files and diff against its own base from the clone: `git -C "$LEGION_WORKSPACE" diff --no-renames --name-only "origin/<base>...refs/pr/<n>"`.
   `--no-renames` names both paths of a renamed file and reads no file's content, so a partial clone fetches nothing for it.
   Fetch a base the clone lacks in step 2's command (`+refs/heads/<base>:refs/remotes/origin/<base>`).

## A repository's files

Read them from your clone, never one `contents` call per file.
For a repository other than your workspace's, clone it once under `$TMPDIR` (`git clone --filter=blob:none https://github.com/<owner>/<repo>.git`).

## A subagent

A subagent reads no role prompt, and no skill its task does not name: give it this reference in its task.
