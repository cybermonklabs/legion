#!/usr/bin/env bash
# The live proof that work is taken into a running workflow end to end, with real agents on one
# node (INFRA-3570's check v-workflow-production): a real Go daemon built from the release under
# test, on tmux, with a scratch Dispatch, the listener, real Oh My Pi agents on a model route, the
# release's own `dispatch` CLI for every write of the person's, and the real smoke repository. Each
# run is one of three operations, on a deployment of its own:
#   - take-in: the architect of a running issue takes in an unplanned, unclaimed issue the person
#     filed in triage, plans it and starts it. The issue runs and merges on its original key.
#   - takeover: the architect of a running issue takes over another tree's planned, running issue,
#     with that issue's architect's acknowledged handover; the work keeps its generation, plan,
#     attempts and worker sessions through the merge under the new manager.
#   - subset: the architect of a running issue claims one ready task of its child, whose own
#     architect and plan run its other tasks; the claimed task runs on the claim's agents, on the
#     child's key, while the source keeps running its own unclaimed work.
# The work of each run is real required work taken from existing cases, copied with the files it
# changes at the commit before its fix: INFRA-8905's defects 395 and 328 (cybermonklabs/legion#11590)
# and INFRA-3149's cache-superseded defect (#10972). The person seeds that copy under
# cases/<project>/ of the smoke repository before it files the run's issues.
# The run captures Dispatch's, the daemon's and GitHub's records before the operation, at its
# receipt, and at the repository_unreadable wait for verification of the recorded merge. The judge
# covers that prefix. Staging's t-tree-close checks issue close and runs the identity control.
# --controls runs the driver's two identity mutations and the required unplanned-takeover,
# handover and subset controls in the release's composed-workflows command.
#
# Run it as `LEGION_E2E_MODEL_ROUTE=<gateway|key-file> … bash scripts/e2e/workflow-production.sh
# --operation <take-in|takeover|subset>` from the operator's own Oh My Pi session on a devbox, as
# multi-task-release.sh runs: the model route, the GitHub routes, the proof human and the scratch
# deployment are lib/tmux-proof.sh's and lib/tmux-deployment.sh's. WORKFLOW_PRODUCTION_RELEASE_TREE
# names the release under test, a clean git checkout (this checkout when unset), and
# WORKFLOW_PRODUCTION_EVIDENCE_DIR (optional) the evidence directory, kept and printed.
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

role_issue=${LEGION_ISSUE:-}
# shellcheck source-path=SCRIPTDIR source=lib/tmux-deployment.sh
. "$(dirname "$0")/lib/tmux-deployment.sh"
drop_role_environment
# Scratch Dispatch must not inherit an App that can act outside the test repository.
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
pg_container="legion-e2ewp-pg-$$"
nats_container="legion-e2ewp-nats-$$"
proof_name="workflow production $operation"
[ "$operation" = controls ] || proof_name+=" rehearsal"
release_variable=WORKFLOW_PRODUCTION_RELEASE_TREE
# The run's issues: the enclosing issue, whose architect takes the work in, the adopted issue,
# whose work it takes, and every issue the person filed, in order.
issue_enclosing=
issue_adopted=
filed=()
# shellcheck source-path=SCRIPTDIR source=lib/tmux-proof.sh
. "$root/scripts/e2e/lib/tmux-proof.sh"

# ---- the existing cases --------------------------------------------------------------------------
# Each file a run's work changes, at the commit before the fix of its case, as `COMMIT:PATH`.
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

# Check the current ref and the open pull request even if a create request lost its reply. An open
# pull request on the same ref that we cannot attribute to this seed also keeps the branch intact.
cleanup_scenario() {
  [ -n "$seed_ref" ] && [ -n "$proof_human" ] || return 0
  local branch=${seed_ref#refs/heads/} head pull
  head=$(timeout 60 gh api --paginate "repos/$repo/git/matching-refs/${seed_ref#refs/}" |
    jq -ers --arg ref "$seed_ref" 'add | map(select(.ref == $ref)) | first
      | if . == null then "" else .object.sha // error("missing ref SHA") end') || {
    note "could not read $repo $seed_ref; left the seed resources alone"
    return 1
  }
  if [ -n "$head" ] && [ "$head" != "$seed_commit" ]; then
    note "$repo $seed_ref points to $head, not this run's $seed_commit; left the seed resources alone"
    return 1
  fi
  pull=$(timeout 60 gh api --paginate -X GET "repos/$repo/pulls" -f state=open -f head="${repo%%/*}:$branch" |
    jq -ers --arg repo "$repo" --arg branch "$branch" --arg sha "$seed_commit" --arg author "$proof_human" --arg pull "$seed_pull" '
      add | map(select(.head.repo.full_name == $repo and .head.ref == $branch))
      | if length == 0 then ""
        elif length == 1 and (.[0] | .state == "open" and .merged_at == null
          and .head.sha == $sha and .base.ref == "main" and .user.login == $author
          and (.number | type) == "number" and ($pull == "" or (.number | tostring) == $pull))
        then .[0].number else error("open pull request does not match this seed") end') || {
    note "could not verify the open pull request for $repo $seed_ref; left the seed resources alone"
    return 1
  }
  if [ -n "$pull" ]; then
    seed_pull=$pull
    timeout 60 gh api -X PATCH "repos/$repo/pulls/$seed_pull" -f state=closed >/dev/null || {
      note "could not close $repo pull request #$seed_pull; kept $seed_ref"
      return 1
    }
    note "closed $repo seed pull request #$seed_pull at $seed_commit"
  fi
  if [ -n "$head" ]; then
    timeout 60 gh api -X DELETE "repos/$repo/git/refs/${seed_ref#refs/}" >/dev/null || {
      note "could not delete $repo $seed_ref at $seed_commit"
      return 1
    }
    note "deleted $repo $seed_ref at $seed_commit"
  fi
  seed_ref=
}

# seed_case commits every case file under cases/<project>/ of the smoke repository's main, as the
# proof human, through a pull request of a branch of the run's own (wp-seed/<project>) that it
# merges once main's required check passes and then deletes. The branch is no `legion/<project>-…`
# branch, so the run's relay never posts it to the daemon. The files stay on main, under a
# directory no later run reads.
seed_case() {
  local entry commit path source mode blob base base_tree tree branch=wp-seed/$project tree_entries='[]' deadline state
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
    blob=$(git -C "$root" show "$commit:$source" | base64 -w0 | jq -Rs '{content: ., encoding: "base64"}' |
      timeout 120 gh api -X POST "repos/$repo/git/blobs" --input - --jq .sha) || fail "GitHub took no blob of $source"
    tree_entries=$(jq -c --arg path "$cases_dir/$path" --arg mode "$mode" --arg sha "$blob" '. + [{path: $path, mode: $mode, type: "blob", sha: $sha}]' <<<"$tree_entries")
  done
  base=$(timeout 60 gh api "repos/$repo/git/ref/heads/main" --jq .object.sha) || fail "GitHub answered no head of $repo's main"
  base_tree=$(timeout 60 gh api "repos/$repo/git/commits/$base" --jq .tree.sha) || fail "GitHub answered no tree of $base"
  tree=$(jq -cn --arg base "$base_tree" --argjson entries "$tree_entries" '{base_tree: $base, tree: $entries}' |
    timeout 120 gh api -X POST "repos/$repo/git/trees" --input - --jq .sha) || fail "GitHub took no tree of the case files"
  # The private work directory's suffix makes the commit distinct even if two runs chose the same
  # project in the same second. Arm cleanup before the first write that can leave a branch.
  seed_commit=$(jq -cn --arg tree "$tree" --arg base "$base" \
    --arg message "Seed the existing cases of workflow production run $project (${work##*.})" \
    '{message: $message, tree: $tree, parents: [$base]}' | timeout 60 gh api -X POST "repos/$repo/git/commits" --input - --jq .sha) ||
    fail "GitHub took no commit of the case files"
  [[ $seed_commit =~ ^[0-9a-f]{40}$ ]] || fail "GitHub did not name the case files' commit"
  seed_ref="refs/heads/$branch"
  note "the case files are at $seed_commit, under $cases_dir/, for $repo $seed_ref"
  timeout 60 gh api -X POST "repos/$repo/git/refs" -f ref="$seed_ref" -f sha="$seed_commit" >/dev/null ||
    fail "GitHub made no branch $branch"
  seed_pull=$(timeout 60 gh api -X POST "repos/$repo/pulls" -f head="$branch" -f base=main \
    -f title="Seed workflow production run $project" -f body="The files of the existing cases the run's issues change." --jq '.number | numbers') ||
    fail "GitHub opened no pull request of $branch"
  [[ $seed_pull =~ ^[1-9][0-9]*$ ]] || fail "GitHub did not name the pull request of $branch"
  note "the case files are pull request #$seed_pull of $repo at $seed_commit, under $cases_dir/"
  deadline=$((SECONDS + 900))
  while :; do
    state=$(timeout 60 gh api "repos/$repo/commits/$seed_commit/check-runs" --jq '[.check_runs[] | select(.name == "gate")] | first | (.conclusion // .status // "none")' 2>/dev/null) || state=unread
    [ "$state" != success ] || break
    if [ "$state" = failure ] || ((SECONDS > deadline)); then
      fail "main's required check gate is $state on the case files' pull request #$seed_pull"
    fi
    sleep 10
  done
  timeout 120 gh api -X PUT "repos/$repo/pulls/$seed_pull/merge" -f merge_method=squash -f sha="$seed_commit" >/dev/null ||
    fail "GitHub did not merge the case files' pull request #$seed_pull"
  cleanup_scenario || true
  note "the case files merged into $repo's main"
}

# ---- the person -----------------------------------------------------------------------------------
# person ARGS… runs the release's own `dispatch` CLI as the person, on a person token Dispatch
# minted for the run (POST /api/v1/me/agent-tokens), so every write of the person's goes through
# the real client and the real routes. The token reaches the CLI through its environment, never its
# command line.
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
# file_issue VAR TITLE SPEC VERIFICATION [PARENT] files an issue as the person, with SPEC as its
# primary document and VERIFICATION as its Verification document, sets VAR to its key and records it
# in filed and issues.txt. It stands in triage with no label. It runs in the run's own shell, never
# a command substitution, so the run's list of filed issues keeps it.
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
# start_issue KEY moves a root to todo and then labels it legion, the status before the label.
start_issue() {
  person issue-update --issue "$1" --status todo >/dev/null || fail "the person could not move $1 to todo"
  person issue-update --issue "$1" --labels-add legion >/dev/null || fail "the person could not label $1 legion"
}
# tell_architect ISSUE TEXT sends ISSUE's live architect the person's message, in its own session.
tell_architect() {
  local session response
  architect_ready "$1"
  session=$(architect_session "$1") || fail "the daemon names no architect session of $1"
  response=$(person send-to-agent --session "$session" --delivery aside --body-file - <<<"$2" 2>&1) ||
    fail "the person's message to $1's architect was refused: $response"
  note "the person told $1's architect ($session): ${2:0:200}"
}

# ---- the deployment's instructions ------------------------------------------------------------------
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
  It adds, drops or changes no task, step or attribute.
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

# plan_fence prints a fenced block of the plan_task blocks on stdin, as each spec gives its plan.
plan_fence() { printf '```text\n'; cat; printf '```\n'; }

# The work of each existing case, as its spec states it and its Verification document checks it, each
# text with @CASES@ for the run's copy of the case files (cases_text). rule_13_work is INFRA-8905's
# defect 395, readers_work its defect 328, and maintenance_work INFRA-3149's cache-superseded
# defect. Each check's command takes only single quotes, which a check block's run attribute holds.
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
# verification BLOCK… prints a Verification document of the check blocks given.
verification() {
  printf '%s\n\n' "# Verification"
  printf '%s\n\n' "$@"
}

spec() {
  local summary=$1 requirements=$2 plan=$3
  printf '## Summary\n\n%s\n\n## Requirements\n\n%s\n\n## Plan\n\n%s' "$summary" "$requirements" "$plan"
}

# ---- the captures ----------------------------------------------------------------------------------
# read_to FILE CMD… writes what CMD prints to FILE, and leaves no FILE where CMD fails: an absent file
# is evidence the judge names as unread, never as empty.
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
# operations prints every legion tool call of take_in, acknowledge_takeover or claim_tasks in the
# run's Oh My Pi sessions, each with the session that made it and the text of its result.
operations() {
  local file session
  {
    for file in "$profile_agent"/sessions/*/*.jsonl "$profile_agent"/sessions/*.jsonl; do
      [ -f "$file" ] || continue
      session=$(jq -R -r 'fromjson? | select(.type == "session") | .id // empty' "$file" | head -n1)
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
# run_pulls prints the run's pull requests on the smoke repository, as the judge reads them.
run_pulls() {
  local numbers number
  numbers=$(timeout 60 gh api --paginate "repos/$repo/pulls?state=all&per_page=100" --jq ".[] | select(.head.ref | startswith(\"legion/$project-\")) | .number") || return 1
  for number in $numbers; do
    jq -c --argjson commits "$(timeout 60 gh api --paginate "repos/$repo/pulls/$number/commits?per_page=100" --jq '.[].sha' | jq -R . | jq -s -c .)" \
      '. + {commits: $commits}' <<<"$(pull "$number")"
  done | jq -s -c .
}
project_issues() {
  dispatch_get "issues?project=$project&limit=200" |
    jq -e 'select((.issues | type) == "array" and .total == (.issues | length)) | .issues'
}
scratch_psql() {
  local -a args=(-X -w -Atq -v ON_ERROR_STOP=1 -v "issue=$issue_adopted")
  if command -v docker >/dev/null; then
    docker exec -i "$pg_container" psql "${args[@]}" -U legion -d "$1"
  else
    psql "${args[@]}" "$pg_url/$1?sslmode=disable"
  fi
}

# A subset reserves tasks without updating the issue or emitting an issue.updated event.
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

# Dispatch records the worker's claim token, not the operation-bearing key on its plan step.
# Read the binding from the daemon's own scratch store; neither this read nor the judge changes it.
subset_agent_bindings() {
  scratch_psql legion <<'SQL'
begin read only;
select coalesce(json_agg(binding order by task, step), '[]'::json)
from (
  select c.operation, c.issue, c.tree, c.generation, t.block_id as block, s.task,
         s.position as step, s.role, s.agent, s.agent_key
  from task_claims c
  join plan_tasks t on t.issue = c.issue and t.generation = c.generation
    and t.block_id = any(c.block_ids)
  join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task
  where c.issue = :'issue' and c.state = 'taken'
) binding;
commit;
SQL
}

# The daemon keeps which sessions acknowledged a takeover after it settles the operation.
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

# capture LABEL keeps, under capture/LABEL, every record the judge reads, as each source answers now.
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
    read_to "$dir/$key/results.json" dispatch_get "issues/$key/results"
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
    [ "$operation" != subset ] || read_to "$dir/subset-agent-bindings.json" subset_agent_bindings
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

# ---- the waits ---------------------------------------------------------------------------------------
# Each predicate reads once and rests 5 s when it does not hold (rest, lib/tmux-proof.sh).
receipt_in() {
  dispatch_events "$issue_adopted" | jq -e --arg kind "$1" 'any(.[]; .payload.taken_in.kind? == $kind)' >/dev/null || rest
}
# Read steps first, then claims: an open Dispatch record can precede its worker's registration.
# Keep the exact pair that passed this check rather than re-reading either side.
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
# waiting_subset_task ISSUE VAR sets VAR to the unstarted defect task and its selected
# plan version while its shared implementer runs the other defect task. Both orders are legal.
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
# Dispatch logs the architect's direct PATCH separately from the daemon's release_children call.
take_in_release_refusal() {
  local sessions session response
  sessions=$(architect_sessions "$issue_enclosing") || { rest; return 1; }
  while IFS= read -r session; do
    [ -n "$session" ] || continue
    response=$(grep -F "method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/$issue_adopted " "$evidence/logs/dispatch.log" |
      grep -F "caller=$session " | grep -F 'status=403 ' | grep -F 'credential=shared-token') || continue
    jq -cn --arg session "$session" --arg response "${response%%$'\n'*}" '{session: $session, response: $response}'
    return
  done <<<"$sessions"
  rest
}
release_taken_in() {
  until_true 1800 "Dispatch to refuse the managing architect's shared-token child release" take_in_release_refusal
  capture transition
  take_in_release_refusal >"$evidence/capture/transition/child-release-refusal.json" ||
    fail "the architect's shared-token refusal could not be captured"
  bun "$root/scripts/e2e/workflow-production-judge.ts" --capture "$evidence/capture" --take-in-transition |
    keep child-release transition-judge.txt ||
    fail "the captured take-in transition did not permit the person's release"
  person issue-update --issue "$issue_adopted" --status todo >/dev/null ||
    fail "the person could not release $issue_adopted"
  note "released by the person: the architect's own release under tmux waits for the per-pane identity PR"
}
close_read_unavailable() {
  record "$issue_adopted" | jq -e '
    .phase == "verifying" and (.closeWait.unread.cause // "" | contains("repository_unreadable"))' >/dev/null || rest
}
await_close_stop() {
  until_true 7200 "$issue_adopted to reach merge verification without a Dispatch App" close_read_unavailable
  note "stop: repository_unreadable; staging verifies the recorded merge and the issue close"
}
# Each control must fail at its named check before the unmodified rehearsal capture can pass.
judged() {
  local control want out status
  for control in missing-claim new-attempt unrelated-pass; do
    case "$control:$operation" in
    missing-claim:*) want='operation-receipt' ;;
    new-attempt:take-in) want='executes-once' ;;
    new-attempt:takeover) want='attempts-retained' ;;
    new-attempt:subset) want='who-ran-it' ;;
    unrelated-pass:*) want='repository-unreadable' ;;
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

# ---- the operations ---------------------------------------------------------------------------------
# The plans the specs give, each a fenced block of plan_task blocks. defects_plan IMPLEMENTER gives
# INFRA-8905's two defects a task each, whose implementer step is IMPLEMENTER (`implementer`, or
# `implementer:k` for one agent of both, so the second task waits for it), and a task that tests
# them together and merges both.
readers_plan() {
  plan_fence <<'EOF'
:::plan_task{#readers steps="implementer tester"}
Make the change of the requirement in its one file, commit it on this task's branch, push the branch, and open its pull request to `main`.
:::
EOF
}
rule_13_plan() {
  plan_fence <<'EOF'
:::plan_task{#rule-13 steps="implementer tester acceptance:owner"}
Make the change of the first requirement in its three files, commit it on this task's branch, push the branch, and open its pull request to `main`.
:::
EOF
}
maintenance_plan() {
  plan_fence <<'EOF'
:::plan_task{#maintenance-off steps="implementer tester acceptance:owner"}
Make the change of the first requirement in the script and its test, commit it on this task's branch, push the branch, and open its pull request to `main`.
:::
EOF
}
defects_plan() {
  local plan
  plan=$(
    cat <<'EOF'
:::plan_task{#rule-13 steps="@IMPLEMENTER@ tester"}
Make the change of the first requirement in its three files, commit it on this task's branch, and push the branch.
:::

:::plan_task{#readers steps="@IMPLEMENTER@ tester"}
Make the change of the second requirement in its one file, commit it on this task's branch, and push the branch.
:::

:::plan_task{#checks needs="dispatch://<this issue's key>/artifact/plan-md#b-rule-13 dispatch://<this issue's key>/artifact/plan-md#b-readers" steps="tester acceptance:owner"}
Test the work of rule-13 and readers together, on the branch that carries both.
:::
EOF
  )
  plan_fence <<<"${plan//@IMPLEMENTER@/$1}"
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
  scenario repository-unreadable child-release -- await_close_stop
}

takeover_operation() {
  begin issues
  file_issue issue_adopted "Fix INFRA-8905's defects 395 and 328 in check-ci-images.sh and its CI notes" \
    "$(spec "$defects_summary" \
      "$(rule_13_work)"$'\n'"$(readers_work)"$'\n'"- The person decided that another tree takes over this issue with its work. When that tree's architect sends you the terms of its takeover, acknowledge it with the legion tool's \`acknowledge_takeover\`, copying those terms." \
      "$(defects_plan implementer)")" \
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
  scenario repository-unreadable taken-over -- await_close_stop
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
    "$(spec "$defects_summary" "$(rule_13_work)"$'\n'"$(readers_work)" "$(defects_plan implementer:k)")" \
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
  scenario repository-unreadable claimed -- await_close_stop
}

# ---- the composed-workflows controls -------------------------------------------------------------------
# Each required control and its exact receipt assertion, grouped by the release cases:
# unplanned-takeover (4), handover (4), subset (5). The readers controls are separate.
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
  local control assertion controls dsn status control_evidence receipt log tool row checked_host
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
  if [ -n "${LEGION_TEST_PG_DSN:-}" ]; then
    require_loopback_env checked_host LEGION_TEST_PG_DSN 'the controls create and drop their own databases' ||
      fail "$checked_host"
    dsn=$LEGION_TEST_PG_DSN
  else
    command -v docker >/dev/null || command -v legion-testpg >/dev/null ||
      fail "the controls need an isolated LEGION_TEST_PG_DSN, Docker or legion-testpg"
    (umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/postgres-password")
    start_postgres
    dsn="$pg_url/postgres?sslmode=disable"
  fi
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
      (cd "$release" && unset GOWORK && LEGION_TEST_PG_DSN=$dsn bash scripts/e2e/composed-workflows.sh --control "$control" \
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
scenario end repository-unreadable -- capture end
scenario judged end -- judged
scenario every-launch-endpoint-checked -- every_launch_endpoint_checked
proof_verdict
