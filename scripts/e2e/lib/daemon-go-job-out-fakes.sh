# shellcheck shell=bash
# shellcheck disable=SC2154 # daemon-go-job-fakes.sh, which the test sources first, sets lib, scratch, repo, git_env and origin.

# daemon_go_out_fixture commits the checkout of daemon_go_script_repo and then a second, empty
# commit, so --ref HEAD~1 names a tree the client copies into its work directory before it asks
# Bazel, and writes the settings.
daemon_go_out_fixture() {
  daemon_go_script_repo
  daemon_go_commit
  "${git_env[@]}" git -C "$repo" commit -q --allow-empty -m second
  daemon_go_settings "$scratch/settings.json"
}

# placed WHERE NAME TMP ARG... runs the client's dry run of the guard.sh step from WHERE, with TMPDIR
# set to TMP, or unset where TMP is empty; its output is in $scratch/NAME.log and its exit status in
# status.
placed() {
  local where=$1 name=$2 tmp=$3
  shift 3
  status=0
  (
    cd "$where"
    if [ -n "$tmp" ]; then export TMPDIR=$tmp; else unset TMPDIR; fi
    client --dry-run --step 'script:scripts/e2e/guard.sh' "$@"
  ) >"$scratch/$name.log" 2>&1 || status=$?
  [ "$status" = 0 ] || [ "$status" = 2 ] || cat "$scratch/$name.log" >&2
}

# worked_in DIR [OUT] says whether the last run that copied the tested tree made its copy, which is
# where the fake Bazel ran, under DIR and outside OUT, the output directory. The census of DIR (leaks)
# then shows that nothing the client made there is left.
worked_in() {
  local pwd
  pwd=$(<"$FAKE_CALLS/bazel-pwd")
  if [[ $pwd == "$1"/* && ( -z ${2:-} || ( $pwd != "$2" && $pwd != "$2"/* ) ) ]]; then echo there; else echo "in $pwd"; fi
}

# census DIR prints the name of each entry of DIR, one per line, sorted; nothing where DIR is missing.
census() { [ ! -d "$1" ] || find "$1" -mindepth 1 -maxdepth 1 -printf '%f\n' | LC_ALL=C sort; }

# leaks DIR BEFORE [OUT] prints each entry of DIR that BEFORE, a census of DIR taken before the run,
# lacks, other than OUT, the name of the run's output: whatever the client named it, a work directory
# it left is one of them.
leaks() {
  local dir=$1 before=$2 out=${3:-}
  LC_ALL=C comm -13 <(sed '/^$/d' <<<"$before") <(census "$dir") | { if [ -n "$out" ]; then grep -vxF -- "$out"; else cat; fi; } || true
}

# daemon_go_sweep_fixture makes $tmp, the TMPDIR that the clients of a sweep test share, and a Bazel
# that hold puts first on PATH: it does what the fake Bazel does, writes its PID namespace to
# FAKE_CALLS/held-pid-ns, says "held", waits for a line of input and fails.
daemon_go_sweep_fixture() {
  daemon_go_out_fixture
  tmp="$scratch/a tmp"
  mkdir -p "$tmp" "$scratch/held"
  cat >"$scratch/held/bazel" <<'BASH'
#!/usr/bin/env bash
"${0%/held/bazel}/bin/bazel" "$@" >/dev/null
readlink /proc/self/ns/pid >"$FAKE_CALLS/held-pid-ns"
echo held >&2
read -r _
exit 1
BASH
  chmod +x "$scratch/held/bazel"
}

# hold NAME [COMMAND...] starts a client, under COMMAND where one is given, and returns when it waits
# in its Bazel query, with its work directory in running and its output until then in
# $scratch/NAME.log. finish lets that Bazel fail, so a client that still runs refuses and exits, and
# returns when no process of the client is left. ended waits for the client and sets held_status, its
# exit status. hold fails the test where its client prints no line for 30 seconds before its Bazel
# query, and finish where a process of the client still runs 30 seconds after the release.
hold() {
  local name=$1 before line=''
  shift
  before=$(census "$tmp")
  coproc held {
    [ "$#" = 0 ] || git_env=("$@" "${git_env[@]}")
    TMPDIR=$tmp PATH="$scratch/held:$PATH" client --dry-run --step 'script:scripts/e2e/guard.sh' --out "$scratch/$name-out" 2>&1
  }
  held_job=$!
  exec {release}>&"${held[1]}" {output}<&"${held[0]}"
  while IFS= read -r -t 30 line && [ "$line" != held ]; do printf '%s\n' "$line"; done <&"$output" >"$scratch/$name.log"
  [ "$line" = held ] || { echo "FAIL the $name client did not reach its Bazel query" >&2; cat "$scratch/$name.log" >&2; exit 1; }
  # shellcheck disable=SC2034 # The caller reads running.
  running=$tmp/$(leaks "$tmp" "$before")
}
finish() {
  echo >&"$release"
  timeout 30 cat <&"$output" >/dev/null || { echo 'FAIL a process of the held client still runs 30 seconds after its Bazel was released' >&2; exit 1; }
  exec {release}>&- {output}<&-
}
# shellcheck disable=SC2034 # The caller reads held_status.
ended() {
  held_status=0
  wait "$held_job" || held_status=$?
}

# sweep NAME runs a client that sweeps $tmp and then stops at once, because its --patch names no file.
# Its output is in $scratch/NAME.log.
sweep() {
  placed "$scratch" "$1" "$tmp" --patch "$scratch/no-patch" --out "$scratch/$1-out"
  expect "the $1 client: it gets past its sweep" "$(logged "$1" 'patch is not a file')" logged
}

# aged PATH AGO dates PATH and all it holds AGO back. there PATH says whether PATH is kept or removed.
# logged NAME TEXT says whether $scratch/NAME.log holds TEXT.
aged() { find "$1" -exec touch -h -d "$2 ago" {} +; }
there() { if [ -e "$1" ] || [ -L "$1" ]; then echo kept; else echo removed; fi; }
logged() { if grep -qF -- "$2" "$scratch/$1.log"; then echo logged; else echo 'not logged'; fi; }
