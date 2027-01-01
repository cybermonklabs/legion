#!/usr/bin/env bash
# spike-setup.sh: check that a scratch repository can host the merge bot's live rehearsals
# (INFRA-7964), and with --apply put the files of spike/ on its main through a pull request.
#
#   spike-setup.sh [--repo owner/name] [--apply]
#
# Checks (always, read-only): the repository is not cybermonklabs/legion (by name and by id), is
# not archived, has main as its default branch; main's rules hold no merge_queue rule and require
# the check merge-bot. It warns when merge-bot is not pinned to App 5341240 (Dispatch's land guard,
# internal/dispatch/mergebot/land_guard.go, then refuses to land) and when a workflow on main has a
# job named merge-bot (GitHub Actions then satisfies the required check on every pull request).
#
# --apply: pushes a branch rehearsal/setup-<stamp>/ci with spike/ copied onto main, opens a pull
# request to main, waits for its checks, squash-merges it pinned to its head, deletes the branch,
# and prints main's new commit. It never pushes to main and never forces. When main already holds
# the files it changes nothing.
#
# Token: GH_TOKEN when set, else `/opt/sami/bin/gh-app-token agent --owner <owner> --repo <name>`
# (the GITHUB_WRITE profile: contents, pull_requests and workflows write). It is never printed and
# never passed in a command's arguments; git gets it through GIT_CONFIG_* variables.
set -euo pipefail

repo=cybermonklabs/merge-queue-spike
apply=0
while [ $# -gt 0 ]; do
	case "$1" in
	--repo) repo=$2; shift 2 ;;
	--apply) apply=1; shift ;;
	-h | --help) sed -n '2,20p' "$0"; exit 0 ;;
	*) echo "spike-setup.sh: unknown argument $1" >&2; exit 64 ;;
	esac
done

here=$(cd "$(dirname "$0")" && pwd)
tree="$here/spike"
production=cybermonklabs/legion
production_id=1146927990
bot_app=5341240

if [ "$(printf '%s' "$repo" | tr 'A-Z' 'a-z')" = "$production" ]; then
	echo "refused: $repo is the production repository" >&2
	exit 2
fi
if [ -z "${GH_TOKEN:-}" ]; then
	GH_TOKEN=$(/opt/sami/bin/gh-app-token agent --owner "${repo%%/*}" --repo "${repo#*/}")
fi
export GH_TOKEN

failed=0
fail() { echo "FAIL: $*"; failed=1; }

meta=$(gh api "repos/$repo")
id=$(jq -r .id <<<"$meta")
full=$(jq -r .full_name <<<"$meta")
archived=$(jq -r .archived <<<"$meta")
default=$(jq -r .default_branch <<<"$meta")
echo "repository: $full id=$id archived=$archived default_branch=$default visibility=$(jq -r .visibility <<<"$meta")"
[ "$id" != "$production_id" ] || { echo "refused: $repo is cybermonklabs/legion's id $production_id" >&2; exit 2; }
[ "$(printf '%s' "$full" | tr 'A-Z' 'a-z')" = "$(printf '%s' "$repo" | tr 'A-Z' 'a-z')" ] || fail "GitHub names $repo as $full"
[ "$archived" = false ] || fail "$repo is archived"
[ "$default" = main ] || fail "default branch is $default, not main"

rules=$(gh api "repos/$repo/rules/branches/main")
echo "main's rules: $(jq -c '[.[] | {type, ruleset_id, parameters}]' <<<"$rules")"
if jq -e 'any(.[]; .type == "merge_queue")' <<<"$rules" >/dev/null; then
	fail "main's rules hold a merge_queue rule"
fi
pins=$(jq -c '[.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[] | select(.context == "merge-bot") | (.integration_id // "any")]' <<<"$rules")
if [ "$pins" = "[]" ]; then
	fail "main's rules do not require the check merge-bot"
elif [ "$pins" != "[$bot_app]" ]; then
	echo "WARN: merge-bot is required from $pins, not from App $bot_app alone: Dispatch's land guard refuses to land, and any App's merge-bot run satisfies GitHub"
fi
for path in $(gh api "repos/$repo/contents/.github/workflows?ref=main" --jq '.[].path' 2>/dev/null || true); do
	if gh api "repos/$repo/contents/$path?ref=main" --jq .content | base64 -d | grep -Eq '^  merge-bot:'; then
		echo "WARN: $path on main has a job named merge-bot: GitHub Actions passes the required check on every pull request"
	fi
done
if [ "$failed" -ne 0 ]; then
	echo "spike-setup.sh: checks failed"
	exit 1
fi
echo "checks passed"
[ "$apply" -eq 1 ] || { echo "dry: --apply would copy $tree onto main of $repo through a pull request"; exit 0; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
auth=$(printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0)
gitenv=(env GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_COUNT=1
	GIT_CONFIG_KEY_0=http.https://github.com/.extraheader "GIT_CONFIG_VALUE_0=Authorization: Basic $auth"
	GIT_AUTHOR_NAME=merge-bot-rehearsals GIT_AUTHOR_EMAIL=merge-bot-rehearsals@users.noreply.github.com
	GIT_COMMITTER_NAME=merge-bot-rehearsals GIT_COMMITTER_EMAIL=merge-bot-rehearsals@users.noreply.github.com)
"${gitenv[@]}" git clone --quiet --depth 1 --branch main "https://github.com/$repo.git" "$work/repo"
main=$("${gitenv[@]}" git -C "$work/repo" rev-parse HEAD)
cp -R "$tree/." "$work/repo/"
"${gitenv[@]}" git -C "$work/repo" add -A
if "${gitenv[@]}" git -C "$work/repo" diff --cached --quiet; then
	echo "main $main already holds the files of spike/: nothing to do"
	exit 0
fi
stamp=$(date -u +%Y%m%dt%H%M%S)
branch="rehearsal/setup-$stamp/ci"
"${gitenv[@]}" git -C "$work/repo" commit --quiet -m "ci: the merge bot's rehearsal tester (INFRA-7964)" \
	-m "Added by cybermonklabs/legion scripts/e2e/merge-bot-rehearsals/spike-setup.sh."
head=$("${gitenv[@]}" git -C "$work/repo" rev-parse HEAD)
"${gitenv[@]}" git -C "$work/repo" push --quiet origin "$head:refs/heads/$branch"
echo "pushed $branch at $head (main $main)"
pr=$(jq -n --arg head "$branch" '{title:"ci: the merge bot rehearsal tester (INFRA-7964)",head:$head,base:"main",body:"Adds the files of cybermonklabs/legion scripts/e2e/merge-bot-rehearsals/spike/: the CI the merge bot tests stagings with in the INFRA-7964 rehearsals."}' |
	gh api -X POST "repos/$repo/pulls" --input -)
number=$(jq -r .number <<<"$pr")
echo "opened $(jq -r .html_url <<<"$pr")"
cleanup_branch() { gh api -X DELETE "repos/$repo/git/refs/heads/$branch" >/dev/null 2>&1 && echo "deleted $branch" || true; }
for _ in $(seq 1 40); do
	checks=$(gh api "repos/$repo/commits/$head/check-runs?per_page=100" --jq '[.check_runs[] | {name, status, conclusion, id}]')
	if [ "$(jq 'any(.[]; .name == "ci") and all(.[]; .status == "completed")' <<<"$checks")" = true ]; then
		break
	fi
	sleep 30
done
echo "checks at $head: $checks"
merge=$(jq -n --arg sha "$head" '{merge_method:"squash",sha:$sha}' | gh api -X PUT "repos/$repo/pulls/$number/merge" --input - 2>&1) || {
	echo "the merge of #$number was refused: $merge"
	gh api -X PATCH "repos/$repo/pulls/$number" -f state=closed >/dev/null || true
	cleanup_branch
	exit 1
}
echo "merged #$number: $(jq -c . <<<"$merge")"
cleanup_branch
echo "main is now $(gh api "repos/$repo/commits/main" --jq .sha)"
