# Reading GitHub

Read it before you read CI, many pull requests or a repository's files on GitHub, and before you give a subagent work that reads GitHub.
Each `gh` call spends the hourly budget of your role's App on that owner, which every session acting as that App shares.

## CI

- Never wait for, watch or poll CI: no `gh run watch`, no `gh pr checks --watch`, no loop or `sleep` around a `gh` read of a check, a run or a job.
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

Never make one `gh` call for each of many pull requests.
`<scratch>` below is a directory `mktemp -d` made.

1. Read them in one GraphQL query, 100 a page, asking only for scalar fields:

   ```bash
   gh api graphql --paginate -f o=<owner> -f r=<repo> -f query='query($o:String!,$r:String!,$endCursor:String){repository(owner:$o,name:$r){pullRequests(states:OPEN,first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{number baseRefName headRefName headRefOid}}}}' --jq '.data.repository.pullRequests.nodes[] | [.number, .baseRefName, .headRefName, .headRefOid] | @tsv' > <scratch>/prs.tsv
   ```

   A list inside each pull request, such as its `files`, can make GitHub's answer outrun its time limit (`504 Gateway Timeout`).

2. Clone the repository into `<scratch>` without file contents, then fetch the heads step 1 printed in one command:

   ```bash
   git clone -q --bare --filter=blob:none --no-tags https://github.com/<owner>/<repo>.git <scratch>/repo.git
   awk -F'\t' '{printf "+refs/pull/%s/head:refs/pr/%s\n", $1, $1}' <scratch>/prs.tsv | xargs -r git -C <scratch>/repo.git fetch -q --no-tags origin
   ```

   The clone is yours alone: it changes no role's workspace, and it holds every branch as of now, each pull request's base among them.
   `refs/pull/*/head` names every pull request the repository ever had, closed ones too: fetch only the numbers you read.

3. List each one's files against its own base: `git -C <scratch>/repo.git diff --no-renames --name-only '<base>...refs/pr/<n>'`, `<base>` as step 1 printed it.
   `--no-renames` names both paths of a renamed file and reads no file's content, so the clone fetches nothing for it.

## A repository's files

Read your workspace's repository from your workspace, never one `contents` call per file.
Clone any other into `<scratch>`: `git clone -q --filter=blob:none https://github.com/<owner>/<repo>.git <scratch>/<repo>`.

## A subagent

A subagent reads no role prompt, and no skill its task does not name: give it this reference in its task.
