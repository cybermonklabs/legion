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
mkdir -p "$tmp" "$scratch/held" "$scratch/unremovable" "$scratch/linked"

cat >"$scratch/held/bazel" <<'BASH'
#!/usr/bin/env bash
"${0%/held/bazel}/bin/bazel" "$@" >/dev/null
echo held >&2
read -r _
BASH
cat >"$scratch/unremovable/rm" <<BASH
#!/usr/bin/env bash
case "\$*" in *daemon-go-job.stuck*) echo "rm: cannot remove 'stuck'" >&2; exit 1 ;; esac
exec "$(command -v rm)" "\$@"
BASH
chmod +x "$scratch/held/bazel" "$scratch/unremovable/rm"

left() {
  mkdir -p "$tmp/daemon-go-job.$1"
  : >"$tmp/daemon-go-job.$1/tree.index"
  [ -z "${2:-}" ] || printf '%s\n' "$2" >"$tmp/daemon-go-job.$1/client"
}
aged() { find "$1" -exec touch -d '13 hours ago' {} +; }
there() { if [ -e "$1" ] || [ -L "$1" ]; then echo kept; else echo removed; fi; }

coproc held { TMPDIR=$tmp PATH="$scratch/held:$PATH" client --dry-run --ref HEAD~1 --step 'script:scripts/e2e/guard.sh' --out "$scratch/killed" 2>&1; }
held_job=$!
exec {release}>&"${held[1]}"
while IFS= read -r line && [ "$line" != held ]; do printf '%s\n' "$line" >&2; done <&"${held[0]}"
running=$(find "$tmp" -mindepth 1 -maxdepth 1 -name 'daemon-go-job.*')
read -r pid start boot pid_ns <"$running/client"
exec {unreaped}< <(bash -c 'cut -d " " -f 1,22 "/proc/$$/stat"' & exec tail --pid=$$ -f /dev/null)
unreaped_parent=$!
read -r unreaped_pid unreaped_start <&"$unreaped"
while [ -e "/proc/$unreaped_pid" ] && ! grep -qF ') Z ' "/proc/$unreaped_pid/stat"; do sleep 0.1; done

left reused "$pid $((start + 1)) $boot $pid_ns"
left unreaped "$unreaped_pid $unreaped_start $boot $pid_ns"
left rebooted "$pid $start 00000000-0000-0000-0000-000000000000 $pid_ns"
left elsewhere "$pid $((start + 1)) $boot pid:[1]"
left elsewhere-old "$pid $((start + 1)) $boot pid:[1]"
left unrecorded
left unrecorded-old
left torn-old "$pid $start"
mkdir "$tmp/daemon-go-job.evidence"
: >"$tmp/daemon-go-job.evidence/verdict.tsv"
cp -r "$tmp/daemon-go-job.rebooted/." "$scratch/linked"
ln -s "$scratch/linked" "$tmp/daemon-go-job.x"
for old in "$tmp/daemon-go-job.elsewhere-old" "$tmp/daemon-go-job.unrecorded-old" "$tmp/daemon-go-job.torn-old" "$tmp/daemon-go-job.evidence"; do
  aged "$old"
done

placed "$scratch" beside-running "$tmp" --out "$scratch/beside-running-out"
expect 'a client beside the directories of others: it renders the Job' "$status" 0
expect "a running client's directory stays" "$(there "$running")" kept
expect 'a recorded process id that another process has now: the directory is removed' "$(there "$tmp/daemon-go-job.reused")" removed
expect 'a recorded process that ended and that its parent has not reaped: the directory is removed' "$(there "$tmp/daemon-go-job.unreaped")" removed
expect 'a record of another boot: the directory is removed' "$(there "$tmp/daemon-go-job.rebooted")" removed
expect 'a record of another PID namespace, changed within 12 hours: the directory stays' "$(there "$tmp/daemon-go-job.elsewhere")" kept
expect 'a record of another PID namespace, unchanged for 13 hours: the directory is removed' "$(there "$tmp/daemon-go-job.elsewhere-old")" removed
expect 'no record, changed within 12 hours: the directory stays' "$(there "$tmp/daemon-go-job.unrecorded")" kept
expect 'no record, unchanged for 13 hours: the directory is removed' "$(there "$tmp/daemon-go-job.unrecorded-old")" removed
expect 'half a record, unchanged for 13 hours: the directory is removed' "$(there "$tmp/daemon-go-job.torn-old")" removed
expect "an old directory that holds nothing of a client's: it stays" "$(there "$tmp/daemon-go-job.evidence/verdict.tsv")" kept
expect 'a symbolic link to a directory with a record of another boot: the link stays' "$(there "$tmp/daemon-go-job.x")" kept
expect 'a symbolic link to a directory with a record of another boot: what it names stays' "$(there "$scratch/linked/tree.index")" kept
expect 'the client names a directory it removed' \
  "$(grep -qF -- "removed $tmp/daemon-go-job.reused," "$scratch/beside-running.log" && echo named || echo 'not named')" named

kill "$unreaped_parent"
kill -KILL "$pid"
killed=0
wait "$held_job" || killed=$?
exec {release}>&-
expect 'the running client is killed' "$killed" 137
expect "a killed client's directory is still there" "$(there "$running")" kept
left stuck "$pid $start $boot $pid_ns"

PATH="$scratch/unremovable:$PATH" placed "$scratch" after-kill "$tmp" --out "$scratch/after-kill-out"
expect 'a client after the kill: it renders the Job' "$status" 0
expect "a killed client's directory is removed" "$(there "$running")" removed
expect 'a directory the client cannot remove: the client warns of it' \
  "$(grep -F 'warning: cannot remove' "$scratch/after-kill.log" | grep -cF -- "$tmp/daemon-go-job.stuck,")" 1

exit "$failed"
