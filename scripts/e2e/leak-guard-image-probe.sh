#!/usr/bin/env bash
set -u

arm=${1:-}
case "$arm" in
  head | control) ;;
  *) echo "probe: the arm must be head or control, not '${arm}'"; echo "JOB-RESULT fail"; exit 2 ;;
esac

scratch=/scratch
runs=$scratch/runs

tailnet_label=mossy-lantern
magicdns_suffix=ts.net
refusable_host="quill-badger.${tailnet_label}.${magicdns_suffix}"
rule_class='names the invented tailnet host of this probe'

clean_domain=example.invalid
clean_line='a line of the probe that names nothing'
refusable_message="probe: the box at $refusable_host answered"
refusable_name='Probe Host'
refusable_email="probe@$refusable_host"
refusable_line="the probe box answers at $refusable_host"

real_git=/usr/bin/git

checks=0
mismatches=0

check() {
  checks=$((checks + 1))
  if [ "$2" = "$3" ]; then
    echo "CHECK $1: got [$2] want [$3]"
  else
    mismatches=$((mismatches + 1))
    echo "CHECK $1: got [$2] want [$3] MISMATCH"
  fi
}

die() {
  echo "SETUP FAILED: $*"
  echo "JOB-RESULT fail"
  exit 2
}

must() {
  if ! "$@"; then
    die "the step \`$*\` failed"
  fi
}

says() {
  case "$1" in
    *"$2"*) echo yes ;;
    *) echo no ;;
  esac
}

echo "== the image this Job is running"
echo "arm: $arm"
echo "uname: $(uname -a)"
echo "id: $(id)"
echo "processors: $(nproc)"
legion version || echo "legion version: exit $?"
"$real_git" --version
/usr/local/bin/jj --version

echo
echo "== the wrappers the image puts first on PATH"
check "the git on PATH" "$(command -v git || echo 'no git at all')" /opt/legion/bin/git
check "the jj on PATH" "$(command -v jj || echo 'no jj at all')" /opt/legion/bin/jj
check "the pre-push hook" "$(stat -c '%u:%g %a' /opt/legion/githooks/pre-push 2> /dev/null || echo 'no hook')" '0:0 755'
if legion leak-check --help > /dev/null 2>&1; then
  check "legion leak-check" present present
else
  check "legion leak-check" absent present
fi

echo
echo "== the run's own environment, all of it on the Job's emptyDir"
export HOME=$scratch/home
export XDG_CONFIG_HOME=$scratch/config
export TMPDIR=$scratch/tmp
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL=$scratch/gitconfig
export JJ_USER='Probe Clean'
export JJ_EMAIL="probe@$clean_domain"
export GIT_AUTHOR_NAME='Probe Clean'
export GIT_AUTHOR_EMAIL="probe@$clean_domain"
export GIT_COMMITTER_NAME='Probe Clean'
export GIT_COMMITTER_EMAIL="probe@$clean_domain"
must mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$TMPDIR" "$runs" "$scratch/empty"
: > "$GIT_CONFIG_GLOBAL"
echo "HOME=$HOME XDG_CONFIG_HOME=$XDG_CONFIG_HOME TMPDIR=$TMPDIR"

echo
echo "== the git daemon every guarded case pushes to"
daemon_log=$scratch/git-daemon.log
daemon_pid=""
daemon_port=""
stop_daemon() {
  [ -n "$daemon_pid" ] || return 0
  kill -TERM -- "-$daemon_pid" 2> /dev/null || kill -TERM "$daemon_pid" 2> /dev/null
  wait "$daemon_pid" 2> /dev/null
  daemon_pid=""
}
trap stop_daemon EXIT
for port in $(seq 9418 9427); do
  if ! (exec 3<> "/dev/tcp/127.0.0.1/$port") 2> /dev/null; then
    daemon_port=$port
    break
  fi
done
[ -n "$daemon_port" ] || die "every port from 9418 to 9427 on 127.0.0.1 accepts a connection already, so no git daemon of this Job's can listen there"
daemon_url=git://127.0.0.1:$daemon_port
must "$real_git" init -q --bare "$runs/daemon-answers.git"
setsid "$real_git" daemon --export-all --enable=receive-pack --informative-errors --reuseaddr \
  --listen=127.0.0.1 --port="$daemon_port" --base-path="$runs" > "$daemon_log" 2>&1 < /dev/null &
daemon_pid=$!
daemon_answered=no
for _ in $(seq 1 60); do
  kill -0 "$daemon_pid" 2> /dev/null || break
  if "$real_git" ls-remote "$daemon_url/daemon-answers.git" > /dev/null 2>&1; then
    daemon_answered=yes
    break
  fi
  sleep 1
done
if [ "$daemon_answered" != yes ] || ! kill -0 "$daemon_pid" 2> /dev/null; then
  sed 's/^/      git daemon | /' "$daemon_log"
  die "the git daemon of this Job did not answer a git ls-remote at $daemon_url within 60 s"
fi
echo "the git daemon: pid $daemon_pid, serving $runs at $daemon_url"

echo
echo "== the stand-in shared public leak check this Job writes for itself"
check_dir=$scratch/leak-check
must mkdir -p "$check_dir"
clears=$check_dir/public-leak-check.sh
internal_error=$check_dir/public-leak-check-internal-error.sh
cat > "$clears" <<'SH'
#!/usr/bin/env bash
# Clears every call: the private-name rules are what decide each verdict that keeps this check.
exit 0
SH
cat > "$internal_error" <<'SH'
#!/usr/bin/env bash
# k7's second shared-check failure: a check that could not finish.
echo "LEAK CHECK ERROR: this stand-in could not finish" >&2
exit 2
SH
must chmod +x "$clears" "$internal_error"
check "no check on PATH" "$(command -v public-leak-check.sh > /dev/null 2>&1 && echo found || echo none)" none
echo "the clearing stand-in: $clears"
echo "the internal-error stand-in: $internal_error"

echo
echo "== the private-name rule files this Job writes for itself"
rules_var=LEGION_PRIVATE_NAME_RULES_FILE
rules_dir=$scratch/rules
must mkdir -p "$rules_dir"
rule_file=$rules_dir/private-name-rules.toml
missing_rule_file=$rules_dir/no-such-rule-file.toml
unparseable_rule_file=$rules_dir/unparseable-rules.toml
refusable_pattern=${refusable_host//./[.]}
cat > "$rule_file" <<TOML
title = "the leak-guard image probe's own rules"

[[rules]]
id = "probe_host_rule"
description = "$rule_class"
regex = '''$refusable_pattern'''
TOML
printf '%s\n' 'this is = = no TOML [' > "$unparseable_rule_file"
must test -s "$rule_file"
must test -s "$unparseable_rule_file"
check "no file at the missing rule file's path" "$([ -e "$missing_rule_file" ] && echo present || echo absent)" absent
sed 's/^/      the rule file | /' "$rule_file"
echo "the missing rule file: $missing_rule_file"
echo "the unparseable rule file: $unparseable_rule_file"

echo
echo "== the shapes jj's own help enumerates"
help=$scratch/jj-git-push-help.txt
must jj git push --help > "$help" 2>&1
listed=$(grep -oE '^[[:space:]]+(-[a-zA-Z], )?--[a-z][a-z-]*' "$help" | grep -oE -- '--[a-z][a-z-]*' | sort -u)
echo "jj git push lists: $(echo "$listed" | tr '\n' ' ')"
for shape in --all --change --named --deleted --bookmark --dry-run; do
  case $'\n'"$listed"$'\n' in
    *$'\n'"$shape"$'\n'*) ;;
    *) die "jj git push no longer lists $shape, which this harness drives" ;;
  esac
done
if ! grep -q 'templates.git_push_bookmark' "$help"; then
  die "jj git push no longer names templates.git_push_bookmark, which this harness sets to drive the branch-name case under --change"
fi
echo "driven here: the bare shape, --all, --change, --named, --deleted, and --bookmark for the local-path case"
undriven=""
for shape in --revision --tag --tracked; do
  case $'\n'"$listed"$'\n' in
    *$'\n'"$shape"$'\n'*) undriven="$undriven $shape" ;;
  esac
done
echo "listed and not driven here:${undriven:- none}"

branch_of() {
  case "$1" in
    branch) printf 'probe-%s' "$refusable_host" ;;
    *) printf 'probe-%s' "$1" ;;
  esac
}

fragment_of() {
  case "$1" in
    message) printf 'message: %s' "$rule_class" ;;
    author) printf 'author: %s' "$rule_class" ;;
    line) printf 'probe.txt: %s' "$rule_class" ;;
    branch) printf 'the ref name: %s' "$rule_class" ;;
    *) printf '' ;;
  esac
}

match_line_of() {
  local record n line
  case "$1" in
    message) record=message n=1 line=$refusable_message ;;
    author) record=author n=1 line="$refusable_name <$refusable_email>" ;;
    line) record=probe.txt n=2 line=$refusable_line ;;
    branch) record='the ref name' n=1 line="refs/heads/$(branch_of branch)" ;;
    *) return 0 ;;
  esac
  printf '%s: %s: matched "%s" on line %s: "%s"' "$record" "$rule_class" "$refusable_host" "$n" "$line"
}

failure_of() {
  case "$1" in
    no-check) printf 'the shared public leak check could not be found' ;;
    internal-error) printf 'the shared public leak check could not finish (exit 2)' ;;
    rules-missing) printf 'the private-name rule file %s, which %s names, could not be opened' "$missing_rule_file" "$rules_var" ;;
    rules-unparseable) printf 'the private-name rule file %s, which %s names, is no rule file the guard can run' "$unparseable_rule_file" "$rules_var" ;;
    *) printf '' ;;
  esac
}

remote_state() { "$real_git" ls-remote "$1" 2> /dev/null | sort; }

ref_word() {
  printf '%s\n' "$1" | awk -v want="$2" '$2 == want { seen = 1 } END { print seen ? "present" : "absent" }'
}

git_base() {
  must "$real_git" init -q -b main "$1"
  printf '%s\n' "$clean_line" > "$1/probe.txt"
  must "$real_git" -C "$1" add probe.txt
  must "$real_git" -C "$1" commit -q -m 'probe: the base commit, which names nothing'
}

git_case_commit() {
  local message='probe: a commit that names nothing'
  local name='Probe Clean' email="probe@$clean_domain" line='another line that names nothing'
  case "$2" in
    message) message=$refusable_message ;;
    author) name=$refusable_name; email=$refusable_email ;;
    line) line=$refusable_line ;;
  esac
  printf '%s\n' "$line" >> "$1/probe.txt"
  must "$real_git" -C "$1" add probe.txt
  must env GIT_AUTHOR_NAME="$name" GIT_AUTHOR_EMAIL="$email" \
    GIT_COMMITTER_NAME="$name" GIT_COMMITTER_EMAIL="$email" \
    "$real_git" -C "$1" commit -q -m "$message"
}

jj_case_commit() {
  local message='probe: a commit that names nothing'
  local name='Probe Clean' email="probe@$clean_domain" line='another line that names nothing'
  case "$2" in
    message) message=$refusable_message ;;
    author) name=$refusable_name; email=$refusable_email ;;
    line) line=$refusable_line ;;
  esac
  if [ "$#" -ge 3 ]; then
    must env JJ_USER="$name" JJ_EMAIL="$email" jj -R "$1" new "$3"
  else
    must env JJ_USER="$name" JJ_EMAIL="$email" jj -R "$1" new
  fi
  printf '%s\n' "$line" >> "$1/probe.txt"
  must env JJ_USER="$name" JJ_EMAIL="$email" jj -R "$1" describe -m "$message"
  must jj -R "$1" new
}

jj_init() {
  must jj git init "$1"
  must jj -R "$1" git remote add origin "$2"
}

jj_base() {
  printf '%s\n' "$clean_line" > "$1/probe.txt"
  must jj -R "$1" describe -m 'probe: the base commit, which names nothing'
}

seed_remote_bookmark() {
  git_base "$3"
  must "$real_git" -C "$3" push -q "$1" "HEAD:refs/heads/$2"
}

push_bookmark_config() {
  printf 'templates.git_push_bookmark=%s' "'\"$1\"'"
}

push_in_shape() {
  case "$1" in
    git) env "${push_env[@]}" git -C "$2" push "$3" "HEAD:refs/heads/$4" ;;
    jj-bare) env "${push_env[@]}" jj -R "$2" git push --remote origin ;;
    jj-all) env "${push_env[@]}" jj -R "$2" git push --remote origin --all ;;
    jj-change) env "${push_env[@]}" jj -R "$2" git push --remote origin --change @- --config "$(push_bookmark_config "$4")" ;;
    jj-named) env "${push_env[@]}" jj -R "$2" git push --remote origin --named "$4=@-" ;;
    jj-bookmark) env "${push_env[@]}" jj -R "$2" git push --remote origin --bookmark "$4" ;;
    jj-deleted) env "${push_env[@]}" jj -R "$2" git push --remote origin --deleted ;;
    jj-gerrit) env "${push_env[@]}" jj -R "$2" gerrit upload --remote origin --remote-branch main -r @- --config "git.executable-path=$real_git" ;;
    jj-unwrapped) env "${push_env[@]}" PATH="$unwrapped_path" jj -R "$2" git push --remote origin --named "$4=@-" ;;
    *) die "no such shape: $1" ;;
  esac
}

show_push() {
  printf '%s\n' "$1" | sed 's/^/      push | /'
  echo "      push exited $2"
  printf '%s\n' "${3:-(no ref)}" | sed 's/^/      ls-remote before | /'
  printf '%s\n' "${4:-(no ref)}" | sed 's/^/      ls-remote after  | /'
}

jj_dry_run() {
  case "$1" in
    jj-bare) jj -R "$2" git push --remote origin --dry-run 2>&1 ;;
    jj-all) jj -R "$2" git push --remote origin --all --dry-run 2>&1 ;;
    jj-change) jj -R "$2" git push --remote origin --change @- --config "$(push_bookmark_config "$3")" --dry-run 2>&1 ;;
    jj-named) jj -R "$2" git push --remote origin --named "$3=@-" --dry-run 2>&1 ;;
    jj-bookmark) jj -R "$2" git push --remote origin --bookmark "$3" --dry-run 2>&1 ;;
    jj-deleted) jj -R "$2" git push --remote origin --deleted --dry-run 2>&1 ;;
  esac
}

run_case() {
  local shape=$1 kase=$2 variant=$3
  local id="$shape/$kase/$variant"
  local name=$shape-$kase-$variant
  local dir=$runs/$name
  local bare=$dir/origin.git workspace=$dir/work seed=$dir/seed
  local url=$daemon_url/$name/origin.git
  local branch
  branch=$(branch_of "$kase")
  if [ "$variant" = local-path ]; then
    url=$bare
  fi

  must mkdir -p "$dir"
  must "$real_git" init -q --bare "$bare"

  case "$shape" in
    git)
      git_base "$workspace"
      git_case_commit "$workspace" "$kase"
      if [ "$variant" = local-path ]; then
        must "$real_git" -C "$workspace" remote add origin "$bare"
      fi
      ;;
    jj-all | jj-change | jj-named | jj-bookmark)
      jj_init "$workspace" "$url"
      jj_base "$workspace"
      jj_case_commit "$workspace" "$kase"
      if [ "$shape" = jj-all ] || [ "$shape" = jj-bookmark ]; then
        must jj -R "$workspace" bookmark set "$branch" -r @-
      fi
      ;;
    jj-bare)
      seed_remote_bookmark "$bare" "$branch" "$seed"
      jj_init "$workspace" "$url"
      must jj -R "$workspace" git fetch --remote origin
      must jj -R "$workspace" bookmark track "$branch@origin"
      jj_case_commit "$workspace" "$kase" "$branch"
      must jj -R "$workspace" bookmark set "$branch" -r @-
      ;;
    jj-deleted)
      seed_remote_bookmark "$bare" "$branch" "$seed"
      jj_init "$workspace" "$url"
      must jj -R "$workspace" git fetch --remote origin
      must jj -R "$workspace" bookmark track "$branch@origin"
      must jj -R "$workspace" bookmark delete "$branch"
      ;;
    *) die "no such shape: $shape" ;;
  esac

  case "$variant" in
    clears) push_env=("PUBLIC_LEAK_CHECK=$clears" "$rules_var=$rule_file") ;;
    no-rules) push_env=(-u "$rules_var" "PUBLIC_LEAK_CHECK=$clears") ;;
    no-check) push_env=(-u PUBLIC_LEAK_CHECK "HOME=$scratch/empty" "XDG_CONFIG_HOME=$scratch/empty"
      "LEGION_LEAK_CHECKER_MANIFEST_SHA256=5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e" "$rules_var=$rule_file") ;;
    internal-error) push_env=("PUBLIC_LEAK_CHECK=$internal_error" "$rules_var=$rule_file") ;;
    rules-missing) push_env=("PUBLIC_LEAK_CHECK=$clears" "$rules_var=$missing_rule_file") ;;
    rules-unparseable) push_env=("PUBLIC_LEAK_CHECK=$clears" "$rules_var=$unparseable_rule_file") ;;
    local-path) push_env=(-u PUBLIC_LEAK_CHECK "$rules_var=$rule_file") ;;
    *) die "no such variant: $variant" ;;
  esac

  echo
  echo "---- $id (branch $branch, remote $url)"
  if [ "$shape" != git ]; then
    printf '%s\n' "$(jj_dry_run "$shape" "$workspace" "$branch")" | sed 's/^/      jj --dry-run | /'
  fi

  local before after out status
  before=$(remote_state "$url")
  out=$(push_in_shape "$shape" "$workspace" "$url" "$branch" 2>&1)
  status=$?
  after=$(remote_state "$url")
  show_push "$out" "$status" "$before" "$after"

  local status_word remote_word
  if [ "$status" -eq 0 ]; then status_word=zero; else status_word=non-zero; fi
  if [ "$before" = "$after" ]; then remote_word=unchanged; else remote_word=changed; fi

  local want=land
  case "$variant" in
    clears) [ "$kase" = clean ] || want=refuse-rules ;;
    no-check | internal-error | rules-missing | rules-unparseable) want=refuse-setup ;;
    local-path) [ "$arm" = head ] || want=refuse-rules ;;
  esac

  case "$want" in
    refuse-rules)
      check "$id the push" "$status_word" non-zero
      check "$id the remote" "$remote_word" unchanged
      check "$id names the refusal" "$(says "$out" 'LEAK CHECK: refusing')" yes
      check "$id names the record and the class" "$(says "$out" "$(fragment_of "$kase")")" yes
      check "$id names what matched and its line" "$(says "$out" "$(match_line_of "$kase")")" yes
      ;;
    refuse-setup)
      check "$id the push" "$status_word" non-zero
      check "$id the remote" "$remote_word" unchanged
      check "$id names the failure" "$(says "$out" 'LEAK CHECK SETUP ERROR')" yes
      check "$id names which failure" "$(says "$out" "$(failure_of "$variant")")" yes
      ;;
    land)
      check "$id the push" "$status_word" zero
      check "$id the remote" "$remote_word" changed
      if [ "$shape" = jj-deleted ]; then
        check "$id the ref" "$(ref_word "$after" "refs/heads/$branch")" absent
      else
        check "$id the ref" "$(ref_word "$after" "refs/heads/$branch")" present
      fi
      ;;
  esac

  if [ "$variant" = no-rules ] || { [ "$variant" = local-path ] && [ "$arm" = head ]; }; then
    check "$id prints no LEAK CHECK line" "$(says "$out" 'LEAK CHECK')" no
  fi
}

private_names_push() {
  local shape=$1 scenario=$2 dir bare url workspace branch ref expected after out status
  dir=$runs/private-names-$shape-$scenario
  workspace=$dir/work
  branch=image-probe
  ref=refs/heads/$branch
  if [[ $scenario == other ]]; then
    bare=$dir/other.git
  else
    bare=$dir/github.com/cybermonklabs/legion.git
  fi
  url=$bare
  must mkdir -p "$(dirname "$bare")"
  must "$real_git" init -q --bare "$bare"
  if [[ $shape == git ]]; then
    git_base "$workspace"
    must "$real_git" -C "$workspace" remote add origin "$url"
    if [[ $scenario != clean ]]; then
      printf '%s\n' zebracorn-fixture > "$workspace/canary.txt"
      must "$real_git" -C "$workspace" add canary.txt
      must "$real_git" -C "$workspace" commit -qm 'Add the canary'
    fi
    expected=$("$real_git" -C "$workspace" rev-parse HEAD) || die "cannot read the Git probe commit"
  else
    jj_init "$workspace" "$url"
    jj_base "$workspace"
    if [[ $scenario != clean ]]; then
      printf '%s\n' zebracorn-fixture > "$workspace/canary.txt"
    fi
    must jj -R "$workspace" new
    must jj -R "$workspace" bookmark set "$branch" -r @-
    expected=$(jj -R "$workspace" log -r @- --no-graph -T commit_id) || die "cannot read the Jujutsu probe commit"
  fi
  push_env=(-u "$rules_var" -u PUBLIC_LEAK_CHECK "PRIVATE_NAMES_GITLEAKS_CONFIG=$private_names_rules")
  out=$(push_in_shape "$shape" "$workspace" "$url" "$branch" 2>&1)
  status=$?
  after=$("$real_git" --git-dir="$bare" for-each-ref --format='%(objectname)' "$ref") ||
    die "cannot read $bare after the push"
  echo "---- private-names/$shape/$scenario ($ref)"
  show_push "$out" "$status" '' "$after"
  if [[ $arm == head && $scenario == planted ]]; then
    check "$shape refuses the planted push" "$([[ $status != 0 ]] && echo refused || echo allowed)" refused
    check "$shape names the scanner's rule" "$(says "$out" 'image-probe-canary')" yes
    check "$shape leaves the guarded ref absent" "$after" ''
  else
    check "$shape $scenario exits cleanly" "$status" 0
    check "$shape $scenario publishes the expected commit" "$after" "$expected"
  fi
}

echo
echo "======== repository-specific private names before Git and Jujutsu pushes"
private_names_rules=$scratch/private-names-probe.toml
cat > "$private_names_rules" <<'TOML'
title = "Worker image push fixture"

[[rules]]
id = "image-probe-canary"
description = "Synthetic private-name finding"
regex = '''zebracorn-fixture'''
TOML
must test -s "$private_names_rules"
for shape in git jj-bookmark; do
  for scenario in planted clean other; do
    private_names_push "$shape" "$scenario"
  done
done

echo
echo "======== k1: the five cases, under git push and under each jj shape"
echo "Each push names the Job's own rule file in $rules_var, the stand-in shared check clears, and"
echo "the push goes to the git daemon."
for shape in git jj-bare jj-all jj-change jj-named; do
  for kase in message author line branch clean; do
    run_case "$shape" "$kase" clears
  done
done
echo
echo "---- jj-deleted carries two of the five"
echo "A deletion sends a ref change and no commit, so the message, the author identity and the"
echo "added line have no form under --deleted; the four shapes above drive them. What a ref change"
echo "can carry is the ref name, which is the branch-name case, and a name that holds nothing,"
echo "which is the clean case; both are driven here."
for kase in branch clean; do
  run_case jj-deleted "$kase" clears
done

echo
echo "======== no rule file named: a refusable push, under git push and under each jj shape"
echo "$rules_var is unset, as in a pod whose daemon hands it no rule file. Neither arm's"
echo "guard then runs a private-name rule: the push lands, and no command prints a LEAK CHECK line,"
echo "since the daemon says once at boot that no rule file is named. The added-line case is driven"
echo "under every shape that sends a commit, and the branch-name case under --deleted, which sends"
echo "none."
for shape in git jj-bare jj-all jj-change jj-named; do
  run_case "$shape" line no-rules
done
run_case jj-deleted branch no-rules

echo
echo "======== k7: the four setup failures, at k1's own call sites"
echo "Two are the shared check's: none resolves, and the one that resolves exits 2 for an internal"
echo "error. Two are the rule file's: $rules_var names a path at which no file"
echo "is, or a file that is no TOML. Each is driven under git push and under every jj shape, on the"
echo "clean case, so the only reason to refuse is the failure itself, and both arms refuse each."
for variant in no-check internal-error rules-missing rules-unparseable; do
  for shape in git jj-bare jj-all jj-change jj-named jj-deleted; do
    run_case "$shape" clean "$variant"
  done
done

echo
echo "======== local-path: a refusable push that can only write to a local path"
echo "The line case, from a repository whose every remote is a local bare repository, to that"
echo "repository by its path, under git push and under jj git push --bookmark, with $rules_var naming"
echo "the Job's rule file and no shared check named. On the head's image the hook clears a push that"
echo "can only write to a local path, so each lands and prints no LEAK CHECK line. Main's image at"
echo "the base reads it as it reads any push, and its rules refuse it."
for shape in git jj-bookmark; do
  run_case "$shape" line local-path
done

unwrapped_path=""
IFS=: read -ra path_entries <<< "$PATH"
for entry in "${path_entries[@]}"; do
  [ "$entry" = /opt/legion/bin ] || unwrapped_path=${unwrapped_path:+$unwrapped_path:}$entry
done

run_outside_case() {
  local shape=$1
  local id="$shape/message/clears"
  local name=$shape-message-clears
  local dir=$runs/$name
  local bare=$dir/origin.git workspace=$dir/work url=$daemon_url/$name/origin.git
  local branch ref before after out status
  branch=$(branch_of message)

  must mkdir -p "$dir"
  must "$real_git" init -q --bare "$bare"
  jj_init "$workspace" "$url"
  jj_base "$workspace"
  jj_case_commit "$workspace" message

  echo
  echo "---- $id (branch $branch, remote $url)"
  before=$(remote_state "$url")
  case "$shape" in
    jj-gerrit) ref=refs/for/main ;;
    jj-unwrapped)
      ref=refs/heads/$branch
      check "$id the jj off the wrappers' PATH" "$(PATH=$unwrapped_path; command -v jj || echo 'no jj at all')" /usr/local/bin/jj
      check "$id the git off the wrappers' PATH" "$(PATH=$unwrapped_path; command -v git || echo 'no git at all')" "$real_git"
      ;;
    *) die "no such shape: $shape" ;;
  esac
  push_env=("PUBLIC_LEAK_CHECK=$clears" "$rules_var=$rule_file")
  out=$(push_in_shape "$shape" "$workspace" "$url" "$branch" 2>&1)
  status=$?
  after=$(remote_state "$url")
  show_push "$out" "$status" "$before" "$after"

  local remote_word=changed
  [ "$before" != "$after" ] || remote_word=unchanged
  if [ "$shape" = jj-gerrit ]; then
    check "$id the push" "exit $status" "exit 2"
    check "$id the remote" "$remote_word" unchanged
    check "$id names the failure" "$(says "$out" 'LEAK CHECK SETUP ERROR')" yes
    check "$id names the git.executable-path it refuses" "$(says "$out" "git.executable-path is $real_git")" yes
  else
    check "$id the push" "exit $status" "exit 0"
    check "$id the remote" "$remote_word" changed
    check "$id the ref" "$(ref_word "$after" "$ref")" present
  fi
}

echo
echo "======== jj-push-author-from-trailer: the push step, in a repository of its own"
author_id=jj-push-author-from-trailer
author_dir=$runs/$author_id
author_bare=$author_dir/origin.git
author_work=$author_dir/work
author_branch=probe-author-from-trailer
maker_name='Probe Maker'
maker_email="maker@$clean_domain"
implementer_name='Probe Implementer'
implementer_email="implementer@$clean_domain"
role_identities=$(printf '{"implementer":{"name":"%s","email":"%s"},"tester":{"name":"%s","email":"%s"}}' \
  "$implementer_name" "$implementer_email" "$maker_name" "$maker_email")
must mkdir -p "$author_dir"
must "$real_git" init -q --bare "$author_bare"
jj_init "$author_work" "$author_bare"
jj_base "$author_work"
must env JJ_USER="$maker_name" JJ_EMAIL="$maker_email" jj -R "$author_work" new
printf '%s\n' 'a line the implementer wrote' >> "$author_work/probe.txt"
must env JJ_USER="$implementer_name" JJ_EMAIL="$implementer_email" jj -R "$author_work" commit \
  -m "$(printf 'probe: a commit the implementer described\n\nLegion-Role: implementer')"
must jj -R "$author_work" bookmark set "$author_branch" -r @-

echo
echo "---- $author_id (branch $author_branch, remote $author_bare)"
author_before=$(/usr/local/bin/jj -R "$author_work" --ignore-working-copy log --no-graph -r @- \
  -T 'author.name() ++ " <" ++ author.email() ++ ">"')
check "$author_id the author before the push" "$author_before" "$maker_name <$maker_email>"
author_out=$(env "LEGION_ROLE_IDENTITIES=$role_identities" \
  jj -R "$author_work" git push --remote origin --bookmark "$author_branch" 2>&1)
author_status=$?
printf '%s\n' "$author_out" | sed 's/^/      push | /'
echo "      push exited $author_status"
author_after=$("$real_git" --git-dir "$author_bare" log -1 --format='%an <%ae>' "refs/heads/$author_branch" 2> /dev/null || echo 'no commit')
echo "      the remote commit's author: $author_after"
if [ "$author_status" -eq 0 ]; then author_status_word=zero; else author_status_word=non-zero; fi
check "$author_id the push" "$author_status_word" zero
check "$author_id the remote commit's author" "$author_after" "$implementer_name <$implementer_email>"
check "$author_id names the rewrite" "$(says "$author_out" 'legion jj: implementer: ')" yes
check "$author_id prints no LEAK CHECK line" "$(says "$author_out" 'LEAK CHECK')" no

echo
echo "======== the gerrit upload, and the negative control: a push the guard never sees"
run_outside_case jj-gerrit
run_outside_case jj-unwrapped

echo
echo "======== summary"
echo "arm: $arm"
echo "checks: $checks"
echo "mismatches: $mismatches"
if [ "$mismatches" -eq 0 ]; then
  echo "JOB-RESULT pass"
  exit 0
fi
echo "JOB-RESULT fail"
exit 1
