#!/usr/bin/env bash
set -euo pipefail

report=pi-durable-trial.json
evidence=
binaries=
only=
late=5
judge_only=
control=
machines=
address=127.0.0.1
model=anthropic/claude-sonnet-5-5
thinking=medium
gateway=${LEGION_TRIAL_GATEWAY:-}
token_file=${LEGION_TRIAL_GATEWAY_TOKEN_FILE:-}
image=${LEGION_TRIAL_IMAGE:-}

while [ $# -gt 0 ]; do
	case $1 in
	--report) report=$2 ;;
	--evidence) evidence=$2 ;;
	--binaries) binaries=$2 ;;
	--only) only=$2 ;;
	--late) late=$2 ;;
	--judge-only) judge_only=$2 ;;
	--control) control=$2 ;;
	--machines) machines=$2 ;;
	--address) address=$2 ;;
	--model) model=$2 ;;
	--thinking) thinking=$2 ;;
	--gateway) gateway=$2 ;;
	--token-file) token_file=$2 ;;
	--image) image=$2 ;;
	*)
		echo "pi-durable-trial.sh: $1 is no option of this script" >&2
		exit 2
		;;
	esac
	shift 2
done

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
trial=$here/pi-durable-trial
if [ -n "$judge_only" ]; then
	exec node "$trial/judge.ts" --evidence "$judge_only" --report "$report" ${control:+--control "$control"}
fi

[ -n "$gateway" ] && [ -n "$token_file" ] || {
	echo "pi-durable-trial.sh: name the model gateway (--gateway or LEGION_TRIAL_GATEWAY) and the file of its token (--token-file or LEGION_TRIAL_GATEWAY_TOKEN_FILE)" >&2
	exit 2
}
root=$(cd -- "$here/../.." && pwd)
work=${evidence:-$(mktemp -d "${TMPDIR:-/tmp}/pi-durable-trial.XXXXXX")}
mkdir -p "$work"
echo "pi-durable-trial.sh: its evidence is in $work" >&2

postgres=
for candidate in /usr/lib/postgresql/*/bin; do
	[ -x "$candidate/postgres" ] && postgres=$candidate
done
[ -n "$postgres" ] || {
	echo "pi-durable-trial.sh: this machine has no PostgreSQL server under /usr/lib/postgresql/*/bin" >&2
	exit 1
}

binaries=${binaries:-$work/bin}
mkdir -p "$binaries"
if [ ! -x "$binaries/answer-trial" ]; then
	echo "pi-durable-trial.sh: building the daemon's answer runner and legion" >&2
	(cd "$root/packages/daemon" && go build -trimpath -buildvcs=false -o "$binaries/" ./cmd/legion ./internal/pidurabletrial/cmd/answer-trial)
fi
[ -d "$trial/node_modules" ] || (cd "$trial" && npm ci --ignore-scripts --no-audit --no-fund >&2)
[ -s "$work/legion-tools.json" ] || (cd "$root/scripts" && bun run e2e/pi-durable-trial/legion-tools.ts) >"$work/legion-tools.json"

omp=${LEGION_TRIAL_OMP:-$(command -v omp)}
[ -x "$omp.real" ] && omp=$omp.real
gh=${LEGION_TRIAL_GH:-/usr/local/libexec/gh-real}
[ -x "$gh" ] || gh=$(command -v gh)
key=${LEGION_TRIAL_KEY:-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')}

node "$trial/trial.ts" \
	--evidence "$work" --key "$key" --legion-tools "$work/legion-tools.json" \
	--gateway "$gateway" --token-file "$token_file" --model "$model" --thinking "$thinking" \
	--postgres "$postgres" --rivet "$trial/node_modules/@rivetkit/engine-cli-linux-x64-musl/rivet-engine" \
	--omp "$omp" --answer-trial "$binaries/answer-trial" --legion "$binaries/legion" --gh "$gh" \
	${only:+--only "$only"} ${machines:+--machines "$machines"} ${image:+--image "$image"} --address "$address" --late "$late"

node "$trial/judge.ts" --evidence "$work" --report "$report" ${control:+--control "$control"}
