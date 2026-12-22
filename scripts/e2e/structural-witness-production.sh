#!/usr/bin/env bash
# The c-production run of the structural witness. It reads the build commit that production's
# Dispatch server reports on its health route, holds that serving commit to a pull request's merge
# commit, and runs scripts/e2e/structural-witness-job.sh at the serving commit from a checkout of
# it, so every case and variant of c-structural runs on the code production serves.
#
# Its one request to production is a GET of the health URL it is given (--health-url), whose path
# must end in /healthz: it sends no credential, follows no redirect and writes nothing there.
# Dispatch answers that route with JSON whose `commit` is the commit its binary was built from
# (packages/envoy/cmd/dispatch/doc.go), on a 200 and on a 503 alike; that member is the serving
# commit. A body without 40 lowercase hex digits there is a run that could not start.
#
# Then, in a checkout of this repository that it fetches at the serving commit, with the history of
# the serving commit, of the merge commit (--merge) and of the default branch fetched without trees,
# it asserts, in this order:
#
#   - the merge commit is on the default branch;
#   - the merge base (--base) is an ancestor of the merge commit, and the merge commit is no
#     ancestor of it, so the driver's negative control runs the code before the change;
#   - `git merge-base --is-ancestor <merge> <serving>`: the serving commit is the merge commit or a
#     later commit that holds it. Where it does not hold it, the check is pending: nothing runs,
#     production.json says pending, and the script exits 4;
#   - the serving commit is on the default branch, so the code that runs is reviewed merged code;
#   - the file that runs hashes, with `git hash-object`, to its blob at the serving commit
#     (`git rev-parse <serving>:<path>`), so the bytes that read production and judge the ancestry
#     are the serving commit's.
#
# It then runs that checkout's scripts/e2e/structural-witness-job.sh with --commit <serving> and
# --out <out>/witness, passing every other argument through unchanged. The driver refuses to run
# unless its checkout's HEAD is --commit, so it runs the serving commit's bytes too, and it runs
# compare-controls.ts from a worktree of that commit with an install of its own; its summary.json
# records its own provenance and each file's that it and its Jobs run.
# Once the driver ends, this script holds that record to the serving commit: a summary.json whose
# commit or driver commit is not the serving commit, or whose driver blob or hash is not the serving
# commit's blob of the driver, fails the run. It then requires the record to say that the run was a
# check run (check_run true): every row on both sides, the commit and its merge base. A record that
# does not say so is a run that proves nothing, whatever the driver exited.
#
# Inputs. The health URL is the deployment's own and never a literal here: this repository is public.
#
#   --health-url <url>   required: production Dispatch's health route,
#                        http(s)://<host>[/<path>]/healthz, with no user or password in it.
#   --merge <40 hex>     required: the pull request's merge commit, on the default branch.
#   --base <40 hex>      required: the pull request's merge base, an ancestor of --merge that does
#                        not hold it; the driver takes it too. The serving commit is on the default
#                        branch, so the driver has no merge base of its own to take.
#   --out <directory>    required: absent or empty, and outside this checkout; production.json
#                        goes there, and the driver's results under witness/.
#   every other argument goes to structural-witness-job.sh unchanged, in its order. --commit is this
#   script's own, the serving commit, and is refused. So are --grep, which narrows the rows, and a
#   --sides other than head,base, which runs one side alone: neither run is a check run. So is
#   --rows, whose one selection, all, judges every row against the merge base for c-ordinary where
#   c-production holds the rows of c-structural to their expectations. So are --cache and
#   --cache-pin: c-production runs once, at the serving commit, so its Jobs fetch every dependency
#   themselves and read nothing another run wrote. With --dry-run the driver renders and validates
#   its manifests and creates nothing.
#
# What --out holds once the run ends: production.json, once the health route has been read: the
# verdict and exit status, why, the health read (its URL, its time, its HTTP status and its body
# verbatim), the serving commit, the merge commit, the merge base, the default branch and its
# commit, each ancestry answer, this script's provenance (the repository, the checkout's origin as
# <owner>/<name>; the path; the commit, which is the serving commit once the file's bytes were held
# to its blob there, and the checkout's HEAD before that; the blob at that commit; the hash of the
# file that ran; and the checkout's HEAD), the driver's path, blob and command, its exit status,
# whether its summary.json says the run was a check run (check_run, null where no summary.json was
# read), whether it was a dry run, and the start and end times; and witness/, the driver's --out,
# with its summary.json.
#
# Needs: the production health URL (--health-url), the pull request's merge commit (--merge) and
# its merge base (--base); curl, jq and git that reaches GitHub; the script run unchanged from a
# checkout of this repository whose file is the serving commit's, with TMPDIR outside it; and
# everything scripts/e2e/structural-witness-job.sh needs, whose inputs it passes through: a
# kubeconfig whose identity may create, read and delete Jobs in the namespace, kubectl, gcloud with
# read access to the results bucket, tar, sha256sum, setsid, timeout, bun at the serving commit's
# .bun-version for the driver's install, which reaches the npm registry, the image by digest and
# the deployment's compute class, labels and annotations; it starts the driver's Jobs, 18 gVisor
# Jobs by default, each up to three hours, and nothing of its own.
#
# Exit statuses:
#
#   0  the serving commit holds the merge commit, the driver exited 0, and its summary.json names
#      the serving commit and its blob of the driver and says check_run true; or a dry run the
#      driver passed.
#   1  the driver exited 1 in a check run, or its summary.json names another commit or driver bytes.
#   2  the check could not run: a usage error, --grep, --rows, --cache, --cache-pin or a --sides
#      other than head,base, this file not committed at its checkout's HEAD or changed, a TMPDIR
#      inside the checkout, a health read that failed or named no commit, a fetch that failed, a
#      merge commit not on the default branch, a merge base that is not an ancestor of the merge
#      commit or that holds it, a serving commit not on the default branch, this file not the
#      serving commit's blob, a driver that
#      wrote no summary.json, whatever it exited, a summary.json that does not say check_run true,
#      or the driver's own 2. Nothing is proved either way.
#   3  the driver's 3: a Job reached no verdict before its deadline, a step's time budget or its
#      harness's wait to start ran out.
#   4  pending: the serving commit does not hold the merge commit, so nothing ran.
#
# Like the driver, it runs for as long as the slowest Job, so a role runs it detached, the way the
# driver's header says (`flock "$log" setsid -f bash scripts/e2e/structural-witness-production.sh
# …`), and stops it by signalling its process group, which the driver's clean-up trap also hears.
# Run it with --dry-run first.

# The rest of this file is one group, which bash reads whole before it runs any of it. Bash reads
# the later commands of a script file only as it reaches them, and this one waits hours for its
# driver, so a rewrite of the file in place in that time would otherwise change the checks it runs
# after the driver, though its bytes were held to the serving commit's blob before it.
{
set -euo pipefail

sha_shape='^[0-9a-f]{40}$'
driver_path=scripts/e2e/structural-witness-job.sh

health_url=""
merge=""
base=""
out=""
passthrough=()
dry_run=0

structural_production_usage() {
  cat << 'USAGE'
usage: scripts/e2e/structural-witness-production.sh --health-url <url> --merge <40 hex>
         --base <40 hex> --out <directory> [--dry-run]
         <every other structural-witness-job.sh argument but --commit, --grep, --rows, --sides,
          --cache and --cache-pin>

  --health-url  production Dispatch's health route, http(s)://<host>[/<path>]/healthz; the one
                request this script makes to production is a GET of it.
  --merge       the pull request's merge commit, on the default branch.
  --base        the pull request's merge base: an ancestor of --merge that does not hold it.
  --out         where production.json and the driver's results (witness/) go: absent or empty,
                outside this checkout.
  --dry-run     passed to the driver, which renders and validates its manifests and creates nothing.

Every other argument goes to structural-witness-job.sh unchanged, and --base too; the driver runs
with --commit set to the serving commit, so --commit is refused here. --grep and a --sides other
than head,base are refused: a run of fewer rows or of one side is no check run. --rows is refused:
its one selection, all, judges every row against the merge base, for c-ordinary. --cache and
--cache-pin are refused: c-production runs once, at the serving commit, and its Jobs fetch every
dependency themselves.

exit statuses: 0 the serving commit holds the merge and the driver passed a check run; 1 the driver
failed, or its record names another commit; 2 the check could not run and nothing is proved, or the
driver's record says it ran no check run; 3 a Job reached no verdict before its deadline, a step's
time budget or its harness's wait to start ran out; 4 pending: the serving commit does not hold the
merge.
USAGE
}

structural_production_refuse() {
  echo "structural-witness-production: $*" >&2
  echo >&2
  structural_production_usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    -h | --help) structural_production_usage; exit 0 ;;
    --dry-run) dry_run=1; passthrough+=("$1"); shift; continue ;;
    --*=*) option=${1%%=*}; value=${1#*=}; shift ;;
    --*) [ $# -ge 2 ] || structural_production_refuse "$1 takes a value"; option=$1; value=$2; shift 2 ;;
    *) structural_production_refuse "unknown argument $1" ;;
  esac
  case "$option" in
    --health-url) health_url=$value ;;
    --merge) merge=$value ;;
    --base)
      base=$value
      passthrough+=("$option" "$value")
      ;;
    --out) out=$value ;;
    --commit) structural_production_refuse "--commit is this script's own: the driver runs at the commit the health route reports" ;;
    --grep) structural_production_refuse "--grep narrows the rows, and a narrowed run is no check run: c-production runs every row" ;;
    --rows) structural_production_refuse "--rows $value judges every row against the merge base, for c-ordinary: c-production holds the rows of c-structural to their expectations; leave it out" ;;
    --sides)
      [ "$value" = head,base ] ||
        structural_production_refuse "--sides $value is not head,base: c-production runs the commit and its merge base, and a run of one side is no check run; leave --sides out"
      passthrough+=("$option" "$value")
      ;;
    --cache | --cache-pin) structural_production_refuse "$option: c-production runs once, at the serving commit, so its Jobs fetch every dependency themselves and read nothing another run wrote; leave it out" ;;
    *) passthrough+=("$option" "$value") ;;
  esac
done

[ -n "$health_url" ] || structural_production_refuse "no --health-url: name production Dispatch's health route"
[[ $health_url =~ ^https?://[^/?#@[:space:]]+(/[^?#[:space:]]*)?/healthz$ ]] ||
  structural_production_refuse "--health-url $health_url is not http(s)://<host>[/<path>]/healthz with no user, query or fragment"
[ -n "$merge" ] || structural_production_refuse "no --merge: name the pull request's merge commit, as 40 lowercase hex digits"
[[ $merge =~ $sha_shape ]] || structural_production_refuse "--merge $merge is not 40 lowercase hex digits"
[ -n "$base" ] || structural_production_refuse "no --base: name the merge base of the pull request, which the serving commit, being on the default branch, cannot give the driver"
[[ $base =~ $sha_shape ]] || structural_production_refuse "--base $base is not 40 lowercase hex digits"
[ -n "$out" ] || structural_production_refuse "no --out: name the directory production.json and the driver's results go to"
for tool in curl git jq; do
  command -v "$tool" > /dev/null 2>&1 || structural_production_refuse "no $tool on PATH"
done

# ---------------------------------------------------------------------------------------------
# Provenance. The file that runs must be the blob that its checkout's HEAD holds before anything is
# read from production, and the serving commit's blob before anything runs at that commit.
# ---------------------------------------------------------------------------------------------
self=$(readlink -f -- "${BASH_SOURCE[0]}")
repo_root=$(git -C "$(dirname -- "$self")" rev-parse --show-toplevel 2> /dev/null) ||
  structural_production_refuse "$self is in no git checkout, so no commit holds the bytes that run"
self_path=$(realpath --relative-to="$repo_root" -- "$self")
self_head=$(git -C "$repo_root" rev-parse --verify --quiet HEAD) || structural_production_refuse "the checkout $repo_root has no HEAD commit"
self_blob=$(git -C "$repo_root" rev-parse --verify --quiet "$self_head:$self_path") ||
  structural_production_refuse "$self_path is not committed at HEAD ($self_head): run it from a checkout of the serving commit"
self_hash=$(git -C "$repo_root" hash-object -- "$self")
[ "$self_hash" = "$self_blob" ] ||
  structural_production_refuse "the file that runs, $self, hashes to $self_hash, not to its blob $self_blob at HEAD ($self_head): run it unchanged from the commit that holds it"
self_commit=$self_head
origin=$(git -C "$repo_root" remote get-url origin 2> /dev/null) ||
  structural_production_refuse "the checkout $repo_root has no remote origin, so the repository to fetch the serving commit from is unknown"
repository=${origin%/}
repository=${repository%.git}
[[ $repository =~ ^(https://github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)$ ]] ||
  structural_production_refuse "the checkout's origin $origin is no GitHub repository, which the driver's Jobs clone the serving commit from"
repository=${repository#https://github.com/}
repository=${repository#git@github.com:}
repository=${repository#ssh://git@github.com/}
repository_url=https://github.com/$repository.git

out=$(realpath -m -- "$out")
case "$out/" in
  "$repo_root"/*) structural_production_refuse "--out $out is inside the checkout $repo_root, whose jj working copy would take the results into a commit" ;;
esac
if [ -e "$out" ]; then
  [ -d "$out" ] || structural_production_refuse "--out $out is not a directory"
  [ -z "$(ls -A -- "$out")" ] || structural_production_refuse "--out $out is not empty; name a directory of this run's own"
fi

# This script's own directory holds its checkout of the serving commit, and the driver makes its
# worktree and install under the same TMPDIR, so it is outside the checkout for the reason --out is.
work_parent=$(realpath -m -- "${TMPDIR:-/tmp}")
case "$work_parent/" in
  "$repo_root"/*) structural_production_refuse "TMPDIR $work_parent is inside the checkout $repo_root, whose jj working copy would take this script's checkout of the serving commit and the driver's worktree into a commit: set TMPDIR outside it" ;;
esac
work=$(mktemp -d "$work_parent/structural-witness-production.XXXXXX")
checkout=$work/checkout
health_body=$work/health-body
started_at=$(date -u +%FT%TZ)
health_read=0
read_at=""
http_status=""
serving=""
default_ref=""
default_commit=""
merge_on_default=""
base_before_merge=""
merge_in_base=""
serving_holds_merge=""
serving_on_default=""
driver_blob=""
driver_command=()
driver_exit=""
check_run=""
verdict=""
reasons=()

# structural_production_json_list <item>...: the items as a JSON array of strings, one a line, so
# that an item starting with -- is never read as an option of jq's.
structural_production_json_list() {
  if [ $# -eq 0 ]; then echo '[]'; else printf '%s\n' "$@" | jq -Rsc 'split("\n") | .[:-1]'; fi
}

# structural_production_write_record <exit status>: production.json, from what the run has read.
structural_production_write_record() {
  jq -n \
    --arg verdict "$verdict" --argjson exit "$1" \
    --arg url "$health_url" --arg read_at "$read_at" --arg http_status "$http_status" \
    --rawfile body <(cat "$health_body" 2> /dev/null || true) \
    --arg serving "$serving" --arg merge "$merge" --arg base "$base" --arg default_ref "$default_ref" --arg default_commit "$default_commit" \
    --arg merge_on_default "$merge_on_default" --arg serving_holds_merge "$serving_holds_merge" \
    --arg base_before_merge "$base_before_merge" --arg merge_in_base "$merge_in_base" \
    --arg serving_on_default "$serving_on_default" \
    --arg repository "$repository" --arg self_path "$self_path" --arg self_commit "$self_commit" \
    --arg self_blob "$self_blob" --arg self_hash "$self_hash" --arg self_head "$self_head" \
    --arg driver_path "$driver_path" --arg driver_blob "$driver_blob" \
    --argjson driver_command "$(structural_production_json_list "${driver_command[@]}")" \
    --arg driver_exit "$driver_exit" --argjson check_run "${check_run:-null}" --argjson dry_run "$dry_run" \
    --arg witness "$(if [ -f "$out/witness/summary.json" ]; then echo "$out/witness/summary.json"; fi)" \
    --arg started_at "$started_at" --arg ended_at "$(date -u +%FT%TZ)" \
    --argjson reasons "$(structural_production_json_list "${reasons[@]}")" \
    'def text: if . == "" then null else . end;
     def answer: if . == "" then null else . == "true" end;
     {verdict: $verdict, exit: $exit, reasons: $reasons,
      health: {url: $url, read_at: ($read_at | text),
               http_status: (if $http_status == "" or $http_status == "000" then null else ($http_status | tonumber) end),
               body: ($body | text), commit: ($serving | text)},
      serving_commit: ($serving | text), merge_commit: $merge, base_commit: $base,
      default_branch: ($default_ref | text), default_branch_commit: ($default_commit | text),
      ancestry: {merge_on_default_branch: ($merge_on_default | answer),
                 base_is_ancestor_of_merge: ($base_before_merge | answer),
                 merge_is_ancestor_of_base: ($merge_in_base | answer),
                 serving_holds_merge: ($serving_holds_merge | answer),
                 serving_on_default_branch: ($serving_on_default | answer)},
      production_script: {repository: $repository, path: $self_path, commit: $self_commit, blob: $self_blob,
                          hash_of_the_file_that_ran: $self_hash, checkout_head: $self_head},
      driver: (if $driver_blob == "" then null else
                {repository: $repository, path: $driver_path, commit: $serving, blob: $driver_blob,
                 command: (if ($driver_command | length) == 0 then null else $driver_command end)} end),
      driver_exit: (if $driver_exit == "" then null else ($driver_exit | tonumber) end),
      check_run: $check_run,
      dry_run: ($dry_run == 1),
      witness_summary: ($witness | text),
      started_at: $started_at, ended_at: $ended_at}' > "$out/production.json"
}

# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
structural_production_cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP
  set +e
  if [ "$health_read" -eq 1 ]; then
    [ -n "$verdict" ] || verdict="could not run"
    if structural_production_write_record "$status"; then
      echo "production.json: $out/production.json"
    else
      echo "structural-witness-production: production.json could not be written" >&2
      [ "$status" -ne 0 ] || status=2
    fi
  fi
  rm -rf -- "$work"
  echo "structural-witness-production: ${verdict:-could not run}, exit $status"
  exit "$status"
}
trap structural_production_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# structural_production_cannot <reason>: the check could not run; production.json keeps the reason.
structural_production_cannot() {
  echo "structural-witness-production: $*" >&2
  reasons+=("$*")
  verdict="could not run"
  exit 2
}

# ---------------------------------------------------------------------------------------------
# The health read: one GET, and the serving commit from its body.
# ---------------------------------------------------------------------------------------------
mkdir -p -- "$out"
health_read=1
read_at=$(date -u +%FT%TZ)
curl_exit=0
http_status=$(curl -q -sS --proto '=http,https' --max-time 30 --max-filesize 1048576 \
  -o "$health_body" -w '%{http_code}' -- "$health_url") || curl_exit=$?
[ "$curl_exit" -eq 0 ] || structural_production_cannot "the GET of $health_url failed (curl exit $curl_exit)"
echo "== GET $health_url at $read_at: HTTP $http_status"
cat "$health_body"
echo
case "$http_status" in
  200 | 503) ;;
  *) structural_production_cannot "the health route answered HTTP $http_status, where Dispatch answers 200 or 503" ;;
esac
serving=$(jq -er 'if type == "object" and (.commit | type) == "string" then .commit else empty end' "$health_body" 2> /dev/null) ||
  structural_production_cannot "the health route's body holds no commit string (a build that stamped no commit reports null)"
[[ $serving =~ $sha_shape ]] ||
  structural_production_cannot "the health route reports the commit [$serving], not 40 lowercase hex digits"
echo "serving commit: $serving"

# ---------------------------------------------------------------------------------------------
# The checkout at the serving commit, with the history the ancestry reads.
# ---------------------------------------------------------------------------------------------
{ git init -q "$checkout" && git -C "$checkout" remote add origin "$repository_url"; } ||
  structural_production_cannot "a git repository for the checkout could not be made in $checkout"
git -C "$checkout" fetch -q --filter=blob:none --depth 1 origin "$serving" ||
  structural_production_cannot "the fetch of the serving commit $serving from $repository_url failed: is it a commit of $repository?"
git -C "$checkout" -c advice.detachedHead=false checkout -q FETCH_HEAD ||
  structural_production_cannot "the checkout of the serving commit $serving failed"
[ "$(git -C "$checkout" rev-parse HEAD)" = "$serving" ] ||
  structural_production_cannot "the checkout's HEAD is not the serving commit $serving"
default_ref=$(git -C "$checkout" ls-remote --symref origin HEAD | awk '$1 == "ref:" { print $2; exit }') ||
  structural_production_cannot "git ls-remote --symref $repository_url HEAD failed, so the default branch is unknown"
[[ $default_ref == refs/heads/* ]] ||
  structural_production_cannot "$repository_url names no default branch (ls-remote --symref HEAD gave [$default_ref])"
git -C "$checkout" fetch -q --filter=tree:0 --unshallow origin "$serving" "$merge" "+$default_ref:refs/remotes/origin/default" ||
  structural_production_cannot "the fetch of the history of $serving, $merge and $default_ref from $repository_url failed: is --merge $merge a commit of $repository?"
default_commit=$(git -C "$checkout" rev-parse refs/remotes/origin/default)

# structural_production_ancestry <ancestor> <descendant>: true when git merge-base --is-ancestor
# exits 0, false when it exits 1; any other exit is a run that could not tell.
structural_production_ancestry() {
  local rc=0
  git -C "$checkout" merge-base --is-ancestor "$1" "$2" || rc=$?
  case "$rc" in
    0) echo true ;;
    1) echo false ;;
    *) return 1 ;;
  esac
}
merge_on_default=$(structural_production_ancestry "$merge" refs/remotes/origin/default) ||
  structural_production_cannot "git merge-base --is-ancestor $merge $default_ref could not read the history"
[ "$merge_on_default" = true ] ||
  structural_production_cannot "--merge $merge is not on $default_ref ($default_commit): name the pull request's merge commit"
# The driver's negative control runs the commit's harness against the merge base's server, so a
# base that already holds the merge runs the change against itself and fails the run on no fault.
base_before_merge=$(structural_production_ancestry "$base" "$merge") ||
  structural_production_cannot "git merge-base --is-ancestor $base $merge could not read the history: is --base $base a commit of $repository?"
[ "$base_before_merge" = true ] ||
  structural_production_cannot "--base $base is not an ancestor of --merge $merge: name the merge base of the pull request"
merge_in_base=$(structural_production_ancestry "$merge" "$base") ||
  structural_production_cannot "git merge-base --is-ancestor $merge $base could not read the history"
[ "$merge_in_base" = false ] ||
  structural_production_cannot "--base $base holds --merge $merge, so the negative control would run the change against itself: name the merge base of the pull request"
serving_holds_merge=$(structural_production_ancestry "$merge" "$serving") ||
  structural_production_cannot "git merge-base --is-ancestor $merge $serving could not read the history"
echo "git merge-base --is-ancestor $merge $serving: $serving_holds_merge"
if [ "$serving_holds_merge" != true ]; then
  reasons+=("the serving commit $serving does not hold the merge commit $merge: the check stays pending until production serves a commit that holds it")
  echo "structural-witness-production: pending: ${reasons[-1]}"
  verdict=pending
  exit 4
fi
serving_on_default=$(structural_production_ancestry "$serving" refs/remotes/origin/default) ||
  structural_production_cannot "git merge-base --is-ancestor $serving $default_ref could not read the history"
[ "$serving_on_default" = true ] ||
  structural_production_cannot "the serving commit $serving is not on $default_ref ($default_commit), so it is no reviewed merged code"

serving_blob=$(git -C "$checkout" rev-parse --verify --quiet "$serving:$self_path") ||
  structural_production_cannot "the serving commit $serving holds no $self_path"
[ "$self_hash" = "$serving_blob" ] ||
  structural_production_cannot "the file that runs, $self, hashes to $self_hash, not to its blob $serving_blob at the serving commit $serving: run $self_path from a checkout of $serving"
self_commit=$serving
self_blob=$serving_blob
driver_blob=$(git -C "$checkout" rev-parse --verify --quiet "$serving:$driver_path") ||
  structural_production_cannot "the serving commit $serving holds no $driver_path"

# ---------------------------------------------------------------------------------------------
# The driver, from the checkout at the serving commit.
# ---------------------------------------------------------------------------------------------
driver_command=(bash "$checkout/$driver_path" --commit "$serving" "${passthrough[@]}" --out "$out/witness")
echo "== ${driver_command[*]}"
driver_exit=0
bash "$checkout/$driver_path" --commit "$serving" "${passthrough[@]}" --out "$out/witness" || driver_exit=$?

if [ "$dry_run" -eq 1 ]; then
  if [ "$driver_exit" -eq 0 ]; then
    verdict="dry run"
  else
    reasons+=("the driver's dry run exited $driver_exit")
    verdict="could not run"
  fi
  exit "$driver_exit"
fi
summary=$out/witness/summary.json
if [ ! -f "$summary" ]; then
  reasons+=("the driver exited $driver_exit and wrote no summary.json")
  verdict="could not run"
  exit 2
fi
check_run=$(jq -c '.check_run' "$summary") || {
  check_run=""
  structural_production_cannot "the driver's summary.json could not be read as JSON"
}
recorded=$(jq -r '[.commit, .driver.commit, .driver.blob, .driver.hash_of_the_file_that_ran] | map(. // "") | join(" ")' "$summary")
if [ "$recorded" != "$serving $serving $driver_blob $driver_blob" ]; then
  reasons+=("summary.json records commit, driver commit, driver blob and driver hash [$recorded], not the serving commit $serving twice and its blob $driver_blob of $driver_path twice")
  echo "structural-witness-production: ${reasons[-1]}" >&2
  verdict=fail
  exit 1
fi
if [ "$check_run" != true ]; then
  why=$(jq -r '.not_a_check_run_because // [] | join("; ")' "$summary")
  reasons+=("summary.json says check_run $check_run, not true: the driver ran no check run${why:+ ($why)}, so nothing is proved")
  echo "structural-witness-production: ${reasons[-1]}" >&2
  verdict="could not run"
  exit 2
fi
verdict=$(jq -r '.verdict' "$summary")
exit "$driver_exit"
}
