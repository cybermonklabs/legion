#!/usr/bin/env bash
# The probe of scripts/e2e/leak-guard-image-job.sh, run inside the worker image by a Kubernetes
# Job. One argument: the arm, which the harness passes as the last argument of the Job's command —
# `head` for the image under test, `control` for main's published image at the base commit the
# change merges onto. Both images carry the wrappers and the hook, and the `legion` of each runs
# the private-name rule file LEGION_PRIVATE_NAME_RULES_FILE names and no rule of its own, so one
# probe serves both and the expectations are stated once: every case gets the same verdict on both
# arms but `local-path`, a refusable push to a local bare repository from a repository whose every
# remote is one, which the head's hook clears, so it lands, and the control's guard refuses. The
# arm is how the probe knows which of the two that case must do. Every other case pushes to a
# `git daemon` the Job serves on 127.0.0.1, a destination with a host, so none of them lands only
# because the head's hook cleared a push to a local path, but `jj-push-author-from-trailer`,
# whose push to a local bare repository must land on both arms. Either arm ends with its own
# negative control, a push the guard never sees, which must land. Every check prints
# `CHECK <name>: got [x] want [y]`, and the last line is `JOB-RESULT pass` or `JOB-RESULT fail`,
# which is the verdict the harness reads; a Job's own phase says only that the container exited 0.
#
# It is no proof of its own and nothing runs it from a checkout: a Job holds no checkout, so the
# harness beside this file reads this text in and writes it into the Job's command, which is the
# only way the probe reaches the container. The two files are one recipe; read them together, and
# change neither alone.
#
# No `set -e`: a refused push is a non-zero status this reads rather than an end of the run. Every
# step that must succeed goes through `must`, which ends the run with `JOB-RESULT fail` when it
# does not, so a probe that could not build its fixtures never reads as a pass.
set -u

arm=${1:-}
case "$arm" in
  head | control) ;;
  *) echo "probe: the arm must be head or control, not '${arm}'"; echo "JOB-RESULT fail"; exit 2 ;;
esac

scratch=/scratch
# Every case's repositories, one directory each, and what the git daemon serves.
runs=$scratch/runs

# The host every refusable case carries. It is of the shape a Tailscale MagicDNS name takes and is
# built here from two pieces, so no line of this file carries such a name whole: the words are
# invented and name no machine and no tailnet.
tailnet_label=mossy-lantern
magicdns_suffix=ts.net
refusable_host="quill-badger.${tailnet_label}.${magicdns_suffix}"
# The class a refusal has to name, or the push was refused for some other reason and the case
# proved nothing: the description of the one rule of the rule file this Job writes (below), which
# both arms' guards run.
rule_class='names the invented tailnet host of this probe'

clean_domain=example.invalid
clean_line='a line of the probe that names nothing'
# What each refusable case writes, in one place, because the head's refusal must name the line of
# the record the host stands on (match_line_of): the commit message, the author identity, and the
# line added to the tracked file.
refusable_message="probe: the box at $refusable_host answered"
refusable_name='Probe Host'
refusable_email="probe@$refusable_host"
refusable_line="the probe box answers at $refusable_host"

# The image's real binaries, behind the wrappers. The build's last step refuses an image whose git
# is anywhere but /usr/bin/git and whose jj is anywhere but /usr/local/bin/jj, so these are the two
# the wrappers run. They are used here for the reads this probe makes of the remote and for seeding
# a remote before a measured push: a seed is not a write under test, and a read through the wrapper
# would put the wrapper in the path of its own observation.
real_git=/usr/bin/git

checks=0
mismatches=0

check() { # check <name> <got> <want>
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
# On both arms' images the two wrappers lead PATH with the real binaries behind them, and the
# pre-push hook is root's in a directory no role can write: main's image at the base carries them
# too, so the arms part only where this change parts them.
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
# On the head's image the hook clears a push that can only write to a local path, so every case
# that a guard is to read pushes to a destination with a host: this daemon, which serves each bare
# repository under the runs directory on 127.0.0.1, inside the Job and nowhere else. A case's
# runs/<case dir>/origin.git is git://127.0.0.1:<port>/<case dir>/origin.git, for `git push` as
# the URL and for each jj shape as origin's URL, and `git ls-remote` reads it there before and
# after each push. The daemon is the real git, so no wrapper and no hook stands between a push and
# the repository it lands in. Its port is the first from 9418 on that nothing in the Job's own
# network namespace accepts a connection at, and it is stopped by its process id when the probe
# exits, however it exits.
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
# setsid makes the daemon the leader of a process group of its own, so the stop reaches the
# receive-pack and upload-pack processes it forks too.
setsid "$real_git" daemon --export-all --enable=receive-pack --informative-errors --reuseaddr \
  --listen=127.0.0.1 --port="$daemon_port" --base-path="$runs" > "$daemon_log" 2>&1 < /dev/null &
daemon_pid=$!
daemon_answered=no
for _ in $(seq 1 60); do
  # A daemon that exited could not listen, and an answer then is some other program's.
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
# A Job runs no launcher, so the daemon pushes it no copy of the private shared check. These
# stand-ins are what PUBLIC_LEAK_CHECK names instead. The clearing one passes every call, so
# wherever a case keeps it, the private-name rules alone decide the verdict; the other two are
# k7's two shared-check failures.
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
# The directory is not on PATH, so the "no check resolves" variant below really resolves none:
# the guard looks at PUBLIC_LEAK_CHECK, then public-leak-check.sh on PATH, then a pointer file
# under the configuration home.
check "no check on PATH" "$(command -v public-leak-check.sh > /dev/null 2>&1 && echo found || echo none)" none
echo "the clearing stand-in: $clears"
echo "the internal-error stand-in: $internal_error"

echo
echo "== the private-name rule files this Job writes for itself"
# A Job runs no launcher, so no daemon hands it the deployment's rule file, as one hands it to each
# role's launch. This Job writes one of its own instead, which k1's cases and the local-path case
# name in LEGION_PRIVATE_NAME_RULES_FILE: one rule, for the invented host above and no other. Its
# pattern is the host with each full stop a one-character class, so it matches the host's own text
# and no line of this file carries the host whole. Its description, rule_class, holds no colon,
# because a report line parts the record, the class and what matched with colons. The two other
# paths are the rule file's two setup failures: a path at which no file is, and a file that is no
# TOML.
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
# The shapes are read out of the image's own jj rather than from a list typed here, and a shape
# this probe drives that jj no longer has ends the run: a harness that silently stopped driving a
# shape would report a pass for a push nobody made.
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
# The branch-name case under --change needs jj's own setting for the generated bookmark name,
# because --change names the bookmark itself.
if ! grep -q 'templates.git_push_bookmark' "$help"; then
  die "jj git push no longer names templates.git_push_bookmark, which this harness sets to drive the branch-name case under --change"
fi
echo "driven here: the bare shape, --all, --change, --named, --deleted, and --bookmark for the local-path case"
# The other options that select what a push sends are named rather than silently left out, and
# they are read out of the same help: each selects updates the shapes driven here already carry
# to the same wrapper, so the wrapper sees nothing new in them.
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

# fragment_of <case> is the part of the report line a refusal must carry: the record, then the
# class of the Job's rule. The records are the guard's own
# (packages/daemon/internal/leakguard/push.go), so the added-line case and the branch-name case
# are told apart here rather than being read as one refusal.
fragment_of() {
  case "$1" in
    message) printf 'message: %s' "$rule_class" ;;
    author) printf 'author: %s' "$rule_class" ;;
    line) printf 'probe.txt: %s' "$rule_class" ;;
    branch) printf 'the ref name: %s' "$rule_class" ;;
    *) printf '' ;;
  esac
}

# match_line_of <case> is the whole report line a refusal by the rules must carry: the record, the
# class of the Job's rule, the text it matched and the line of the record that text stands on, as
# the guard writes one (`<record>: <class>: matched "<match>" on line <n>: "<line>"`, RuleSet.scan
# in packages/daemon/internal/leakguard/rules.go). Each of these lines is printable ASCII with no
# double quote and no backslash, so Go's quoting of it is the line between double quotes. The
# message and the identity are one line each, the added line is the tracked file's second, after
# the base commit's one, and the ref is named in full.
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

# failure_of <variant> is what a setup failure must say it met: the shared check's two failures in
# the guard's words for them (packages/daemon/internal/leakguard/check.go), and the rule file's two
# naming the file, the variable that named it and why it cannot be used (Guard.rules,
# packages/daemon/internal/leakguard/leakguard.go).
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

# A git clone with one clean commit holding the tracked file every case appends to.
git_base() {
  must "$real_git" init -q -b main "$1"
  printf '%s\n' "$clean_line" > "$1/probe.txt"
  must "$real_git" -C "$1" add probe.txt
  must "$real_git" -C "$1" commit -q -m 'probe: the base commit, which names nothing'
}

# The case's own commit, on top of that base. Exactly one thing about it names the host, which is
# what makes each case a case: the message, the identity, the added line, or nothing at all (the
# branch-name case, whose only hit is the ref, and the clean case, which has none).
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

# The same, in a jj repository. The case's commit is made under the case's own identity, because
# jj sets a commit's author when it creates it: a `jj describe` afterwards moves the committer and
# leaves the author as it was, so an identity set only at describe time would never reach the
# author record the guard reads. The third argument is the revision to build on, where the shape
# has one of its own. @ is left empty above the case's commit, so every shape pushes @- and none
# pushes the working copy itself; nothing empty and undescribed is left between the commits a
# push would send, which jj refuses to push at all.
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

jj_init() { # jj_init <workspace> <url>
  must jj git init "$1"
  must jj -R "$1" git remote add origin "$2"
}

# One clean base commit for a shape whose remote holds none: it is @ itself, described, so that
# the case's commit sits straight on top of it.
jj_base() { # jj_base <workspace>
  printf '%s\n' "$clean_line" > "$1/probe.txt"
  must jj -R "$1" describe -m 'probe: the base commit, which names nothing'
}

# A remote that already holds the bookmark, pushed to by its path with the real git, so the bare
# and --deleted shapes have a tracked bookmark to move and to delete. Seeding is not a write under
# test: it is how the state those two shapes need comes to exist at all.
seed_remote_bookmark() { # seed_remote_bookmark <bare> <branch> <seed dir>
  git_base "$3"
  must "$real_git" -C "$3" push -q "$1" "HEAD:refs/heads/$2"
}

# The measured push itself, one shape at a time. push_env is the environment the push is made in,
# which run_case sets from the case's variant.
# jj-gerrit and jj-unwrapped are the two pushes outside the git push shapes, run_outside_case's,
# and are described above it.
#
# --change names the bookmark itself, from the change id, so the branch-name case reaches it only
# through jj's own setting for that name. The value is a TOML string holding a template, and the
# template for a fixed name is a string literal, which is why the name is quoted twice: the outer
# single quotes are TOML's and the inner double quotes are the template's.
push_bookmark_config() { # push_bookmark_config <branch>
  printf 'templates.git_push_bookmark=%s' "'\"$1\"'"
}

push_in_shape() { # push_in_shape <shape> <workspace> <url> <branch>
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

# show_push <output> <status> <remote before> <remote after>: what a measured push printed, its exit
# status, and the remote's refs before it and after it.
show_push() {
  printf '%s\n' "$1" | sed 's/^/      push | /'
  echo "      push exited $2"
  printf '%s\n' "${3:-(no ref)}" | sed 's/^/      ls-remote before | /'
  printf '%s\n' "${4:-(no ref)}" | sed 's/^/      ls-remote after  | /'
}

# What jj itself says the shape would change, read before the measured push. This is the shapes
# being driven against jj's own `--dry-run` output rather than against a list typed here: a shape
# that selected nothing would print nothing, and the check below would catch it.
jj_dry_run() { # jj_dry_run <shape> <workspace> <branch>
  case "$1" in
    jj-bare) jj -R "$2" git push --remote origin --dry-run 2>&1 ;;
    jj-all) jj -R "$2" git push --remote origin --all --dry-run 2>&1 ;;
    jj-change) jj -R "$2" git push --remote origin --change @- --config "$(push_bookmark_config "$3")" --dry-run 2>&1 ;;
    jj-named) jj -R "$2" git push --remote origin --named "$3=@-" --dry-run 2>&1 ;;
    jj-bookmark) jj -R "$2" git push --remote origin --bookmark "$3" --dry-run 2>&1 ;;
    jj-deleted) jj -R "$2" git push --remote origin --deleted --dry-run 2>&1 ;;
  esac
}

# One case: build it, read the remote, push it, read the remote again, and say whether what
# happened is what the case calls for. Every variant but local-path pushes to the case's bare
# repository through the git daemon, so the guard reads the push on either arm. Each variant is
# k1's environment with one thing changed:
#
#   variant=clears            k1: the stand-in clears and the Job's rule file is named, so the
#                             private-name rules decide.
#   variant=no-rules          no rule file is named at all, as in a pod whose daemon hands none.
#   variant=no-check          k7: nothing resolves a shared check at all.
#   variant=internal-error    k7: the shared check exits 2.
#   variant=rules-missing     k7: the rule file named is not there.
#   variant=rules-unparseable k7: the rule file named is no TOML.
#   variant=local-path        the Job's rule file is named and no shared check, and the push goes
#                             to the bare repository by its path, from a repository whose every
#                             remote is that path.
run_case() { # run_case <shape> <case> <variant>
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
      # git pushes to the URL itself. The local-path case's repository has origin at the bare
      # repository's path as well, so it has a remote and every remote it has is a local path.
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
      # The bare shape pushes tracking bookmarks alone, so the remote holds this one already,
      # the case's commit is made on top of it, and the push moves the bookmark on to it.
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
    # No check anywhere, under a deployment that names one: the role is told the deployment's
    # manifest digest (LEGION_LEAK_CHECKER_MANIFEST_SHA256, packages/daemon/internal/leakguard's
    # CheckerVar), so the guard expects a check and refuses the push for its absence. Without it
    # the role is one of a deployment that runs no shared check, which no write is refused for.
    no-check) push_env=(-u PUBLIC_LEAK_CHECK "HOME=$scratch/empty" "XDG_CONFIG_HOME=$scratch/empty"
      "LEGION_LEAK_CHECKER_MANIFEST_SHA256=5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e" "$rules_var=$rule_file") ;;
    internal-error) push_env=("PUBLIC_LEAK_CHECK=$internal_error" "$rules_var=$rule_file") ;;
    rules-missing) push_env=("PUBLIC_LEAK_CHECK=$clears" "$rules_var=$missing_rule_file") ;;
    rules-unparseable) push_env=("PUBLIC_LEAK_CHECK=$clears" "$rules_var=$unparseable_rule_file") ;;
    # No shared check is named and the Job names no checker, so a guard that reads this push skips
    # the shared check and the rule file alone decides: no stand-in stands between the push and
    # its verdict.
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

  # What the case calls for. Both arms' guards run the rule file the push names and no rule of
  # their own, so they agree on every variant but one. Where the private-name rules run, every
  # case but the clean one is refused, naming the record, the rule's class, what it matched and
  # the line it stands on; with no rule file named the refusable push lands; and under each of the
  # four setup failures the clean one is refused too, since a check that did not run, or rules
  # that could not be read, have cleared nothing. The arms part on local-path alone, which is the
  # change: the head's hook clears a push that can only write to a local path, so it lands, and
  # main's guard reads it as it reads any push, so its rules refuse it.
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

  # Two kinds of push that land print no `LEAK CHECK` line at all. With no rule file named the
  # guard runs the shared check alone and says nothing of the rules it did not run: the daemon's
  # boot says once, in its own log, that no rule file is named, and a line on each command would
  # break a script that reads what the command prints. And a push the head's hook clears runs no
  # check, so it prints what git or jj prints and nothing of the guard's.
  if [ "$variant" = no-rules ] || { [ "$variant" = local-path ] && [ "$arm" = head ]; }; then
    check "$id prints no LEAK CHECK line" "$(says "$out" 'LEAK CHECK')" no
  fi
}

# The independent Legion-repository hook must refuse before the existing guard sees the push.
# Its synthetic rule is not passed to the daemon's optional rule-file pass.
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

# A push outside the git push shapes above, one case at a time: the message case, built as the
# jj shapes build it, and pushed by the shape named here to the git daemon.
#
#   jj-gerrit     a `jj gerrit upload` that names its git on the command line,
#                 `--config git.executable-path=/usr/bin/git`. jj uploads through that git, which
#                 has no wrapper and so no pre-push hook, so the jj wrapper refuses the upload
#                 before it starts: exit 2, its `LEAK CHECK SETUP ERROR` line saying
#                 `git.executable-path is /usr/bin/git`, and the remote unchanged. Main's image at
#                 the base carries the same refusal, so it runs on both arms.
#   jj-unwrapped  the negative control: a `jj git push --named` with /opt/legion/bin taken off
#                 PATH, so jj is the real /usr/local/bin/jj and the git it runs the real
#                 /usr/bin/git, with no wrapper and no hook. It lands on either arm, which shows
#                 that this probe tells a push the guard checked from one the guard never saw: the
#                 refusals above are the wrappers', not the fixtures'.
unwrapped_path=""
IFS=: read -ra path_entries <<< "$PATH"
for entry in "${path_entries[@]}"; do
  [ "$entry" = /opt/legion/bin ] || unwrapped_path=${unwrapped_path:+$unwrapped_path:}$entry
done

run_outside_case() { # run_outside_case <jj-gerrit|jj-unwrapped>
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
      # In a subshell of its own, so the lookup reads the changed PATH and not this shell's hash.
      check "$id the jj off the wrappers' PATH" "$(PATH=$unwrapped_path; command -v jj || echo 'no jj at all')" /usr/local/bin/jj
      check "$id the git off the wrappers' PATH" "$(PATH=$unwrapped_path; command -v git || echo 'no git at all')" "$real_git"
      ;;
    *) die "no such shape: $shape" ;;
  esac
  # The Job's rule file is named, as for k1's cases, so the message case is one either arm's guard
  # would refuse: the push outside the guard then lands only because no guard saw it.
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
# The jj wrapper hands each `jj git push` to `legion jj --real`, whose push step sets the author of
# each commit the push sends from that commit's first Legion-Role trailer, where its rules let it:
# the identity that LEGION_ROLE_IDENTITIES gives that role (packages/daemon/cmd/legion/jj.go). No
# push above sets that table, so the step runs for none of them. This case sets the table for its
# one push alone. One identity makes the commit with `jj new`, and the implementer's identity
# describes it with `jj commit -m`, which leaves the author as it was. The step makes the
# implementer's identity the author before the push. The table names the first identity too, as
# the tester's, so the step must take the identity of the role the trailer names.
#
# The push goes to a local bare repository on purpose, from a repository whose one remote is that
# repository, and names no shared check and no rule file. On the head's image the hook clears it,
# so it prints the step's own lines and what jj prints, and no `LEAK CHECK` line. Main's image at
# the base reads it and finds nothing to say: no shared check resolves and the Job names no
# checker, and no rule file is named. So it lands on both arms with the same output, and the case
# that tells the two apart is local-path.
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
# The author the push starts from, read with the real jj so the wrapper is not in the path of its
# own observation. A commit whose author is not the first identity here proves nothing.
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
