#!/usr/bin/env bash
# forced-serve.sh <request prefix>: the serve loop of a warm build Job of forced-job.sh version 2.
# It serves the requests written under the prefix in seq order, one at a time. Each request is one
# run of one entry beside this script, in the checked-out tree of the commit it names, and the run's
# status goes into the Job's log between frame lines that the caller reads.
#
#   forced-serve.sh gs://<bucket>/<path>/
#
# It runs in the runner's --sh command, from the inputs commit that the command fetched, so this
# script's directory is that commit's proof-inputs/ and its parent is the inputs checkout. RT_ROOT
# is the runner's checkout of --ref, the Job's HEAD, and RT_SECOND_ROOT, where it is set, the
# runner's checkout of --second-ref, the Job's BASE. The runner checked both, so the loop takes HEAD,
# BASE and the inputs commit from the three checkouts as it starts.
#
# A request is the object <prefix><seq>.json, seq from 1. The loop polls the next seq every 2 s,
# reads the object at the generation it found, and prints
#
#   FORCED-SERVE-BEGIN <seq> <generation> <sha256 of the bytes it read>
#
# A request of version 1 is {"v":1,"seq":<seq>,"nonce":<32 hex>,"commit":<40 hex>,"inputs":<40 hex>,
# "entry":<entry>,"args":[<strings>]}, or {"v":1,"seq":<seq>,"stop":true}. The loop runs nothing for
# a request that is not version 1 JSON, whose entry is not forced-run.sh, late-verdict-replay.sh or
# goroot-replay.sh, whose args hold a line break, whose commit is neither HEAD nor BASE, whose
# tree's HEAD is not that commit, whose inputs is not the inputs commit, whose path argument is
# absolute, holds .. or names nothing under proof-inputs/, or that gives forced-run.sh --parse, which
# reads a saved output and which no control uses:
#
#   FORCED-SERVE-EXIT <seq> <generation> <nonce, or - where it has none> refused <reason>
#
# Otherwise it runs `bash <this directory>/<entry> <args>` once, the arguments as an array, with
# each path argument rewritten to <this directory>/<path>:
#   forced-run.sh           in the tree's root; the forcing file, the fifth argument after
#                           forced-run.sh's options (version 1's index rule);
#   late-verdict-replay.sh  in the tree's packages/envoy; its patch, the first argument after its
#                           own options, and the value of each --extra-forcing. Before the first such
#                           run in a tree, the loop downloads there, with the network, the nats.go
#                           module that the script reads offline, and prints the download's status;
#   goroot-replay.sh        in the tree's root, with TMPDIR a fresh directory under the loop's own
#                           TMPDIR; its control directory, the fifth argument from the end.
# Each line of the run's output, and of the download's, comes out after `| `, so no such line reads
# as a frame. The loop's own lines and the heartbeat take turns on a lock, so neither cuts the other.
# A line of the run, a third writer, can still take a heartbeat line inside it where it does not
# reach the log in one whole write: on a Linux pipe a write of more than 4096 bytes (PIPE_BUF), and
# under gVisor shorter ones too, while the pipe is full. The rest of that line then has no `| `. A
# BEGIN or END line of the call needs its generation, and its EXIT line also its nonce, neither of
# which an entry is given, so that rest gives no status. At worst it ends the call 3, as a
# follow-stall line does, or reads as the loop's own end line, so that the next call stops the Job
# and its rows become 3 attempts. Then it prints
#
#   FORCED-SERVE-EXIT <seq> <generation> <nonce> <status>
#   FORCED-SERVE-END <seq> <generation>
#
# The status is the entry's exit, 125 where the run's directory cannot be entered, and the word
# unknown where the loop cannot read the exit back; neither of the last two is a verdict. A download
# that exits other than 0 runs nothing: the loop prints `FORCED-SERVE-EXIT <seq> <generation> <nonce>
# fetch-failed` and the END line, and the next late-verdict-replay.sh run in that tree downloads
# again. A failure of the Job's own that is no defect of the request, such as a tree whose HEAD git
# cannot read, args that cannot be read back, a tree with no packages/envoy or a TMPDIR for
# goroot-replay.sh that cannot be made, runs nothing either and prints `FORCED-SERVE-EXIT <seq>
# <generation> <nonce> failed <reason>`. None of fetch-failed, failed, unknown and 125 is a verdict
# or a refusal.
#
# A stop request prints its BEGIN and END and ends the loop with 0, and so does no request for
# 600 s: a generation read that answers that the object does not exist, 600 s or more after the last
# request. After a failed read, of the generation or of the bytes, the loop reads again, however
# long it has had no request, so that it never ends with a request unread. The costs, where the store
# never answers: the loop keeps its Job until the next call's stop request, which it cannot read
# either, so the call sends that Job's runner SIGTERM after its stop's waits, and the runner's 143
# makes every unrecorded row of that Job a 3 attempt. Where the next call comes within the idle rule
# of forced-job.sh, the routing gives it the Job and its create lands, but the loop cannot read it;
# the heartbeat keeps the call's silence rule quiet, so the call ends 3 only at its deadline, about
# 7200 s after its create, and retires the Job, with the same 143. Where no call comes, as after a
# lane's last row, the unreadable stop request from forced-job.sh --stop-lane cannot end the loop:
# it ends at the SIGTERM sent after that stop's waits, or at the runner's 43200 s deadline.
# A process of the loop's own prints FORCED-SERVE-ALIVE every 30 s for the loop's whole life, so
# neither a slow read nor a long run holds the heartbeat back.
#
# The loop reads each object through the storage JSON API, with an access token of the Job pod's own
# account from the metadata server, read for each call, which goes to curl on standard input; a read
# that the store answers 401 is made once more with a new token. It lists no objects. With
# FORCED_SERVE_STORE_DIR set, a local directory stands in for the bucket: gs://<bucket>/<name> is
# the symbolic link $FORCED_SERVE_STORE_DIR/<bucket>/<name>, whose target, <base name>@<generation>
# in the same directory, holds the bytes. FORCED_SERVE_TEST_SCALE, a positive number, multiplies
# every wait.
#
# Exit: 0 after a stop request or the idle limit; 3 when the store refuses the Job's account a read
# (HTTP 401 with a second token too, or 403); 4 before any read, for no prefix or one that is not
# gs://<bucket>/<path>/, a FORCED_SERVE_TEST_SCALE that is not a positive number, an RT_ROOT,
# RT_SECOND_ROOT or inputs checkout whose HEAD git cannot read, or no work directory under TMPDIR.

set -u

refuse() {
	printf 'forced-serve: refused: %s\n' "$*"
	exit 4
}

[ $# -eq 1 ] || refuse "want one argument, the request prefix gs://<bucket>/<path>/, not $#"
prefix=$1
[[ $prefix =~ ^gs://([a-z0-9][-a-z0-9_.]*[a-z0-9])/(([A-Za-z0-9._-]+/)+)$ ]] ||
	refuse "the request prefix '$prefix' is not gs://<bucket>/<path>/"
bucket=${BASH_REMATCH[1]} path=${BASH_REMATCH[2]}
case /$path in */./* | */../*) refuse "the request prefix '$prefix' holds a . or .. segment" ;; esac

scale=${FORCED_SERVE_TEST_SCALE:-1}
[[ $scale =~ ^([0-9]+\.?[0-9]*|\.[0-9]+)$ && $scale =~ [1-9] ]] ||
	refuse "FORCED_SERVE_TEST_SCALE is '$scale', not a positive number"
# wait_ms <seconds>: the wait, scaled, in whole milliseconds, at least 1.
wait_ms() { awk -v s="$1" -v k="$scale" 'BEGIN { v = int(s * k * 1000 + 0.5); print (v < 1 ? 1 : v) }'; }
secs() { awk -v m="$1" 'BEGIN { printf "%g", m / 1000 }'; }
poll_ms=$(wait_ms 2) alive_ms=$(wait_ms 30) idle_ms=$(wait_ms 600)
poll_s=$(secs "$poll_ms") alive_s=$(secs "$alive_ms") idle_s=$(secs "$idle_ms")

here=$(cd -P -- "$(dirname -- "$0")" && pwd -P) || refuse "cannot find this script's directory"
inputs_root=${here%/*}
inputs=$(git -C "$inputs_root" rev-parse --verify --quiet HEAD) ||
	refuse "git cannot read the HEAD of the inputs checkout $inputs_root"
[ -n "${RT_ROOT:-}" ] || refuse "RT_ROOT, the runner's checkout of --ref, is not set"
head_tree=$(cd -P -- "$RT_ROOT" 2>/dev/null && pwd -P) && head=$(git -C "$head_tree" rev-parse --verify --quiet HEAD) ||
	refuse "git cannot read the HEAD of RT_ROOT ($RT_ROOT)"
base="" base_tree=""
if [ -n "${RT_SECOND_ROOT:-}" ]; then
	base_tree=$(cd -P -- "$RT_SECOND_ROOT" 2>/dev/null && pwd -P) && base=$(git -C "$base_tree" rev-parse --verify --quiet HEAD) ||
		refuse "git cannot read the HEAD of RT_SECOND_ROOT ($RT_SECOND_ROOT)"
fi
tmp_root=${TMPDIR:-/tmp}
work=$(mktemp -d "$tmp_root/forced-serve.XXXXXX") || refuse "cannot make a work directory under $tmp_root"
trap 'rm -rf -- "$work"' EXIT

# store_generation <name>: gen is the generation of the live object, empty where there is none. It
# returns 2 for a read that failed and 3 for a refusal of the Job's account, with the answer in code.
# store_read <name> <generation> <file>: the object's bytes at that generation. It returns 3 for a
# refusal of the Job's account, as store_generation does, and 1 for any other failure, with the
# answer in code.
if [ -n "${FORCED_SERVE_STORE_DIR:-}" ]; then
	store_generation() {
		local link=$FORCED_SERVE_STORE_DIR/$bucket/$1 target
		gen="" code=200
		[ -L "$link" ] || return 0
		target=$(readlink -- "$link") || return 2
		gen=${target##*@}
		[[ $gen =~ ^[0-9]+$ ]] || {
			gen=""
			return 2
		}
	}
	store_read() {
		local object=$FORCED_SERVE_STORE_DIR/$bucket/$1
		cat -- "${object%/*}/${1##*/}@$2" >"$3" 2>/dev/null || {
			code=000
			return 1
		}
	}
else
	token() {
		tok=$(curl -fsS --max-time 10 --retry 3 -H 'Metadata-Flavor: Google' \
			http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token 2>/dev/null |
			jq -r '.access_token // empty' 2>/dev/null)
		[ -n "$tok" ]
	}
	# authed <curl arguments...>: code is the store's answer to one call with a token read for it, 000
	# for none. A token can lapse between its read and its use, and the store refuses a lapsed one with
	# 401 and nothing done, so a 401 makes the call once more with a new token.
	authed() {
		local try
		code=000
		for try in 1 2; do
			token || return 1
			code=$(printf 'Authorization: Bearer %s\n' "$tok" | curl -sS -w '%{http_code}' -H @- "$@" 2>/dev/null) || code=000
			[ "$code" = 401 ] || return 0
		done
	}
	store_generation() {
		gen=""
		authed --max-time 30 -o "$work/meta" "https://storage.googleapis.com/storage/v1/b/$bucket/o/${1//\//%2F}?fields=generation" ||
			return 2
		case $code in
		200)
			gen=$(jq -r '.generation // empty' "$work/meta" 2>/dev/null)
			[[ $gen =~ ^[0-9]+$ ]] || {
				gen=""
				return 2
			}
			;;
		404) ;;
		401 | 403) return 3 ;;
		*) return 2 ;;
		esac
	}
	store_read() {
		authed --max-time 60 -o "$3" "https://storage.googleapis.com/storage/v1/b/$bucket/o/${1//\//%2F}?alt=media&generation=$2" ||
			return 1
		case $code in
		200) ;;
		401 | 403) return 3 ;;
		*) return 1 ;;
		esac
	}
fi

now_ms() {
	local t=${EPOCHREALTIME/[.,]/}
	now=$((10#$t / 1000))
}

# run_framed <directory> <command...>: the command once, in the directory, with standard input from
# /dev/null and each line of its output after "| ". status is its exit; 125 where the directory
# cannot be entered, and unknown where the exit cannot be read back, so neither reads as a verdict.
run_framed() {
	local wd=$1 pid
	shift
	rm -f -- "$work/status"
	{
		exec {print_lock}>&-
		(cd -- "$wd" || exit 125; exec "$@") </dev/null 2>&1 | awk '{ print "| " $0; fflush() }'
		{ printf '%s\n' "${PIPESTATUS[0]}" >"$work/status"; } 2>/dev/null
	} &
	pid=$!
	wait "$pid"
	status=$(cat -- "$work/status" 2>/dev/null)
	[[ $status =~ ^[0-9]+$ ]] || status=unknown
}

# inside <path>: rewritten is <this directory>/<path>, for an argument that names a file or a
# directory of proof-inputs/; it fails, with the reason in reason, for an absolute path, one that
# holds .. or one that names nothing there.
inside() {
	case $1 in
	'') reason="an empty path argument" ;;
	/*) reason="the path argument '$1' is absolute" ;;
	*..*) reason="the path argument '$1' holds .." ;;
	*) [ -e "$here/$1" ] || reason="the path argument '$1' names nothing under proof-inputs/" ;;
	esac
	[ -z "$reason" ] || return 1
	rewritten=$here/$1
}

refused() { say "FORCED-SERVE-EXIT $seq $gen $nonce refused $1" "FORCED-SERVE-END $seq $gen"; }
failed() { say "FORCED-SERVE-EXIT $seq $gen $nonce failed $1" "FORCED-SERVE-END $seq $gen"; }

declare -A fetched=()
# serve: the request in $work/request, read at seq and gen; it returns 10 for a stop request.
serve() {
	local sha verdict tree wd entry count i k
	local -a args=() run=()
	sha=$(sha256sum <"$work/request")
	sha=${sha%% *}
	say "FORCED-SERVE-BEGIN $seq $gen $sha"
	nonce=-
	if ! jq -e -s 'length == 1 and (.[0] | type) == "object"' "$work/request" >/dev/null 2>&1; then
		refused "the request is not one JSON object"
		return 0
	fi
	{
		read -r nonce
		read -r verdict
	} < <(jq -r --argjson seq "$seq" '
		def hex($n): type == "string" and test("^[0-9a-f]{\($n)}$");
		def entries: ["forced-run.sh", "late-verdict-replay.sh", "goroot-replay.sh"];
		(if (.nonce | hex(32)) then .nonce else "-" end),
		(if .v != 1 then "bad the request is not of version 1 (v is \(.v | tojson))"
		elif .seq != $seq then "bad the request names seq \(.seq | tojson) in the object of seq \($seq)"
		elif .stop == true then (if (keys - ["seq", "stop", "v"]) == [] then "stop" else "bad a stop request with other fields" end)
		elif (.nonce | hex(32)) | not then "bad the nonce is not 32 hex digits"
		elif (.commit | hex(40)) | not then "bad the commit is not 40 hex digits"
		elif (.inputs | hex(40)) | not then "bad the inputs commit is not 40 hex digits"
		elif (.entry | type) != "string" then "bad the request names no entry"
		elif (.entry as $e | entries | any(.[]; . == $e)) | not then "bad the entry \(.entry | tojson) is not forced-run.sh, late-verdict-replay.sh or goroot-replay.sh"
		elif (.args | type) != "array" then "bad args is \(.args | type), not an array"
		elif (.args | all(type == "string")) | not then "bad args holds a value that is not a string"
		elif (.args | any(explode | any(. == 10 or . == 13 or . == 0))) then "bad an argument holds a line break or a NUL"
		else "run \(.commit) \(.inputs) \(.entry) \(.args | length)" end)' "$work/request" 2>/dev/null)
	case $verdict in
	stop)
		say "FORCED-SERVE-END $seq $gen" "forced-serve: stop request $seq: the loop ends"
		return 10
		;;
	run\ *) ;;
	bad\ *)
		refused "${verdict#bad }"
		return 0
		;;
	*)
		refused "the request cannot be read"
		return 0
		;;
	esac
	read -r _ commit req_inputs entry count <<<"$verdict"
	if [ "$commit" = "$head" ]; then
		tree=$head_tree
	elif [ -n "$base" ] && [ "$commit" = "$base" ]; then
		tree=$base_tree
	else
		refused "the commit $commit is neither HEAD $head nor BASE ${base:-(none)}"
		return 0
	fi
	if ! k=$(git -C "$tree" rev-parse --verify --quiet HEAD); then
		failed "git cannot read the HEAD of $tree"
		return 0
	fi
	if [ "$k" != "$commit" ]; then
		refused "the HEAD of $tree is $k, not $commit"
		return 0
	fi
	if [ "$req_inputs" != "$inputs" ]; then
		refused "the inputs commit $req_inputs is not the fetched $inputs"
		return 0
	fi
	mapfile -t args < <(jq -r '.args[]' "$work/request")
	if [ "${#args[@]}" -ne "$count" ]; then
		failed "args holds $count values, and ${#args[@]} were read"
		return 0
	fi
	reason=""
	wd=$tree
	case $entry in
	forced-run.sh)
		i=0
		while [ "$i" -lt "${#args[@]}" ]; do
			case ${args[i]} in
			--inverted | --race) i=$((i + 1)) ;;
			--timeout | --wall | --test-file | --require | --forbid) i=$((i + 2)) ;;
			--timeout=* | --wall=* | --test-file=* | --require=* | --forbid=*) i=$((i + 1)) ;;
			--parse)
				reason="forced-run.sh's --parse reads a saved output and runs no test; no control uses it"
				break
				;;
			--) i=$((i + 1)) && break ;;
			*) break ;;
			esac
		done
		k=$((i + 4))
		if [ -z "$reason" ] && [ "$k" -lt "${#args[@]}" ]; then
			inside "${args[k]}" && args[k]=$rewritten
		fi
		;;
	late-verdict-replay.sh)
		wd=$tree/packages/envoy
		i=0
		while [ "$i" -lt "${#args[@]}" ] && [ -z "$reason" ]; do
			case ${args[i]} in
			--source) i=$((i + 2)) ;;
			--extra-forcing)
				if [ $((i + 1)) -lt "${#args[@]}" ] && inside "${args[i + 1]}"; then args[i + 1]=$rewritten; fi
				i=$((i + 2))
				;;
			*) break ;;
			esac
		done
		if [ -z "$reason" ] && [ "$i" -lt "${#args[@]}" ]; then
			inside "${args[i]}" && args[i]=$rewritten
		fi
		;;
	goroot-replay.sh)
		k=$((${#args[@]} - 5))
		if [ "$k" -ge 0 ]; then
			inside "${args[k]}" && args[k]=$rewritten
		fi
		;;
	esac
	if [ -n "$reason" ]; then
		refused "$reason"
		return 0
	fi
	if [ ! -d "$wd" ]; then
		failed "the tree $tree has no ${wd#"$tree"/}"
		return 0
	fi
	run=(bash "$here/$entry" "${args[@]}")
	if [ "$entry" = goroot-replay.sh ]; then
		if ! k=$(mktemp -d "$tmp_root/goroot-replay-tmp.XXXXXX"); then
			failed "cannot make a TMPDIR for goroot-replay.sh under $tmp_root"
			return 0
		fi
		run=(env "TMPDIR=$k" "${run[@]}")
	fi
	if [ "$entry" = late-verdict-replay.sh ] && [ -z "${fetched[$tree]:-}" ]; then
		# shellcheck disable=SC2016 # the download's shell expands $v
		run_framed "$wd" bash -c 'v=$(go list -m -f "{{.Version}}" github.com/nats-io/nats.go) && go mod download -json "github.com/nats-io/nats.go@$v"'
		say "forced-serve: module fetch in $wd exited $status"
		if [ "$status" != 0 ]; then
			say "FORCED-SERVE-EXIT $seq $gen $nonce fetch-failed" "FORCED-SERVE-END $seq $gen"
			return 0
		fi
		fetched[$tree]=1
	fi
	run_framed "$wd" "${run[@]}"
	say "FORCED-SERVE-EXIT $seq $gen $nonce $status" "FORCED-SERVE-END $seq $gen"
}

printf 'forced-serve: requests under %s; HEAD %s, BASE %s, inputs %s\n' "$prefix" "$head" "${base:-(none)}" "$inputs"
printf 'forced-serve: waits: poll %s s, heartbeat %s s, idle %s s\n' "$poll_s" "$alive_s" "$idle_s"
loop=$$
# The loop's own lines from here on and the heartbeat's take turns on the lock of print.lock, each
# writer on a descriptor of its own, so that neither cuts a line of the other. No other process
# keeps the loop's descriptor (the heartbeat and each run close it), so a lock that the loop holds
# as it dies goes with it.
exec {print_lock}>>"$work/print.lock" || refuse "cannot open $work/print.lock"
# say <line>...: the lines, each whole, between the heartbeat's.
say() {
	flock "$print_lock"
	printf '%s\n' "$@"
	flock -u "$print_lock"
}
# The heartbeat is a process of its own for the loop's whole life, so neither a slow read nor a long
# run holds it back; it ends with the loop.
(
	exec {print_lock}>&-
	trap 'kill "$tick" 2>/dev/null; exit 0' TERM
	exec {beat_lock}>>"$work/print.lock"
	while :; do
		sleep "$alive_s" &
		tick=$!
		wait "$tick"
		kill -0 "$loop" 2>/dev/null || exit 0
		flock "$beat_lock"
		printf 'FORCED-SERVE-ALIVE\n'
		flock -u "$beat_lock"
	done
) &
ticker=$!
trap 'kill "$ticker" 2>/dev/null; rm -rf -- "$work"' EXIT
trap 'exit 143' TERM
now_ms
last_request=$now failed_note=0
seq=1
while :; do
	name=$path$seq.json
	store_generation "$name"
	rc=$?
	if [ "$rc" -eq 3 ]; then
		say "forced-serve: the read of gs://$bucket/$name answered HTTP $code: the Job's account may not read the request"
		exit 3
	fi
	now_ms
	if [ "$rc" -ne 0 ] && [ $((now - failed_note)) -ge 60000 ]; then
		say "forced-serve: the read of gs://$bucket/$name failed (HTTP $code); the loop reads it again"
		failed_note=$now
	fi
	if [ -n "$gen" ]; then
		store_read "$name" "$gen" "$work/request"
		read_rc=$?
		if [ "$read_rc" -eq 0 ]; then
			serve
			[ $? -ne 10 ] || exit 0
			seq=$((seq + 1))
			now_ms
			last_request=$now
			continue
		fi
		if [ "$read_rc" -eq 3 ]; then
			say "forced-serve: the read of gs://$bucket/$name answered HTTP $code: the Job's account may not read the request"
			exit 3
		fi
		now_ms
		if [ $((now - failed_note)) -ge 60000 ]; then
			say "forced-serve: the read of the bytes of gs://$bucket/$name at generation $gen failed (HTTP $code); the loop reads it again"
			failed_note=$now
		fi
	fi
	if [ "$rc" -eq 0 ] && [ -z "$gen" ] && [ $((now - last_request)) -ge "$idle_ms" ]; then
		say "forced-serve: no request for $idle_s s: the loop ends"
		exit 0
	fi
	sleep "$poll_s"
done
