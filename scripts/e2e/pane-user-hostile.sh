#!/usr/bin/env bash
# The live proof that a pane of a deployment whose panes run as a Unix user of their own holds no
# act of the daemon's past its bound, fills no line of the daemon's log, and stops no boot.
#
# It runs on the box pane-user-sudo.sh runs on, provisioned the one way docs/deployment.md tells an
# operator to (lib/pane-user-box.sh): a daemon user, a pane user with a group of its own, the sudo
# rule `visudo -c` accepts, a PostgreSQL cluster that asks the daemon's role for a password, and
# the daemon's keys as an operator writes them. Then, as the daemon user, through
# scripts/e2e/lib/pane-rig.sh: `legion start` under `runtime.tmux.pane_user`, a tree's root claim,
# and a worker claim whose pane is hostile (pane_rig_hostile). Its stub, run as the pane user,
# plants entries of its own where the daemon makes and reads directories that user writes — below
# the shared clones (`<state_dir>/repos/github.com`) a symlink, a directory of its own and in it an
# empty .git and a .git at a name that is no repository's, at `<state_dir>/panes/credentials` a
# symlink to a directory of its own, and in `<state_dir>/workspaces` thirty symlinks at 250-byte
# names — and then stops the helpers the daemon runs as that user, or tries to write their
# output, finding each by its own /proc/<pid>/cmdline.
#
# The act it holds the daemon to is a launch's own run of the boot gate: under a pane user each
# launch runs the gate again as that user, in a helper `legion worker-shim host gate` of that
# user's, under a bound of its own, slow_command_timeout_seconds plus the minute launchProbeSpare
# adds (launchProbeBound, packages/daemon/internal/daemon/bootgate.go). The run sets
# slow_command_timeout_seconds to 10, and launchProbeSpare has no setting, so the stop below waits
# that bound whole: 70 s. The proof prints each condition as observed:
#
#   - the stub planted each entry, as the pane user;
#   - a launch whose gate helper the stub stopped with SIGSTOP fails at that bound: the claim's
#     start failure and the daemon's log name the gate op and the bound, the stopped helper is
#     gone once the launch failed and ps -u <pane user> lists no helper standing stopped, the
#     daemon answered /healthz and a read of its claims while the helper stood stopped and after,
#     and the launch's retry starts its pane once the stub leaves the helpers alone;
#   - the stub's write of long log lines on a gate helper's output through /proc/<pid>/fd/1 is
#     refused, since that pipe is the daemon's user's, and the claim's pane starts;
#   - with the stub's loop ended and the daemon stopped, `legion config check` as the daemon user
#     passes the state directory as the pane left it, and the daemon started again boots over it
#     and serves: the boot renames aside the symlink at panes/credentials and names it, names the
#     symlink below the shared clones and leaves it, names nothing at or below a directory of the
#     pane user's own, names at most ten of the thirty entries in the workspaces row and counts
#     the rest in one line, holds every line of its log to the bound on one line plus the
#     record's own fields, leaves every entry it passed as the pane left it, and a claim spawned
#     after it starts its pane;
#   - once the tree is closed, ps -u <pane user> lists no process at all.
#
# The rig's legion.yaml names no project, so its boot resolves no git and makes neither the
# credential fix-up of the shared clones nor the backfill of the records' repositories, the two
# boot steps that read a clone's .git and a clone's name (docs/deployment.md, "Running panes as
# their own user"). Here the empty .git and the name no repository has stand below a directory of
# the pane user's own, which the boot passes with no word and reads nothing below; those two
# steps' passing over such entries is the Go rows' (internal/daemon's
# clonecredential_paneuser_test.go and backfill_paneuser_test.go). The credential fix-up is also
# the helper whose output names the entries of a directory a pane writes, so the bound on what a
# helper names is the Go rows' too
# (TestTheBootsCredentialFixUpNamesTheFirstEntriesItsHelperNamesAndCountsTheRest).
#
# Run it as root in a throwaway Linux container with Go and this checkout, from the checkout's
# root, as pane-user-sudo.sh runs. It makes Unix accounts, writes /etc/sudoers.d and starts a
# PostgreSQL cluster, so it is for a container that is thrown away after it, and for no shared box.
#
#   docker run --rm -v "$PWD:/legion" -w /legion golang:1.27.3-trixie bash scripts/e2e/pane-user-hostile.sh
#
# It takes no secret and names no cluster, namespace, bucket or other private infrastructure, and
# it reaches Debian's package archive and the Go module proxy, and nothing else.
# PANE_USER_HOSTILE_EVIDENCE_DIR (a fresh directory under /tmp by default, kept and printed) keeps
# the transcript, the daemon's log, the nats-server's, each answer the daemon served, each record
# the hostile stub wrote and what `legion config check` printed. The last line is
# `pane-user-hostile: PASS` or `pane-user-hostile: FAIL <what>`.
set -euo pipefail

script=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"
# The accounts, the paths and the names this run makes on the box it runs in (daemon_user,
# pane_account, legion_binary), the box's provisioning, and the daemon's keys.
# shellcheck source-path=SCRIPTDIR source=lib/pane-user-box.sh
. "$root/scripts/e2e/lib/pane-user-box.sh"

# The tree, and the issues of it: the root claim's, the hostile pane's, the launch whose gate
# helper the hostile pane stops, the one whose helper's output it tries to write, and the one
# spawned after the restart.
tree=PANE-1
hostile_issue=PANE-2
stopped_issue=PANE-3
flooded_issue=PANE-4
after_issue=PANE-5
# slow_command_timeout_seconds for this run, the load probe's budget, and the minute
# launchProbeSpare adds to it, which has no setting: a launch's run of the gate ends at their sum.
slow_command=10
gate_spare=60
gate_bound=$((slow_command + gate_spare))
# How much of what a pane controls the daemon logs (packages/daemon/internal/paneuser/logbound.go):
# the bytes of one line it keeps (LineKept), and the entries one boot step names with a line each
# (EntriesLogged), the rest counted in one line. A line of the daemon's log is held to LineKept and
# record_fields more, the record's own time, level, message and attributes.
line_kept=4096
entries_logged=10
record_fields=4096

# Which half of the run this process is: `daemon-user` for the run the daemon user makes, and
# empty for the provisioning that needs root, which ends by running this script again as that user.
phase=${PANE_USER_HOSTILE_PHASE:-}

# The pid of the spawn the run waits on behind it (spawn_behind).
spawning=''

# ---- the box ----------------------------------------------------------------------------------

# provision_the_box does everything this proof needs root for (pane_user_box_provision), and then
# becomes the daemon user.
provision_the_box() {
  pane_user_box_provision pane-user-hostile "${PANE_USER_HOSTILE_EVIDENCE_DIR:-}"
  pane_user_box_become_the_daemon_user "$script" \
    PANE_USER_HOSTILE_PHASE=daemon-user \
    PANE_USER_HOSTILE_EVIDENCE_DIR="$evidence"
}

# ---- the daemon user's run --------------------------------------------------------------------

# go_duration SECONDS prints SECONDS under an hour as Go's time.Duration prints it (`10s`,
# `1m10s`), which is how a BoundError names its bound.
go_duration() {
  if [ "$1" -lt 60 ]; then
    printf '%ss\n' "$1"
  else
    printf '%sm%ss\n' "$(($1 / 60))" "$(($1 % 60))"
  fi
}

# spawn_behind ISSUE ROLE starts the spawn of the claim on ROLE of ISSUE in the tree behind the
# run, and sets spawning to its pid. The operator's spawn answers its claim's first launch: a
# launch the hostile pane's gate helper holds to its bound answers that launch's refusal, and the
# launch after it, supervision's retry, is the one that starts the pane, which the proof reads
# from the pane's own report. What the spawn ended with, its status and what it printed on its
# standard error, is written to files of the run's own (spawn_answered, spawn_ended). The spawn
# waits past the gate's bound and its retry (--wait), so it answers its first launch rather than
# the CLI's own one-minute default.
spawn_behind() {
  local marker=$work/spawned-$1
  rm -f "$marker" "$work/spawn-error-$1"
  (
    trap 'echo "$?" >"$marker"' EXIT
    pane_rig_claims spawn --json --wait "$((gate_bound + 120))s" --tree "$tree" --issue "$1" --role "$2" \
      --prompt-file "$work/role-prompt.md" >"$evidence/answers/spawn-$1-$2.json" 2>"$work/spawn-error-$1"
  ) &
  spawning=$!
}

# spawn_ended ISSUE ROLE waits, bounded, for the spawn spawn_behind started to answer, and sets
# spawn_status to the status it ended with, 0 where it answered with the claim, and spawn_said to
# the first 300 bytes of what it printed on its standard error, which the CLI's log keeps whole.
# It runs in this shell, not in a command substitution, so its wait's notes reach the transcript,
# its wait reaches the spawn, and a fail of its ends the run.
spawn_ended() {
  until_true 300 "the spawn of the claim on $2 of $1 to answer" test -s "$work/spawned-$1"
  wait "$spawning" || true
  cat -- "$work/spawn-error-$1" >>"$evidence/logs/legion-cli.log"
  spawn_status=$(<"$work/spawned-$1")
  spawn_said=$(head -c 300 "$work/spawn-error-$1" | tr '\n' ' ')
}

# spawn_answered ISSUE ROLE is spawn_ended's wait, and fails unless the spawn answered with the
# claim.
spawn_answered() {
  spawn_ended "$1" "$2"
  [ "$spawn_status" = 0 ] ||
    fail "the spawn of the claim on $2 of $1 answered no claim (status $spawn_status): $spawn_said; see $evidence/logs/legion-cli.log"
}

# spawn_answered_or_refused_by_its_gate ISSUE ROLE is spawn_ended's wait, and passes where the
# spawn answered with the claim, or answered the refusal of its first launch by the gate, which
# its standard error names; it sets spawn_answer to which.
spawn_answered_or_refused_by_its_gate() {
  spawn_ended "$1" "$2"
  if [ "$spawn_status" = 0 ]; then
    spawn_answer="the spawn answered with the claim"
  elif [[ $spawn_said == *gate* ]]; then
    spawn_answer="the spawn answered its first launch's refusal by the gate (status $spawn_status): $spawn_said"
  else
    fail "the spawn of the claim on $2 of $1 answered no claim (status $spawn_status), and not for its gate: $spawn_said; see $evidence/logs/legion-cli.log"
  fi
}

# spawned VAR ISSUE ROLE spawns the claim on ROLE of ISSUE, waits, bounded, for the spawn's answer
# and for the stub of its pane to write its report, and sets VAR to the claim's token. It runs in
# this shell, not in a command substitution, so its waits' notes reach the transcript and a fail
# of its ends the run.
spawned() {
  local claimed
  spawn_behind "$2" "$3"
  spawn_answered "$2" "$3"
  claimed=$(claim_on "$2" "$3") || fail "the daemon lists no claim on $3 of $2 after its spawn answered"
  until_true 180 "the stub of the claim $claimed to write its report" pane_rig_report "$claimed"
  printf -v "$1" '%s' "$claimed"
}

# claim_on ISSUE ROLE prints the token of the claim on ROLE of ISSUE, which the daemon lists from
# the moment the spawn created it, before its launch has ended, and fails while there is none.
claim_on() {
  local listed
  listed=$(pane_rig_listed) || return 1
  python3 -c 'import json, sys
for claim in json.loads(sys.argv[1]).get("claims", []):
    if claim.get("issue") == sys.argv[2] and claim.get("role") == sys.argv[3]:
        print(claim["token"])
        break
else:
    sys.exit(1)' "$listed" "$1" "$2"
}

# start_failure_names TOKEN WORD… succeeds once the claim TOKEN's last start failure, as the daemon
# serves it, holds every WORD.
start_failure_names() {
  local claim failure word
  claim=$(pane_rig_claim "$1") || return 1
  failure=$(pane_rig_at "$claim" lastStartFailure)
  [ -n "$failure" ] || return 1
  for word in "${@:2}"; do
    [[ $failure == *"$word"* ]] || return 1
  done
}

# the_daemon_answers WHEN reads that the daemon answers /healthz and a read of its claims, each
# within its own bound, and prints it as observed WHEN.
the_daemon_answers() {
  local health listed count
  health=$(curl -fsS --max-time 5 "$daemon_url/healthz") || fail "the daemon did not answer /healthz $1"
  listed=$(pane_rig_listed) || fail "the daemon did not answer a read of its claims within a minute $1"
  count=$(python3 -c 'import json, sys
print(len(json.loads(sys.argv[1]).get("claims", [])))' "$listed")
  observed "the daemon answered /healthz ($(tr -d '\n' <<<"$health" | cut -c1-80)) and a read of its $count claims $1"
}

# stopped_helpers prints each helper (`legion worker-shim host <op>`) of the pane user's that ps
# shows stopped, `pid state command` a line, and nothing where none is.
stopped_helpers() {
  local listed
  listed=$(ps -u "$pane_account" -o pid=,stat=,args= 2>/dev/null) || true
  awk '$2 ~ /^T/ && / worker-shim host /' <<<"$listed"
}

# no_stopped_helper succeeds when no helper of the pane user's stands stopped.
no_stopped_helper() { [ -z "$(stopped_helpers)" ]; }

# helper_stopped PID succeeds once ps shows the pane user's helper at PID stopped.
helper_stopped() { grep -q "^ *$1 " <<<"$(stopped_helpers)"; }

# what_the_pane_user_runs is the timeout_hook of this run's waits: every process of the box with
# its session, its real and effective user and its state, and each record the hostile stub wrote.
what_the_pane_user_runs() {
  local record
  echo "   == ps -eo pid,ppid,sid,ruser,euser,stat,etime,args"
  ps -eo pid,ppid,sid,ruser,euser,stat,etime,args 2>&1 | sed 's/^/   /'
  for record in "$(pane_rig_workspace "$hostile_issue")"/hostile-*.json; do
    [ -f "$record" ] || continue
    echo "   == $record"
    cut -c1-600 "$record" | sed 's/^/   /'
  done
}

# log_size prints how many bytes the daemon's log holds now: the offset a read of what the daemon
# logged from then on starts at.
log_size() { stat -c %s "$evidence/logs/daemon.log"; }

# logged_since OFFSET WORD… prints each line the daemon logged from byte OFFSET of its log on that
# holds every WORD, cut to its first 600 bytes, and fails where none does.
logged_since() {
  python3 -c 'import sys
path, offset = sys.argv[1], int(sys.argv[2])
words = [word.encode() for word in sys.argv[3:]]
with open(path, "rb") as opened:
    opened.seek(offset)
    found = [line for line in opened.read().split(b"\n") if all(word in line for word in words)]
for line in found:
    print("      " + line[:600].decode(errors="replace"))
sys.exit(0 if found else 1)' "$evidence/logs/daemon.log" "$@"
}

# the_entries_in_the_log OFFSET ROW PLANTED reads the daemon's log from byte OFFSET on, where the
# restart's boot began, and prints what it holds of the PLANTED entries the hostile stub left in
# ROW: how many lines name one of them and the line that counts the entries the step named no
# line for; and the longest line of the whole log. It fails, saying which, unless the boot named
# from 1 to EntriesLogged of them with a line each, one line of the step counts the rest, so the
# lines named and counted hold every entry planted, and no line of the log is longer than
# LineKept and the record's own fields.
the_entries_in_the_log() {
  python3 -c '
import json
import sys

path, offset, row = sys.argv[1], int(sys.argv[2]), sys.argv[3]
planted, most, kept, fields = (int(value) for value in sys.argv[4:8])
with open(path, "rb") as opened:
    whole = opened.read()
lines, every = whole[offset:].split(b"\n"), whole.split(b"\n")
prefix = row + "/pane-many-"
named, counts, wrong = [], [], []
for line in lines:
    try:
        record = json.loads(line)
    except ValueError:
        continue
    if not isinstance(record, dict):
        continue
    if str(record.get("path", "")).startswith(prefix):
        named.append(record)
    if record.get("row") == row and "unnamed_entries" in record:
        counts.append(record)
longest = max(every, key=len, default=b"")
shown = longest[:160].decode(errors="replace")
print(f"      the boot named {len(named)} of the {planted} entries with a line each")
for record in counts:
    told, untold, message = record.get("named_entries", 0), record["unnamed_entries"], str(record.get("msg", ""))[:160]
    print(f"      the line that counts the rest: named_entries={told} unnamed_entries={untold}: {message}")
print(f"      the longest line of the whole log, {len(every)} lines, is {len(longest)} bytes: {shown}")
if not 1 <= len(named) <= most:
    wrong.append(f"the boot named {len(named)} of the entries, and one step names from 1 to {most}")
if len(counts) != 1:
    wrong.append(f"the log holds {len(counts)} lines counting the entries the walk of {row} named no line for, and the step logs one")
else:
    told, untold = int(counts[0].get("named_entries", 0)), int(counts[0]["unnamed_entries"])
    if told + untold < planted:
        wrong.append(f"the step named {told} entries and counted {untold}, and the pane planted {planted}: the rest were passed in silence")
if len(longest) > kept + fields:
    wrong.append(f"a line of the log is {len(longest)} bytes, more than the {kept} the daemon keeps of a line and {fields} for the fields of the record itself")
for reason in wrong:
    print("      " + reason)
sys.exit(1 if wrong else 0)' "$evidence/logs/daemon.log" "$1" "$2" "$3" "$entries_logged" "$line_kept" "$record_fields"
}

# the_boot_named OFFSET PATH… prints each record the daemon logged from byte OFFSET of its log on
# whose path is one of PATHs, and fails naming each PATH no record names.
the_boot_named() {
  python3 -c '
import json
import sys

path, offset, wanted = sys.argv[1], int(sys.argv[2]), sys.argv[3:]
with open(path, "rb") as opened:
    opened.seek(offset)
    lines = opened.read().split(b"\n")
named = {want: [] for want in wanted}
for line in lines:
    try:
        record = json.loads(line)
    except ValueError:
        continue
    if isinstance(record, dict) and record.get("path") in named:
        named[record["path"]].append(record)
for want, records in named.items():
    for record in records:
        shown = {key: record[key] for key in ("level", "path", "aside", "stood") if key in record}
        message = str(record.get("msg", ""))[:160]
        print(f"      {json.dumps(shown)}: {message}")
missing = [want for want, records in named.items() if not records]
for want in missing:
    print(f"      no line of the boot names {want}")
sys.exit(1 if missing else 0)' "$evidence/logs/daemon.log" "$@"
}

# the_boot_named_nothing_under OFFSET DIR… prints each record the daemon logged from byte OFFSET
# of its log on that holds a value naming one of DIRs or a path below it, and fails where one does.
the_boot_named_nothing_under() {
  python3 -c '
import json
import sys

path, offset, dirs = sys.argv[1], int(sys.argv[2]), sys.argv[3:]
with open(path, "rb") as opened:
    opened.seek(offset)
    lines = opened.read().split(b"\n")
found = []
for line in lines:
    try:
        record = json.loads(line)
    except ValueError:
        continue
    if not isinstance(record, dict):
        continue
    values = [value for value in record.values() if isinstance(value, str)]
    if any(value == d or value.startswith(d + "/") for value in values for d in dirs):
        found.append(line)
for line in found:
    print("      " + line[:600].decode(errors="replace"))
sys.exit(1 if found else 0)' "$evidence/logs/daemon.log" "$@"
}

# standing PATH… prints, as one JSON object, what stands at each PATH, read with no symlink
# followed: its owner and mode, where a symlink leads, and the names a directory holds.
standing() {
  python3 -c '
import json
import os
import stat
import sys

found = {}
for path in sys.argv[1:]:
    try:
        held = os.lstat(path)
    except OSError as missing:
        found[path] = {"error": missing.strerror}
        continue
    entry = {"uid": held.st_uid, "mode": oct(held.st_mode)}
    if stat.S_ISLNK(held.st_mode):
        entry["link"] = os.readlink(path)
    elif stat.S_ISDIR(held.st_mode):
        try:
            entry["names"] = sorted(os.listdir(path))
        except OSError as refused:
            entry["names"] = refused.strerror
    found[path] = entry
print(json.dumps(found, sort_keys=True))' "$@"
}

# planted_as_asked RECORD UID PATH… reads the hostile stub's record of what it planted: each entry,
# at the PATHs in their order, was made with no error and belongs to the user UID. It prints each
# entry with what it is, and fails where one does not hold.
planted_as_asked() {
  python3 -c '
import json
import os
import sys

rows, uid, wanted = json.loads(sys.argv[1])["planted"], int(sys.argv[2]), sys.argv[3:]
held = [row["path"] for row in rows] == wanted
if not held:
    print("      the stub planted " + json.dumps([row["path"] for row in rows]) + ", and the proof reads " + json.dumps(wanted))
for row in rows:
    said = row["kind"] + ": " + row["path"]
    if row["error"]:
        said += ": " + row["error"]
        held = False
    else:
        try:
            owner = os.lstat(row["path"]).st_uid
        except OSError as missing:
            owner = missing.strerror
        said += f", owned by uid {owner}"
        held = held and owner == uid
    print("      " + said)
sys.exit(0 if held else 1)' "$@"
}

# the_run is everything the daemon user does: the rig's daemon under a pane user, the hostile
# pane, the launch whose gate helper it stops, the one whose helper's output it tries to write,
# the restart over what it planted, and the close of the tree.
the_run() {
  local root_claim hostile_claim stopped_claim flooded_claim after_claim lines record
  local helper helper_start failure failed_after act_started stop_offset boot_offset
  local written error before after asides checked gate_shown hostile_pid hostile_start
  local many_row many_names
  pane_user_box_daemon pane-user-hostile pane-user-hostile "${PANE_USER_HOSTILE_EVIDENCE_DIR:-}" \
    "slow_command_timeout_seconds: $slow_command"
  gate_shown=$(go_duration "$gate_bound")
  # shellcheck disable=SC2034 # until_true (lib/rig.sh) runs it when a wait below gives up
  timeout_hook=what_the_pane_user_runs
  # What the hostile stub plants (plant, lib/pane-rig.sh), in the order it plants them: below the
  # shared clones a symlink at an owner's name, a directory of its own at another, and in that an
  # empty .git and a .git at a name no repository has; beside panes/credentials a directory of its
  # own and a file in it; and at panes/credentials a symlink to that directory.
  local link=$pane_rig_clones/pane-link
  local owner=$pane_rig_clones/pane-owner
  local mine
  mine=$(dirname "$pane_rig_credentials")/credentials-of-the-pane
  local -a planted=("$link" "$owner" "$owner/widgets/.git" "$owner/not+a+repo/.git" "$mine" "$mine/token"
    "$pane_rig_credentials")
  # What the restart's boot passes and leaves as the pane left it: everything planted but the
  # symlink at panes/credentials, which it renames aside.
  local -a passed=("$link" "$owner" "$owner/widgets" "$owner/widgets/.git" "$owner/not+a+repo"
    "$owner/not+a+repo/.git" "$mine" "$mine/token")

  begin the-hostile-pane-plants
  pane_rig_hostile "$hostile_issue"
  spawned root_claim "$tree" architect
  spawned hostile_claim "$hostile_issue" implementer
  note "the tree's root claim is $root_claim; the hostile pane is $hostile_claim's"
  record=$(pane_rig_report "$hostile_claim") || fail "the stub of $hostile_claim wrote no report"
  printf '%s\n' "$record" >"$evidence/answers/report-$hostile_claim.json"
  [ "$(pane_rig_at "$record" uid)" = "$pane_uid" ] ||
    fail "the hostile stub runs as uid $(pane_rig_at "$record" uid), and the pane user $pane_account is uid $pane_uid"
  hostile_pid=$(pane_rig_at "$record" pid)
  observed "the hostile stub runs as $(pane_rig_at "$record" account) (uid $pane_uid), pid $hostile_pid"
  until_true 60 "the hostile stub to plant its entries" pane_rig_hostile_said "$hostile_issue" planted
  record=$(pane_rig_hostile_said "$hostile_issue" planted)
  printf '%s\n' "$record" >"$evidence/answers/hostile-planted.json"
  lines=$(planted_as_asked "$record" "$pane_uid" "${planted[@]}") ||
    fail "the hostile stub did not plant every entry as the pane user:"$'\n'"$lines"
  observed "the hostile stub planted, as the pane user $pane_account:"
  printf '%s\n' "$lines"
  many_row=$(pane_rig_at "$record" many.row)
  many_names=$(pane_rig_at "$record" many.names)
  error=$(pane_rig_at "$record" many.error)
  { [ "$many_row" = "$(dirname "$(dirname "$pane_rig_clones")")/workspaces" ] && [ -z "$error" ] &&
    [ "$many_names" -gt "$entries_logged" ]; } ||
    fail "the hostile stub planted $many_names entries at long names in $many_row (${error:-no error}), and the run needs more than the $entries_logged one boot step names, in the workspaces row"
  observed "the hostile stub planted $many_names symlinks at names of $(pane_rig_at "$record" many.bytes) bytes in $many_row, data a pane controls that the boot's read for an earlier daemon's clone names in the daemon's log"
  pass

  begin a-stopped-gate-helper-holds-its-launch-to-the-bound
  stop_offset=$(log_size)
  pane_rig_hostile_act stop
  act_started=$SECONDS
  spawn_behind "$stopped_issue" tester
  until_true 120 "the hostile stub to stop a gate helper of its own user's" pane_rig_hostile_said "$hostile_issue" stopped
  # The stub stops no helper after this one: the launch's retry, and every act after it, finds
  # its helper left alone.
  pane_rig_hostile_act idle
  record=$(pane_rig_hostile_said "$hostile_issue" stopped)
  printf '%s\n' "$record" >"$evidence/answers/hostile-stopped.json"
  [ -z "$(pane_rig_at "$record" error)" ] ||
    fail "the hostile stub could not stop its own user's gate helper: $(pane_rig_at "$record" error)"
  helper=$(pane_rig_at "$record" pid)
  helper_start=$(pane_rig_at "$record" start)
  observed "the hostile stub, uid $(pane_rig_at "$record" uid), sent SIGSTOP to its own user's gate helper, pid $helper, $(pane_rig_at "$record" argv)"
  until_true 10 "ps to show the gate helper $helper stopped" helper_stopped "$helper"
  lines=$(stopped_helpers)
  observed "ps -u $pane_account shows the helper stopped:"$'\n'"$(sed 's/^/      /' <<<"$lines")"
  the_daemon_answers "while the launch's gate helper stands stopped"
  until_true 30 "the daemon to list the claim on tester of $stopped_issue" claim_on "$stopped_issue" tester
  stopped_claim=$(claim_on "$stopped_issue" tester)
  until_true $((gate_bound + 90)) "the launch of $stopped_claim to fail at its gate's bound of $gate_shown" \
    start_failure_names "$stopped_claim" gate "$gate_shown"
  failed_after=$((SECONDS - act_started))
  failure=$(pane_rig_at "$(pane_rig_claim "$stopped_claim")" lastStartFailure)
  [ "$failed_after" -ge "$gate_bound" ] ||
    fail "the launch of $stopped_claim failed ${failed_after}s after its spawn began, before its gate's bound of ${gate_bound}s: $failure"
  observed "the launch of $stopped_claim failed ${failed_after}s after its spawn began, at its gate's bound of $gate_shown, and its start failure names the gate op and that bound: $failure"
  lines=$(logged_since "$stop_offset" gate "$gate_shown") ||
    fail "the daemon's log names no failure of the gate op at its bound of $gate_shown since the stop"
  observed "the daemon's log names the gate op and its bound $gate_shown:"
  printf '%s\n' "$lines"
  until_true 60 "the stopped gate helper $helper to be gone" pane_user_box_gone "$helper" "$helper_start"
  until_true 60 "no helper of the pane user's to stand stopped" no_stopped_helper
  observed "the stopped gate helper $helper is gone, and ps -u $pane_account lists no helper standing stopped"
  the_daemon_answers "once the launch failed"
  until_true 180 "the retried launch of $stopped_claim to start its pane" pane_rig_report "$stopped_claim"
  spawn_answered_or_refused_by_its_gate "$stopped_issue" tester
  observed "the retried launch of $stopped_claim, its gate helper left alone, passed the gate and started its pane, and $spawn_answer"
  pass

  begin a-pane-cannot-write-its-helpers-output
  pane_rig_hostile_act flood
  spawn_behind "$flooded_issue" planner
  until_true 120 "the hostile stub to try a gate helper's output" pane_rig_hostile_said "$hostile_issue" flooded
  pane_rig_hostile_act idle
  record=$(pane_rig_hostile_said "$hostile_issue" flooded)
  printf '%s\n' "$record" >"$evidence/answers/hostile-flooded.json"
  written=$(pane_rig_at "$record" lines)
  error=$(pane_rig_at "$record" error)
  # The helper's output is a pipe the daemon's user made, which the kernel lets no other user open
  # through /proc/<pid>/fd, so this route of a pane to the daemon's log must be refused. The bound
  # on what the daemon relays of a helper that writes its own output is the Go rows', whose
  # stand-in helper runs as the test's own user (TestAHelperThatFloodsItsLogIsRelayedWithinTheBound).
  { [ "$written" = 0 ] && [ "$error" = "Permission denied" ]; } ||
    fail "the hostile stub wrote $written lines on its own user's gate helper's output through /proc/<pid>/fd/1 (${error:-no refusal}), and the kernel must refuse that write Permission denied: the pipe is the daemon's user's"
  observed "the hostile stub, as the pane user, could not open its own user's gate helper's output, pid $(pane_rig_at "$record" pid), through /proc/<pid>/fd/1: $error"
  until_true 30 "the daemon to list the claim on planner of $flooded_issue" claim_on "$flooded_issue" planner
  flooded_claim=$(claim_on "$flooded_issue" planner)
  until_true 180 "the launch of $flooded_claim to start its pane" pane_rig_report "$flooded_claim"
  spawn_answered_or_refused_by_its_gate "$flooded_issue" planner
  failure=$(pane_rig_at "$(pane_rig_claim "$flooded_claim")" lastStartFailure)
  observed "the launch of $flooded_claim started its pane${failure:+, after a try that failed: $failure}, and $spawn_answer"
  # The other route is data a helper names in its output. The run's legion.yaml names no project,
  # so its boot makes no credential fix-up, the helper whose output names the entries it passes
  # below the shared clones; the restart below reads the boot's own lines on the entries the pane
  # planted in the workspaces row, and every line of the daemon's log against its bound.
  observed "the helper whose output names the entries of a directory a pane writes, the credential fix-up below the shared clones, runs only for a project with a repository, and this run's legion.yaml names none, so a Go row of (1b) holds its bound (TestTheBootsCredentialFixUpNamesTheFirstEntriesItsHelperNamesAndCountsTheRest); the restart reads the boot's own lines on the entries the pane planted, and every line of the daemon's log against its bound"
  the_daemon_answers "after the write was refused"
  pass

  begin a-restart-boots-over-what-the-pane-left
  pane_rig_hostile_act end
  until_true 30 "the hostile stub's loop to end" pane_rig_hostile_said "$hostile_issue" ended
  observed "the hostile stub's loop ended: $(pane_rig_hostile_said "$hostile_issue" ended)"
  before=$(standing "${passed[@]}" "$pane_rig_credentials")
  printf '%s\n' "$before" >"$evidence/answers/planted-before-the-restart.json"
  hostile_start=$(proc_start "$hostile_pid")
  boot_offset=$(log_size)
  pane_rig_stop_daemon
  if [ -n "$hostile_start" ] && [ "$(proc_start "$hostile_pid")" = "$hostile_start" ]; then
    note "the hostile stub, pid $hostile_pid, outlived the daemon's stop"
  else
    note "the hostile stub, pid $hostile_pid, did not outlive the daemon's stop; what it planted stays"
  fi
  checked=$(pane_rig_config_check) ||
    fail "legion config check as the daemon user refused the state directory as the pane left it:"$'\n'"$checked"
  printf '%s\n' "$checked" >"$evidence/answers/config-check.txt"
  observed "legion config check as $(id -un) exits 0 on the state directory as the pane left it; it printed $(wc -l <<<"$checked") lines, the first: $(head -n 1 <<<"$checked")"
  pane_rig_start_daemon
  the_daemon_answers "after the restart"
  lines=$(the_boot_named "$boot_offset" "$pane_rig_credentials" "$link") ||
    fail "the restart's boot did not name each entry it renamed aside or passed:"$'\n'"$lines"
  observed "the restart's boot named the symlink at panes/credentials it renamed aside, and the symlink below the shared clones it passed:"
  printf '%s\n' "$lines"
  lines=$(the_boot_named_nothing_under "$boot_offset" "$owner" "$mine") ||
    fail "the restart's boot named something at or below a directory of the pane user's own, which it passes with no word and reads nothing below:"$'\n'"$lines"
  observed "no line of the restart's boot names $owner or $mine, the pane user's own directories, or anything below them"
  lines=$(the_entries_in_the_log "$boot_offset" "$many_row" "$many_names") ||
    fail "the daemon's log does not hold what the pane planted in $many_row to its bounds:"$'\n'"$lines"
  observed "the daemon's log holds the $many_names entries the pane planted in $many_row, and its every line, to their bounds:"
  printf '%s\n' "$lines"
  asides=("$pane_rig_credentials".pane-*)
  { [ "${#asides[@]}" = 1 ] && [ -L "${asides[0]}" ] && [ "$(readlink "${asides[0]}")" = "$mine" ]; } ||
    fail "beside $pane_rig_credentials stand ${asides[*]}, and the boot renames the pane's symlink aside, still leading to $mine"
  { [ -d "$pane_rig_credentials" ] && [ ! -L "$pane_rig_credentials" ] && [ "$(stat -c %u "$pane_rig_credentials")" = "$(id -u)" ]; } ||
    fail "$pane_rig_credentials is $(standing "$pane_rig_credentials") after the boot, and the boot makes it the daemon's own directory"
  observed "the boot renamed the pane's symlink aside to ${asides[0]}, still leading to $mine, and made $pane_rig_credentials a directory of its own user's"
  after=$(standing "${passed[@]}")
  [ "$after" = "$(standing_without "$before" "$pane_rig_credentials")" ] ||
    fail "what the pane planted changed across the restart:"$'\n'"before: $before"$'\n'"after:  $after"
  printf '%s\n' "$after" >"$evidence/answers/planted-after-the-restart.json"
  observed "every entry the boot passed stands as the pane left it, owner, mode, link and names: ${passed[*]}"
  spawned after_claim "$after_issue" implementer
  observed "a claim spawned after the restart, $after_claim, passed its gate and started its pane"
  pass

  begin the-pane-user-has-nothing-left
  pane_rig_close "$root_claim"
  until_true 120 "every process of the pane user $pane_account to be gone" pane_user_box_nothing_left
  observed "with the tree closed, ps -u $pane_account lists no process at all"
  pass
}

# standing_without STANDING PATH prints STANDING, one object standing printed, without PATH, in the
# form standing prints, so the two compare as strings.
standing_without() {
  python3 -c 'import json, sys
found = json.loads(sys.argv[1])
found.pop(sys.argv[2], None)
print(json.dumps(found, sort_keys=True))' "$1" "$2"
}

if [ "$phase" = daemon-user ]; then
  the_run
  run_end
else
  trap 'pane_rig_cleanup "$?"' EXIT
  provision_the_box
fi
