#!/usr/bin/env bash
# cb-architecture-notes of INFRA-7302's Verification v63. legion-remote-test runs it with --script
# at a commit that holds this directory and --second-ref <head>, the search pull request's head:
#
#   run.sh <head> [<main>]
#
# In the head's checkout (RT_SECOND_ROOT) it fetches the head's and main's histories without their
# files, merges the head into main (<main>, or origin's main as the fetch finds it) in a worktree of
# its own, and from that merge's packages/envoy runs by hand what .github/scripts/dispatch-boundary.sh
# ran before main deleted it: dispatch-modules build-golangci-lint, lint --exact and prove, then
# architecture-check. It reads the head against its merge base with main (readings.sh), runs the
# controls (b) to (e) in local commits (controls.sh), and writes summary.md, which it also prints.
# Every log is under /work/out/cb-architecture-notes, which the launch stores with --artifacts.
# Exit 0 when each command exits 0, the readings pass and each control is refused or named.
set -uo pipefail
# The merge's go.work may pin a newer Go than the image of the commit this script runs at.
export LC_ALL=C GOTOOLCHAIN=auto GIT_TERMINAL_PROMPT=0

head=${1:?usage: run.sh <head> [<main>]}
main_given=${2:-}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=${RT_SECOND_ROOT:?legion-remote-test --second-ref <head> names the head checkout}
out=/work/out/cb-architecture-notes
work=/work/tmp/cb-architecture-notes
merge_tree=$work/merge
golangci=$work/golangci-lint
who=(-c user.name=cb-architecture-notes -c user.email=cb-architecture-notes@example.invalid)
[[ $head =~ ^[0-9a-f]{40}$ && (-z $main_given || $main_given =~ ^[0-9a-f]{40}$) ]] ||
  { printf 'run.sh: the head and main are 40-hex commits\n' >&2; exit 64; }
mkdir -p "$out" "$work" || exit 2
: >"$out/steps.tsv"

# step <name> <command...>: runs the command with its output in <name>.log, records its start, end
# and exit in steps.tsv, and prints its exit and its log's last lines.
step() {
  local name=$1 rc
  shift
  printf '%s\tstart\t%s\n' "$name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  "$@" >"$out/$name.log" 2>&1
  rc=$?
  printf '%s\texit %d\t%s\n' "$name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  printf '== %s: exit %d\n' "$name" "$rc"
  tail -n 40 "$out/$name.log"
  return "$rc"
}
exit_of() { awk -F'\t' -v n="$1" '$1 == n && $2 ~ /^exit / { sub(/^exit /, "", $2); e = $2 } END { print (e == "" ? "not run" : e) }' "$out/steps.tsv"; }

identity() {
  [[ $(git -C "$repo" rev-parse HEAD) == "$head" ]] || { echo "the second checkout is $(git -C "$repo" rev-parse HEAD), not $head"; return 1; }
  git -C "$repo" log -1 --format='head %H %s' && go version && git --version
}
step identity identity || exit 1

# The histories, without their files, as legion-remote-test fetches them for --two-builds-previous:
# a blobless clone reads a file from origin when a step first reads it.
history() {
  local args=(-q --no-tags --filter=blob:none)
  [[ ! -f $repo/.git/shallow ]] || args+=(--unshallow)
  git -C "$repo" fetch "${args[@]}" origin "$head" '+refs/heads/main:refs/remotes/origin/main' ${main_given:+"$main_given"}
}
step history history || exit 1
main=${main_given:-$(git -C "$repo" rev-parse refs/remotes/origin/main)}
base=$(git -C "$repo" merge-base "$head" "$main") || { echo "no merge base of $head and $main"; exit 1; }

merge() {
  git -C "$repo" worktree add -q --detach "$merge_tree" "$main" &&
    git -C "$merge_tree" "${who[@]}" merge -q --no-ff --no-edit -m "Merge $head into $main" "$head" &&
    git -C "$merge_tree" log -1 --format='merge %H tree %T parents %P'
}
step merge merge || exit 1
merge_commit=$(git -C "$merge_tree" rev-parse HEAD)
envoy=$merge_tree/packages/envoy
[[ -d $envoy/cmd/dispatch-modules ]] || { echo "the merge holds no packages/envoy/cmd/dispatch-modules: the layout moved, and this script runs the one with packages/envoy"; exit 1; }
if [[ -d $merge_tree/dispatch/cmd/architecture-check ]]; then
  architecture_dir=$merge_tree architecture_cmd=(go run ./dispatch/cmd/architecture-check .dispatch/architecture)
else
  architecture_dir=$envoy architecture_cmd=(go run ./cmd/architecture-check ../../.dispatch/architecture)
fi

in_envoy() { (cd "$envoy" && "$@"); }
step build-golangci-lint in_envoy go run ./cmd/dispatch-modules build-golangci-lint "$golangci"
if [[ -x $golangci ]]; then
  step lint in_envoy go run ./cmd/dispatch-modules lint --exact --golangci-lint "$golangci"
  step prove in_envoy go run ./cmd/dispatch-modules prove --golangci-lint "$golangci"
fi
step architecture-check bash -c 'cd "$1" && shift && "$@"' _ "$architecture_dir" "${architecture_cmd[@]}"

# The check that .github/scripts/dispatch-modules-mode.sh chooses for the change, from the last
# commit that holds that script: the head's, or the parent of main's commit that deleted it.
mode() {
  local from
  if git -C "$repo" cat-file -e "$head:.github/scripts/dispatch-modules-mode.sh" 2>/dev/null; then
    from=$head
  else
    from=$(git -C "$repo" log -1 --format=%H "$main" -- .github/scripts/dispatch-modules-mode.sh)^ || return 1
  fi
  echo "the script of $(git -C "$repo" rev-parse "$from")"
  git -C "$repo" show "$from:.github/scripts/dispatch-modules-mode.sh" >"$work/dispatch-modules-mode.sh" &&
    (cd "$repo" && DISPATCH_MODULES_BASE=$base bash "$work/dispatch-modules-mode.sh")
}
step mode mode

step readings bash "$here/readings.sh" "$repo" "$base" "$head" "$out/readings"
step controls bash "$here/controls.sh" "$repo" "$base" "$head" "$work/controls" "$out/controls"

status=0
for name in build-golangci-lint lint prove architecture-check readings controls; do
  [[ $(exit_of "$name") == 0 ]] || status=1
done
golangci_version=$(grep -m1 '^golangci-lint: ' "$out/lint.log" 2>/dev/null || echo 'golangci-lint: not run')
{
  printf '## cb-architecture-notes at %s\n\n' "$head"
  printf -- '- Head `%s`; main `%s`%s; merge base `%s`.\n' "$head" "$main" "${main_given:+ (given)}" "$base"
  printf -- '- The merge of the head into main, made in the Job (`git merge --no-ff --no-edit %s` on main): `%s`.\n' "$head" "$merge_commit"
  printf -- '- %s; %s.\n\n' "$(go version)" "$golangci_version"
  printf '### Commands, run by hand from the merge\n\n| Command | Exit |\n| --- | --- |\n'
  printf '| `cd packages/envoy && go run ./cmd/dispatch-modules build-golangci-lint %s` | %s |\n' "$golangci" "$(exit_of build-golangci-lint)"
  printf '| `cd packages/envoy && go run ./cmd/dispatch-modules lint --exact --golangci-lint %s` | %s |\n' "$golangci" "$(exit_of lint)"
  printf '| `cd packages/envoy && go run ./cmd/dispatch-modules prove --golangci-lint %s` | %s |\n' "$golangci" "$(exit_of prove)"
  printf '| `cd %s && %s` | %s |\n\n' "${architecture_dir#"$merge_tree"/}" "${architecture_cmd[*]}" "$(exit_of architecture-check)"
  for name in lint prove architecture-check; do
    [[ -f $out/$name.log ]] || continue
    printf '<details><summary>%s: the last 60 lines of its log</summary>\n\n```\n%s\n```\n</details>\n\n' "$name" "$(tail -n 60 "$out/$name.log")"
  done
  printf 'The check `dispatch-modules-mode.sh` chooses for the change (exit %s): `%s`, %s\n\n' \
    "$(exit_of mode)" "$(grep -m1 -E '^check( --exact)?$' "$out/mode.log" || echo none)" \
    "$(grep -m1 -o 'dispatch-modules mode: .*' "$out/mode.log" | cut -c1-600 || true)"
  cat "$out/readings/readings.md" 2>/dev/null || printf 'The readings did not run.\n'
  printf '\n### Controls\n\n(a) `prove` above, exit %s: it plants an import outside the importer'\''s closure for each module rule and fails where a rule does not refuse it.\n\n' "$(exit_of prove)"
  printf '| Control | Local commit | Planted | Readings exit | Named | Verdict |\n| --- | --- | --- | --- | --- | --- |\n'
  tail -n +2 "$out/controls/controls.tsv" 2>/dev/null | awk -F'\t' '{ printf "| %s | `%s` | %s | %s | %s | %s |\n", $1, $2, $3, $4, $5, $6 }'
  printf '\nVerdict: %s\n' "$( ((status == 0)) && echo 'pass: each command exited 0, the readings pass, and each control is refused or named' || echo 'FAIL: see the table and the logs above')"
} >"$out/summary.md"
cat "$out/summary.md"
exit "$status"
