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
