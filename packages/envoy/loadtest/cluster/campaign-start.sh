#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
usage: campaign-start.sh --state <dir> --namespace <namespace> --campaign <id> --title-check-accept <list>
         --inputs <dir> [--pack <archive>=<sha256>]... [--tree <dir>=<sha256>]...
         -- <arguments of a start> [-- <arguments of a take-up>]

Runs loadgen campaign as a Job's one command, so that each start of the Job goes on with the same
campaign: without the claim <id>-records it starts the campaign, with it it takes the campaign up.

  --state               the campaign's state, the same absolute path at each start of the Job
  --title-check-accept  the title columns that a person accepted; it has no default
  --inputs              the folder that the archives are unpacked into
  --pack                an archive of inputs, and its SHA-256
  --tree                a folder of inputs, and the SHA-256 of its SHA256SUMS, which lists its files

It checks every sum before it unpacks or calls anything, and exits 2 where one is wrong. At every end of
the program, a failure and a termination included, it writes the result files to standard output as
loadgen job-files does, under the run <id>, and exits with the program's own code: 0 done, 3 stopped,
4 needs the next dump, 5 waits for a word, 1 an error.
EOF
}

note() { printf 'campaign-start: %s\n' "$*" >&2; }
refuse() {
  note "$* (see campaign-start.sh --help); nothing was called"
  exit 2
}

stop() {
  stopped=1
  [ -n "${!:-}" ] || exit 143
  kill -TERM "$!" 2>/dev/null || :
}
trap stop TERM INT

state='' namespace='' campaign='' titles='' inputs='' packs=() trees=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  [ "$1" != --help ] || { usage; exit; }
  [ "$#" -ge 2 ] && [ -n "$2" ] && [ "$2" != -- ] || refuse "$1 takes a value"
  case $1 in
    --state) state=$2 ;;
    --namespace) namespace=$2 ;;
    --campaign) campaign=$2 ;;
    --title-check-accept) titles=$2 ;;
    --inputs) inputs=$2 ;;
    --pack | --tree)
      [[ $2 =~ ^.+=[0-9a-f]{64}$ ]] || refuse "$1 '$2' is not <path>=<sha256>"
      if [ "$1" = --pack ]; then packs+=("$2"); else trees+=("$2"); fi
      ;;
    *) refuse "$1 is not an option" ;;
  esac
  shift 2
done
[ -n "$state" ] || refuse "--state is required"
[ -n "$namespace" ] || refuse "--namespace is required"
[ -n "$campaign" ] || refuse "--campaign is required"
[ -n "$titles" ] || refuse "--title-check-accept is required"
[ -n "$inputs" ] || refuse "--inputs is required"
[ "$#" -gt 1 ] || refuse "the program's arguments are required after --"
shift
start=() take_up=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  start+=("$1")
  shift
done
[ "$#" = 0 ] || take_up=("${@:2}")

for pack in "${packs[@]}"; do
  sha256sum --check --status --strict <<<"${pack##*=}  ${pack%=*}" || refuse "${pack%=*} is absent or has not the SHA-256 ${pack##*=}"
done
for tree in "${trees[@]}"; do
  dir=${tree%=*}
  sha256sum --check --status --strict <<<"${tree##*=}  $dir/SHA256SUMS" || refuse "$dir/SHA256SUMS is absent or has not the SHA-256 ${tree##*=}"
  (cd -- "$dir" && sha256sum --check --quiet --strict SHA256SUMS) || refuse "$dir holds a file that its SHA256SUMS does not"
done

mkdir -p -- "$inputs"
for pack in "${packs[@]}"; do tar -xf "${pack%=*}" -C "$inputs"; done

claim=$(kubectl -n "$namespace" get persistentvolumeclaim "$campaign-records" --ignore-not-found -o name) || {
  note "whether $namespace holds the claim $campaign-records could not be read, so the campaign is neither started nor taken up"
  exit 1
}
args=(-state "$state" -namespace "$namespace" -campaign "$campaign" -title-check-accept "$titles" "${start[@]}")
[ -z "$claim" ] || args=(-state "$state" -resume -namespace "$namespace" -campaign "$campaign" -title-check-accept "$titles" "${take_up[@]}")
note "$campaign has ${claim:-no records} in $namespace: loadgen campaign ${args[*]}"

loadgen campaign "${args[@]}" </dev/null &
while :; do
  stopped='' code=0
  wait "$!" || code=$?
  [ -n "$stopped" ] || break
done
note "loadgen campaign ended with $code"

last=0
for dir in "$state"/reports/*/; do
  number=$(basename -- "$dir")
  [[ ! $number =~ ^[0-9]+$ ]] || ((number <= last)) || last=$number
done
printed=''
for name in shapes-result.md post-database.md post-storage.md checks.json estimate.md estimate.json instances-after.json \
  hub-growth.json degraded-causes.json dry-run-check.json "reports/$last/SHAPES.md" "reports/$last/shapes.json" state.json; do
  [ -f "$state/$name" ] || continue
  printed=1
  loadgen job-files -step "$state" -run "$campaign" "$name" || note "$state/$name was not printed"
done
[ -n "$printed" ] || note "$state holds no result file"
exit "$code"
