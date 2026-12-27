#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out-sweep
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-out-fakes.sh
. "$lib/daemon-go-job-out-fakes.sh"
daemon_go_out_fixture

tmp="$scratch/a tmp"
mkdir -p "$tmp" "$scratch/held" "$scratch/lockless" "$scratch/unremovable"

cat >"$scratch/held/bazel" <<'BASH'
#!/usr/bin/env bash
rules=$("${0%/held/bazel}/bin/bazel" "$@")
readlink /proc/self/ns/pid >"$FAKE_CALLS/held-pid-ns"
echo held >&2
read -r _
printf '%s\n' "$rules"
BASH
printf '#!/usr/bin/env bash\nexit 1\n' >"$scratch/lockless/flock"
cat >"$scratch/unremovable/rm" <<BASH
#!/usr/bin/env bash
case "\$*" in *daemon-go-job.stuck/tree.index*)
  if flock -n "$tmp/daemon-go-job.stuck/client.lock" true; then lock=free; else lock=held; fi
  echo "rm: cannot remove 'stuck', its lock is \$lock" >&2
  exit 1 ;;
esac
exec "$(command -v rm)" "\$@"
BASH
chmod +x "$scratch/held/bazel" "$scratch/lockless/flock" "$scratch/unremovable/rm"

hold() {
  local name=$1 before line
  shift
  before=$(census "$tmp")
  coproc held {
    [ "$#" = 0 ] || git_env=("$@" "${git_env[@]}")
    TMPDIR=$tmp PATH="$scratch/held:$PATH" client --dry-run --ref HEAD~1 --step 'script:scripts/e2e/guard.sh' --out "$scratch/$name-out" 2>&1
  }
  held_job=$!
  exec {release}>&"${held[1]}" {output}<&"${held[0]}"
  while IFS= read -r line && [ "$line" != held ]; do printf '%s\n' "$line"; done <&"$output" >"$scratch/$name.log"
  [ "$line" = held ] || { echo "FAIL the $name client ended before its Bazel query" >&2; cat "$scratch/$name.log" >&2; exit 1; }
  running=$tmp/$(leaks "$tmp" "$before")
}
finish() {
  echo >&"$release"
  cat <&"$output" >/dev/null
  exec {release}>&- {output}<&-
}
ended() {
  held_status=0
  wait "$held_job" || held_status=$?
}
left() {
  mkdir "$tmp/daemon-go-job.$1"
  : >"$tmp/daemon-go-job.$1/tree.index"
  : >"$tmp/daemon-go-job.$1/client.lock"
}
aged() { find "$1" -exec touch -h -d "$2 ago" {} +; }
there() { if [ -e "$1" ] || [ -L "$1" ]; then echo kept; else echo removed; fi; }
logged() { if grep -qF -- "$2" "$scratch/$1.log"; then echo logged; else echo 'not logged'; fi; }

left dead-early
aged "$tmp/daemon-go-job.dead-early" '61 minutes'
hold lockless env PATH="$scratch/lockless:$scratch/held:$PATH"
expect 'a client that cannot lock: it leaves no client.lock' "$(there "$running/client.lock")" removed
expect 'a client that cannot lock: it warns of it' "$(logged lockless "warning: cannot lock $running,")" logged
expect "a client that cannot lock: a dead client's directory stays" "$(there "$tmp/daemon-go-job.dead-early")" kept
finish
ended
expect 'a client that cannot lock: it renders the Job' "$held_status" 0

hold namespace unshare --user --map-root-user --pid --fork
expect 'a client in another PID namespace: it runs in one' \
  "$([ "$(<"$FAKE_CALLS/held-pid-ns")" != "$(readlink /proc/self/ns/pid)" ] && echo another || echo same)" another
aged "$running" '13 hours'
placed "$scratch" beside-namespace "$tmp" --out "$scratch/beside-namespace-out"
expect 'a client beside one in another PID namespace: it renders the Job' "$status" 0
expect 'a running client in another PID namespace, unchanged for 13 hours: its directory stays' "$(there "$running")" kept
finish
ended
expect 'a client in another PID namespace: it renders the Job' "$held_status" 0
expect 'a client in another PID namespace: it removes its directory when it ends' "$(there "$running")" removed

hold killed
for name in dead unreadable unlocked linked-lock; do left "$name"; done
mkdir "$tmp/daemon-go-job.unreadable/closed"
rm "$tmp/daemon-go-job.unlocked/client.lock"
mv "$tmp/daemon-go-job.linked-lock/client.lock" "$scratch/a-lock"
ln -s "$scratch/a-lock" "$tmp/daemon-go-job.linked-lock/client.lock"
cp -r "$tmp/daemon-go-job.dead" "$scratch/linked"
ln -s "$scratch/linked" "$tmp/daemon-go-job.x"
for name in dead unreadable linked-lock x; do aged "$tmp/daemon-go-job.$name" '61 minutes'; done
aged "$scratch/linked" '61 minutes'
aged "$tmp/daemon-go-job.unlocked" '400 days'
aged "$running" '13 hours'
chmod 000 "$tmp/daemon-go-job.unreadable/closed"
placed "$scratch" beside-running "$tmp" --out "$scratch/beside-running-out"
[ ! -d "$tmp/daemon-go-job.unreadable/closed" ] || chmod 700 "$tmp/daemon-go-job.unreadable/closed"
expect 'a client beside the directories of others: it renders the Job' "$status" 0
expect 'a running client, unchanged for 13 hours: its directory stays' "$(there "$running")" kept
expect 'a lock nobody holds, unchanged for 61 minutes: the directory is removed' "$(there "$tmp/daemon-go-job.dead")" removed
expect 'a lock nobody holds, unchanged for 61 minutes: the client names the directory' \
  "$(logged beside-running "removed $tmp/daemon-go-job.dead,")" logged
expect 'a directory the client cannot read whole: it stays' "$(there "$tmp/daemon-go-job.unreadable")" kept
expect 'a directory the client cannot read whole: the client warns of it' \
  "$(logged beside-running "warning: kept $tmp/daemon-go-job.unreadable,")" logged
expect 'no client.lock, unchanged for 400 days: the directory stays' "$(there "$tmp/daemon-go-job.unlocked/tree.index")" kept
expect 'a client.lock that is a symbolic link: the directory stays' "$(there "$tmp/daemon-go-job.linked-lock/tree.index")" kept
expect 'a symbolic link to a directory with a lock nobody holds: the link stays' "$(there "$tmp/daemon-go-job.x")" kept
expect 'a symbolic link to a directory with a lock nobody holds: what it names stays' "$(there "$scratch/linked/tree.index")" kept

pkill -KILL -P "$held_job"
ended
expect 'the running client is killed' "$held_status" 137
aged "$running" '61 minutes'
placed "$scratch" beside-orphan "$tmp" --out "$scratch/beside-orphan-out"
expect 'a killed client whose Bazel still runs, unchanged for 61 minutes: its directory stays' "$(there "$running")" kept
finish

left stuck
aged "$tmp/daemon-go-job.stuck" '61 minutes'
aged "$running" '61 minutes'
aged "$running/tree.index" '10 minutes'
PATH="$scratch/unremovable:$PATH" placed "$scratch" after-kill "$tmp" --out "$scratch/after-kill-out"
expect 'a client after the kill: it renders the Job' "$status" 0
expect 'a killed client, one file changed 10 minutes ago: its directory stays' "$(there "$running")" kept
expect 'a directory the client cannot remove: the client warns of it' \
  "$(logged after-kill "warning: cannot remove $tmp/daemon-go-job.stuck,")" logged
expect 'a directory the client cannot remove: the client holds its lock while it removes it' \
  "$(logged after-kill "'stuck', its lock is held")" logged
expect 'a directory the client cannot remove: it keeps its lock file for the next client' "$(there "$tmp/daemon-go-job.stuck/client.lock")" kept

aged "$running" '61 minutes'
placed "$scratch" hour-after-kill "$tmp" --out "$scratch/hour-after-kill-out"
expect 'a client an hour after the kill: it renders the Job' "$status" 0
expect 'a killed client, unchanged for 61 minutes: its directory is removed' "$(there "$running")" removed

exit "$failed"
