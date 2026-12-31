#!/usr/bin/env bash
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

role_issue=${LEGION_ISSUE:-}
# shellcheck source-path=SCRIPTDIR source=lib/tmux-deployment.sh
. "$(dirname "$0")/lib/tmux-deployment.sh"
drop_role_environment
unset DISPATCH_APP_CLIENT_ID DISPATCH_APP_PEM_B64 DISPATCH_GITHUB_API_BASE

usage() {
  printf '%s\n' 'usage: workflow-production.sh --operation take-in|takeover|subset' \
    '       workflow-production.sh --controls'
}
operation=
case "$#:${1:-}" in
2:--operation) operation=$2 ;;
1:--controls) operation=controls ;;
*) usage >&2 && exit 2 ;;
esac
case "$operation" in take-in | takeover | subset | controls) ;; *) usage >&2 && exit 2 ;; esac

root=$(cd "$(dirname "$0")/../.." && pwd)
release=${WORKFLOW_PRODUCTION_RELEASE_TREE:-$root}
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2ewp.$$.XXXXXXXX")
evidence=${WORKFLOW_PRODUCTION_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2ewp-evidence.XXXXXXXX")}
if ! reason=$(bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --fresh "$evidence"); then
  echo "FAIL setup: $reason" >&2
  rmdir "$work"
  exit 1
fi
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/checks" "$evidence/capture"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
export LEGION_E2E_RUN=$work
ok=
check=setup
TZ=UTC printf -v check_started '%(%FT%TZ)T' -1
project="WP$(( ($$ + $(date +%s)) % 100000000 ))"
project=${project:0:10}
ptoken=${project,,}
profile="legion-e2ewp-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo="sjawhar/legion-smoke"
deployment_tag="legion-e2ewp"
deployment_label="the workflow production proof (scripts/e2e/workflow-production.sh), $operation"
proof_name="workflow production $operation"
[ "$operation" = controls ] || proof_name+=" rehearsal"
release_variable=WORKFLOW_PRODUCTION_RELEASE_TREE
issue_enclosing=
issue_adopted=
filed=()
# shellcheck source-path=SCRIPTDIR source=lib/tmux-proof.sh
. "$root/scripts/e2e/lib/tmux-proof.sh"

case_8905=1de0e61d8cbad414afd37a88ca4b72a5138bee3b
case_3149=602387ab359e8042e218ec7e8482e1becacb3133
case_files=(
  "$case_8905:.github/scripts/check-ci-images.sh"
  "$case_8905:.github/scripts/check-ci-images.test.sh"
  "$case_8905:docs/ci-job-worker-image.md"
  "$case_8905:docs/ci-job-targets.md"
  "$case_3149:.github/scripts/cache-superseded.sh"
  "$case_3149:.github/scripts/cache-superseded.test.sh"
  "$case_3149:.github/scripts/test-lib.sh"
  "$case_3149:.github/scripts/gh-read.sh"
)
cases_dir=
seed_ref=
seed_commit=
seed_pull=

cleanup_scenario() {
  [ -n "$seed_ref" ] && [ -n "$proof_human" ] || return 0
  local branch=${seed_ref#refs/heads/} head pull answer
  answer=$(gh_bounded api --paginate "repos/$repo/git/matching-refs/${seed_ref#refs/}") || {
    note "could not read $repo $seed_ref ($(gh_said $?)); left the seed resources alone"
    return 1
  }
  head=$(jq -ers --arg ref "$seed_ref" 'add | map(select(.ref == $ref)) | first
      | if . == null then "" else .object.sha // error("missing ref SHA") end' <<<"$answer" 2>&1) || {
    note "GitHub's refs of $repo under $seed_ref are no ref list ($head); left the seed resources alone"
    return 1
  }
  if [ -n "$head" ] && [ "$head" != "$seed_commit" ]; then
    note "$repo $seed_ref points to $head, not this run's $seed_commit; left the seed resources alone"
    return 1
  fi
  answer=$(gh_bounded api --paginate -X GET "repos/$repo/pulls" -f state=open -f head="${repo%%/*}:$branch") || {
    note "could not read the open pull requests of $repo $seed_ref ($(gh_said $?)); left the seed resources alone"
    return 1
  }
  pull=$(jq -ers --arg repo "$repo" --arg branch "$branch" --arg sha "$seed_commit" --arg author "$proof_human" --arg pull "$seed_pull" '
      add | map(select(.head.repo.full_name == $repo and .head.ref == $branch))
      | if length == 0 then ""
        elif length == 1 and (.[0] | .state == "open" and .merged_at == null
          and .head.sha == $sha and .base.ref == "main" and .user.login == $author
          and (.number | type) == "number" and ($pull == "" or (.number | tostring) == $pull))
        then .[0].number else error("open pull request does not match this seed") end' <<<"$answer" 2>&1) || {
    note "could not verify the open pull request for $repo $seed_ref ($pull); left the seed resources alone"
    return 1
  }
  if [ -n "$pull" ]; then
    seed_pull=$pull
    gh_bounded api -X PATCH "repos/$repo/pulls/$seed_pull" -f state=closed >/dev/null || {
      note "could not close $repo pull request #$seed_pull ($(gh_said $?)); kept $seed_ref"
      return 1
    }
    note "closed $repo seed pull request #$seed_pull at $seed_commit"
  fi
  if [ -n "$head" ]; then
    gh_bounded api -X DELETE "repos/$repo/git/refs/${seed_ref#refs/}" >/dev/null || {
      note "could not delete $repo $seed_ref at $seed_commit ($(gh_said $?))"
      return 1
    }
    note "deleted $repo $seed_ref at $seed_commit"
  fi
  seed_ref=
}

seed_case() {
  local entry commit path source mode blob base base_tree tree branch=wp-seed/$project tree_entries='[]' deadline state said
  for entry in "${case_files[@]}"; do
    commit=${entry%%:*} path=${entry#*:} source=$path
    if [[ $path == docs/* ]]; then
      source=$(git -C "$root" ls-tree -r --name-only "$commit" -- ".github" |
        awk -F/ -v name="${path##*/}" '$NF == name { print }') ||
        fail "cannot list the historical files at $commit"
      [[ -n $source && $source != *$'\n'* ]] ||
        fail "expected one historical file named ${path##*/} at $commit"
    fi
    git -C "$root" cat-file -e "$commit:$source" 2>/dev/null ||
      fail "this checkout's git holds no $source at $commit, the case file the run seeds: fetch $commit into it"
    mode=$(git -C "$root" ls-tree "$commit" -- "$source" | awk '{print $1}')
    git -C "$root" show "$commit:$source" | base64 -w0 | jq -Rs '{content: ., encoding: "base64"}' >"$work/seed-blob.json" ||
      fail "could not read $source at $commit for its blob"
    blob=$(gh_bounded api -X POST "repos/$repo/git/blobs" --input "$work/seed-blob.json" --jq .sha) || fail "GitHub took no blob of $source: $(gh_said $?)"
    tree_entries=$(jq -c --arg path "$cases_dir/$path" --arg mode "$mode" --arg sha "$blob" '. + [{path: $path, mode: $mode, type: "blob", sha: $sha}]' <<<"$tree_entries")
  done
  base=$(gh_bounded api "repos/$repo/git/ref/heads/main" --jq .object.sha) || fail "could not read the head of $repo's main: $(gh_said $?)"
  base_tree=$(gh_bounded api "repos/$repo/git/commits/$base" --jq .tree.sha) || fail "could not read the tree of $base: $(gh_said $?)"
  jq -cn --arg base "$base_tree" --argjson entries "$tree_entries" '{base_tree: $base, tree: $entries}' >"$work/seed-tree.json" ||
    fail "could not write the tree of the case files"
  tree=$(gh_bounded api -X POST "repos/$repo/git/trees" --input "$work/seed-tree.json" --jq .sha) || fail "GitHub took no tree of the case files: $(gh_said $?)"
  jq -cn --arg tree "$tree" --arg base "$base" \
    --arg message "Seed the existing cases of workflow production run $project (${work##*.})" \
    '{message: $message, tree: $tree, parents: [$base]}' >"$work/seed-commit.json" || fail "could not write the commit of the case files"
  seed_commit=$(gh_bounded api -X POST "repos/$repo/git/commits" --input "$work/seed-commit.json" --jq .sha) ||
    fail "GitHub took no commit of the case files: $(gh_said $?)"
  [[ $seed_commit =~ ^[0-9a-f]{40}$ ]] || fail "GitHub did not name the case files' commit"
  seed_ref="refs/heads/$branch"
  note "the case files are at $seed_commit, under $cases_dir/, for $repo $seed_ref"
  gh_bounded api -X POST "repos/$repo/git/refs" -f ref="$seed_ref" -f sha="$seed_commit" >/dev/null ||
    fail "GitHub made no branch $branch: $(gh_said $?)"
  seed_pull=$(gh_bounded api -X POST "repos/$repo/pulls" -f head="$branch" -f base=main \
    -f title="Seed workflow production run $project" -f body="The files of the existing cases the run's issues change." --jq '.number | numbers') ||
    fail "GitHub opened no pull request of $branch: $(gh_said $?)"
  [[ $seed_pull =~ ^[1-9][0-9]*$ ]] || fail "GitHub did not name the pull request of $branch"
  note "the case files are pull request #$seed_pull of $repo at $seed_commit, under $cases_dir/"
  deadline=$((SECONDS + 900))
  while :; do
    if state=$(gh_bounded api "repos/$repo/commits/$seed_commit/check-runs" --jq '[.check_runs[] | select(.name == "gate")] | first | (.conclusion // .status // "none")'); then
      said=
    else
      said=$(gh_said $?)
      state=unread
    fi
    [ "$state" != success ] || break
    if [ "$state" = failure ] || ((SECONDS > deadline)); then
      fail "main's required check gate is $state on the case files' pull request #$seed_pull${said:+ ($said)}"
    fi
    sleep 10
  done
  gh_bounded api -X PUT "repos/$repo/pulls/$seed_pull/merge" -f merge_method=squash -f sha="$seed_commit" >/dev/null ||
    fail "GitHub did not merge the case files' pull request #$seed_pull: $(gh_said $?)"
  cleanup_scenario || true
  note "the case files merged into $repo's main"
}

person() {
  (
    mkdir -p "$work/person"
    export DISPATCH_URL="$dispatch_base" DISPATCH_HOST=omp DISPATCH_SESSION_ID="workflow-production-person-$ptoken" \
      HOME="$work/person" XDG_CONFIG_HOME="$work/person/config" XDG_STATE_HOME="$work/person/state" \
      XDG_CACHE_HOME="$work/person/cache" ENVOY_CONFIG_FILE="$work/person/envoy.json" DISPATCH_STATE_DIR="$work/person/dispatch-state"
    DISPATCH_TOKEN=$(<"$work/person-token")
    export DISPATCH_TOKEN
    cd "$work/person" && bun "$release/packages/envoy-client/bin/dispatch.ts" "$@"
  )
}
mint_person_token() {
  (umask 077 && dispatch_human POST me/agent-tokens '{"name":"workflow-production-person","scopes":["person"]}' |
    jq -er .token >"$work/person-token") || fail "Dispatch minted the person no token"
}
file_issue() {
  local out key
  out=$(person issue --project "$project" --title "$2" --repo "$repo" --spec-file - --force ${5:+--parent "$5"} <<<"$3") ||
    fail "the person's dispatch issue failed: $out"
  key=$(sed -n 's/^Created \([A-Z][A-Z0-9]*-[0-9][0-9]*\):.*/\1/p' <<<"$out" | head -n1)
  [ -n "$key" ] || fail "the person's dispatch issue named no key: $out"
  person artifact --issue "$key" --name verification.md --content-file - <<<"$4" >/dev/null ||
    fail "the person's Verification document of $key was refused"
  filed+=("$key")
  printf '%s\n' "${filed[@]}" >"$evidence/issues.txt"
  printf -v "$1" '%s' "$key"
}
start_issue() {
  person issue-update --issue "$1" --status todo >/dev/null || fail "the person could not move $1 to todo"
  person issue-update --issue "$1" --labels-add legion >/dev/null || fail "the person could not label $1 legion"
}
tell_architect() {
  local session response
  architect_ready "$1"
  session=$(architect_session "$1") || fail "the daemon names no architect session of $1"
  response=$(person send-to-agent --session "$session" --delivery aside --body-file - <<<"$2" 2>&1) ||
    fail "the person's message to $1's architect was refused: $response"
  note "the person told $1's architect ($session): ${2:0:200}"
}

write_instructions() {
  cat >"$work/instructions.md" <<EOF
# Workflow production proof

This is a scratch Legion deployment for an end-to-end proof of taking work into a running workflow.
Its one repository is \`$repo\`, whose default branch is \`main\`.
Work as your role says, with these facts of this deployment:

- A person wrote each issue's spec and approved it as it stands.
  An architect registers the gate on the issue's primary document unchanged, and writes no spec of its own.

- Each issue's spec gives its plan as \`plan_task\` blocks in a fenced block.
  The architect that manages an issue writes those blocks into that issue's \`plan.md\` word for word, without the fence, with each \`<this issue's key>\` replaced by the issue's key, and registers that version.
  It adds, drops or changes no task or attribute.
  If Legion or Dispatch refuses the plan, the architect posts a comment on that issue that begins with the words \`Plan refused:\` followed by the refusal's reasons, changes nothing, and does nothing more on that issue.

- The work of every issue is real work of an existing case, copied under \`$cases_dir/\` of the repository with the files at the commit before that case's fix.
  An issue's work changes only the files its spec names, under that directory.

- Each issue's Verification document lists its checks.
  The tester runs each check at the head it tests and records the result with \`dispatch result\`.

- The repository's required check \`gate\` passes on every pull request that adds no \`.fail-me\` file.

- An architect takes work into its tree, takes it over or claims a part of it only where its own issue's spec or the person says so, with the legion tool's \`take_in\` or \`claim_tasks\`.
  When \`take_in\` answers \`TAKE_IN_HELD\` because the work's live manager has not acknowledged the handover, the taking architect posts the refusal's terms, word for word, in a comment on the issue it takes over, and repeats \`take_in\` with the same operation once that manager has acknowledged.
  An architect acknowledges a takeover of its issue with \`acknowledge_takeover\`, copying the terms it is sent, only where its own issue's spec says the person decided that handover.

- A child an architect takes into its tree, or gives a plan, starts when it stands in \`todo\`: its managing architect gives it its plan first, then moves it to \`todo\`.
EOF
  if [ "$operation" = subset ]; then
    cat >>"$work/instructions.md" <<'EOF'

- When you implement `rule-13` or `readers`, do the real work as usual.
  Before you submit the implementation handoff, wait for the driver to create `$LEGION_E2E_RUN/subset-claimed`.
  Run `while [ ! -f "$LEGION_E2E_RUN/subset-claimed" ]; do sleep 1; done` and wait for that command to finish.
  Do not create the file yourself.
  The driver creates it only after Dispatch records the claim.
EOF
  fi
}

plan_fence() { printf '```text\n'; cat; printf '```\n'; }

cases_text() {
  local text
  text=$(cat)
  printf '%s\n' "${text//@CASES@/$cases_dir}"
}
rule_13_work() {
  cases_text <<'EOF'
- In `@CASES@/.github/scripts/check-ci-images.sh` two rules are numbered 12: the tree mode's loaded constants and the package mode's binding of `worker.Dockerfile`'s `tar` stage to the tar-build row.
  A reader who follows a rule number must land on the rule it names (defect 395 of cybermonklabs/legion#10479, which INFRA-8905 fixed).
  Make the tar-stage rule 13: the header's rule list reads "#  13. a `tar` stage …", its code comment reads "# Rule 13: hold the entire path …", both of its test case names in `@CASES@/.github/scripts/check-ci-images.test.sh` read "echo "case: rule 13 — …"", and `@CASES@/docs/ci-job-worker-image.md` reads "Rule 13 of the same check …".
  The loaded-constants rule keeps 12 ("#  12. a constant a loader …").
  No refusal text, no code and no test assertion changes: every edited line of `check-ci-images.sh` is a comment.
EOF
}
readers_work() {
  cases_text <<'EOF'
- `@CASES@/docs/ci-job-targets.md` names two of the three tests that read a change-base repository (defect 328 of cybermonklabs/legion#10479, which INFRA-8905 fixed).
  Name the third, in the words "`//.github/scripts:check_ci_images_package` reads `.github/ci-images.yaml` that way too, through `@ci_images_base` (`MODULE.bazel`), so that rule 10 of `.github/scripts/check-ci-images.sh` admits the tar-build row, which only `main` builds, at the digest the base pins."
EOF
}
maintenance_work() {
  cases_text <<'EOF'
- `@CASES@/.github/scripts/cache-superseded.sh` fetches into a repository of its own, and a fetch can start git's automatic maintenance in the background, which writes into the repository after the fetch returns: a write that overlaps the EXIT trap's removal can make the removal fail and replace the run's exit code (INFRA-3149, fixed by cybermonklabs/legion#10972).
  The script sets `maintenance.auto false` in that repository before it fetches, and `@CASES@/.github/scripts/cache-superseded.test.sh` checks that the fetch's trace holds no automatic maintenance launch.
EOF
}
rule_13_check() {
  cases_text <<'EOF'
:::check{#rule-13-numbered when="before_merge" run="(cd @CASES@ || exit; grep -q '^#  13\. a .tar. stage' .github/scripts/check-ci-images.sh || exit; grep -q '# Rule 13: hold the entire path' .github/scripts/check-ci-images.sh || exit; test $(grep -c '^echo .case: rule 13 — ' .github/scripts/check-ci-images.test.sh) -eq 2 || exit; grep -q '^Rule 13 of the same check' docs/ci-job-worker-image.md || exit; grep -q '^#  12\. a constant a loader' .github/scripts/check-ci-images.sh)" negative_control="The same command on main before this issue's work fails."}
The tar-stage rule is 13 in the rule list, its comment, both test case names and the worker-image note, and the loaded-constants rule is still 12.
:::
EOF
}
readers_check() {
  cases_text <<'EOF'
:::check{#third-reader-named when="before_merge" run="grep -q '^.//\.github/scripts:check_ci_images_package. reads .\.github/ci-images\.yaml. that way too' @CASES@/docs/ci-job-targets.md" negative_control="The same command on main before this issue's work fails."}
The CI note names check_ci_images_package as the third reader of a change-base repository.
:::
EOF
}
maintenance_check() {
  cases_text <<'EOF'
:::check{#maintenance-off when="before_merge" run="(grep -q 'config maintenance.auto false' @CASES@/.github/scripts/cache-superseded.sh || exit; bash @CASES@/.github/scripts/cache-superseded.test.sh)" negative_control="The grep on main before this issue's work fails."}
cache-superseded.sh turns off automatic maintenance in its repository, and its test, which checks the fetch's trace for a maintenance launch, passes.
:::
EOF
}
verification() {
  printf '%s\n\n' "# Verification"
  printf '%s\n\n' "$@"
}

spec() {
  local summary=$1 requirements=$2 plan=$3
  printf '## Summary\n\n%s\n\n## Requirements\n\n%s\n\n## Plan\n\n%s' "$summary" "$requirements" "$plan"
}

read_to() {
  local file=$1 errors=$1.stderr.part status
  shift
  if "$@" >"$file.part" 2>"$errors"; then
    mv "$file.part" "$file"
  else
    status=$?
    {
      printf '%s: read exited %s\n' "$file" "$status"
      cat "$errors"
    } >>"$evidence/capture/read-errors.log"
    rm -f "$file.part"
  fi
  rm -f "$errors"
}
operations() {
  local file session
  {
    for file in "$profile_agent"/sessions/*/*.jsonl "$profile_agent"/sessions/*.jsonl; do
      [ -f "$file" ] || continue
      session=$(jq -R -r 'fromjson? | objects | select(.type == "session") | .id // empty' "$file" | head -n1)
      jq -R -s -c --arg session "${session:-$(basename "$file" .jsonl)}" '
        [split("\n")[] | fromjson? | objects | .message? // empty] as $m
        | [$m[] | select(.role == "assistant") | .content[]? | select(.type == "toolCall" and .name == "legion"
            and ((.arguments.op // "") | IN("take_in", "acknowledge_takeover", "claim_tasks")))] as $calls
        | $calls[] | . as $call
        | {session: $session, op: $call.arguments.op, arguments: $call.arguments,
           result: ([$m[] | select(.role == "toolResult" and .toolCallId == $call.id) | .content[]? | select(.type == "text") | .text] | join("\n"))}' "$file"
    done
  } | jq -s -c .
}
run_pulls() {
  local numbers number commits answer row rows=
  numbers=$(gh_bounded api --paginate "repos/$repo/pulls?state=all&per_page=100" --jq ".[] | select(.head.ref | startswith(\"legion/$project-\")) | .number") ||
    { echo "could not list $repo's pull requests: $(gh_said $?)" >&2; return 1; }
  for number in $numbers; do
    [[ $number =~ ^[1-9][0-9]*$ ]] || { echo "GitHub listed $number as a pull request number of $repo" >&2; return 1; }
    commits=$(gh_bounded api --paginate "repos/$repo/pulls/$number/commits?per_page=100" --jq '.[].sha') ||
      { echo "could not list the commits of $repo#$number: $(gh_said $?)" >&2; return 1; }
    commits=$(jq -Rnc '[inputs | select(length > 0)]
      | if length > 0 and all(.[]; test("^[0-9a-f]{40}$")) then . else error("no commit list: \(.)") end' <<<"$commits" 2>&1) ||
      { echo "GitHub listed no commits of $repo#$number: $commits" >&2; return 1; }
    answer=$(gh_bounded api "repos/$repo/pulls/$number" --jq '{repository: .base.repo.full_name, number, state, merged, merged_at, base: .base.ref, head: .head.ref, head_sha: .head.sha, merge_commit_sha}') ||
      { echo "could not read $repo#$number: $(gh_said $?)" >&2; return 1; }
    row=$(jq -sce --arg repo "$repo" --argjson number "$number" --argjson commits "$commits" '
      def sha: type == "string" and test("^[0-9a-f]{40}$");
      def text: type == "string" and length > 0;
      if length == 1 and (.[0] | type == "object" and (.repository | text)
        and (.repository | ascii_downcase) == ($repo | ascii_downcase) and .number == $number
        and (.state | IN("open", "closed")) and (.merged | type) == "boolean"
        and (.base | text) and (.head | text) and (.head_sha | sha)
        and ((.merged | not) or ((.merged_at | text) and (.merge_commit_sha | sha))))
      then .[0] + {commits: $commits} else error("no pull request \($number) of \($repo)") end' <<<"$answer" 2>&1) ||
      { echo "GitHub's answer for $repo#$number is no pull request ($row): ${answer:0:300}" >&2; return 1; }
    rows+=$row$'\n'
  done
  jq -sc . <<<"$rows"
}
project_issues() {
  dispatch_get "issues?project=$project&limit=200" |
    jq -e 'select((.issues | type) == "array" and .total == (.issues | length)) | .issues'
}
scratch_psql() {
  psql -X -w -Atq -v ON_ERROR_STOP=1 -v "issue=$issue_adopted" "$(pg_dsn "$1")"
}

subset_receipts() {
  scratch_psql dispatch <<'SQL'
begin read only;
select coalesce(json_agg(reservation order by created_at, receipt->>'operation'), '[]'::json)
from (
  select c.issue_key,
         (select min(r.created_at) from task_reservations r where r.operation = c.operation) as created_at,
         json_build_object('operation', c.operation, 'tree', c.tree,
           'session', c.session, 'block_ids', c.block_ids, 'generation', c.generation) as receipt
  from task_reservation_operations c
  where c.issue_key = :'issue'
) reservation;
commit;
SQL
}

takeover_records() {
  scratch_psql legion <<'SQL'
begin read only;
select coalesce(json_agg(takeover order by operation), '[]'::json)
from (
  select operation, issue, tree, session, state, acknowledged
  from take_ins
  where issue = :'issue' and kind = 'takeover'
) takeover;
commit;
SQL
}

capture() {
  local dir=$evidence/capture/$1 key sessions='{}' session_file
  mkdir -p "$dir"
  date -u +%FT%T.%6NZ >"$dir/at.txt"
  read_to "$dir/issues.json" project_issues
  read_to "$dir/state.json" daemon_state
  if [ "$1" = before ] && [ "$operation" != take-in ]; then
    mkdir -p "$dir/$issue_adopted"
    until_true 3600 "the open steps of $issue_adopted to have registered worker sessions" capture_open_steps "$dir"
  else
    read_to "$dir/claims.json" claims_list
  fi
  for key in "${filed[@]}"; do
    mkdir -p "$dir/$key"
    read_to "$dir/$key/issue.json" dispatch_get "issues/$key"
    read_to "$dir/$key/events.json" dispatch_events "$key"
    if [ "$1" != before ] || [ "$operation" = take-in ] || [ "$key" != "$issue_adopted" ]; then
      read_to "$dir/$key/steps.json" dispatch_steps "$key"
    fi
    if [ -f "$dir/$key/steps.json" ]; then
      read_to "$dir/$key/plan-blocks.json" document_blocks "$(<"$dir/$key/steps.json")"
    fi
    read_to "$dir/$key/results.json" dispatch_get "issues/$key/results"
    read_to "$dir/$key/checks.json" issue_checks_read "$key"
    read_to "$dir/$key/close.json" issue_close_read "$key"
    read_to "$dir/$key/workflow.json" dispatch_get_v2 "issues/$key/workflow"
    read_to "$dir/$key/attestations.json" dispatch_get "issues/$key/attestations"
    read_to "$dir/$key/role-holders.json" dispatch_get "issues/$key/role-holders"
    session_file="$dir/$key/architect-sessions.txt"
    read_to "$session_file" architect_sessions "$key"
    if [ -f "$session_file" ]; then
      sessions=$(jq -c --arg key "$key" --argjson list "$(jq -R . <"$session_file" | jq -s -c .)" \
        '. + {($key): $list}' <<<"$sessions")
      rm -f "$session_file"
    fi
  done
  printf '%s\n' "$sessions" >"$dir/architect-sessions.json"
  read_to "$dir/operations.json" operations
  [ "$operation" != subset ] || read_to "$dir/subset-receipts.json" subset_receipts
  if [ "$1" = end ]; then
    read_to "$dir/pulls.json" run_pulls
    [ "$operation" != takeover ] || read_to "$dir/takeover-records.json" takeover_records
  fi
  note "captured $1: $(find "$dir" -type f | wc -l) files; unread: $(grep -c . "$evidence/capture/read-errors.log" 2>/dev/null || echo 0) error lines so far"
}
write_run() {
  jq -n --arg operation "$operation" --arg project "$project" --arg repo "$repo" --arg enclosing "$issue_enclosing" \
    --arg adopted "$issue_adopted" --argjson filed "$(printf '%s\n' "${filed[@]}" | jq -R . | jq -s -c .)" \
    --argjson claimed "$(printf '%s\n' "$@" | jq -R 'select(. != "")' | jq -s -c .)" --arg daemon "$(daemon_actor)" \
    '{operation: $operation, project: $project, repo: $repo, enclosing: $enclosing, adopted: $adopted, filed: $filed,
      daemon_actor: $daemon} + (if $operation == "subset" then {claimed: $claimed} else {} end)' >"$evidence/capture/run.json"
}

receipt_in() {
  dispatch_events "$issue_adopted" | jq -e --arg kind "$1" 'any(.[]; .payload.taken_in.kind? == $kind)' >/dev/null || rest
}
capture_open_steps() {
  local dir=$1 steps="$1/$issue_adopted/steps.json"
  dispatch_steps "$issue_adopted" >"$steps" || { rest; return 1; }
  claims_list >"$dir/claims.json" || { rest; return 1; }
  jq -e --slurpfile claims "$dir/claims.json" '
    [.tasks[].steps[] | select(.kind == "step" and .started_at != null and .ended_at == null)] as $open
    | ($open | length > 0) and all($open[]; . as $step
        | any($claims[0].claims[]; .token == $step.agent and .issue == $step.issue
            and (.session | type == "string" and length > 0)))' "$steps" >/dev/null || rest
}
waiting_subset_task() {
  local selected
  selected=$(dispatch_steps "$1" | jq -er '
    [.tasks[] | select(.task == "rule-13" or .task == "readers")] as $defects
    | select(($defects | length) == 2)
    | [$defects[] | select(any(.steps[]; .kind == "step" and .role == "implementer"
        and .started_at != null and .ended_at == null))] as $running
    | select(($running | length) == 1)
    | $defects[]
    | select(.task != $running[0].task and (.steps | length) == 0)
    | select((.document.artifact_id | type) == "string" and (.document.version | type) == "number")
    | [.task, .document.artifact_id, .document.version] | @tsv') || { rest; return 1; }
  printf -v "$2" '%s' "$selected"
}
subset_receipt_in() {
  subset_receipts | jq -e --arg block "$1" --arg tree "$issue_enclosing" '
    length == 1 and (.[0].receipt | .tree == $tree and .block_ids == [$block])' >/dev/null || rest
}
await_subset_claim() {
  until_true 3600 "the subset receipt for $1 on $issue_adopted" subset_receipt_in "$1"
  capture transition
  : >"$work/subset-claimed"
}
await_takeover() {
  until_true 3600 "the takeover receipt on $issue_adopted" receipt_in takeover
  capture transition
}
# The taking architect's own release of its new child (a status write to todo) on its pane's credential, as Dispatch
# answered it. The issue route also carries title and parent writes, and Dispatch refuses a parent write with the same
# STATUS_WRITE_NOT_PERMITTED, so neither a request line nor its code names a status write:
# - permitted: the child's first todo event names an architect session as its actor. The answer keeps that session's
#   2xx lines on the child; the judge takes the release time from the event, which Dispatch commits before it answers.
# - refused: the child has no todo event, and an architect claim's transcript holds a tool call that names the child and
#   todo, whose result is Dispatch's refusal of a status write of the child ("<child> stays triage: ..."). The answer is
#   that claim session's 403 STATUS_WRITE_NOT_PERMITTED on the child, logged between the call and its result.
# - foreign: another actor moved the child to todo first.
take_in_release_answer() {
  local sessions events released actor claims session file answer
  sessions=$(architect_sessions "$issue_enclosing") || { rest; return 1; }
  events=$(dispatch_events "$issue_adopted") || { rest; return 1; }
  released=$(status_changes <<<"$events" | jq -c '[.[] | select(.status == "todo")] | first // empty') || { rest; return 1; }
  if [ -n "$released" ]; then
    actor=$(jq -r '.actor.id // empty' <<<"$released")
    if [ -z "$actor" ] || ! grep -qxF -- "$actor" <<<"$sessions"; then
      jq -cn --argjson release "$released" '{outcome: "foreign", release: $release}'
      return
    fi
    claims=$(jq -cn --arg session "$actor" '{session: $session, file: ""}')
  else
    claims=$(claims_list | jq -c --arg issue "$issue_enclosing" '.claims[]
      | select(.issue == $issue and .role == "architect" and (.session // "") != "" and (.sessionFile // "") != "")
      | {session, file: .sessionFile}') || { rest; return 1; }
  fi
  while IFS= read -r session; do
    [ -n "$session" ] || continue
    file=$(jq -r .file <<<"$session") session=$(jq -r .session <<<"$session")
    answer=$(bun -e '
      const [parser, log, issue, session, transcript] = process.argv.slice(-5);
      const { dispatchRequestLine, paneWriteCredential, requestNumber } = await import(parser);
      const millis = (time) => typeof time === "string" ? Date.parse(time.replace(/(\.\d{3})\d+/, "$1")) : NaN;
      const requests = [];
      for (const line of (await Bun.file(log).text()).split("\n")) {
        const request = dispatchRequestLine(line);
        if (request?.method !== "PATCH" || request.route !== "/api/v1/issues/{key}" ||
            request.path !== `/api/v1/issues/${issue}` || request.caller !== session ||
            !paneWriteCredential(request.credential)) continue;
        requests.push({ line, request, code: requestNumber(request.status), at: millis(request.time) });
      }
      if (transcript === "") {
        const lines = requests.filter(({ code }) => code !== undefined && code >= 200 && code < 300).map(({ line }) => line);
        if (lines.length === 0) process.exit(1);
        console.log(JSON.stringify({ outcome: "permitted", responses: lines }));
        process.exit(0);
      }
      const todo = /(^|[^A-Za-z_])todo([^A-Za-z_]|$)/;
      const calls = new Map();
      let found;
      for (const row of (await Bun.file(transcript).text()).split("\n")) {
        let message;
        try { message = JSON.parse(row)?.message; } catch { continue; }
        if (!message || !Array.isArray(message.content) || typeof message.timestamp !== "number") continue;
        if (message.role === "assistant") {
          for (const item of message.content) {
            const args = JSON.stringify(item?.arguments ?? null);
            if (item?.type === "toolCall" && typeof item.id === "string" && args.includes(issue) && todo.test(args))
              calls.set(item.id, { arguments: args, at: message.timestamp });
          }
        } else if (message.role === "toolResult" && calls.has(message.toolCallId)) {
          const text = message.content.filter((item) => item?.type === "text" && typeof item.text === "string")
            .map((item) => item.text).join("\n");
          const call = calls.get(message.toolCallId);
          const answered = requests.filter(({ code, request, at }) => code === 403 &&
            request.code === "STATUS_WRITE_NOT_PERMITTED" && call.at <= at && at <= message.timestamp);
          if (text.includes(`${issue} stays triage:`) && answered.length > 0)
            found = { outcome: "refused", responses: [answered.at(-1).line], call, refusal: { text, at: message.timestamp } };
        }
      }
      if (!found) process.exit(1);
      console.log(JSON.stringify(found));
    ' "$root/scripts/e2e/lib/dispatch-request-line.ts" "$evidence/logs/dispatch.log" "$issue_adopted" "$session" "$file") || continue
    jq -c --arg session "$session" --argjson release "${released:-null}" '{session: $session} + . + {release: $release}' <<<"$answer"
    return
  done <<<"$claims"
  rest
}
release_taken_in() {
  local outcome
  until_true 1800 "Dispatch to refuse or permit the managing architect's child release on its pane's credential" take_in_release_answer
  capture transition
  take_in_release_answer >"$evidence/capture/transition/child-release.json" ||
    fail "the architect's child release could not be captured"
  outcome=$(jq -r .outcome "$evidence/capture/transition/child-release.json")
  [ "$outcome" != foreign ] ||
    fail "$issue_adopted was moved to todo by $(jq -c .release.actor "$evidence/capture/transition/child-release.json"), no session of $issue_enclosing's architect, before Dispatch answered the architect's own release"
  bun "$root/scripts/e2e/workflow-production-judge.ts" --capture "$evidence/capture" --take-in-transition |
    keep child-release transition-judge.txt ||
    fail "the captured take-in transition did not show the architect's child release refused or permitted"
  if [ "$outcome" = permitted ]; then
    note "released by the architect: Dispatch permitted its child status write on its pane's credential"
    return
  fi
  person issue-update --issue "$issue_adopted" --status todo >/dev/null ||
    fail "the person could not release $issue_adopted"
  note "released by the person: Dispatch refused the architect's child status write on its pane's credential (STATUS_WRITE_NOT_PERMITTED)"
}
close_stop_checks() {
  if [ "$operation" = take-in ]; then
    printf '%s\n' '["third-reader-named"]'
  else
    printf '%s\n' '["rule-13-numbered", "third-reader-named"]'
  fi
}
close_stop_closed=
close_stop_reread=30
close_stop_confirms() {
  jq -se --arg repo "$repo" --arg branch "legion/$issue_adopted" --argjson entry "$1" '
    length == 1 and (.[0] | type == "object" and (.repository | type) == "string"
      and (.repository | ascii_downcase) == ($repo | ascii_downcase) and .number == $entry.number
      and .merged == true and (.merged_at | type) == "string" and .base == "main" and .base == $entry.base
      and (.head == $branch or ((.head | type) == "string" and (.head | startswith($branch + "."))))
      and .head_sha == $entry.head and .merge_commit_sha == $entry.merge)' >/dev/null
}
close_stop_merged() {
  local entry=$1 number dir=$work/close-stop-merges answer why
  number=$(jq -r .number <<<"$entry")
  if [ -s "$dir/$number.json" ] && close_stop_confirms "$entry" <"$dir/$number.json"; then
    printf '%s\n' "$(<"$dir/$number.json")"
    return
  fi
  mkdir -p "$dir"
  [ ! -e "$dir/$number.read" ] || (($(date +%s) - $(stat -c %Y "$dir/$number.read") >= close_stop_reread)) || return 1
  touch "$dir/$number.read"
  if answer=$(gh_bounded api "repos/$repo/pulls/$number" --jq '{repository: .base.repo.full_name, number, merged, merged_at, base: .base.ref, head: .head.ref, head_sha: .head.sha, merge_commit_sha}'); then
    if close_stop_confirms "$entry" <<<"$answer"; then
      printf '%s\n' "$answer" >"$dir/$number.part" && mv "$dir/$number.part" "$dir/$number.json" && printf '%s\n' "$answer"
      return
    fi
    why="GitHub's $repo#$number, ${answer:0:400}, is not Dispatch's merge $entry"
  else
    why="could not read $repo#$number: $(gh_said $?)"
  fi
  printf '%s %s\n' "$(date -u +%FT%TZ)" "$why" >>"$evidence/capture/close-stop-github.log"
  return 1
}
close_stop_unrecorded() {
  local dir=$work/close-stop-merges branch="legion/$issue_adopted" listed missing why
  mkdir -p "$dir"
  [ ! -e "$dir/list.wait" ] || (($(date +%s) - $(stat -c %Y "$dir/list.wait") >= close_stop_reread)) || return 1
  if listed=$(gh_bounded api "repos/$repo/pulls?state=closed&base=main&sort=updated&direction=desc&per_page=100" --jq '[.[] | {number, head: .head.ref, merged_at}]'); then
    if missing=$(jq -ce --arg branch "$branch" --argjson recorded "$1" '
      select(type == "array" and all(.[]; type == "object" and (.number | type) == "number"))
      | [.[] | select(.merged_at != null and (.head | type) == "string"
          and (.head == $branch or (.head | startswith($branch + "."))))
        | .number | select(IN($recorded[].number) | not)]' <<<"$listed"); then
      if [ "$missing" = '[]' ]; then
        rm -f "$dir/list.wait"
        return 0
      fi
      why="GitHub merged $repo pull request(s) $missing from $branch into main, and Dispatch's workflow read does not record them"
    else
      why="GitHub's list of $repo's closed pull requests into main is no list of pull requests: ${listed:0:400}"
    fi
  else
    why="could not list $repo's closed pull requests into main: $(gh_said $?)"
  fi
  touch "$dir/list.wait"
  printf '%s %s\n' "$(date -u +%FT%TZ)" "$why" >>"$evidence/capture/close-stop-github.log"
  return 1
}
close_read_unavailable() {
  local close checks workflow recorded entry merged github='[]'
  close=$(issue_close_read "$issue_adopted") || { rest; return; }
  if jq -e '.state == "closed"' <<<"$close" >/dev/null; then
    close_stop_closed=$close
    return 0
  fi
  checks=$(issue_checks_read "$issue_adopted") || { rest; return; }
  jq -e --arg issue "$issue_adopted" --argjson ids "$(close_stop_checks)" --argjson checks "$checks" '
    ((first(.blockers[] | select(.rule == "CLOSE_CHECK_PENDING")) // {keys: []}) | .keys) as $pending
    | .state == "open"
      and all($ids[]; . as $id
        | IN($pending[]; $id)
          and any($checks.items[]; .block_id == $id and .issue_key == $issue
            and .compared_nothing == "no_github_reader" and .pass_stands.answer == "unknown"))' <<<"$close" >/dev/null || { rest; return; }
  workflow=$(dispatch_get_v2 "issues/$issue_adopted/workflow") || { rest; return; }
  recorded=$(jq -c --arg repo "$repo" '[.pull_requests[]? | select(.state == "merged" and (.merge // "") != "")]
    | select(length > 0 and all(.[]; (.repository | type) == "string" and (.repository | ascii_downcase) == ($repo | ascii_downcase)
      and (.number | type) == "number" and .number >= 1 and (.number | floor) == .number))' <<<"$workflow") &&
    [ -n "$recorded" ] || { rest; return; }
  while IFS= read -r entry; do
    merged=$(close_stop_merged "$entry") || { rest; return; }
    github=$(jq -c --argjson merged "$merged" '. + [$merged]' <<<"$github")
  done < <(jq -c '.[]' <<<"$recorded")
  jq -e --arg issue "$issue_adopted" --argjson ids "$(close_stop_checks)" --argjson github "$github" '
    . as $checks
    | ([$github[].merged_at] | max) as $at
    | ([$github[] | select(.merged_at == $at) | .head_sha] | unique) as $newest
    | ($newest | length) == 1
      and all($ids[]; . as $id
        | any($checks.items[]; .block_id == $id and .issue_key == $issue
          and any(.results[]?; .issue_key == $issue and .role == "tester" and .verdict == "pass" and .commit_sha == $newest[0])))' <<<"$checks" >/dev/null || { rest; return; }
  close_stop_unrecorded "$recorded" || rest
}
close_stop_timed_out() { capture timeout || true; }
await_close_stop() {
  timeout_hook=close_stop_timed_out
  until_true 7200 "$issue_adopted to reach merge verification, a tester pass of each of $(close_stop_checks | jq -r 'join(", ")') at the head of the newest merge Dispatch records, and Dispatch's close read to hold each pending, compared with nothing for no_github_reader" close_read_unavailable
  timeout_hook=
  [ -z "$close_stop_closed" ] ||
    fail "Dispatch's close read of $issue_adopted answers closed, and with no GitHub reader the run expects it open: $(jq -c . <<<"$close_stop_closed")"
  note "stop: Dispatch's close read of $issue_adopted holds $(close_stop_checks | jq -r 'join(", ")') pending, each with a tester pass at the head of the newest merge Dispatch records and compared with nothing (no_github_reader); staging verifies the recorded merge and the issue close"
}
judged() {
  local control want out status
  for control in missing-claim new-attempt unrelated-pass; do
    case "$control:$operation" in
    missing-claim:*) want='operation-receipt' ;;
    new-attempt:take-in) want='executes-once' ;;
    new-attempt:takeover) want='attempts-retained' ;;
    new-attempt:subset) want='who-ran-it' ;;
    unrelated-pass:*) want='no-github-reader' ;;
    esac
    status=0
    out=$(bun "$root/scripts/e2e/workflow-production-judge.ts" --capture "$evidence/capture" --rehearsal --control "$control" 2>&1 | keep judge "control-$control.txt") || status=$?
    if [ "$status" != 1 ] || ! grep -q "^FAIL $want:" <<<"$out"; then
      fail "the $control control did not fail at $want (exit $status): $(tail -n 1 <<<"$out")"
    fi
    note "control $control failed at $want, as it must"
  done
  out=$(bun "$root/scripts/e2e/workflow-production-judge.ts" --capture "$evidence/capture" --rehearsal 2>&1 | keep judge judge.txt) ||
    fail "the judge: $(grep '^FAIL ' <<<"$out" | tr '\n' ' ')"
  note "the judge: $(tail -n 1 <<<"$out")"
}

tested_plan() {
  local task=$1 work=$2 accepted=${3:-} ref="dispatch://<this issue's key>/artifact/plan-md#b-"
  {
    printf ':::plan_task{#%s role="implementer"}\n%s\n:::\n\n' "$task" "$work"
    printf ':::plan_task{#%s-test role="tester" needs="%s%s" attests="%s%s"}\n%s\n:::\n' "$task" "$ref" "$task" "$ref" "$task" \
      "Test the work of $task: run each check of this issue's Verification document at the head of that work, and record each result with \`dispatch result\`. Pass when every check passes."
    [ -z "$accepted" ] || printf '\n:::plan_task{#%s-accept role="acceptance" agent="owner" needs="%s%s-test"}\n%s\n:::\n' "$task" "$ref" "$task" \
      "Accept the work of $task once its test passed."
  } | plan_fence
}
readers_plan() {
  tested_plan readers "Make the change of the requirement in its one file, commit it on this task's branch, push the branch, and open its pull request to \`main\`."
}
rule_13_plan() {
  tested_plan rule-13 "Make the change of the first requirement in its three files, commit it on this task's branch, push the branch, and open its pull request to \`main\`." accepted
}
maintenance_plan() {
  tested_plan maintenance-off "Make the change of the first requirement in the script and its test, commit it on this task's branch, push the branch, and open its pull request to \`main\`." accepted
}
defects_plan() {
  local agent=${1:+ agent=\"$1\"} ref="dispatch://<this issue's key>/artifact/plan-md#b-"
  plan_fence <<EOF
:::plan_task{#rule-13 role="implementer"$agent merges="false"}
Make the change of the first requirement in its three files, commit it on this task's branch, and push the branch.
:::

:::plan_task{#readers role="implementer"$agent merges="false"}
Make the change of the second requirement in its one file, commit it on this task's branch, and push the branch.
:::

:::plan_task{#checks role="joiner" merges="true" needs="${ref}rule-13 ${ref}readers"}
Join the work of rule-13 and readers on this task's branch, push the branch, and open its pull request to \`main\`.
:::

:::plan_task{#checks-test role="tester" needs="${ref}checks" attests="${ref}rule-13 ${ref}readers ${ref}checks"}
Test the work of rule-13 and readers together, at the head of the branch that joins both: run each check of this issue's Verification document there, and record each result with \`dispatch result\`. Pass when every check passes.
:::

:::plan_task{#checks-accept role="acceptance" agent="owner" needs="${ref}checks-test"}
Accept the joined work of rule-13 and readers once its test passed.
:::
EOF
}
defects_summary="A reader who follows a rule number of check-ci-images.sh lands on the rule it names, and the CI note on change-base repositories lists every test that reads one."
maintenance_summary="cache-superseded.sh keeps its exit code when git's automatic maintenance races its cleanup."

take_in_operation() {
  begin issues
  file_issue issue_adopted "Name the third reader of a change-base repository in the CI notes" \
    "$(spec "A CI note lists every test that reads a change-base repository." "$(readers_work)" "$(readers_plan)")" \
    "$(verification "$(readers_check)")"
  file_issue issue_enclosing "Number the tar-stage rule of check-ci-images.sh 13" \
    "$(spec "A reader who follows a rule number of check-ci-images.sh lands on the rule it names." \
      "$(rule_13_work)"$'\n'"- Issue $issue_adopted holds this work's other defect. It is unplanned and nobody runs it. Take it into this issue's tree as a child (legion \`take_in\`, issue \`$issue_adopted\`, parent \`<this issue's key>\`), give it the plan its spec gives, and start it." \
      "$(rule_13_plan)")" \
    "$(verification "$(rule_13_check)")"
  write_run
  note "the adopted issue $issue_adopted stands in triage with no parent and no label; the enclosing issue is $issue_enclosing"
  pass
  begin before
  capture before
  start_issue "$issue_enclosing"
  note "the person moved $issue_enclosing to todo and labelled it legion"
  pass
  scenario taken-in -- until_true 3600 "the take-in receipt on $issue_adopted" receipt_in take_in
  scenario child-release taken-in -- release_taken_in
  scenario no-github-reader child-release -- await_close_stop
}

takeover_operation() {
  begin issues
  file_issue issue_adopted "Fix INFRA-8905's defects 395 and 328 in check-ci-images.sh and its CI notes" \
    "$(spec "$defects_summary" \
      "$(rule_13_work)"$'\n'"$(readers_work)"$'\n'"- The person decided that another tree takes over this issue with its work. When that tree's architect sends you the terms of its takeover, acknowledge it with the legion tool's \`acknowledge_takeover\`, copying those terms." \
      "$(defects_plan)")" \
    "$(verification "$(rule_13_check)" "$(readers_check)")"
  write_run
  start_issue "$issue_adopted"
  note "$issue_adopted, the work to be taken over, is in todo with the legion label"
  pass
  begin before
  capture before
  pass
  begin enclosing
  file_issue issue_enclosing "Keep cache-superseded.sh's exit code when git maintenance races its cleanup" \
    "$(spec "$maintenance_summary" \
      "$(maintenance_work)"$'\n'"- The person decided that this issue's tree takes over issue $issue_adopted, with its plan, its branches and the work running on it, as a child of this issue. Take it over with the legion tool's \`take_in\` (issue \`$issue_adopted\`, parent \`<this issue's key>\`), and manage it to done." \
      "$(maintenance_plan)")" \
    "$(verification "$(maintenance_check)")"
  write_run
  start_issue "$issue_enclosing"
  pass
  scenario taken-over -- await_takeover
  scenario no-github-reader taken-over -- await_close_stop
}

subset_operation() {
  local selected_task task artifact version block
  begin issues
  file_issue issue_enclosing "Keep cache-superseded.sh's exit code when git maintenance races its cleanup" \
    "$(spec "$maintenance_summary" \
      "$(maintenance_work)"$'\n'"- When the person tells you a task of a child of this issue is ready and waits for its agent, claim that one task with the legion tool's \`claim_tasks\` and run it with this tree's agents; the child's own architect manages the rest of the child." \
      "$(maintenance_plan)")" \
    "$(verification "$(maintenance_check)")"
  file_issue issue_adopted "Fix INFRA-8905's defects 395 and 328 in check-ci-images.sh and its CI notes" \
    "$(spec "$defects_summary" "$(rule_13_work)"$'\n'"$(readers_work)" "$(defects_plan k)")" \
    "$(verification "$(rule_13_check)" "$(readers_check)")"
  start_issue "$issue_enclosing"
  start_issue "$issue_adopted"
  note "$issue_enclosing and $issue_adopted are roots in todo with the legion label"
  pass
  begin before
  until_true 3600 "one defect task of $issue_adopted to wait for its shared implementer" waiting_subset_task "$issue_adopted" selected_task
  IFS=$'\t' read -r task artifact version <<<"$selected_task"
  block=$(dispatch_get "artifacts/$artifact/versions/$version?blocks=true&task-identities=true" |
    jq -er --arg task "$task" '.blocks[] | select(.type == "plan_task" and .id == $task) | .block_id | strings | select(length > 0)') ||
    fail "Dispatch did not give the original plan block for $issue_adopted/$task"
  write_run "$task"
  person issue-update --issue "$issue_adopted" --parent "$issue_enclosing" >/dev/null ||
    fail "the person could not move $issue_adopted under $issue_enclosing"
  note "the person moved $issue_adopted, running, under $issue_enclosing"
  capture before
  tell_architect "$issue_enclosing" "Task $task of $issue_adopted, a child of your issue, is ready and waits for its agent. Claim it now with the legion tool's claim_tasks (issue $issue_adopted, tasks [$task])."
  pass
  scenario claimed -- await_subset_claim "$block"
  scenario no-github-reader claimed -- await_close_stop
}

composed_controls() {
  printf '%s\t%s\n' \
    identity 'copied work and unverified close were refused' \
    exclusive-ownership 'queued admission gave an independent reservation while take-in held it' \
    plan-before-start 'started an independent default pipeline before its owner selected a plan' \
    silent-holder 'silent-holder ownership: take_in gave' \
    live-manager 'live-manager ownership: take_in gave' \
    fresh-adoption 'handover preservation: saved position, branch, attempt or verdict changed' \
    management-fence "handover management fence: the old manager's late register_plan was not refused" \
    skip-acknowledgement 'handover acknowledgement: a live manager without acknowledgement did not prevent reservation' \
    forget-skipped "handover fresh architect: the taken issue's next architect start resumed the old session" \
    issue-wide 'subset scope: the source manager or its other worker lost control' \
    both-schedulers 'subset single execution: b ran on more than one agent or twice' \
    stale-completion 'subset completion: a completion without the current task claim was accepted' \
    parent-approval "subset approval: a pending-approval source task started on the parent's approval" \
    access-bypass 'subset access: an unauthorized contributor started the task'
}
controls_mode() {
  local control assertion controls status control_evidence receipt log tool row checked_host
  local -a rows
  begin prerequisites
  [ -d "$release" ] || fail "$release_variable names $release, which is no directory"
  release=$(cd "$release" && pwd -P)
  [[ "$evidence" = /* ]] || evidence="$PWD/$evidence"
  git -C "$release" rev-parse --verify HEAD >/dev/null 2>&1 || fail "$release_variable names $release, which is no git checkout"
  [ -z "$(git -C "$release" status --porcelain --untracked-files=no)" ] || fail "the release tree $release has changes to its tracked files"
  for tool in go bun git jj jq tar awk python3 psql; do command -v "$tool" >/dev/null || fail "$tool is required"; done
  (cd "$release" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/logs/control-install.log" 2>&1 ||
    fail "bun install in the release tree failed; see $evidence/logs/control-install.log"
  controls=$(composed_controls) && [[ -n "$controls" ]] || fail "the required composed-workflows control list is empty"
  mapfile -t rows <<<"$controls"
  note "the release under test: $release at $(git -C "$release" rev-parse HEAD); required controls: $(cut -f1 <<<"$controls" | tr '\n' ' ')"
  note "the identity control reads the capture that WORKFLOW_PRODUCTION_IDENTITY_CAPTURE names"
  pass
  begin postgres
  [ -n "${LEGION_TEST_PG_DSN:-}" ] ||
    fail "LEGION_TEST_PG_DSN is unset, so there is no PostgreSQL to run the controls against: set it to an isolated loopback server whose role can create and drop databases. A process of a Legion role drops the variable (drop_role_environment), so run the controls in a build Job"
  require_loopback_env checked_host LEGION_TEST_PG_DSN 'the controls create and drop their own databases' ||
    fail "$checked_host"
  pass
  for row in "${rows[@]}"; do
    IFS=$'\t' read -r control assertion <<<"$row"
    begin "control-$control"
    control_evidence="$evidence/checks/control-$control"
    receipt="$control_evidence/control.json"
    log="$evidence/logs/control-$control.log"
    status=0
    if [ "$control" = identity ]; then
      mkdir -p "$control_evidence"
      bun "$root/scripts/e2e/workflow-production-judge.ts" --identity-control \
        --capture "${WORKFLOW_PRODUCTION_IDENTITY_CAPTURE:-}" >"$receipt" 2>"$log" || status=$?
    else
      (cd "$release" && unset GOWORK && bash scripts/e2e/composed-workflows.sh --control "$control" \
        --evidence-dir "$control_evidence") >"$log" 2>&1 || status=$?
    fi
    outcome[control-$control]=fail
    if ((status != 0)); then
      printf 'FAIL %s: exit %s; see %s\n' "$check" "$status" "$log" >&2
    elif [[ ! -f "$receipt" ]] || ! jq -es --arg control "$control" --arg assertion "$assertion" '
      length == 1 and (.[0] | type == "object" and
        .control == $control and .assertion == $assertion and .complete == true and
        (if $control == "identity" then
          (.mutations | type == "object" and keys == ["copied-work", "unverified-close"]
            and all(.[]; type == "string" and length > 0))
         else
          (.failing_status | type == "number" and isfinite and . > 0 and . == floor)
         end))' "$receipt" >/dev/null; then
      printf 'FAIL %s: missing or invalid receipt %s; see %s\n' "$check" "$receipt" "$log" >&2
    else
      outcome[control-$control]=ok
      pass
    fi
  done
  proof_verdict
}

if [ "$operation" = controls ]; then
  controls_mode
  exit 0
fi

cases_dir="cases/$project"
proof_prerequisites
begin cases
seed_case
pass
proof_rig
mint_person_token
note "identity control: runs on staging (t-tree-close)"
case "$operation" in
take-in) take_in_operation ;;
takeover) takeover_operation ;;
subset) subset_operation ;;
esac
scenario end no-github-reader -- capture end
scenario judged end -- judged
scenario every-launch-endpoint-checked -- every_launch_endpoint_checked
proof_verdict
