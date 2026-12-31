#!/usr/bin/env bash
# run-live.sh: run one merge-bot rehearsal test of packages/envoy/cmd/dispatch (build tag testhooks)
# in live mode against a real GitHub repository (default cybermonklabs/merge-queue-spike), on a
# legion-remote-test pod (INFRA-7964).
#
#   run-live.sh --test '<go -run regex>' --ref <40-hex pushed commit> [--control <name>]
#     [--title <text>] [--out <log>] [--go-timeout <go duration>] [--repo <owner/name>]
#     [--write-token-cmd <cmd>] [--checks-token-cmd <cmd>] [--author-token-cmd <cmd>]
#     [--lrt <legion-remote-test.sh>] [--keep-inputs] [--dry-run]
#
# Steps:
#  1. Mint three GitHub App installation tokens into a private mktemp directory (umask 077), each
#     by a shell command that prints the token on stdout, never on the terminal:
#       write   every call Dispatch makes (staging pushes, merges, reads, check runs, approvals):
#               App 5341240's bare token, by default the broker profile GITHUB_MERGE_BOT_SCRATCH
#               through agent-secrets; give the profile that releases it with --write-token-cmd
#       checks  check-run writes and PR approvals: by default the write token's own file
#       author  the harness's PRs and member pushes: gh-app-token's agent profile (another App
#               than the checks token's, since an App cannot approve its own PR)
#     Each must be a real installation token (ghs_...). An airlock placeholder works only through
#     this machine's broker proxy, never in a remote pod, so the launcher refuses one.
#  2. Write config.json: {repo, write_token_file, checks_token_file, author_token_file}, with
#     the file names relative to the config's directory (the pod's $RT_INPUTS, /work/in).
#  3. Upload config and token files, create-only, to
#     gs://theorem-build-io/in/merge-bot-rehearsals/<run>/, and read back each object's
#     generation and SHA-256 at that generation.
#  4. Start legion-remote-test --sh with one --input per object. --sh gets the PostgreSQL and NATS
#     sidecars (DISPATCH_TEST_DATABASE_URL, LEGION_TEST_NATS_URL), RT_INPUTS=/work/in, Go, and the
#     pod's network through Cloud NAT; --bazel would pass no environment to the test.
#  5. Delete the uploaded objects at exit, unless --keep-inputs, or unless legion-remote-test
#     exited 75 (it stopped while the Job runs on, so the pod may still need them).
#
# Installation tokens last one hour from the mint, so a run must end within about 45 minutes of
# it: the Go timeout defaults to 30m (pod setup takes up to 15 more) and may not exceed 40m.
#
# --dry-run prints every command and makes no token, no upload, no GitHub call and no remote run.
# --lrt defaults to the legion-remote-test copy below, never to the pod's LEGION_REMOTE_TEST, which
# names the image's older copy. LEGION_REMOTE_TEST_SRC_BUNDLE defaults to off.
set -euo pipefail

readonly BUCKET=theorem-build-io
readonly PREFIX=merge-bot-rehearsals
readonly LEGION_REPO_NAME=cybermonklabs/legion
readonly LEGION_REPO_ID=1146927990
readonly DEFAULT_LRT=/work/.tmp/lrt-main-0f087c3e/legion/remote-test/legion-remote-test.sh

die() {
	printf 'run-live: %s\n' "$*" >&2
	exit 1
}
usage() {
	sed -n '2,10p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
	exit "${1:-64}"
}
note() { printf 'run-live: %s\n' "$*"; }
# sq: one shell word in single quotes, for the pod's bash.
sq() { printf "'%s'" "${1//\'/\'\\\'\'}"; }

test_re="" control="" ref="" title="" out="" repo=cybermonklabs/merge-queue-spike go_timeout=30m lrt=$DEFAULT_LRT
dry_run=0 keep_inputs=0
write_cmd="" checks_cmd="" author_cmd=""
need() { (($2 >= 2)) || die "$1 needs a value"; }
while (($#)); do
	case $1 in
	--test) need "$1" $#; test_re=$2; shift 2 ;;
	--control) need "$1" $#; control=$2; shift 2 ;;
	--ref) need "$1" $#; ref=$2; shift 2 ;;
	--title) need "$1" $#; title=$2; shift 2 ;;
	--out) need "$1" $#; out=$2; shift 2 ;;
	--repo) need "$1" $#; repo=$2; shift 2 ;;
	--go-timeout) need "$1" $#; go_timeout=$2; shift 2 ;;
	--lrt) need "$1" $#; lrt=$2; shift 2 ;;
	--write-token-cmd) need "$1" $#; write_cmd=$2; shift 2 ;;
	--checks-token-cmd) need "$1" $#; checks_cmd=$2; shift 2 ;;
	--author-token-cmd) need "$1" $#; author_cmd=$2; shift 2 ;;
	--keep-inputs) keep_inputs=1; shift ;;
	--dry-run) dry_run=1; shift ;;
	-h | --help) usage 0 ;;
	*) printf 'run-live: unknown argument %s\n' "$1" >&2; usage ;;
	esac
done

[[ -n $test_re ]] || die "--test <go -run regex> is required"
[[ $test_re != *$'\n'* ]] || die "--test must be one line"
[[ $ref =~ ^[0-9a-f]{40}$ ]] || die "--ref must be a pushed commit as 40 lower-case hex characters, got '$ref'"
[[ -z $control || $control =~ ^[A-Za-z0-9._-]+$ ]] || die "--control takes a fault name of letters, digits, . _ -, got '$control'"
[[ $go_timeout =~ ^[1-9][0-9]*(s|m|h)$ ]] || die "--go-timeout takes a Go duration such as 30m, got '$go_timeout'"
timeout_secs=${go_timeout%?}
case $go_timeout in *h) timeout_secs=$((timeout_secs * 3600)) ;; *m) timeout_secs=$((timeout_secs * 60)) ;; esac
((timeout_secs <= 2400)) || die "--go-timeout $go_timeout is over 40m: the tokens last one hour from the mint, and the pod's setup takes up to 15 minutes more"
[[ $repo =~ ^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$ ]] || die "--repo takes owner/name, got '$repo'"
[[ ${repo,,} != "$LEGION_REPO_NAME" ]] || die "refusing $repo: rehearsals never write to $LEGION_REPO_NAME"
owner=${repo%%/*} name=${repo#*/}

# The default token commands. Each prints one token on stdout.
reason="INFRA-7964 merge bot proof rehearsal on $repo: Dispatch's staging pushes, merges and merge-bot checks from a legion-remote-test pod"
# shellcheck disable=SC2016 # the release's own sh expands $GITHUB_MERGE_BOT_SCRATCH, never this shell
extract='v=$GITHUB_MERGE_BOT_SCRATCH; if t=$(printf %s "$v" | jq -er --arg o "$1" ".installations[\$o].token" 2>/dev/null); then printf "run-live: GITHUB_MERGE_BOT_SCRATCH released an installations object; %s token expires_at %s\n" "$1" "$(printf %s "$v" | jq -r --arg o "$1" ".installations[\$o].expires_at" 2>/dev/null)" >&2; v=$t; fi; printf "%s\n" "$v"'
[[ -n $write_cmd ]] || write_cmd="agent-secrets GITHUB_MERGE_BOT_SCRATCH --reason $(sq "$reason") --target $(sq "$repo") -- sh -c $(sq "$extract") _ $(sq "$owner")"
[[ -n $author_cmd ]] || author_cmd="GH_APP_TOKEN_MIN_LIFETIME=3600 /opt/sami/bin/gh-app-token agent --owner $(sq "$owner") --repo $(sq "$name")"
checks_separate=0
[[ -z $checks_cmd ]] || checks_separate=1

src_bundle=${LEGION_REMOTE_TEST_SRC_BUNDLE:-off}
run="$(date -u +%Y%m%dT%H%M%SZ)-${ref:0:12}-$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')"
[[ -n $out ]] || out="${TMPDIR:-/tmp}/merge-bot-rehearsal-$run.log"
object_dir="$PREFIX/$run"

# The input files: name -> the file in the private directory. checks_token_file is write.token
# unless --checks-token-cmd names a token of its own.
inputs=(config.json write.token author.token)
checks_file=write.token
if ((checks_separate)); then
	inputs+=(checks.token)
	checks_file=checks.token
fi

# The pod's command. $RT_INPUTS expands in the pod. The test's exit is the command's exit.
pod_env="LEGION_MERGE_BOT_REHEARSAL_LIVE=\$RT_INPUTS/config.json"
[[ -z $control ]] || pod_env+=" LEGION_MERGE_BOT_RUNTIME_CONTROL=$(sq "$control")"
pod_cmd="/work/bin/rt-npm-cache bun install --frozen-lockfile && cd packages/envoy && $pod_env go test -tags testhooks -count=1 -timeout $go_timeout -v -run $(sq "$test_re") ./cmd/dispatch; rc=\$?; echo \"exit=\$rc\"; exit \$rc"
# The run states the go timeout and 15 minutes of setup (bun install, the Go builds of dispatch
# and the conflict worker) for its cost annotations.
go_secs=${go_timeout%?}
case $go_timeout in *h) go_secs=$((go_secs * 3600)) ;; *m) go_secs=$((go_secs * 60)) ;; esac
expect_secs=$((go_secs + 900))
deadline=$((expect_secs + 2700))

lrt_args=(--ref "$ref" --owner engineering --project infra --out "$out" --mem 12Gi
	--expect-secs "$expect_secs" --deadline "$deadline")
[[ -z $title ]] || lrt_args+=(--title "$title")

config_json() {
	jq -n --arg repo "$repo" --arg write write.token --arg checks "$checks_file" --arg author author.token \
		'{repo: $repo, write_token_file: $write, checks_token_file: $checks, author_token_file: $author}'
}

if ((dry_run)); then
	note "dry run $run: no token, no upload, no GitHub call, no remote run"
	note "repo $repo; test $test_re; control ${control:-none}; ref $ref; go -timeout $go_timeout"
	note "would make a private directory: umask 077; mktemp -d"
	note "would mint the write token: ($write_cmd) > <private dir>/write.token"
	if ((checks_separate)); then
		note "would mint the checks token: ($checks_cmd) > <private dir>/checks.token"
	else
		note "the checks token is the write token's file, write.token"
	fi
	note "would mint the author token: ($author_cmd) > <private dir>/author.token"
	note "would check each token is one ghs_ installation token and no agent-secrets placeholder, by its length and prefix alone, and that the author token differs from the checks token"
	note "would read GET https://api.github.com/repos/$repo with each token: 200, full_name $repo, id not $LEGION_REPO_ID, not archived"
	note "would write <private dir>/config.json: $(config_json | jq -c .)"
	for f in "${inputs[@]}"; do
		note "would upload: gcloud storage cp --if-generation-match=0 <private dir>/$f gs://$BUCKET/in/$object_dir/$f"
		note "would read back: gcloud storage objects describe gs://$BUCKET/in/$object_dir/$f --format='value(generation)'; gcloud storage cat gs://$BUCKET/in/$object_dir/$f#<generation> | sha256sum"
	done
	shown=("${lrt_args[@]}")
	for f in "${inputs[@]}"; do shown+=(--input "$f=$object_dir/$f#<generation>@<sha256>"); done
	shown+=(--sh "$pod_cmd")
	note "would run:"
	printf '  LEGION_REMOTE_TEST_SRC_BUNDLE=%s %s' "$src_bundle" "$(sq "$lrt")"
	for arg in "${shown[@]}"; do
		case $arg in
		--*) printf ' \\\n    %s' "$arg" ;;
		*) printf ' %s' "$(sq "$arg")" ;;
		esac
	done
	printf '\n'
	if ((keep_inputs)); then
		note "--keep-inputs: would leave gs://$BUCKET/in/$object_dir/ and print its delete command"
	else
		note "would delete at exit: gcloud storage rm $(for f in "${inputs[@]}"; do printf 'gs://%s/in/%s/%s#<generation> ' "$BUCKET" "$object_dir" "$f"; done)"
	fi
	exit 0
fi

command -v gcloud >/dev/null || die "gcloud is not on PATH"
command -v jq >/dev/null || die "jq is not on PATH"
[[ -x $lrt ]] || die "legion-remote-test is not executable at $lrt (set LEGION_REMOTE_TEST)"

umask 077
private=$(mktemp -d)
uploaded=() lrt_rc=""
# shellcheck disable=SC2329 # the EXIT trap below invokes it
cleanup() {
	local status=$?
	rm -rf -- "$private"
	if ((${#uploaded[@]})); then
		if ((keep_inputs)); then
			note "--keep-inputs: left ${uploaded[*]}; delete them with: gcloud storage rm ${uploaded[*]}"
		elif [[ $lrt_rc == 75 ]]; then
			note "legion-remote-test exited 75 and its Job may run on, so the inputs stay: ${uploaded[*]}; delete them once the Job ends with: gcloud storage rm ${uploaded[*]}"
		elif gcloud storage rm "${uploaded[@]}" >/dev/null 2>&1; then
			note "deleted the inputs: ${uploaded[*]}"
		else
			note "could not delete the inputs; delete them with: gcloud storage rm ${uploaded[*]}"
			((status != 0)) || status=1
		fi
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mint() { # ROLE COMMAND FILE
	local rc=0
	note "minting the $1 token"
	bash -c "$2" >"$3" || rc=$?
	case $rc in
	0) return 0 ;;
	75) die "the $1 token's broker request still waits for approval (agent-secrets exit 75); run again once it is granted. The command was: $2" ;;
	77) die "the broker denied the $1 token (agent-secrets exit 77). The command was: $2" ;;
	*) die "the $1 token command failed (exit $rc). The command was: $2" ;;
	esac
}
# shape ROLE FILE: one line, a ghs_ installation token, no airlock placeholder. Says its length alone.
shape() {
	local value lines
	lines=$(wc -l <"$2")
	value=$(<"$2")
	[[ -n $value ]] || die "the $1 token command printed nothing"
	((lines <= 1)) && [[ $value != *$'\n'* ]] || die "the $1 token command printed more than one line"
	case $value in
	agent-secrets-placeholder-*)
		die "the $1 token is an airlock placeholder (prefix agent-secrets-placeholder-): it works only through this machine's broker proxy (HTTPS_PROXY), not in a remote pod. The broker profile serves no real value; ask for a profile that releases the token itself."
		;;
	ghs_*) note "$1 token: ${#value} characters, prefix ghs_ (a GitHub App installation token)" ;;
	*) die "the $1 token is no GitHub App installation token (prefix ghs_); its length is ${#value}" ;;
	esac
}
# preflight ROLE FILE: a read of the repository with that token alone.
preflight() {
	local answer status
	answer=$(printf 'Authorization: Bearer %s' "$(<"$2")" |
		curl -sS -H @- -H 'Accept: application/vnd.github+json' -w '\n%{http_code}' "https://api.github.com/repos/$repo") ||
		die "GET /repos/$repo with the $1 token failed"
	status=${answer##*$'\n'}
	answer=${answer%$'\n'*}
	[[ $status == 200 ]] || die "GET /repos/$repo with the $1 token answered HTTP $status: $(jq -r '.message // empty' <<<"$answer" 2>/dev/null)"
	jq -e --arg repo "$repo" --argjson legion "$LEGION_REPO_ID" \
		'(.full_name | ascii_downcase) == ($repo | ascii_downcase) and .id != $legion and .archived == false' <<<"$answer" >/dev/null ||
		die "GET /repos/$repo with the $1 token: $(jq -c '{full_name, id, archived}' <<<"$answer"); want full_name $repo, an id other than $LEGION_REPO_ID, archived false"
	note "$1 token reads $repo: $(jq -c '{full_name, id, archived, default_branch}' <<<"$answer")"
}

mint write "$write_cmd" "$private/write.token"
((!checks_separate)) || mint checks "$checks_cmd" "$private/checks.token"
mint author "$author_cmd" "$private/author.token"
shape write "$private/write.token"
((!checks_separate)) || shape checks "$private/checks.token"
shape author "$private/author.token"
if cmp -s "$private/$checks_file" "$private/author.token"; then
	die "the author token is the checks token: one App cannot approve its own pull request, so the author must be another App"
fi
preflight write "$private/write.token"
((!checks_separate)) || preflight checks "$private/checks.token"
preflight author "$private/author.token"
config_json >"$private/config.json"

input_args=()
for f in "${inputs[@]}"; do
	url="gs://$BUCKET/in/$object_dir/$f"
	sum=$(sha256sum "$private/$f" | cut -d' ' -f1)
	gcloud storage cp --if-generation-match=0 "$private/$f" "$url" >/dev/null 2>"$private/gcloud.err" ||
		die "upload of $url failed: $(tail -n 3 "$private/gcloud.err" | tr '\n' ' ')"
	uploaded+=("$url")
	generation=$(gcloud storage objects describe "$url" --format='value(generation)' 2>"$private/gcloud.err") ||
		die "cannot read the generation of $url: $(tail -n 3 "$private/gcloud.err" | tr '\n' ' ')"
	[[ $generation =~ ^[1-9][0-9]{0,18}$ ]] || die "$url has no usable generation: '$generation'"
	uploaded[-1]="$url#$generation"
	back=$(gcloud storage cat "$url#$generation" 2>"$private/gcloud.err" | sha256sum | cut -d' ' -f1)
	[[ $back == "$sum" ]] || die "$url#$generation reads back sha256 $back; the uploaded file has $sum"
	note "uploaded $url generation $generation sha256 $sum"
	input_args+=(--input "$f=$object_dir/$f#$generation@$sum")
done

note "starting legion-remote-test: run $run, log $out"
set +e
LEGION_REMOTE_TEST_SRC_BUNDLE=$src_bundle "$lrt" "${lrt_args[@]}" "${input_args[@]}" --sh "$pod_cmd"
lrt_rc=$?
set -e
note "legion-remote-test exited $lrt_rc; log $out"
exit "$lrt_rc"
