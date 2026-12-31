#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")"/.. && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/skew-packs.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

git init -q --template= --object-format=sha1 "$work/src"
printf 'old\n' >"$work/src/file"
git -C "$work/src" add file
git -C "$work/src" commit -qm parent
parent=$(git -C "$work/src" rev-parse HEAD)
printf 'new\n' >"$work/src/file"
git -C "$work/src" add file
git -C "$work/src" commit -qm tip
commit=$(git -C "$work/src" rev-parse HEAD)
tree=$(git -C "$work/src" rev-parse 'HEAD^{tree}')
blob=$(git -C "$work/src" rev-parse HEAD:file)
printf 'extra\n' >"$work/src/second"
git -C "$work/src" add second
git -C "$work/src" commit -qm second
second=$(git -C "$work/src" rev-parse HEAD)
second_tree=$(git -C "$work/src" rev-parse 'HEAD^{tree}')
extra=$(git -C "$work/src" rev-parse HEAD:second)

make_pack=$root/scripts/e2e/make-daemon-dispatch-skew-pack.sh
import_pack=$root/scripts/e2e/import-daemon-dispatch-skew-pack.sh
bash "$make_pack" "$work/src" "$commit" "$work/good.pack"
printf '%s\n' "$commit" "$tree" | git -C "$work/src" pack-objects --stdout >"$work/missing-blob.pack"
printf '%s\n' "$commit" "$tree" "$blob" "$parent" | git -C "$work/src" pack-objects --stdout >"$work/extra-history.pack"
printf '%s\n' "$second" "$second_tree" "$extra" | git -C "$work/src" pack-objects --stdout >"$work/second-missing-blob.pack"

reject() {
  local reason=$1 output
  shift
  output=$(bash "$import_pack" "$@" 2>&1) && { echo "accepted a pack that should fail: $reason" >&2; exit 1; }
  if [[ $output != *"$reason"* ]]; then printf 'expected %s, got\n%s\n' "$reason" "$output" >&2; exit 1; fi
  printf '%s\n' "$output"
}
state() { cat "$1/.git/shallow" 2>/dev/null; ls "$1/.git/objects/pack"; }

git init -q --template= --object-format=sha1 "$work/target"
git init -q --template= --object-format=sha1 "$work/decoy"
reject "missing commit $parent" "$work/target" "$work/good.pack" "$parent" "$tree"
reject "wrong root tree for $commit" "$work/target" "$work/good.pack" "$commit" "$blob"
reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
GIT_ALTERNATE_OBJECT_DIRECTORIES=$work/src/.git/objects reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
reject 'pack includes objects outside the pinned shallow tree' "$work/target" "$work/extra-history.pack" "$commit" "$tree"
GIT_DIR=$work/decoy/.git GIT_OBJECT_DIRECTORY=$work/decoy/.git/objects bash "$import_pack" "$work/target" "$work/good.pack" "$commit" "$tree"
[[ $(git -C "$work/target" rev-parse --is-shallow-repository) = true ]]
[[ $(git -C "$work/target" show "$commit:file") = new ]]
if git -C "$work/target" cat-file -e "$parent" 2>/dev/null; then
  echo 'the pack unexpectedly contains parent history' >&2
  exit 1
fi
if git -C "$work/decoy" cat-file -e "$commit" 2>/dev/null; then
  echo 'an inherited GIT_DIR sent the import to another repository' >&2
  exit 1
fi
before=$(state "$work/target")
reject "missing object ?$blob" "$work/target" "$work/second-missing-blob.pack" "$second" "$second_tree"
[[ $(state "$work/target") == "$before" ]] || { echo 'a rejected second pack changed the scratch repository' >&2; exit 1; }

mkdir "$work/out-dir"
if bash "$make_pack" "$work/src" "$commit" "$work/out-dir" 2>"$work/out-dir.err"; then
  echo 'pack creation accepted an existing directory as its output' >&2
  exit 1
fi
[[ -z $(ls -A "$work/out-dir") ]] || { echo 'pack creation wrote into the existing output directory' >&2; exit 1; }
[[ -z $(compgen -G "$work/out-dir.????????") ]] || { echo 'pack creation left its temporary file beside the output' >&2; exit 1; }
cat "$work/out-dir.err"

launcher=$root/scripts/e2e/daemon-dispatch-skew-live.sh
mkdir -p "$work/bin" "$work/runfiles/state"
printf '#!/bin/sh\nprintf "%%s\\n" "$*" >>"%s/docker.calls"\nexit 0\n' "$work" >"$work/bin/docker"
chmod +x "$work/bin/docker"
refuse_launch() {
  local want=$1 state=$2 host=$3 cgroup=$4 status=0 output
  rm -rf -- "$work/outputs"
  if [[ $state == none ]]; then rm -f -- "$work/runfiles/state/missing"; else printf '%s\n' "$state" >"$work/runfiles/state/missing"; fi
  output=$(PATH="$work/bin:$PATH" TEST_SRCDIR="$work/runfiles" SKEW_PACK_STATE=state/missing TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs" \
    TEST_TMPDIR="$work" LEGION_TEST_DOCKER_HOST="$host" LEGION_TEST_NET_CGROUP="$cgroup" bash "$launcher" 2>&1) || status=$?
  [[ $status == 1 ]] || { printf 'the launcher exited %s, want 1, for %s:\n%s\n' "$status" "$want" "$output" >&2; exit 1; }
  [[ $output == "daemon-dispatch-skew live: $want" ]] || { printf 'expected the launcher to print only %s, got\n%s\n' "$want" "$output" >&2; exit 1; }
  [[ ! -e $work/docker.calls ]] || { echo "the launcher called Docker before it refused: $want" >&2; exit 1; }
  [[ ! -e $work/outputs ]] || { echo "the launcher wrote evidence before it refused: $want" >&2; exit 1; }
  printf 'launcher refused: %s\n' "$output"
}
host=unix:///run/legion-test-docker/docker.sock cgroup=/init/legion-test-net/tests
refuse_launch 'missing inputs: dispatch-pack' dispatch-pack "$host" "$cgroup"
refuse_launch 'missing inputs: daemon-pack' daemon-pack "$host" "$cgroup"
refuse_launch 'missing inputs: daemon-pack dispatch-pack' 'daemon-pack dispatch-pack' "$host" "$cgroup"
refuse_launch "cannot read the pack state $work/runfiles/state/missing" none "$host" "$cgroup"
refuse_launch 'requires an isolated --grade-docker Job' '' unix:///var/run/docker.sock "$cgroup"
refuse_launch 'requires an isolated --grade-docker Job' '' "$host" /init/other/tests
refuse_launch 'requires an isolated --grade-docker Job' '' '' ''

filter=$root/scripts/e2e/daemon-dispatch-skew-event.jq
event_name=TestTheNamedTest event_package=github.com/sjawhar/legion/daemon/internal/daemon
other_package=github.com/example/unrelated/internal/daemon
terminal() { printf '{"Time":"2026-12-31T00:00:09Z","Action":"%s","Package":"%s","Test":"%s","Elapsed":3.1}\n' "$1" "$2" "$3"; }
select_event() {
  local events=$1 want=$2 got status=0
  got=$(jq -Rrse --arg name "$event_name" --arg package "$event_package" -f "$filter" "$events" 2>"$work/jq.err") || status=$?
  if [[ $want == refuse ]]; then
    if ((status == 0)) || ! grep -Fq "$event_name: expected exactly one passing terminal event in $event_package" "$work/jq.err"; then
      echo "the event filter accepted $events (exit $status): $got" >&2
      exit 1
    fi
  elif [[ $status != 0 || $got != "$want" ]]; then
    echo "the event filter printed '$got' (exit $status) for $events, want '$want'" >&2
    exit 1
  fi
}
pass_line=$(terminal pass "$event_package" "$event_name")
{
  printf '{"Action":"start","Package":"%s"}\nnot json\n' "$event_package"
  printf '%s\n' "$pass_line"
  printf '{"Action":"pass","Package":"%s","Elapsed":4.0}\n' "$event_package"
} >"$work/events-pinned"
select_event "$work/events-pinned" "$pass_line"
terminal pass "$other_package" "$event_name" >"$work/events-other-package"
select_event "$work/events-other-package" refuse
{ printf '%s\n' "$pass_line"; terminal pass "$other_package" "$event_name"; } >"$work/events-two-packages"
select_event "$work/events-two-packages" refuse
printf '{"Time":"2026-12-31T00:00:09Z","Action":"pass","Test":"%s","Elapsed":3.1}\n' "$event_name" >"$work/events-no-package"
select_event "$work/events-no-package" refuse
terminal fail "$event_package" "$event_name" >"$work/events-failed"
select_event "$work/events-failed" refuse
terminal pass "$event_package" "$event_name/sub" >"$work/events-subtest"
select_event "$work/events-subtest" refuse
printf 'skew pack fixture: verified good pack and rejected wrong commit, wrong tree, missing blob, missing blob behind an inherited alternate, extra history, a second pack that relies on the first import, and a directory as output; an inherited GIT_DIR left the import in place\n'
printf 'skew launcher fixture: refused one missing pack of each kind, both missing, an unreadable pack state, a Docker that is not the Job test Docker, a cgroup that is not the isolated test cgroup, and neither, each before any Docker call or evidence\n'
printf 'skew event filter fixture: kept the one passing event of the named test in %s, and refused the same event in another package, events in two packages, an event with no package, a failed event and a subtest event alone\n' "$event_package"
