#!/usr/bin/env bash
# The probe of scripts/e2e/leak-guard-image-job.sh, run inside the worker image by a Kubernetes
# Job. One argument: the arm, which the harness passes as the last argument of the Job's command —
# `head` for the image under test, `control` for main's published image at the base commit of the
# change that made the hook clear a push that can only write to a local path, and `no-step` for
# main's published image at the base of the change that adds the push step: an image whose hook
# clears such a push, as the head's does, and has no push step. Each image carries the wrappers and
# the hook, and the `legion` of each runs the private-name rule file LEGION_PRIVATE_NAME_RULES_FILE
# names and no rule of its own, so one probe serves all three and the expectations are stated
# once: every case gets the same verdict on every arm but `local-path`, a refusable push to a local
# bare repository from a repository whose every remote is one, which the head's and the no-step
# image's hooks clear, so it lands, and the control's guard refuses. The arm is how the probe knows
# which of the two that case must do. Every other case pushes to a `git daemon` the Job serves on
# 127.0.0.1, a destination with a host, so none of them lands only because a hook cleared a push
# to a local path, but `jj-push-author-from-trailer`, whose push to a local bare repository must
# land on every arm. Each arm ends with its own negative control, a push the guard never sees,
# which must land. Every check prints `CHECK <name>: got [x] want [y]`, and the last line is
# `JOB-RESULT pass`, `JOB-RESULT fail` or `JOB-RESULT incomplete`, which is the verdict the
# harness reads; a Job's own phase says only that the container exited 0
# (skills/legion-worker/references/tools.md).
#
# The push step's cases (the section "The push step", below) run only in prepush mode, which the
# harness selects by naming a source commit in LEAK_GUARD_PREPUSH_SOURCE, on the head arm and on
# the no-step arm, never on the control arm. Without it the Job holds no trusted list, and every
# arm runs exactly the leak guard's cases.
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
  head | control | no-step) ;;
  *) echo "probe: the arm must be head, control or no-step, not '${arm}'"; echo "JOB-RESULT fail"; exit 2 ;;
esac

# Prepush mode, and Q, the one repository the Job's trusted list names: a bare repository this
# probe serves through its git daemon at a fixed port, so that the harness can write its URL into
# the list before the pod starts. The list is projected read-only at the fixed path the push step
# reads; the probe holds it to exactly this URL, and serves the daemon at this port or not at all,
# so no case can trust a URL the list does not name.
prepush_source=${LEAK_GUARD_PREPUSH_SOURCE:-}
prepush_mode=no
[ -z "$prepush_source" ] || prepush_mode=yes
if [ "$prepush_mode" = yes ] && [ "$arm" = control ]; then
  echo "probe: the control arm runs no case of the push step, and the harness names it no source commit"
  echo "JOB-RESULT fail"
  exit 2
fi
ps_q_port=9418
ps_q_url=git://127.0.0.1:$ps_q_port/prepush/q.git
ps_untrusted_url=git://127.0.0.1:$ps_q_port/prepush/untrusted.git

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
# exits, however it exits. In prepush mode it is ps_q_port and no other: the Job's trusted list
# names Q at that port, and a daemon elsewhere would serve a Q the list does not name.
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
if [ "$prepush_mode" = yes ]; then
  if (exec 3<> "/dev/tcp/127.0.0.1/$ps_q_port") 2> /dev/null; then
    die "something in this Job already accepts a connection at 127.0.0.1:$ps_q_port, the port at which the trusted list names Q ($ps_q_url); the push step's cases trust no other URL"
  fi
  daemon_port=$ps_q_port
else
  for port in $(seq 9418 9427); do
    if ! (exec 3<> "/dev/tcp/127.0.0.1/$port") 2> /dev/null; then
      daemon_port=$port
      break
    fi
  done
fi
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
  # change the control arm stands for: the head's hook clears a push that can only write to a local
  # path, and so does the no-step image's, which has that change, so it lands, and the control's
  # guard reads it as it reads any push, so its rules refuse it.
  local want=land
  case "$variant" in
    clears) [ "$kase" = clean ] || want=refuse-rules ;;
    no-check | internal-error | rules-missing | rules-unparseable) want=refuse-setup ;;
    local-path) [ "$arm" != control ] || want=refuse-rules ;;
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
  # break a script that reads what the command prints. And a push the head's or the no-step
  # image's hook clears runs no check, so it prints what git or jj prints and nothing of the guard's.
  if [ "$variant" = no-rules ] || { [ "$variant" = local-path ] && [ "$arm" != control ]; }; then
    check "$id prints no LEAK CHECK line" "$(says "$out" 'LEAK CHECK')" no
  fi
}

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
echo "the Job's rule file and no shared check named. On the head's image and the no-step image the"
echo "hook clears a push that can only write to a local path, so each lands and prints no LEAK CHECK"
echo "line. The control's image reads it as it reads any push, and its rules refuse it."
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

# ---------------------------------------------------------------------------------------------
# The push step.
#
# In prepush mode the probe then drives the push step itself, through the image's own wrappers,
# its root-owned pre-push hook, `legion leak-check` and, on the head arm, its root-owned
# /opt/legion/githooks/prepush-check, which runs each pushed commit's own bazel/prepush.sh: that
# commit's pinned Bazel and its own required-target quality plan, the real checks and no stand-in.
# Every pushed commit is built on C, the source commit the harness names
# (LEAK_GUARD_PREPUSH_SOURCE), whose history the probe fetches without file contents
# (--filter=blob:none) from LEAK_GUARD_PREPUSH_REPOSITORY, and then C's own files. Each case
# commit is made with git's plumbing, with a fixed identity and date, so its id is the same in
# every repository that holds C, and the cases' bundle (cases.bundle, below) hands CI the same
# commits with C as their parent.
#
# The cases, each through `git push` and through `jj git push`, to Q (ps_q_url), which the Job's
# trusted list names, from a clean checkout of C whose origin is Q:
#
#   clean      a gofmt-clean declaration added to a Go file of the tools module, which also names
#              the sentinel term: the head passes it and it lands.
#   behavior   a Go test added to a test file of the tools module, which writes a start marker and
#              fails: no check of the step's plan runs it, so the marker never appears, and it
#              lands.
#   fault      a gofmt fault in the same Go file: the head refuses it before any ref reaches Q,
#              naming the commit and //.github/scripts:gofmt_check.
#   pre-graph  the first parent of the commit of C's history that added MODULE.bazel, which holds
#              no bazel/prepush.sh: the step says so, and the push lands.
#   mixed      two new refs whose second commit adds a line that names the invented host: the
#              leak check refuses the push, and the step starts nothing, as the same push to an
#              unlisted twin of Q (ps_untrusted_url) shows.
#   context    a clean change pushed with the caller's eight Git context variables exported, its
#              GIT_INDEX_FILE an index that stages the fault: the consumer sees none of them and
#              keeps the runtime's git settings, and neither index changes.
#   stopped    (head) a clean change whose push gets SIGTERM once its consumer works: no process,
#              worktree or directory of it is left, within the bound.
#
# The head arm first primes C, the predecessor of every measured case (a push, the direct command,
# a second push), and compares the clean, behavior and fault pushes each with the direct command
# on the same commit and base. It ends with its negative controls: a copied step that hands the
# caller's Git context on, a syntax-only stand-in for the gofmt check, a push of a commit checked
# before, and the behavior test run on its own, which must write its marker. The no-step arm
# drives the same cases but the stopped one, and expects no line of the step: the fault lands
# there, and the leak check still refuses the mixed push.
#
# Every run's output, the step's and the consumer's native evidence, the recorder's log and each
# run's test logs go into a directory of the run's own under ps_art, which is packed and kept
# under LEAK_GUARD_ARTIFACTS once the run has ended and no process of it is alive, before the next
# run starts. A run that stops short of a verdict, or whose evidence is not kept, leaves the proof
# incomplete (`JOB-RESULT incomplete`), never passed.
# ---------------------------------------------------------------------------------------------
ps_image_path=$PATH
ps_root=$scratch/prepush
ps_art=$ps_root/artifacts
ps_home=$ps_root/home
ps_tmp=$ps_root/tmp
ps_cache=$ps_root/cache
ps_markers=$ps_root/behavior-markers
ps_seed=$ps_root/seed
ps_git_repo=$ps_root/git-client
ps_jj_repo=$ps_root/jj-client
ps_q=$runs/prepush/q.git
ps_untrusted=$runs/prepush/untrusted.git
ps_rec_bin=$ps_root/recorder/bin
ps_rec_log=$ps_root/recorder/calls
ps_rec_env=$ps_root/recorder/env
ps_checked=$ps_root/checked-trees
ps_table=$ps_art/runs.tsv
ps_check_path=/opt/legion/githooks/prepush-check
ps_gh=/var/run/legion/gh
ps_list=$ps_gh/prepush-repositories.txt
# The two files the cases change, both in the tools module, whose whole-module checks run for a
# change to any of its files, and neither of them a source of the consumer's own tools. The test
# file must import os and testing, which the behavior case's test uses.
ps_go_file=tools/moves/internal/refuse/refuse.go
ps_go_test=tools/moves/internal/gitx/gitx_test.go
ps_behavior_package=//tools/moves/internal/gitx
ps_fault_check=//.github/scripts:gofmt_check
# The sentinel term the clean case's commit names, and the fixed date of every case commit: both
# are part of each commit's id, so neither may change from run to run. The credential sentinels
# are made anew in each run and are in no commit.
ps_term=marrow-finch-ledger
ps_date='1767225600 +0000'
ps_zero=0000000000000000000000000000000000000000
ps_git_context=(GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_PREFIX GIT_CONFIG_PARAMETERS)
ps_seq=0
ps_incomplete=0
ps_lost=0
ps_extra=()
ps_left=()
declare -A ps_commit_of=()
declare -A ps_sentinel=()

# A fixture of the push step that could not be made: nothing of the step is proved, which is an
# incomplete proof, and a failed one where a check above has already failed.
ps_die() {
  echo "SETUP FAILED: $*"
  echo "INCOMPLETE the push step's cases: their fixtures could not be made"
  if [ "$mismatches" -eq 0 ]; then echo "JOB-RESULT incomplete"; else echo "JOB-RESULT fail"; fi
  exit 2
}

ps_must() {
  "$@" || ps_die "the step \`$*\` failed"
}

# A case or a control that reached no verdict of its own, named once.
ps_incomplete_case() {
  ps_incomplete=$((ps_incomplete + 1))
  echo "INCOMPLETE $*"
}

ps_zero() { if [ "$1" -eq 0 ]; then echo zero; else echo non-zero; fi; }

# ps_regex <text>: text as an extended regular expression that matches it and nothing else.
ps_regex() { printf '%s' "$1" | sed 's#[][\.*^$+?(){}|]#\\&#g'; }

# The harness's inputs of prepush mode, each refused where it is not what the cases need.
ps_inputs() {
  [[ $prepush_source =~ ^[0-9a-f]{40}$ ]] || ps_die "LEAK_GUARD_PREPUSH_SOURCE is [$prepush_source], not a full commit id"
  ps_repository=${LEAK_GUARD_PREPUSH_REPOSITORY:-}
  [ -n "$ps_repository" ] || ps_die "no LEAK_GUARD_PREPUSH_REPOSITORY, the repository C is fetched from"
  ps_artifacts=${LEAK_GUARD_ARTIFACTS:-}
  [[ $ps_artifacts =~ ^gs://[a-z0-9][a-z0-9._-]*/[^[:space:]]+$ ]] ||
    ps_die "LEAK_GUARD_ARTIFACTS is [$ps_artifacts], not gs://<bucket>/<prefix>: a case whose native evidence is kept nowhere outside the Job proves nothing"
  ps_artifacts=${ps_artifacts%/}
  ps_rows=${LEAK_GUARD_PREPUSH_ROWS:-}
  local pair count i key value
  for pair in $ps_rows; do
    [[ $pair =~ ^[0-9a-f]{40}:[0-9a-f]{40}$ ]] || ps_die "LEAK_GUARD_PREPUSH_ROWS holds [$pair], not <predecessor>:<version>, two full commit ids"
  done
  # The runtime's git settings, which every role process of a pod carries and which the harness
  # builds from its checkout (rolegitconfig), under names of the probe's own so that no git of the
  # leak guard's cases reads them.
  count=${LEAK_GUARD_ROLE_GIT_CONFIG_COUNT-}
  [[ $count =~ ^[0-9]+$ ]] || ps_die "no LEAK_GUARD_ROLE_GIT_CONFIG_COUNT: the runtime's git settings, which every push of a pod carries"
  ps_role_git=("GIT_CONFIG_COUNT=$count")
  for ((i = 0; i < count; i++)); do
    key=LEAK_GUARD_ROLE_GIT_CONFIG_KEY_$i
    value=LEAK_GUARD_ROLE_GIT_CONFIG_VALUE_$i
    if [ -z "${!key+set}" ] || [ -z "${!value+set}" ]; then
      ps_die "the runtime's git settings name $count pairs and lack $key or $value"
    fi
    ps_role_git+=("GIT_CONFIG_KEY_$i=${!key}" "GIT_CONFIG_VALUE_$i=${!value}")
  done
  ps_role_git_lines=$(printf '%s\n' "${ps_role_git[@]}" GIT_TERMINAL_PROMPT=0 | LC_ALL=C sort)
  echo "source C: $prepush_source, fetched from $ps_repository"
  echo "native evidence is kept under: $ps_artifacts"
  echo "the runtime's git settings, which every push and the direct command carry:"
  printf '      %s\n' "${ps_role_git[@]}" GIT_TERMINAL_PROMPT=0
  echo "diagnostic rows: ${ps_rows:-none}"
}

# What the image holds for the push step, the consumer's prerequisites as this image has them,
# and the Job's shape, which says whether any time or memory read here is the benchmark's.
ps_facts() {
  echo
  echo "== the image's push step, the consumer's prerequisites and this Job's shape"
  if [ "$arm" = head ]; then
    check "the push step" "$(stat -c '%u:%g %a' "$ps_check_path" 2> /dev/null || echo absent)" '0:0 755'
  else
    check "the no-step image holds no push step" "$([ -e "$ps_check_path" ] && echo present || echo absent)" absent
  fi
  local tool
  for tool in bash git python3 jq curl timeout setsid pkill ps mktemp sha256sum zstd tar go; do
    printf '      %-10s %s\n' "$tool" "$(command -v "$tool" || echo absent)"
  done
  echo "      bash $BASH_VERSION; $("$real_git" --version)"
  echo "      $(python3 -c 'import sys, yaml; print("python", sys.version.split()[0], "PyYAML", yaml.__version__)' 2>&1)"
  echo "      $(jq --version 2>&1); $(curl --version 2>&1 | head -n 1)"
  echo "      $(timeout --version 2>&1 | head -n 1); $(setsid --version 2>&1 | head -n 1)"
  echo "      $(pkill --version 2>&1 | head -n 1); $(ps --version 2>&1 | head -n 1); $(zstd --version 2>&1 | head -n 1)"
  check "python3 imports yaml, which bazel/prepush.sh needs" "$(python3 -c 'import yaml' 2> /dev/null && echo yes || echo no)" yes
  echo "      shape: $(nproc) processors; memory limit $(cat /sys/fs/cgroup/memory.max 2> /dev/null || cat /sys/fs/cgroup/memory/memory.limit_in_bytes 2> /dev/null || echo unread)"
  echo "      A time or a memory figure of this Job is the benchmark's only at 2 processors and 8 GiB; at any other shape it is a diagnostic."
  check "no Docker socket in the Job" "$([ -e /var/run/docker.sock ] && echo present || echo absent)" absent
}

# ps_try <command…>: allowed, or the refusal in the command's own words, on one line.
ps_try() {
  local err
  if err=$("$@" 2>&1); then
    echo allowed
  else
    printf '%s' "$err" | tr '\n' ' '
  fi
}

# The trusted list as the Job projects it: the downward-API volume at the fixed path, its owner,
# group, mode and mount, and every change the runner tries of it, each of which must be refused,
# with its content unchanged after them all. The projection is root's and the runner, uid 1000,
# holds no capability, so a chmod is refused because the runner does not own the file: gVisor
# enforces no read-only mount on a chmod, and nothing here relies on it doing so.
ps_projection() {
  echo
  echo "== the trusted list, the Job's read-only downward-API projection at $ps_gh"
  ls -la "$ps_gh" 2>&1 | sed 's/^/      /'
  echo "      $(stat -c '%N' "$ps_list" 2>&1)"
  local content before after owner mode kind uid caps mount real opts try answer
  content=$(cat "$ps_list" 2>&1; echo x)
  content=${content%x}
  printf '%s' "$content" | sed 's/^/      list | /'
  check "the trusted list names Q at its URL, and nothing else" "$([ "$content" = "$ps_q_url"$'\n' ] && echo exact || echo differs)" exact
  owner=$(stat -L -c '%u:%g' "$ps_list" 2> /dev/null || echo unread)
  mode=$(stat -L -c '%a' "$ps_list" 2> /dev/null || echo unread)
  kind=$(stat -L -c '%F' "$ps_list" 2> /dev/null || echo unread)
  uid=$(id -u)
  caps=$(awk '/^CapEff:/ { print $2 }' /proc/self/status)
  real=$(readlink -f "$ps_gh")
  mount=$(awk -v a="$ps_gh" -v b="$real" '$5 == a || $5 == b' /proc/self/mountinfo)
  opts=$(awk '{ print $6 }' <<< "$mount")
  echo "      the list: owner $owner, mode $mode, a $kind; the runner: $(id), effective capabilities $caps"
  echo "      the mount: ${mount:-none at $ps_gh or $real}"
  check "the list's owner" "${owner%%:*}" 0
  check "the list's mode" "$mode" 440
  check "the runner is not the list's owner" "$([ "${owner%%:*}" != "$uid" ] && echo 'not the owner' || echo owner)" 'not the owner'
  check "the runner holds no capability that overrides an owner's" "$caps" 0000000000000000
  check "the projection's mount is read-only" "$(case ",$opts," in *,ro,*) echo ro ;; *) echo "${opts:-no mount}" ;; esac)" ro
  before=$(sha256sum < "$ps_list" | cut -c1-64)
  for try in write rename delete mode create; do
    case $try in
      write) answer=$(ps_try sh -c 'printf planted >> "$1"' sh "$ps_list") ;;
      rename) answer=$(ps_try mv -f "$ps_gh/renames.txt" "$ps_list") ;;
      delete) answer=$(ps_try rm -f "$ps_list") ;;
      mode) answer=$(ps_try chmod 0666 "$ps_list") ;;
      create) answer=$(ps_try sh -c ': > "$1"' sh "$ps_gh/planted") ;;
    esac
    echo "      the runner's $try (uid $uid): $answer"
    check "the runner's $try of the list is refused" "$([ "$answer" = allowed ] && echo allowed || echo refused)" refused
  done
  after=$(sha256sum < "$ps_list" 2> /dev/null | cut -c1-64)
  check "the list's content after the tries" "$after" "$before"
  check "the list is still a regular file" "$(stat -L -c '%F' "$ps_list" 2> /dev/null || echo gone)" "$kind"
}

# The recorder: a program of the probe's own for each name below, first on the PATH of every push
# and of the direct command, which logs each run of it, its arguments and its parent, and runs the
# image's own program of that name. git puts its exec path first on a hook's PATH, and that
# directory holds none of these names, so the push step, bazel/prepush.sh and every Bazel action
# that finds one of them on PATH meet the recorder's. It writes the whole environment of the
# consumer's start (`bash <dir>/prepush.sh <commit> <ref>`, and its `python3 - …`), of the step's
# `mktemp -d`, which holds the hook's environment, and of any run of Docker, of the broker's
# client, of gh or of the credential helper that the runtime's git settings name. Docker, Podman
# and gcloud run nothing and fail; agent-secrets is the stand-in broker, in the shape of the fake
# agent-secrets of packages/envoy/cmd/ci-report's tests, which serves `NAME -- COMMAND` alone, and
# with a sentinel; `legion git-credential` answers a sentinel credential; `gh auth token` a
# sentinel token. A sandboxed action that cannot write the log runs its program all the same.
ps_recorder() {
  local name real
  for name in bash python3 mktemp setsid timeout date docker podman agent-secrets gh gcloud legion; do
    real=$(PATH=$ps_image_path command -v "$name" 2> /dev/null || true)
    case $real in /*) ;; *) real="" ;; esac
    {
      printf '#!/bin/bash\n'
      printf '# The leak-guard image probe'"'"'s recorder of %s (leak-guard-image-probe.sh, ps_recorder).\n' "$name"
      printf 'name=%q real=%q log=%q envdir=%q\n' "$name" "$real" "$ps_rec_log" "$ps_rec_env"
      printf 'cred=%q token=%q broker=%q term=%q\n' "${ps_sentinel[git-credential]}" "${ps_sentinel[gh]}" "${ps_sentinel[broker]}" "$ps_term"
      cat << 'RECORDER'
args=""
[ "$#" -eq 0 ] || printf -v args ' %q' "$@"
[ -w "$log" ] && printf '%s %s %s%s\n' "${EPOCHREALTIME:-0}" "$PPID" "$name" "$args" >> "$log"
dump=no
case $name in
  bash) [ "$#" -eq 3 ] && case $1 in */prepush.sh) dump=yes ;; esac ;;
  python3) [ "$#" -eq 5 ] && [ "$1" = - ] && case $2 in */prepush.*) dump=yes ;; esac ;;
  mktemp) [ "$#" -eq 1 ] && [ "$1" = -d ] && dump=yes ;;
  docker | podman | agent-secrets | gh | gcloud | legion) dump=yes ;;
esac
if [ "$dump" = yes ] && [ -w "$envdir" ]; then
  /usr/bin/env -0 > "$envdir/$name.${EPOCHREALTIME/./}.$$.env"
fi
case $name in
  docker | podman | gcloud)
    echo "leak-guard probe recorder: $name ran:$args" >&2
    exit 127
    ;;
  agent-secrets)
    if [ "$#" -ge 3 ] && [ "$2" = -- ] && [[ $1 =~ ^[A-Z_][A-Z0-9_]*$ ]]; then
      served=$broker
      [ "$1" != PRIVATE_NAME_TERMS ] || served=$term
      export "$1=$served"
      shift 2
      exec "$@"
    fi
    echo "leak-guard probe recorder: the stand-in broker serves NAME -- COMMAND alone:$args" >&2
    exit 2
    ;;
  legion)
    if [ "${1-}" = git-credential ]; then
      cat > /dev/null
      [ "${2-}" != get ] || printf 'username=x-access-token\npassword=%s\n' "$cred"
      exit 0
    fi
    ;;
  gh)
    if [ "${1-} ${2-}" = "auth token" ]; then
      printf '%s\n' "$token"
      exit 0
    fi
    ;;
esac
if [ -z "$real" ]; then
  echo "leak-guard probe recorder: this image has no $name" >&2
  exit 127
fi
exec "$real" "$@"
RECORDER
    } > "$ps_rec_bin/$name" || ps_die "the recorder's $name could not be written"
    ps_must chmod 0755 "$ps_rec_bin/$name"
  done
  echo "the recorder: $ps_rec_bin, first on every push's PATH; its log: $ps_rec_log"
}

# The living processes of this Job but the probe itself and its git daemon's, read from /proc by
# the shell's own reads, which start no process: each is <pid>:<program>, in ps_left.
ps_alive() {
  ps_left=()
  local d pid stat rest state pgrp arg0
  for d in /proc/[0-9]*; do
    pid=${d#/proc/}
    if [ "$pid" = "$$" ] || [ "$pid" = "$BASHPID" ]; then continue; fi
    IFS= read -r stat < "$d/stat" 2> /dev/null || continue
    rest=${stat##*) }
    read -r state _ pgrp _ <<< "$rest"
    [ "$state" != Z ] || continue
    if [ -n "$daemon_pid" ] && [ "$pgrp" = "$daemon_pid" ]; then continue; fi
    arg0=""
    IFS= read -r -d '' arg0 < "$d/cmdline" 2> /dev/null
    ps_left+=("$pid:${arg0:-?}")
  done
  return 0
}

# ps_wait_gone <epoch seconds>: waits for every process ps_alive finds to end, until then.
ps_wait_gone() {
  while ps_alive && [ "${#ps_left[@]}" -gt 0 ] && [ "$EPOCHSECONDS" -lt "$1" ]; do
    sleep 0.5
  done
}

ps_evidence_list() { find "$ps_cache/evidence" -mindepth 2 -maxdepth 2 -type d 2> /dev/null | LC_ALL=C sort; }

# The test logs of the output base as the run left them, which the next run replaces.
ps_testlogs() {
  local root=$ps_cache/output-base/execroot/_main/bazel-out
  [ -d "$root" ] || return 0
  mkdir -p "$1/testlogs" &&
    (cd "$root" && find . -mindepth 2 -maxdepth 2 -name testlogs -type d -print0 | tar --null -T - -cf -) |
    tar -C "$1/testlogs" -xf -
}

# ps_begin <kind> <label>: the run's own directory, and what the run is read against when it ends.
ps_begin() {
  ps_seq=$((ps_seq + 1))
  ps_kind=$1
  ps_label=$2
  ps_dir=$ps_art/$(printf '%02d' "$ps_seq")-$2
  mkdir -p "$ps_dir/env" || ps_die "no directory for the run $2"
  ps_evidence_before=$(ps_evidence_list)
  ps_tmp_before=$(ls -A "$ps_tmp" | LC_ALL=C sort)
  ps_log_from=$(wc -l < "$ps_rec_log")
  ps_started=""
  ps_t0=$EPOCHREALTIME
}

# ps_end <repository>: what the run left. It waits for every process of the run to end, until
# 241 s after the step's first line, the bound and the second that line rounds away, or 10 s after
# the run ended where no step ran, and kills what is left then, by its pid. It moves the recorder's
# lines and environments of the run into the run's directory, copies the native evidence the run
# made and the output base's test logs there, and shows what the run printed.
ps_end() {
  ps_t1=$EPOCHREALTIME
  ps_t1s=$EPOCHSECONDS
  local deadline new d rel entry
  ps_started=$(grep -oE 'prepush: started at [0-9]+' "$ps_dir/output" | head -n 1 | awk '{ print $4 }')
  if [ -n "$ps_started" ]; then deadline=$((ps_started + 241)); else deadline=$((ps_t1s + 10)); fi
  ps_wait_gone "$deadline"
  ps_left_word=none
  if [ "${#ps_left[@]}" -gt 0 ]; then
    ps_left_word=${ps_left[*]}
    printf '%s\n' "${ps_left[@]}" > "$ps_dir/left"
    for entry in "${ps_left[@]}"; do kill -KILL "${entry%%:*}" 2> /dev/null; done
    sleep 1
  fi
  tail -n +"$((ps_log_from + 1))" "$ps_rec_log" > "$ps_dir/recorder"
  for d in "$ps_rec_env"/*; do
    [ ! -e "$d" ] || mv "$d" "$ps_dir/env/"
  done
  ps_worktrees=$("$real_git" -C "$1" worktree list --porcelain | grep -c '^worktree ')
  ps_tmp_left=$(LC_ALL=C comm -13 <(printf '%s\n' "$ps_tmp_before") <(ls -A "$ps_tmp" | LC_ALL=C sort) |
    grep -E '^(tmp\.|legion-prepush-lines-)' | tr '\n' ' ')
  new=$(LC_ALL=C comm -13 <(printf '%s\n' "$ps_evidence_before") <(ps_evidence_list))
  ps_new_evidence=0
  while IFS= read -r d; do
    [ -n "$d" ] || continue
    rel=${d#"$ps_cache/evidence/"}
    mkdir -p "$ps_dir/evidence" && cp -a "$d" "$ps_dir/evidence/${rel//\//-}"
    ps_new_evidence=$((ps_new_evidence + 1))
  done <<< "$new"
  [ ! -d "$ps_dir/native" ] || ps_new_evidence=$((ps_new_evidence + 1))
  [ "$ps_new_evidence" -eq 0 ] || ps_testlogs "$ps_dir"
  ps_seconds=$(awk -v a="$ps_t0" -v b="$ps_t1" 'BEGIN { printf "%.1f", b - a }')
  sed 's/^/      out | /' "$ps_dir/output"
  echo "      exit $ps_status after $ps_seconds s; the step started at ${ps_started:-no time, no step ran}; left: $ps_left_word;" \
    "worktrees: $ps_worktrees; left in TMPDIR: ${ps_tmp_left:-nothing}; native evidence copied: $ps_new_evidence"
}

# ps_row <outcome>: the run's line in the table of every run, the priming, predecessor and
# incomplete ones among them, which the summary prints whole.
ps_row() {
  local after_start=""
  [ -z "$ps_started" ] || after_start=$((ps_t1s - ps_started))
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$ps_seq" "$ps_kind" "$ps_label" "$ps_seconds" "${ps_started:--}" "${after_start:--}" "$1" >> "$ps_table"
}

# ps_upload <file> <name>: the file kept as the object <prefix>/<name> of LEAK_GUARD_ARTIFACTS,
# through the Cloud Storage JSON API, and the stored object's generation and size. The token is
# read from the metadata server inside a bash of its own and goes to curl on a descriptor, so no
# argument, variable of this shell, environment or log line holds it.
ps_upload() {
  local dest=${ps_artifacts#gs://}
  bash -s -- "$1" "${dest%%/*}" "${dest#*/}/$2" << 'UPLOAD'
set -o pipefail
file=$1 bucket=$2 object=$3
tok=$(curl -sS -m 30 -H 'Metadata-Flavor: Google' "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" | jq -r '.access_token // empty') || exit 1
[ -n "$tok" ] || { echo "the metadata server gave no token"; exit 1; }
name=$(jq -rn --arg o "$object" '$o | @uri') || exit 1
curl -sS -m 1800 --fail-with-body -X POST -H @/dev/fd/3 -H 'Content-Type: application/octet-stream' --upload-file "$file" \
  "https://storage.googleapis.com/upload/storage/v1/b/$bucket/o?uploadType=media&name=$name" 3<< EOF |
Authorization: Bearer $tok
EOF
  jq -r '"generation \(.generation), \(.size) bytes"'
UPLOAD
}

# ps_checkpoint [<dir>]: the run's directory, packed and kept under LEAK_GUARD_ARTIFACTS before any
# later run can lose it. No token is read while a process of a run is alive.
ps_checkpoint() {
  local dir=${1:-$ps_dir} name answer tarball=$ps_root/checkpoint.tar.zst
  name=${dir##*/}
  rm -f "$tarball"
  tar -C "${dir%/*}" -cf - "$name" | zstd -q -3 -f -o "$tarball"
  if [ ! -s "$tarball" ]; then
    ps_lost=$((ps_lost + 1))
    echo "CHECKPOINT $name: NOT KEPT: it could not be packed"
    return
  fi
  ps_alive
  if [ "${#ps_left[@]}" -gt 0 ]; then
    ps_lost=$((ps_lost + 1))
    echo "CHECKPOINT $name: NOT KEPT: no token is read while these are alive: ${ps_left[*]}"
    return
  fi
  if answer=$(ps_upload "$tarball" "$name.tar.zst" 2>&1); then
    echo "CHECKPOINT $name: $ps_artifacts/$name.tar.zst, $answer, sha256 $(sha256sum < "$tarball" | cut -c1-64)"
  else
    ps_lost=$((ps_lost + 1))
    echo "CHECKPOINT $name: NOT KEPT: $(printf '%s' "$answer" | tr '\n' ' ' | cut -c1-400)"
  fi
  rm -f "$tarball"
}

# ps_commit <repository> <parent> <path> <content file> <message>: the commit of parent's tree
# with path's content replaced, made with git's plumbing at the probe's fixed identity and date,
# so it is the same commit in any repository that holds the parent.
ps_commit() {
  local repo=$1 parent=$2 path=$3 file=$4 message=$5 index=$ps_root/index.$BASHPID mode blob tree
  mode=$("$real_git" -C "$repo" ls-tree "$parent" -- "$path" | awk '{ print $1 }')
  [ -n "$mode" ] || return 1
  blob=$("$real_git" -C "$repo" hash-object -w --no-filters -- "$file") || return 1
  rm -f "$index"
  GIT_INDEX_FILE=$index "$real_git" -C "$repo" read-tree "$parent" || return 1
  GIT_INDEX_FILE=$index "$real_git" -C "$repo" update-index --cacheinfo "$mode,$blob,$path" || return 1
  tree=$(GIT_INDEX_FILE=$index "$real_git" -C "$repo" write-tree) || return 1
  rm -f "$index"
  GIT_AUTHOR_NAME='Probe Clean' GIT_AUTHOR_EMAIL="probe@$clean_domain" GIT_AUTHOR_DATE=$ps_date \
    GIT_COMMITTER_NAME='Probe Clean' GIT_COMMITTER_EMAIL="probe@$clean_domain" GIT_COMMITTER_DATE=$ps_date \
    "$real_git" -C "$repo" commit-tree "$tree" -p "$parent" -m "$message"
}

# ps_record <repository> <name> <commit>: in the seed, the case's commit and its ref
# refs/cases/<name>; in any other repository, a check that the commit made there is the seed's.
ps_record() {
  if [ "$1" = "$ps_seed" ]; then
    ps_commit_of[$2]=$3
    "$real_git" -C "$ps_seed" update-ref "refs/cases/$2" "$3"
  elif [ "${ps_commit_of[$2]}" != "$3" ]; then
    echo "the $2 case's commit is $3 in $1 and ${ps_commit_of[$2]} in the seed"
    return 1
  fi
}

# The content of each case's changed file, from C's own file.
ps_contents() {
  local dir=$ps_root/content client up
  "$real_git" -C "$ps_seed" cat-file blob "$prepush_source:$ps_go_file" > "$dir/go" || ps_die "C holds no $ps_go_file, which the cases change"
  "$real_git" -C "$ps_seed" cat-file blob "$prepush_source:$ps_go_test" > "$dir/test" || ps_die "C holds no $ps_go_test, which the behavior case changes"
  grep -qx "$(printf '\t"os"')" "$dir/test" && grep -qx "$(printf '\t"testing"')" "$dir/test" ||
    ps_die "C's $ps_go_test does not import both os and testing, which the behavior case's test uses"
  for client in git jj; do
    case $client in git) up=Git ;; jj) up=Jj ;; esac
    {
      cat "$dir/go"
      printf '\n// PrepushProbeClean%s is the clean change the leak-guard image probe pushes through %s; it\n// names the sentinel term %s.\nconst PrepushProbeClean%s = "%s"\n' "$up" "$client" "$ps_term" "$up" "$client"
    } > "$dir/clean-$client"
    { cat "$dir/go"; printf '\nconst PrepushProbeFault%s="%s"\n' "$up" "$client"; } > "$dir/fault-$client"
    { cat "$dir/go"; printf '\n// PrepushProbeContext%s is the change the probe pushes through %s with a caller Git context.\nconst PrepushProbeContext%s = "%s"\n' "$up" "$client" "$up" "$client"; } > "$dir/context-$client"
    { cat "$dir/go"; printf '\n// PrepushProbeStopped%s is the change whose push through %s the probe stops.\nconst PrepushProbeStopped%s = "%s"\n' "$up" "$client" "$up" "$client"; } > "$dir/stopped-$client"
    { cat "$dir/go"; printf '\n// PrepushProbeMixed%s is the first commit of the probe'"'"'s mixed push through %s.\nconst PrepushProbeMixed%s = "%s"\n' "$up" "$client" "$up" "$client"; } > "$dir/mixed1-$client"
    { cat "$dir/mixed1-$client"; printf '\n// The probe box answers at %s.\n' "$refusable_host"; } > "$dir/mixed2-$client"
    {
      cat "$dir/test"
      printf '\n// TestPrepushProbeBehavior%s is the leak-guard image probe'"'"'s behavior-only failure, pushed\n// through %s: the push step runs no behavior suite, so it never starts there.\n' "$up" "$client"
      printf 'func TestPrepushProbeBehavior%s(t *testing.T) {\n\tt.Log("PREPUSH-PROBE-BEHAVIOR-STARTED %s")\n' "$up" "$client"
      printf '\t_ = os.WriteFile("%s", []byte("started\\n"), 0o644)\n\tt.Fatal("the leak-guard image probe'"'"'s behavior-only failure")\n}\n' "$ps_markers/$client"
    } > "$dir/behavior-$client"
  done
}

# ps_build <repository>: every case's commit, made in the repository.
ps_build() {
  local repo=$1 client name c
  for client in git jj; do
    for name in clean fault context stopped mixed1; do
      c=$(ps_commit "$repo" "$prepush_source" "$ps_go_file" "$ps_root/content/$name-$client" "probe: the $name case through $client") || return 1
      ps_record "$repo" "$name-$client" "$c" || return 1
    done
    c=$(ps_commit "$repo" "$prepush_source" "$ps_go_test" "$ps_root/content/behavior-$client" "probe: the behavior case through $client") || return 1
    ps_record "$repo" "behavior-$client" "$c" || return 1
    c=$(ps_commit "$repo" "${ps_commit_of[mixed1-$client]}" "$ps_go_file" "$ps_root/content/mixed2-$client" "probe: the second commit of the mixed case through $client") || return 1
    ps_record "$repo" "mixed2-$client" "$c" || return 1
  done
}

# ps_backfill <repository> <promisor remote> <commit>…: fetches every object a push of the commits
# beyond C reads that the repository lacks: the trees and files they reach, and the files of each
# of their commits' parents that the commit changes, which the leak check reads as its diff.
ps_backfill() {
  local repo=$1 remote=$2 want=$ps_root/backfill c
  shift 2
  "$real_git" -C "$repo" rev-list --objects --missing=print "$@" "^$prepush_source" | sed -n 's/^?//p' > "$want" || return 1
  for c in $("$real_git" -C "$repo" rev-list "$@" "^$prepush_source"); do
    "$real_git" -C "$repo" diff-tree -r -m --no-commit-id --no-renames --raw "$c" | awk '{ print $3; print $4 }'
  done | grep -v '^0*$' | GIT_NO_LAZY_FETCH=1 "$real_git" -C "$repo" cat-file --batch-check='%(objectname)' 2> /dev/null |
    sed -n 's/ missing$//p' >> "$want"
  LC_ALL=C sort -u -o "$want" "$want"
  [ -s "$want" ] || return 0
  echo "fetching the $(wc -l < "$want") objects the diagnostic rows reach and $repo lacks, from $remote"
  GIT_TERMINAL_PROMPT=0 timeout -k 10 1800 "$real_git" -C "$repo" -c fetch.negotiationAlgorithm=noop fetch -q --no-tags \
    --no-write-fetch-head --recurse-submodules=no --filter=blob:none "$remote" --stdin < "$want"
}

# ps_pushing_repo <dir>: a clean checkout of C whose origin is Q and whose second remote is Q's
# unlisted twin, each with its remote-tracking ref of main at C and its HEAD naming that ref, as a
# clone's are. It is a clone of the seed without file contents, whose checkout fetches C's files
# from the seed; its promisor, upstream, then names the source repository itself, so that a check
# that reads a file of an older commit fetches it, as it would read it in a full clone, and the
# Job holds no unfiltered history.
ps_pushing_repo() {
  local remote
  ps_must "$real_git" clone -q --filter=blob:none --no-local --origin upstream "file://$ps_seed" "$1"
  ps_must "$real_git" -C "$1" remote set-url upstream "$ps_repository"
  ps_must "$real_git" -C "$1" config gc.auto 0
  ps_must "$real_git" -C "$1" config maintenance.auto false
  ps_must "$real_git" -C "$1" remote add origin "$ps_q_url"
  ps_must "$real_git" -C "$1" remote add untrusted "$ps_untrusted_url"
  for remote in origin untrusted; do
    ps_must "$real_git" -C "$1" update-ref "refs/remotes/$remote/main" "$prepush_source"
    ps_must "$real_git" -C "$1" symbolic-ref "refs/remotes/$remote/HEAD" "refs/remotes/$remote/main"
  done
}

# The fixtures of every case: the directories, the sentinels, the recorder, the environment of
# every push, the seed, Q and its twin, both pushing repositories with every case's commit and
# branch, and the diagnostic rows.
ps_prepare() {
  echo
  echo "== the push step's fixtures"
  ps_must mkdir -p "$ps_art" "$ps_home/.config/gh" "$ps_home/.config/gcloud" "$ps_tmp" "$ps_cache" "$ps_markers" \
    "$runs/prepush" "$ps_rec_bin" "$ps_rec_env" "$ps_root/content"
  : > "$ps_checked"
  : > "$ps_rec_log"
  printf 'seq\tkind\tlabel\tseconds\tstep started at\tseconds from the step'"'"'s start to the end\toutcome\n' > "$ps_table"
  local token kind name client c i pair
  token=$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
  for kind in gh github git-credential broker aws-key aws-secret aws-session gcloud; do
    ps_sentinel[$kind]=leak-guard-probe-sentinel-$kind-$token
  done
  # The caller's credentials as a role's home and environment hold them, each a sentinel of this
  # run: gh's token, a git credential file, a Google credential file, GitHub's token variables,
  # the cache writer's keys, the broker's address, and the deployment's private term list.
  printf 'github.com:\n    oauth_token: %s\n    user: probe\n' "${ps_sentinel[gh]}" > "$ps_home/.config/gh/hosts.yml"
  printf 'https://x-access-token:%s@github.com\n' "${ps_sentinel[git-credential]}" > "$ps_home/.git-credentials"
  printf '{"type":"authorized_user","client_id":"probe","client_secret":"probe","refresh_token":"%s"}\n' \
    "${ps_sentinel[gcloud]}" > "$ps_home/.config/gcloud/application_default_credentials.json"
  ps_must chmod 0600 "$ps_home/.config/gh/hosts.yml" "$ps_home/.git-credentials" "$ps_home/.config/gcloud/application_default_credentials.json"
  # The shared check of these pushes keeps the update lines the guard hands it, byte for byte, and
  # clears the push, so the Job's private-name rules alone decide it.
  printf '#!/bin/sh\n# The probe'"'"'s shared check of the push step'"'"'s cases: it keeps the update lines it is handed.\nif [ -n "${LEAK_GUARD_PROBE_UPDATE_LINES:-}" ]; then cat >> "$LEAK_GUARD_PROBE_UPDATE_LINES"; else cat > /dev/null; fi\nexit 0\n' \
    > "$ps_root/public-leak-check.sh"
  ps_must chmod 0755 "$ps_root/public-leak-check.sh"
  ps_recorder
  # Every push's and the direct command's whole environment: what a role's push carries, the
  # runtime's git settings and GIT_TERMINAL_PROMPT=0 among it (mainEnvironment,
  # packages/daemon/internal/runtime/sandbox/manifest.go), and the caller's sentinels. Nothing
  # else of the probe's own reaches a push.
  ps_env=(
    "PATH=$ps_rec_bin:$ps_image_path" "HOME=$ps_home" "XDG_CONFIG_HOME=$ps_home/.config" "TMPDIR=$ps_tmp"
    "PREPUSH_CACHE=$ps_cache"
    "GIT_AUTHOR_NAME=Probe Clean" "GIT_AUTHOR_EMAIL=probe@$clean_domain"
    "GIT_COMMITTER_NAME=Probe Clean" "GIT_COMMITTER_EMAIL=probe@$clean_domain"
    "JJ_USER=Probe Clean" "JJ_EMAIL=probe@$clean_domain"
    "${ps_role_git[@]}" GIT_TERMINAL_PROMPT=0
    "PUBLIC_LEAK_CHECK=$ps_root/public-leak-check.sh" "$rules_var=$rule_file"
    "GH_TOKEN=${ps_sentinel[gh]}" "GITHUB_TOKEN=${ps_sentinel[github]}"
    "AWS_ACCESS_KEY_ID=${ps_sentinel[aws-key]}" "AWS_SECRET_ACCESS_KEY=${ps_sentinel[aws-secret]}"
    "AWS_SESSION_TOKEN=${ps_sentinel[aws-session]}"
    "AGENT_SECRETS_URL=http://127.0.0.1:9/${ps_sentinel[broker]}"
    "GOOGLE_APPLICATION_CREDENTIALS=$ps_home/.config/gcloud/application_default_credentials.json"
    "PRIVATE_NAME_TERMS=$ps_term"
  )
  [ -z "${LANG:-}" ] || ps_env+=("LANG=$LANG")

  echo
  echo "== C's history without file contents, and C's own files"
  ps_must "$real_git" init -q -b probe-seed "$ps_seed"
  ps_must "$real_git" -C "$ps_seed" remote add origin "$ps_repository"
  local key value t0=$EPOCHSECONDS
  while read -r key value; do
    ps_must "$real_git" -C "$ps_seed" config "$key" "$value"
  done << 'CONFIG'
core.repositoryformatversion 1
extensions.partialClone origin
remote.origin.promisor true
remote.origin.partialclonefilter blob:none
uploadpack.allowFilter true
uploadpack.allowAnySHA1InWant true
gc.auto 0
maintenance.auto false
CONFIG
  GIT_TERMINAL_PROMPT=0 timeout -k 10 1800 "$real_git" -C "$ps_seed" fetch -q --no-tags --filter=blob:none origin "+$prepush_source:refs/heads/main" ||
    ps_die "C ($prepush_source) could not be fetched from $ps_repository"
  GIT_TERMINAL_PROMPT=0 timeout -k 10 1800 "$real_git" -C "$ps_seed" checkout -q main ||
    ps_die "C's files could not be fetched from $ps_repository"
  echo "fetched in $((EPOCHSECONDS - t0)) s: $("$real_git" -C "$ps_seed" rev-list --count main) commits;" \
    "C's tree $("$real_git" -C "$ps_seed" rev-parse 'main^{tree}'); $("$real_git" -C "$ps_seed" count-objects -vH | tr '\n' ' ')"
  check "the source commit the seed holds" "$("$real_git" -C "$ps_seed" rev-parse --verify 'main^{commit}')" "$prepush_source"
  check "C holds bazel/prepush.sh, the consumer each case's commit carries" \
    "$("$real_git" -C "$ps_seed" cat-file -e "$prepush_source:bazel/prepush.sh" 2> /dev/null && echo present || echo absent)" present
  # The commit before the one of C's history that added MODULE.bazel: no Bazel workspace and no
  # consumer. It is an ancestor of C, so its push sends no object and the leak check reads none.
  name=$("$real_git" -C "$ps_seed" log --no-renames --format=%H --diff-filter=A main -- MODULE.bazel | tail -n 1)
  [ -n "$name" ] || ps_die "no commit of C's history adds MODULE.bazel"
  ps_pre_graph=$("$real_git" -C "$ps_seed" rev-parse -q --verify "$name^1") || ps_die "$name, which adds MODULE.bazel, has no parent"
  if "$real_git" -C "$ps_seed" cat-file -e "$ps_pre_graph:MODULE.bazel" 2> /dev/null ||
    "$real_git" -C "$ps_seed" cat-file -e "$ps_pre_graph:bazel/prepush.sh" 2> /dev/null; then
    ps_die "$ps_pre_graph, the first parent of $name, holds MODULE.bazel or bazel/prepush.sh"
  fi
  echo "the pre-graph commit: $ps_pre_graph, the first parent of $name, which adds MODULE.bazel"

  ps_contents
  ps_build "$ps_seed" || ps_die "the cases' commits could not be made in the seed"
  for name in $(printf '%s\n' "${!ps_commit_of[@]}" | LC_ALL=C sort); do
    echo "      case commit $name: ${ps_commit_of[$name]}"
  done

  # Q and its unlisted twin, served by the git daemon: clones of C without file contents, whose
  # promisor is the seed.
  for c in "$ps_q" "$ps_untrusted"; do
    ps_must "$real_git" clone -q --bare --filter=blob:none --no-local "file://$ps_seed" "$c"
    ps_must "$real_git" -C "$c" config gc.auto 0
    ps_must "$real_git" -C "$c" config receive.autogc false
    ps_must "$real_git" -C "$c" config maintenance.auto false
  done
  check "Q's main, before any push" "$(ps_ref_at "$(remote_state "$ps_q_url")" main)" "$prepush_source"
  check "the unlisted twin's main, before any push" "$(ps_ref_at "$(remote_state "$ps_untrusted_url")" main)" "$prepush_source"

  for client in git jj; do
    c=$ps_git_repo
    [ "$client" = git ] || c=$ps_jj_repo
    ps_pushing_repo "$c"
    ps_build "$c" || ps_die "the cases' commits made in $c are not the seed's"
    for name in clean behavior fault context stopped; do
      ps_must "$real_git" -C "$c" update-ref "refs/heads/$name-$client" "${ps_commit_of[$name-$client]}"
    done
    ps_must "$real_git" -C "$c" update-ref "refs/heads/mixed-$client-1" "${ps_commit_of[mixed1-$client]}"
    ps_must "$real_git" -C "$c" update-ref "refs/heads/mixed-$client-2" "${ps_commit_of[mixed2-$client]}"
    ps_must "$real_git" -C "$c" update-ref "refs/heads/pre-graph-$client" "$ps_pre_graph"
  done
  ps_must "$real_git" -C "$ps_git_repo" update-ref refs/heads/prime-cold "$prepush_source"
  ps_must "$real_git" -C "$ps_git_repo" update-ref refs/heads/prime-warm "$prepush_source"
  ps_must "$real_git" -C "$ps_git_repo" update-ref refs/heads/again-git "${ps_commit_of[clean-git]}"

  # The diagnostic rows: each predecessor and version, fetched by its id without file contents into
  # the seed, whose trees say whether a row was checked before, and into the git client's
  # repository with every file their pushes' leak check reads, so that no check of the guard's
  # waits on one fetch for each file.
  if [ -n "$ps_rows" ]; then
    local -a shas=()
    for pair in $ps_rows; do shas+=("${pair%%:*}" "${pair#*:}"); done
    for c in "$ps_seed" "$ps_git_repo"; do
      name=origin
      [ "$c" = "$ps_seed" ] || name=upstream
      GIT_TERMINAL_PROMPT=0 timeout -k 10 1800 "$real_git" -C "$c" fetch -q --no-tags --filter=blob:none "$name" "${shas[@]}" ||
        ps_die "the diagnostic rows could not be fetched from $ps_repository into $c"
      for pair in "${shas[@]}"; do ps_must "$real_git" -C "$c" update-ref "refs/rows/$pair" "$pair"; done
    done
    ps_backfill "$ps_git_repo" upstream "${shas[@]}" || ps_die "the objects of the diagnostic rows could not be fetched from $ps_repository"
    i=0
    for pair in $ps_rows; do
      i=$((i + 1))
      ps_must "$real_git" -C "$ps_git_repo" update-ref "refs/heads/diag-$i-pred" "${pair%%:*}"
      ps_must "$real_git" -C "$ps_git_repo" update-ref "refs/heads/diag-$i" "${pair#*:}"
    done
  fi

  # jj reads the repository through gitoxide; a jj that cannot take this one, a clone without file
  # contents, leaves the jj client's cases with no verdict and the git client's to run.
  ps_jj_ready=yes
  if ! jj git init --colocate "$ps_jj_repo"; then
    ps_jj_ready=no
    ps_incomplete_case "jj: jj git init --colocate could not take $ps_jj_repo, so no case of the jj client ran"
  fi
  echo "the git client's repository: $ps_git_repo; the jj client's, colocated: $ps_jj_repo; each one's promisor: $ps_repository"
}

# ps_push <label> <client> <remote> <ref>…: one push of the refs through the image's own client,
# from that client's repository, in ps_env and ps_extra's environment.
ps_push() {
  local label=$1 client=$2 remote=$3 repo=$ps_git_repo ref
  local -a argv
  shift 3
  [ "$client" = git ] || repo=$ps_jj_repo
  ps_url=$ps_q_url
  [ "$remote" = origin ] || ps_url=$ps_untrusted_url
  if [ "$client" = git ]; then
    argv=(git push "$remote" "$@")
  else
    argv=(jj git push --remote "$remote")
    for ref; do argv+=(-b "$ref"); done
  fi
  echo
  echo "---- push: $label, $client to $remote, refs $*"
  ps_begin push "$label"
  ps_before=$(remote_state "$ps_url")
  (cd "$repo" && exec env -i "${ps_env[@]}" "LEAK_GUARD_PROBE_UPDATE_LINES=$ps_dir/update-lines" "${ps_extra[@]}" "${argv[@]}") \
    > "$ps_dir/output" 2>&1 < /dev/null
  ps_status=$?
  ps_after=$(remote_state "$ps_url")
  ps_end "$repo"
  printf '%s\n' "${ps_before:-(no ref)}" | sed 's/^/      ls-remote before | /'
  printf '%s\n' "${ps_after:-(no ref)}" | sed 's/^/      ls-remote after  | /'
}

# ps_direct <label> <commit> <seconds>: the direct command on the commit, `bazel/prepush.sh <commit>
# refs/remotes/origin/HEAD` from the commit's own bazel/prepush.sh, in the git client's checkout,
# with the pushes' environment and its native evidence in the run's own directory.
ps_direct() {
  echo
  echo "---- the direct command: $1, bazel/prepush.sh $2 refs/remotes/origin/HEAD, at most $3 s"
  ps_begin direct "$1"
  if ! "$real_git" -C "$ps_git_repo" cat-file blob "$2:bazel/prepush.sh" > "$ps_dir/prepush.sh"; then
    echo "$2 holds no bazel/prepush.sh" > "$ps_dir/output"
    ps_status=3
  else
    (cd "$ps_git_repo" && exec env -i "${ps_env[@]}" "PREPUSH_EVIDENCE_DIR=$ps_dir/native" \
      timeout -k 30 "$3" bash "$ps_dir/prepush.sh" "$2" refs/remotes/origin/HEAD) > "$ps_dir/output" 2>&1 < /dev/null
    ps_status=$?
  fi
  ps_end "$ps_git_repo"
  ps_mark_checked "$2"
  ps_row "direct, exit $ps_status: $(ps_final "$ps_dir/output")"
}

# ps_verdict <commit>: the step's line of the commit, after `prepush <commit>: `; jj passes on a
# line its git printed after `git: `.
ps_verdict() {
  grep -E "^(git: )?prepush $1: " "$ps_dir/output" | tail -n 1 | sed -E "s/^(git: )?prepush $1: //; s/[[:space:]]+\$//"
}

ps_word() {
  case $1 in
    pass) echo pass ;;
    FAIL*) echo FAIL ;;
    incomplete*) echo incomplete ;;
    'not run'*) echo 'not run' ;;
    '') echo none ;;
    *) echo other ;;
  esac
}

ps_has_step() { if grep -qE '^(git: )?prepush[ :]' "$ps_dir/output"; then echo yes; else echo no; fi; }

ps_says_line() { if grep -qE "^(git: )?$(ps_regex "$1")[[:space:]]*\$" "$ps_dir/output"; then echo yes; else echo no; fi; }

# What a consumer's run printed, as the comparison of a push with the direct command reads it:
# its base, its planned groups, each target's and configuration's native verdict, and its verdict.
ps_base() { grep -oE '^(git: )?prepush: (B=[0-9a-f]{40}|no B: .*)' "$1" | head -n 1 | sed -E 's/^(git: )?prepush: //; s/[[:space:]]+$//'; }
ps_planned() { grep -E '^(git: )?prepush: planned ' "$1" | sed -E 's/^(git: )?prepush: //; s/[[:space:]]+$//' | LC_ALL=C sort; }
ps_targets() { grep -oE '^(git: )?prepush: //[^ ]+ configuration=[^:;]+: (PASS|FAIL|INCOMPLETE)' "$1" | sed -E 's/^(git: )?prepush: //' | LC_ALL=C sort -u; }
ps_final() { grep -oE '^(git: )?prepush: (PASS|FAIL|INCOMPLETE)[[:space:]]*$' "$1" | tail -n 1 | sed -E 's/^(git: )?prepush: //; s/[[:space:]]+$//'; }

# ps_same <name> <the push's> <the direct command's>: one check that the two are the same, which
# shows both where they are not.
ps_same() {
  if [ "$2" = "$3" ]; then
    check "$1" same same
  else
    printf '%s\n' "$2" | sed 's/^/      the push   | /'
    printf '%s\n' "$3" | sed 's/^/      the direct | /'
    check "$1" differs same
  fi
}

ps_ref_at() { printf '%s\n' "$1" | awk -v want="refs/heads/$2" '$2 == want { print $1 }'; }

ps_landed() { # ps_landed <id> <branch> <commit>
  check "$1 the push" "$(ps_zero "$ps_status")" zero
  check "$1 Q's $2" "$(ps_ref_at "$ps_after" "$2")" "$3"
}

ps_refused_at() { # ps_refused_at <id>
  check "$1 the push" "$(ps_zero "$ps_status")" non-zero
  check "$1 no ref reaches its destination" "$([ "$ps_before" = "$ps_after" ] && echo unchanged || echo changed)" unchanged
}

# What every push leaves, and the bound of each push the step ran for: it ends within 250 s of the
# step's first line, the step's 240 s and 10 s for the transfer.
ps_common() { # ps_common <id>
  check "$1 leaves no process" "$ps_left_word" none
  check "$1 leaves no worktree" "$ps_worktrees" 1
  check "$1 leaves no directory of the step in TMPDIR" "${ps_tmp_left:-nothing}" nothing
  if [ -n "$ps_started" ]; then
    local after=$((ps_t1s - ps_started))
    check "$1 ends within 250 s of the step's start" "$([ "$after" -le 250 ] && echo within || echo "$after s")" within
  fi
}

# A commit whose tree an earlier run checked is primed, and the time of its push is invalid.
ps_unprimed() {
  local tree
  tree=$("$real_git" -C "$ps_seed" rev-parse "$1^{tree}")
  if grep -qxF "$tree" "$ps_checked"; then
    echo "primed: an earlier run checked its tree $tree"
  elif [ -d "$ps_cache/evidence/$1" ]; then
    echo "primed: its native evidence is in the cache"
  else
    echo unprimed
  fi
}
ps_mark_checked() { "$real_git" -C "$ps_seed" rev-parse "$1^{tree}" >> "$ps_checked"; }

# ps_context_in <environment file>: the Git context variables the environment holds, or none.
ps_context_in() {
  local name found=""
  for name in "${ps_git_context[@]}"; do
    if grep -qz "^$name=" "$1"; then found+=" $name"; fi
  done
  if [ -n "$found" ]; then echo "${found# }"; else echo none; fi
}

# The consumer's environment as its bash and its python started, once each: no Git context of
# the caller's, and the runtime's git settings exactly as the push carried them.
ps_consumer_env() { # ps_consumer_env <id>
  local kind f n got
  for kind in bash python3; do
    n=0
    for f in "$ps_dir"/env/"$kind".*.env; do
      [ -e "$f" ] || continue
      n=$((n + 1))
      check "$1 the consumer's $kind saw no Git context of the caller's" "$(ps_context_in "$f")" none
      got=$(tr '\0' '\n' < "$f" | grep -E '^(GIT_CONFIG_(COUNT|KEY_[0-9]+|VALUE_[0-9]+)|GIT_TERMINAL_PROMPT)=' | LC_ALL=C sort)
      if [ "$got" = "$ps_role_git_lines" ]; then
        check "$1 the consumer's $kind kept the runtime's git settings" kept kept
      else
        printf '%s\n' "$got" | sed 's/^/      the consumer saw | /'
        check "$1 the consumer's $kind kept the runtime's git settings" differs kept
      fi
    done
    check "$1 the consumer's $kind started once, and its environment was recorded" "$n" 1
  done
}

# ps_case <case> <client> <pass|FAIL>: one measured push of the case's commit, checked as the case
# calls for on the head, and as a push the step never sees on the no-step image.
ps_case() {
  local kase=$1 client=$2 want=$3 id="$2/$1" commit line word
  commit=${ps_commit_of[$kase-$client]}
  [ "$arm" != head ] || check "$id was checked by no earlier run, so its time is valid" "$(ps_unprimed "$commit")" unprimed
  ps_push "$kase-$client" "$client" origin "$kase-$client"
  ps_common "$id"
  ps_mark_checked "$commit"
  if [ "$arm" = no-step ]; then
    ps_row "no step"
    check "$id prints no line of the push step" "$(ps_has_step)" no
    ps_landed "$id" "$kase-$client" "$commit"
    return
  fi
  line=$(ps_verdict "$commit")
  word=$(ps_word "$line")
  ps_row "$word: $line"
  case $word in
    pass | FAIL) ;;
    *)
      # An incomplete run lets the push go on; the case reached no verdict.
      ps_incomplete_case "$id: the step gave $commit no verdict: ${line:-no line of its}"
      ps_landed "$id" "$kase-$client" "$commit"
      return
      ;;
  esac
  check "$id the step's verdict of $commit" "$word" "$want"
  if [ "$want" = pass ]; then
    ps_landed "$id" "$kase-$client" "$commit"
  else
    ps_refused_at "$id"
    check "$id names the commit it refuses" "$(ps_says_line "prepush: the push is refused, since a check failed on $commit")" yes
    check "$id names the failing check $ps_fault_check" \
      "$(grep -qE "^(git: )?prepush: $(ps_regex "$ps_fault_check"): FAIL;" "$ps_dir/output" && echo yes || echo no)" yes
  fi
  check "$id the consumer's own verdict" "$(ps_final "$ps_dir/output")" "$([ "$want" = pass ] && echo PASS || echo FAIL)"
  check "$id the step's run of the consumer, as the recorder saw it" \
    "$(grep -c ' setsid -w timeout -k 10 215 ' "$ps_dir/recorder")" 1
  ps_consumer_env "$id"
}

# ps_compare <id> <the push's run directory> <commit>: the direct command on the same commit and
# base, whose plan, native verdicts and verdict must be the push's.
ps_compare() {
  local pushed=$2 direct
  ps_direct "direct-${1//\//-}" "$3" 1800
  direct=$ps_dir
  ps_common "$1 (direct)"
  if [ -z "$(ps_final "$pushed/output")" ] || [ "$(ps_final "$pushed/output")" = INCOMPLETE ] ||
    [ -z "$(ps_final "$direct/output")" ] || [ "$(ps_final "$direct/output")" = INCOMPLETE ]; then
    ps_incomplete_case "$1: the push or the direct command on $3 reached no verdict, so the two are not compared"
    ps_checkpoint
    return
  fi
  check "$1 the push's native verdicts name targets" "$([ -n "$(ps_targets "$pushed/output")" ] && echo yes || echo no)" yes
  ps_same "$1 the direct command's base B is the push's" "$(ps_base "$pushed/output")" "$(ps_base "$direct/output")"
  ps_same "$1 the direct command's planned groups are the push's" "$(ps_planned "$pushed/output")" "$(ps_planned "$direct/output")"
  ps_same "$1 the direct command's native verdict of each target and configuration is the push's" \
    "$(ps_targets "$pushed/output")" "$(ps_targets "$direct/output")"
  check "$1 the direct command's verdict" "$(ps_final "$direct/output")" "$(ps_final "$pushed/output")"
  ps_consumer_env "$1 (direct)"
  ps_checkpoint
}

# After the behavior case's push: the test it adds never started, and no planned group holds it.
ps_behavior_checks() { # ps_behavior_checks <client>
  local client=$1 id="$1/behavior"
  check "$id its test's start marker" "$([ -e "$ps_markers/$client" ] && echo written || echo absent)" absent
  check "$id no record of the run holds its test's start" \
    "$(grep -rlF --exclude-dir=env "PREPUSH-PROBE-BEHAVIOR-STARTED $client" "$ps_dir" 2> /dev/null | wc -l)" 0
  if [ "$arm" = head ]; then
    check "$id no planned group names a target of $ps_behavior_package" \
      "$(grep -rhF "$ps_behavior_package:" "$ps_dir"/evidence/*/plan 2> /dev/null | wc -l)" 0
  fi
}

ps_pre_graph_case() { # ps_pre_graph_case <client>
  local client=$1 id="$1/pre-graph" line
  ps_push "pre-graph-$client" "$client" origin "pre-graph-$client"
  ps_common "$id"
  ps_landed "$id" "pre-graph-$client" "$ps_pre_graph"
  if [ "$arm" = head ]; then
    line=$(ps_verdict "$ps_pre_graph")
    ps_row "$(ps_word "$line"): $line"
    check "$id the step's line" "$line" "incomplete, the commit holds no bazel/prepush.sh"
  else
    ps_row "no step"
    check "$id prints no line of the push step" "$(ps_has_step)" no
  fi
  ps_checkpoint
}

# ps_line <client> <branch> <commit>: the update line git hands the hook for a new branch: git
# names the local ref, and jj's refspec names the commit itself.
ps_line() {
  if [ "$1" = git ]; then
    printf 'refs/heads/%s %s refs/heads/%s %s\n' "$2" "$3" "$2" "$ps_zero"
  else
    printf '%s %s refs/heads/%s %s\n' "$3" "$3" "$2" "$ps_zero"
  fi
}

ps_mixed_refused() { # ps_mixed_refused <id> <the update lines the leak check must have read>
  local out
  out=$(cat "$ps_dir/output")
  ps_refused_at "$1"
  check "$1 names the leak check's refusal" "$(says "$out" 'LEAK CHECK: refusing')" yes
  check "$1 names the rule's class and the host it matched" "$(says "$out" "$rule_class: matched \"$refusable_host\"")" yes
  check "$1 prints no line of the push step" "$(ps_has_step)" no
  check "$1 the leak check read both update lines, as git wrote them" \
    "$(printf '%s' "$2" | cmp -s - "$ps_dir/update-lines" && echo same || echo differs)" same
  check "$1 starts no program of the step's" \
    "$(grep -cE ' (date|mktemp|setsid|timeout|python3) | bash .*/prepush\.sh ' "$ps_dir/recorder")" 0
  check "$1 starts no consumer" "$(find "$ps_dir/env" -name '*.env' | wc -l)" 0
}

# The recorder's programs of a run, with their arguments and without their time and parent.
ps_programs() { cut -d ' ' -f 3- "$1"; }

ps_mixed_case() { # ps_mixed_case <client>
  local client=$1 id="$1/mixed" first=mixed-$1-1 second=mixed-$1-2 lines with listed listed_status
  lines=$(ps_line "$client" "$first" "${ps_commit_of[mixed1-$client]}"; ps_line "$client" "$second" "${ps_commit_of[mixed2-$client]}")
  lines+=$'\n'
  ps_push "mixed-$client" "$client" origin "$first" "$second"
  ps_common "$id"
  ps_row "refused by the leak check: exit $ps_status"
  ps_mixed_refused "$id" "$lines"
  with=$ps_dir
  listed_status=$ps_status
  ps_checkpoint
  # The same push to the twin of Q that the list does not name, from which the leak check's
  # answer alone decides, as it does for any push it refuses.
  ps_push "mixed-$client-unlisted" "$client" untrusted "$first" "$second"
  ps_common "$id (unlisted)"
  ps_row "refused by the leak check: exit $ps_status"
  ps_mixed_refused "$id (unlisted)" "$lines"
  listed=$(ps_programs "$with/recorder")
  ps_same "$id starts the programs that the same push to an unlisted destination starts" \
    "$listed" "$(ps_programs "$ps_dir/recorder" | sed -E "s#$(ps_regex "$ps_untrusted_url")#$ps_q_url#g")"
  check "$id exits as the same push to an unlisted destination does" "$listed_status" "$ps_status"
  ps_checkpoint
}

# The caller's Git context, as a caller's shell would export it, naming the checkout, but for its
# GIT_INDEX_FILE, an index of the caller's own that stages the fault case's file.
ps_context_env() { # ps_context_env <repository> <context directory>
  ps_extra=("GIT_DIR=$1/.git" "GIT_WORK_TREE=$1" "GIT_INDEX_FILE=$2/index" "GIT_OBJECT_DIRECTORY=$1/.git/objects"
    "GIT_ALTERNATE_OBJECT_DIRECTORIES=$2/empty-objects" "GIT_COMMON_DIR=$1/.git" "GIT_PREFIX=$1"
    "GIT_CONFIG_PARAMETERS='user.name'='caller'")
}

# ps_file_state <file>: the file's content hash, owner and mode, as one word each.
ps_file_state() { printf '%s %s\n' "$(sha256sum < "$1" | cut -c1-64)" "$(stat -c '%u:%g %a' "$1")"; }

ps_context_case() { # ps_context_case <client>
  local client=$1 id="$1/context" repo=$ps_git_repo ctx=$ps_root/context-$1 blob own_before ctx_before status_before
  [ "$client" = git ] || repo=$ps_jj_repo
  ps_must mkdir -p "$ctx/empty-objects"
  ps_must cp "$repo/.git/index" "$ctx/index"
  blob=$("$real_git" -C "$repo" hash-object -w --no-filters -- "$ps_root/content/fault-$client") || ps_die "the fault's file could not be written in $repo"
  ps_must env GIT_INDEX_FILE="$ctx/index" "$real_git" -C "$repo" update-index --cacheinfo "100644,$blob,$ps_go_file"
  own_before=$(ps_file_state "$repo/.git/index")
  ctx_before=$(ps_file_state "$ctx/index")
  status_before=$("$real_git" --no-optional-locks -C "$repo" status --porcelain 2>&1)
  ps_context_env "$repo" "$ctx"
  ps_case context "$client" pass
  ps_extra=()
  # jj keeps a colocated repository's own index in step with its working copy, so that index is
  # the step's to keep alone in the git client's push; the exported index is the caller's in both.
  if [ "$client" = git ]; then
    check "$id the caller's own index after the push, its bytes, owner and mode" "$(ps_file_state "$repo/.git/index")" "$own_before"
  else
    echo "      the jj repository's own index: before [$own_before], after [$(ps_file_state "$repo/.git/index")]"
  fi
  check "$id the index the caller exported, which stages the fault, after the push" "$(ps_file_state "$ctx/index")" "$ctx_before"
  check "$id the caller's working tree after the push" "$("$real_git" --no-optional-locks -C "$repo" status --porcelain 2>&1)" "$status_before"
  if [ "$arm" = head ]; then
    local f carried=no
    for f in "$ps_dir"/env/mktemp.*.env; do
      if [ -e "$f" ] && grep -qz '^GIT_DIR=' "$f"; then carried=yes; fi
    done
    check "$id the step itself was handed the caller's GIT_DIR" "$carried" yes
  fi
  ps_checkpoint
}

# ps_stopped_case <client>: a push started in a session of its own, sent SIGTERM to its process
# group, as a terminal's signal reaches git and its hook, three seconds after its consumer's python
# started, which the recorder's dump of its environment shows whatever the client prints and when:
# nothing of it is left within the bound, and no ref reaches Q.
ps_stopped_case() {
  local client=$1 id="$1/stopped" repo=$ps_git_repo commit pid sent=no until
  local -a argv=(git push origin "stopped-$1")
  commit=${ps_commit_of[stopped-$client]}
  if [ "$client" = jj ]; then
    repo=$ps_jj_repo
    argv=(jj git push --remote origin -b "stopped-$1")
  fi
  echo
  echo "---- push: stopped-$client, $client to origin, refs stopped-$client, sent SIGTERM once its consumer works"
  ps_begin push "stopped-$client"
  ps_url=$ps_q_url
  ps_before=$(remote_state "$ps_q_url")
  (cd "$repo" && exec setsid env -i "${ps_env[@]}" "LEAK_GUARD_PROBE_UPDATE_LINES=$ps_dir/update-lines" "${argv[@]}") \
    > "$ps_dir/output" 2>&1 < /dev/null &
  pid=$!
  until=$((EPOCHSECONDS + 240))
  while kill -0 "$pid" 2> /dev/null && [ "$EPOCHSECONDS" -lt "$until" ]; do
    if compgen -G "$ps_rec_env/python3.*.env" > /dev/null; then
      sleep 3
      kill -TERM -- "-$pid" 2> /dev/null && sent=yes
      echo "      SIGTERM sent to the push's process group $pid at $EPOCHREALTIME"
      break
    fi
    sleep 0.2
  done
  wait "$pid"
  ps_status=$?
  ps_after=$(remote_state "$ps_q_url")
  ps_end "$repo"
  ps_mark_checked "$commit"
  if [ "$sent" != yes ]; then
    ps_row "no signal: the push ended before its consumer's python started"
    ps_incomplete_case "$id: the push ended before its consumer's python started, so no SIGTERM was sent"
    ps_common "$id"
    ps_checkpoint
    return
  fi
  ps_row "stopped by SIGTERM: exit $ps_status"
  ps_common "$id"
  ps_refused_at "$id"
  check "$id gives its commit no verdict" "$(ps_word "$(ps_verdict "$commit")")" none
  ps_checkpoint
}

# C, the predecessor of every measured case, which none of them is: its push, the direct command
# on it with no bound but its own, and its push again. Each is kept and shown, the incomplete ones
# too.
ps_prime() {
  echo
  echo "======== priming: C, the predecessor of every measured case"
  local label
  for label in prime-cold prime-direct prime-warm; do
    if [ "$label" = prime-direct ]; then
      ps_direct prime-direct "$prepush_source" 5400
      ps_common "C (direct)"
    else
      ps_push "$label" git origin "$label"
      ps_common "git/$label"
      ps_mark_checked "$prepush_source"
      ps_row "priming: $(ps_verdict "$prepush_source")"
    fi
    ps_checkpoint
  done
}

# The negative control of the context case: the head's own step, copied with its removal of the
# caller's Git context taken out, run as the hook runs it on the git client's context push. Its
# consumer must see the caller's context, which the context case's check refuses.
ps_mutant_control() {
  local mutant=$ps_root/prepush-check-without-git-context ctx=$ps_root/context-git commit leaked f
  commit=${ps_commit_of[context-git]}
  echo
  echo "---- negative control: a copied step that hands the caller's Git context to bazel/prepush.sh"
  sed -e '/^[[:space:]]*-u GIT_DIR -u GIT_WORK_TREE /d' -e '/^[[:space:]]*-u GIT_ALTERNATE_OBJECT_DIRECTORIES /d' "$ps_check_path" > "$mutant"
  chmod 0755 "$mutant"
  if cmp -s "$ps_check_path" "$mutant" || ! sh -n "$mutant"; then
    check "the copied step without its removal of the caller's Git context could be made" no yes
    return
  fi
  diff "$ps_check_path" "$mutant" | sed 's/^/      mutant | /'
  ps_begin control context-mutant
  ps_line git context-git "$commit" > "$ps_dir/update-lines-given"
  ps_context_env "$ps_git_repo" "$ctx"
  (cd "$ps_git_repo" && exec env -i "${ps_env[@]}" "${ps_extra[@]}" "$mutant" origin "$ps_q_url" refs/remotes/origin/HEAD) \
    < "$ps_dir/update-lines-given" > "$ps_dir/output" 2>&1
  ps_status=$?
  ps_extra=()
  ps_end "$ps_git_repo"
  leaked=none
  for f in "$ps_dir"/env/bash.*.env; do
    [ ! -e "$f" ] || leaked=$(ps_context_in "$f")
  done
  ps_row "the copied step's consumer saw: $leaked"
  check "the copied step's consumer, handed the caller's Git context, fails the context case" \
    "$([ "$leaked" != none ] && echo caught || echo missed)" caught
  ps_common "the copied step"
  ps_checkpoint
}

# The negative control of the fault case: a syntax-only stand-in for the gofmt check, the graph's
# own gofmt with -e, misses the fault the real check refuses, so its verdict cannot match the real
# check's.
ps_synthetic_control() {
  local gofmt file=$ps_root/synthetic/refuse.go syntax real
  echo
  echo "---- negative control: a syntax-only stand-in for $ps_fault_check, on the git fault's file"
  gofmt=$(find "$ps_cache/output-base/external" -maxdepth 4 -type f -path '*/bin/gofmt' 2> /dev/null | head -n 1)
  if [ -z "$gofmt" ]; then
    ps_incomplete_case "control: the output base holds no gofmt of the graph's Go SDK, so the syntax-only stand-in was not run"
    return
  fi
  mkdir -p "${file%/*}" && cp "$ps_root/content/fault-git" "$file"
  if "$gofmt" -e "$file" > /dev/null 2>&1; then syntax=PASS; else syntax=FAIL; fi
  real=$(grep -oE "^(git: )?prepush: $(ps_regex "$ps_fault_check"): (PASS|FAIL|INCOMPLETE)" "$ps_fault_dir/output" | tail -n 1 | sed -E 's/.*: //')
  echo "      $gofmt -e, syntax alone: $syntax; the graph's $ps_fault_check on the git fault: ${real:-no verdict}"
  check "the syntax-only stand-in misses the fault" "$syntax" PASS
  check "the syntax-only stand-in's verdict differs from the real check's, so it fails parity" \
    "$([ "$syntax" != "$real" ] && echo differs || echo agrees)" differs
}

# The negative control of a measured case's time: the git clean case's commit, pushed again, was
# checked before, so its time is invalid.
ps_primed_control() {
  echo
  echo "---- negative control: a push of a commit an earlier run checked"
  check "the git clean case's commit, pushed again, is primed" "$(ps_unprimed "${ps_commit_of[clean-git]}" | cut -d : -f 1)" primed
  ps_push again-git git origin again-git
  ps_common "git/again"
  ps_row "primed, its time invalid: $(ps_verdict "${ps_commit_of[clean-git]}")"
  ps_checkpoint
}

# The control of the behavior case: its test, run on its own with the image's go, writes its
# marker and fails, so the marker's absence after the pushes says the test never started.
ps_marker_control() {
  local wt=$ps_root/marker-control status
  echo
  echo "---- control: the behavior case's test, run on its own, writes its marker and fails"
  if ! command -v go > /dev/null 2>&1; then
    ps_incomplete_case "control: the image has no go, so the behavior case's marker was not shown to work"
    return
  fi
  if ! "$real_git" -C "$ps_git_repo" worktree add -q --detach "$wt" "${ps_commit_of[behavior-git]}"; then
    ps_incomplete_case "control: no worktree of the behavior case's commit could be made"
    return
  fi
  rm -f "$ps_markers/git"
  (cd "$wt/tools" && GOWORK=off GOCACHE=$ps_root/go/cache GOMODCACHE=$ps_root/go/mod GOPATH=$ps_root/go/path \
    timeout -k 10 1800 go test -count=1 -run '^TestPrepushProbeBehaviorGit$' ./moves/internal/gitx) > "$ps_root/marker-control.out" 2>&1
  status=$?
  sed 's/^/      go test | /' "$ps_root/marker-control.out"
  check "the behavior case's test, run on its own, fails" "$(ps_zero "$status")" non-zero
  check "the behavior case's test, run on its own, writes its marker" "$([ -e "$ps_markers/git" ] && echo written || echo absent)" written
  rm -f "$ps_markers/git"
  "$real_git" -C "$ps_git_repo" worktree remove --force "$wt"
}

# The diagnostic rows: each version pushed after its predecessor, whose push warms it. Each push is
# kept and shown, the incomplete ones too; no row is a timing proof.
ps_rows_case() {
  local i=0 pair
  [ -n "$ps_rows" ] || return 0
  echo
  echo "======== the diagnostic rows: each version pushed after its predecessor"
  echo "A diagnostic alone: these rows replace no complete-row timing proof."
  for pair in $ps_rows; do
    i=$((i + 1))
    ps_push "diag-$i-pred" git origin "diag-$i-pred"
    ps_common "git/diag-$i-pred"
    ps_mark_checked "${pair%%:*}"
    ps_row "predecessor: $(ps_verdict "${pair%%:*}")"
    ps_checkpoint
    check "git/diag-$i was checked by no earlier run, so its time is valid" "$(ps_unprimed "${pair#*:}")" unprimed
    ps_push "diag-$i" git origin "diag-$i"
    ps_common "git/diag-$i"
    ps_mark_checked "${pair#*:}"
    ps_row "version: $(ps_verdict "${pair#*:}")"
    ps_checkpoint
  done
}

# What all the runs left, read together: the sentinels in no native record and no output, no
# remote cache, no Docker, no broker and no credential request; the checkers the graph resolved;
# each run's native states; the cases' bundle for CI; and the table of every run.
ps_wrap_up() {
  local list=$ps_root/sentinels hits=$ps_root/sentinel-hits kind value n
  local -a refs=()
  echo
  echo "======== the push step: what every run left"
  : > "$list"
  for kind in "${!ps_sentinel[@]}"; do printf '%s\n' "${ps_sentinel[$kind]}" >> "$list"; done
  printf '%s\n' "$ps_term" >> "$list"
  find "$ps_art" -type f -name 'execution-log.binpb.zst' -print0 | xargs -0 -r zstd -dcq 2> /dev/null |
    grep -a -o -F -f "$list" > "$hits.spawns"
  {
    find "$ps_art" -type f \( -name bep.json -o -path '*/plan/*' -o -path '*/groups/*' -o -path '*/results/*' \) -print0 |
      xargs -0 -r cat 2> /dev/null
    find "$ps_art" -type f -name 'profile.json.gz' -print0 | xargs -0 -r zcat -f 2> /dev/null
  } | grep -a -o -F -f "$list" > "$hits.events"
  {
    grep -r -a -o -h -F -f "$list" --exclude-dir=env --exclude=output --exclude=recorder \
      --exclude=update-lines --exclude=update-lines-given "$ps_art" 2> /dev/null
    grep -r -a -o -h -F -f "$list" "$ps_cache/output-base/execroot/_main/bazel-out" 2> /dev/null
  } > "$hits.outputs"
  cat "$ps_cache"/output-base/java.log* 2> /dev/null | grep -a -o -F -f "$list" > "$hits.server"
  for kind in $(printf '%s\n' "${!ps_sentinel[@]}" | LC_ALL=C sort); do
    value=${ps_sentinel[$kind]}
    check "no spawn of any run's execution log holds the $kind sentinel" "$(grep -cxF -- "$value" "$hits.spawns")" 0
    check "no build event or native verdict holds the $kind sentinel" "$(grep -cxF -- "$value" "$hits.events")" 0
    check "no test log or output holds the $kind sentinel" "$(grep -cxF -- "$value" "$hits.outputs")" 0
    check "no Bazel server log of the output base holds the $kind sentinel" "$(grep -cxF -- "$value" "$hits.server")" 0
  done
  check "no spawn of any run's execution log holds the sentinel term" "$(grep -cxF -- "$ps_term" "$hits.spawns")" 0
  check "no build event or native verdict holds the sentinel term" "$(grep -cxF -- "$ps_term" "$hits.events")" 0
  echo "      the sentinel term, which the clean case's commit names, in test logs and outputs: $(grep -cxF -- "$ps_term" "$hits.outputs")"
  n=$(find "$ps_art" -name bep.json -print0 | xargs -0 -r grep -l -E -- '--(remote_cache|remote_executor|bes_backend)=[^"]' | wc -l)
  check "no invocation names a remote cache, a remote executor or an event service" "$n" 0
  echo "      invocations whose cache is the local disk cache: $(find "$ps_art" -name bep.json -print0 | xargs -0 -r grep -l -F -- "--disk_cache=$ps_cache/disk-cache" | wc -l)"
  check "no program of any run started Docker or Podman" "$(grep -cE '^[^ ]+ [^ ]+ (docker|podman)( |$)' "$ps_rec_log")" 0
  check "no program of any run asked the broker or gcloud" "$(grep -cE '^[^ ]+ [^ ]+ (agent-secrets|gcloud)( |$)' "$ps_rec_log")" 0
  check "no program of any run asked for a git credential" "$(grep -cE '^[^ ]+ [^ ]+ legion git-credential' "$ps_rec_log")" 0
  check "no program of any run asked gh for a credential or GitHub's API" "$(grep -cE '^[^ ]+ [^ ]+ gh (auth|api)( |$)' "$ps_rec_log")" 0
  cp "$ps_rec_log" "$ps_art/recorder-calls"

  echo
  echo "== the checkers the graph resolved, and the tools the consumer installed"
  mkdir -p "$ps_art/identities"
  n=0
  while IFS= read -r -d '' value; do
    n=$((n + 1))
    kind=$(basename "$(dirname "$value")")
    cp "$value" "$ps_art/identities/$kind.resolution.v1.json"
    echo "      $kind: $(jq -c . "$value" 2> /dev/null | cut -c1-600)"
  done < <(find "$ps_cache/output-base/external" -mindepth 2 -maxdepth 2 -name resolution.v1.json -print0 2> /dev/null)
  echo "      $n resolutions of the graph's checkers"
  find "$ps_cache/output-base/execroot/_main/bazel-out" -name 'consumer-bindings.v1.json' -exec cp {} "$ps_art/identities/" \; 2> /dev/null
  find "$ps_cache/tools" -type f -path '*/bin/*' -exec sha256sum {} + 2> /dev/null | sed 's/^/      /'

  echo
  echo "== each run's native states, as the graph's own bazel-cache reads them"
  value=$(find "$ps_cache/output-base/execroot/_main/bazel-out" -type f -path '*/tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache' 2> /dev/null | head -n 1)
  if [ -n "$value" ]; then
    for kind in "$ps_art"/*/evidence/*/keep "$ps_art"/*/native/keep; do
      [ -d "$kind" ] || continue
      "$value" ran "$kind" > "$kind.ran" 2>&1
      echo "      ${kind#"$ps_art"/}: $(awk '{ print $2 }' "$kind.ran" | LC_ALL=C sort | uniq -c | tr -s ' \n' ' ')"
    done
  else
    echo "      the output base holds no bazel-cache of the graph's; each run's states are its native evidence alone"
  fi

  echo
  echo "== the cases' commits, for CI's run of the same inputs"
  for kind in "${!ps_commit_of[@]}"; do refs+=("refs/cases/$kind"); done
  "$real_git" -C "$ps_seed" bundle create "$ps_art/cases.bundle" "^$prepush_source" "${refs[@]}" > /dev/null 2>&1 ||
    echo "the cases' bundle could not be made"
  for kind in $(printf '%s\n' "${!ps_commit_of[@]}" | LC_ALL=C sort); do
    echo "CI-INPUT $kind: H=${ps_commit_of[$kind]} parent=$("$real_git" -C "$ps_seed" rev-parse "${ps_commit_of[$kind]}^") tree=$("$real_git" -C "$ps_seed" rev-parse "${ps_commit_of[$kind]}^{tree}")"
  done
  echo "CI-INPUT pre-graph: H=$ps_pre_graph"
  echo "CI-INPUT B=$prepush_source, the default branch's tip of every case"

  echo
  echo "== every run, the priming, predecessor and incomplete ones among them"
  sed 's/^/      /' "$ps_table"
  ps_begin final summary
  rmdir "$ps_dir/env"
  (cd "$ps_art" && cp -a runs.tsv recorder-calls identities "$ps_dir/" && { [ ! -e cases.bundle ] || cp cases.bundle "$ps_dir/"; })
  cp "$hits".* "$ps_dir/" 2> /dev/null
  ps_checkpoint
}

ps_main() {
  local client
  ps_inputs
  ps_facts
  ps_projection
  ps_prepare
  [ "$arm" != head ] || ps_prime
  for client in git jj; do
    [ "$client" = git ] || [ "$ps_jj_ready" = yes ] || continue
    echo
    echo "======== the push step's cases through $client"
    ps_case clean "$client" pass
    ps_checkpoint
    [ "$arm" != head ] || ps_compare "$client/clean" "$ps_dir" "${ps_commit_of[clean-$client]}"
    ps_case behavior "$client" pass
    ps_behavior_checks "$client"
    ps_checkpoint
    [ "$arm" != head ] || ps_compare "$client/behavior" "$ps_dir" "${ps_commit_of[behavior-$client]}"
    ps_case fault "$client" FAIL
    ps_checkpoint
    [ "$client" != git ] || ps_fault_dir=$ps_dir
    [ "$arm" != head ] || ps_compare "$client/fault" "$ps_dir" "${ps_commit_of[fault-$client]}"
    ps_pre_graph_case "$client"
    ps_mixed_case "$client"
    ps_context_case "$client"
    [ "$arm" != head ] || ps_stopped_case "$client"
  done
  if [ "$arm" = head ]; then
    ps_mutant_control
    ps_synthetic_control
    ps_primed_control
    ps_marker_control
    ps_rows_case
  fi
  ps_wrap_up
}

echo
echo "======== the push step"
if [ "$prepush_mode" = yes ]; then
  ps_main
else
  echo "not run: the harness named no source commit (LEAK_GUARD_PREPUSH_SOURCE), so this Job holds no trusted list and no case of the push step"
fi

echo
echo "======== summary"
echo "arm: $arm"
echo "checks: $checks"
echo "mismatches: $mismatches"
if [ "$prepush_mode" = yes ]; then
  echo "the push step's cases and controls with no verdict: $ps_incomplete"
  echo "runs whose native evidence was not kept outside the Job: $ps_lost"
fi
if [ "$mismatches" -ne 0 ]; then
  echo "JOB-RESULT fail"
  exit 1
fi
# A case of the push step that reached no verdict, or whose native evidence is kept nowhere
# outside the Job, proves nothing either way: the proof is incomplete, never passed.
if [ "$prepush_mode" = yes ] && { [ "$ps_incomplete" -ne 0 ] || [ "$ps_lost" -ne 0 ]; }; then
  echo "JOB-RESULT incomplete"
  exit 3
fi
echo "JOB-RESULT pass"
exit 0
