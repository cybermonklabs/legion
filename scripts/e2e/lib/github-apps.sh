# shellcheck shell=bash disable=SC2034,SC2154 # require_app_inputs sets <role>_app_* by name; the caller sets work
# Legion's role Apps as a live proof takes them: their ids and the implement App's broker secret
# from the defaults below or a deployment's own inputs, the review App's key from the operator's
# command, and either App proved against GitHub before the run writes anything there. One id for
# both roles is one App working both roles, which takes no review App key.
#
# Sourced, never run. The caller defines fail (which exits) and note, and sets work, the run's
# scratch directory. require_app_inputs reads each role from its own inputs:
#   LEGION_E2E_<ROLE>_APP_ID           the App's numeric id (ROLE is IMPLEMENT or REVIEW), which
#                                      defaults to the id below
#   LEGION_E2E_IMPLEMENT_APP_SECRET    the name of the secrets broker's profile of the implement
#                                      App's github-app secret, which `agent-secrets` turns into a
#                                      release of that App's installation tokens, never its key; the
#                                      broker's profiles file declares it and its read profile, the
#                                      same name with _READ after it (docs/deployment.md), each at
#                                      agent tier, and it defaults to the name below
#   LEGION_E2E_REVIEW_APP_KEY_COMMAND  shell text that prints the review App's PEM private key on
#                                      stdout. The run runs it once, on the driver, in the
#                                      operator's own environment (write_github_apps --key-dir),
#                                      so it may read the operator's HOME, their own gcloud or
#                                      kubectl configuration and any variable of their shell. The
#                                      daemon never runs it: it reads the key from the run's own
#                                      0600 file, whose `cat` is the private_key_command the
#                                      block below carries. The input has no default and no
#                                      fallback: this repository is public (AGENTS.md), so a
#                                      value a live script needs is a required operator input the
#                                      script refuses to start without, never a literal, and no
#                                      name of the infrastructure a deployment keeps its key in
#                                      belongs here. What that command prints enters no variable,
#                                      no argv, no note and no message here: it passes from its
#                                      stdout to the run's own key file. The input itself may
#                                      hold a key even so — a one-line `printf` of a PEM is a
#                                      command, and runs — so it is in app_key_unsets, and no
#                                      process a proof starts with that list (the listener,
#                                      Dispatch, the daemon, the bridge) inherits it.
# LEGION_E2E_REVIEW_APP_SECRET is retired, and a run that still exports it is refused when the
# review role is read: that App's tokens no longer come from the broker.
# write_github_apps writes the `github_apps` block of legion.yaml from them, one credential field
# a role, which is what the daemon admits: the implement App a token_command that runs
# `agent-secrets <secret> … -- …`, the review App a private_key_command that reads the run's own key
# file with `cat`. The operator's command is never that field. It runs here instead, once, before
# the run writes anything, in the caller's own environment, and what it prints goes to a 0600 file
# of a directory the caller names and its cleanup removes unconditionally on every exit: --key-dir
# DIR, which write_github_apps resolves itself. The check below and the daemon cannot disagree about
# the key command, since both run the same `cat`, and a command that reads the operator's HOME or
# their own configuration is fine. Then check_github_apps proves each App from its token, whether
# its inputs came from a default or an operator: lib/app-logins.ts reads the token's bot login from
# GraphQL's viewer and refuses the run unless GitHub's GET /apps/<slug> answers the configured id
# and the write permission the role's work needs. No key that command prints enters this shell or
# an argv: it passes from the command's stdout to an owner-only file of a directory its caller
# names and removes at teardown.
# The other route, --proxy OWNER/REPO, writes the block for a run whose broker serves no review
# App, as in a Legion issue pod. claude-backend-tmux.sh takes it when no review App key command is
# given: both roles act as the implement App, the block names that App alone and sets
# one_app_for_both_roles, and its token_command prints a release whose token is the placeholder of
# a nested `agent-secrets GITHUB_WRITE` (GITHUB_READ for a read-only request) run narrowed to
# OWNER/REPO. Only the broker's airlock proxy replaces the placeholder with the App's token, so no
# process of the run holds a GitHub token or an App key. check_github_apps proves the App inside a
# proxy run of its own, as the caller's daemon must run inside one. The proxy route's caller runs
# `require_app_inputs implement` alone, since both roles act as that App.
# The third route, the minted-token route, is a run whose installation tokens a workflow minted
# beforehand, as CI does, which holds no App key and no broker identity. It is taken whenever
# LEGION_E2E_TOKEN_DIR is set, and reads three inputs in place of every other:
#   LEGION_E2E_TOKEN_DIR    the absolute path of the directory the tokens were minted into, one
#                           JSON file an installation, each an entry of the release appauth reads
#                           ({"installation_id":…,"token":"ghs_…","expires_at":"…"}):
#                           implement.json, review.json and read.json for the rig's own owner, and
#                           <login>.json for each other owner
#   LEGION_E2E_APP_ID       the numeric id of the one App those tokens are of, which both roles
#                           act as; it has no default
#   LEGION_E2E_TOKEN_OWNER  the login, in lower case, of the rig's own owner, whose three files
#                           the directory holds; it defaults to the login below
# require_app_inputs refuses the run, naming the variable and printing no value, while any
# exported variable is a key command (*_KEY_COMMAND) or names a private key (*PRIVATE_KEY*), or
# holds a private key's PEM, that PEM in base64 or the key's DER in base64, and while a per-role
# App id differs from LEGION_E2E_APP_ID or a broker profile's name is set. write_github_apps
# writes the implement App alone with one_app_for_both_roles, its token_command
# app_file_token_command's, which reads the directory at every call, so a later mint step's
# rewrite of a file reaches the next call. No
# function of the route runs agent-secrets, and --proxy is refused.
# Each caller that writes a legion.yaml includes $work/github-apps.yaml as it is
# (`$(<"$work/github-apps.yaml")` in its heredoc), never a copy or an edit, so the block the check
# proved is the block the daemon loads. app_key_unsets is the `env` argument list that keeps
# every App credential variable out of a process the run starts.
# It is built when require_app_inputs runs, so a variable a caller exports after that call is not
# in it.

github_apps_lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)

# When a credential command's stderr reaches the operator is decided by the stages its relay
# pipeline is made of (app_token_mint_command: `head -c`, `tr`, app_token_stderr_bound, then
# app_token_redact_key), because each of them can hold a line it has already
# read until its own buffer fills or its writer closes, with the tools a Debian devbox and this
# pod have. A command that prints a line and then waits, a progress
# line before a slow read of a deployment's own store, reaches nobody until it exits:
#   awk        mawk, which is awk on a Debian devbox and in this pod (mawk 1.3.4), reads a pipe a
#              block at a time unless it is given `-W interactive`, which has it read a line at a
#              time and write each line out as it goes. gawk and busybox awk read a pipe a line
#              at a time already, flag or no flag.
#   head, tr   each writes its stdout through stdio, which is fully buffered on a pipe, so it
#              holds the first line until 4 KiB have gone by or its input ends, unless it is run
#              under `stdbuf -o0`.
# The buffers are in series, so one stage left buffered holds the line by itself and both flags
# are wanted.
# Measure this in a script run by `bash`, never at a prompt of a shell whose `head` is a builtin
# (`type head` says which): a builtin writes straight out, so the pipeline looks prompt there
# while the one a stage proof runs, with /usr/bin/head in it, is not.
#
# Each flag is taken by a probe of the invocation rather than by a check of a tool's name or
# version, because each belongs to one implementation: POSIX reserves `-W` for an
# implementation's own options, so another awk may take `-W interactive`, refuse it, or take it
# with a warning, and `stdbuf` works by preloading a libc shim, so on a host whose libc it cannot
# preload into (musl) it runs the program, exits 0, says nothing and leaves it buffered as
# before, where the prefix is useless rather than wrong. A warning is the answer that must be
# refused: it would be a line of noise in the run's transcript once for each awk stage, in the
# channel the relay exists to keep readable.
# So app_token_flag_taken runs the flag exactly as the pipeline runs it and takes it only when that
# run exits 0 and writes nothing at all to stderr. Both probes run once, here where the lib is
# sourced, rather than per relay call, since neither answer can change within a run. A tool that
# refuses its flag leaves its array empty and is run bare, with nothing said about it: an awk that
# refuses `-W interactive` (gawk, busybox awk) reads a line at a time already, and a `head` or `tr`
# left buffered holds a line until the stage holding it fills its own buffer or the command exits.
# The refusal is locked by the row of github-apps.test.ts that reads the relay's own silence ("the
# relay writes nothing of its own"), which puts first on PATH a stand-in awk that warns on `-W` and
# otherwise runs the real one: on a host whose awk takes the flag silently, as this pod's mawk and a
# Debian devbox's do, a probe that wrongly accepted a warning would show up nowhere but as warning
# lines in the transcript, and that stand-in is what puts them in front of the row. The probes
# write nothing anywhere and read nothing of the caller's: their input is /dev/null, their output
# goes to /dev/null, and what they would have written to stderr is what they judge themselves by.
# app_token_flag_taken COMMAND... is that probe: it returns 0 when COMMAND, run as the relay
# pipeline runs it, exits 0 and writes nothing to stderr.
app_token_flag_taken() {
  local said
  said=$(LC_ALL=C "$@" </dev/null 2>&1 >/dev/null) && [ -z "$said" ]
}
app_token_awk_interactive=()
if app_token_flag_taken awk -W interactive '{ print }'; then
  app_token_awk_interactive=(-W interactive)
fi
app_token_unbuffered=()
if app_token_flag_taken stdbuf -o0 head -c 1; then
  app_token_unbuffered=(stdbuf -o0)
fi

# The defaults, which a run that sets no input takes: the App ids of the legion-implementer and
# legion-reviewer Apps, the name of the secrets broker github-app secret the implement App's
# tokens come from, which is agent tier, and the minted-token route's own owner, the account of
# this repository's live proofs. The review App has no default credential, since the only
# credential it takes is a key (see the header). A deployment with Apps of its own passes them
# through the inputs; no other deployment's ids or names belong here.
default_implement_app_id=5341240
default_implement_app_secret=LEGION_IMPLEMENT_APP
default_review_app_id=5341243
default_token_owner=cybermonklabs

# app_key_squeezed VALUE prints VALUE with every whitespace character, one surrounding quote of
# either kind and a leading UTF-8 byte-order mark taken out: the text the key guard below judges,
# so that an indented paste, a quoted one and one a text editor marked are read as the value they
# carry. It prints its argument and reads nothing else. Its argument may be a key itself, so it
# turns the shell's xtrace off for itself (`local -`).
app_key_squeezed() {
  local -
  set +x
  local value=${1//[[:space:]]/}
  value=${value#$'\xEF\xBB\xBF'}
  value=${value#[\"\']}
  value=${value%[\"\']}
  printf '%s' "${value#$'\xEF\xBB\xBF'}"
}

# require_app_inputs ROLE... reads each ROLE's inputs (implement, review) and fails naming an input
# that is set but malformed, never echoing its value (an operator who pastes a credential where its
# name or its command goes must not see it in the transcript). It sets <role>_app_id from
# LEGION_E2E_<ROLE>_APP_ID for each role, defaulting to the id above: 1 to 12 digits. For implement
# it sets implement_app_secret from LEGION_E2E_IMPLEMENT_APP_SECRET, defaulting to the name above:
# letters, digits and underscores, so it is safe in the token command's shell text and as a
# variable name. For review it sets review_app_key_command from LEGION_E2E_REVIEW_APP_KEY_COMMAND,
# which has no default, and refuses a value that is unset, empty, whitespace alone, or one of the
# common pastes of the key itself where its command goes: with the value's whitespace, its
# surrounding quotes and a leading byte-order mark taken out, one that starts with -----BEGIN (a
# PEM) and one that is base64 characters alone (the shape of the key GH_REVIEW_APP_PRIVATE_KEY_B64
# held, below, which `base64` wraps at 76 columns), and a value with three or more lines that are
# 40 or more base64 characters alone once a quoting `>` is off the front of each (a PEM body line
# is 64 and a `base64` line 76), each refused by its own message, which names the input and prints
# no part of the value. Every other value is taken, `awk '/-----BEGIN/,/-----END/' <file>` and a
# command carrying one long base64 word among them, since arbitrary shell text has no shape every
# legitimate command has and no positive test can stand. A paste these refusals do not catch is
# run: `sh` echoes back the lines it cannot run, and app_token_mint_command relays that
# stderr through app_token_redact_key, which masks a PEM's armour and the body lines of a key at
# its usual width, but not every shape a key can arrive in (that relay says which). It also
# refuses a run that still exports the retired LEGION_E2E_REVIEW_APP_SECRET, whose broker secret
# that App no longer has.
# When this call reads both roles under one App id, one App works both roles, as the daemon's
# github_apps.one_app_for_both_roles runs them: it sets github_apps_one_app, reads no review key
# command, since the review role has no key of its own, and refuses a run that sets
# LEGION_E2E_REVIEW_APP_KEY_COMMAND, even empty, naming it. It records the roles it read for
# write_github_apps, and sets
# app_key_unsets: `-u NAME` for the implement App's profile name and its read profile's, when that
# role is read (the review App has no broker secret), for the implement default's two, for
# LEGION_REVIEW_APP, the name of the broker secret that released the review App's tokens before
# its key replaced them, for GH_REVIEW_APP_PRIVATE_KEY_B64, the variable an older recipe's
# private_key_command read that key out of, for LEGION_E2E_REVIEW_APP_KEY_COMMAND, which this lib
# alone reads and whose value may be a key itself, and for every exported variable whose name
# holds PRIVATE_KEY, so a process the run starts inherits no App credential, the proof human's
# included.
# On the minted-token route, whenever LEGION_E2E_TOKEN_DIR is set, it reads that route's inputs
# instead (require_token_dir_inputs), and the route's token directory and owner are
# github_apps_token_dir and github_apps_token_owner, both empty after a call that took another route.
github_apps_read=()
github_apps_one_app=
github_apps_token_dir=
github_apps_token_owner=
app_key_unsets=()
require_app_inputs() {
  # The key command may be a key itself, so a run under `bash -x` traces none of this function
  # (`local -`), as lib/process-tree.sh's names_dir does for its environment read.
  local -
  set +x
  # The checks below use bracket ranges, which bash's =~ reads in the caller's locale: under a
  # UTF-8 locale [0-9] and [A-Za-z] admit fullwidth digits and accented letters. C keeps them ASCII.
  local LC_ALL=C
  local role upper id_var id_default id secret key_command key_squeezed key_line key_b64_lines name roles_read=()
  github_apps_token_dir=
  github_apps_token_owner=
  if [ -n "${LEGION_E2E_TOKEN_DIR+set}" ]; then
    require_token_dir_inputs "$@"
    return
  fi
  for role in "$@"; do
    case "$role" in implement | review) ;; *) fail "require_app_inputs: no App role '$role'" ;; esac
    upper=${role^^}
    id_var=LEGION_E2E_${upper}_APP_ID
    id_default=default_${role}_app_id
    # An input set to an empty value is a command that printed nothing, not a choice of the
    # default: it is refused, where an unset one takes the default.
    id=${!id_var-${!id_default}}
    # The bounds keep a pasted credential out of the message: a token is letters and digits too, so
    # only its length tells it from a secret's name, and a refusal prints neither.
    [[ "$id" =~ ^[1-9][0-9]*$ && ${#id} -le 12 ]] || fail "$id_var must be the $role App's numeric id (1 to 12 digits, no leading zero); its value is not printed"
    printf -v "${role}_app_id" %s "$id"
    roles_read+=("$role")
  done
  # One id for both roles is one App working both roles, the daemon's
  # github_apps.one_app_for_both_roles: the review role is the implement App and has no key of its
  # own, so a review App key command is refused rather than read by nothing.
  github_apps_one_app=
  if [[ " ${roles_read[*]} " == *" implement "* && " ${roles_read[*]} " == *" review "* && "$implement_app_id" == "$review_app_id" ]]; then
    [ -z "${LEGION_E2E_REVIEW_APP_KEY_COMMAND+set}" ] ||
      fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND is set, but LEGION_E2E_IMPLEMENT_APP_ID and LEGION_E2E_REVIEW_APP_ID are both $implement_app_id: one App works both roles and takes no review App key, so unset it; its value is not printed"
    github_apps_one_app=1
  fi
  for role in "${roles_read[@]}"; do
    if [ "$role" = review ]; then
      # The review App's credential is its key, which the operator's command prints: a required
      # input with no default, since this repository is public (AGENTS.md). Only the command's text
      # passes through this shell, and a refusal prints neither it nor the retired variable.
      [ -z "${LEGION_E2E_REVIEW_APP_SECRET+set}" ] ||
        fail "LEGION_E2E_REVIEW_APP_SECRET is retired: the review App's credential is its key, not a secrets broker release. Unset it and set LEGION_E2E_REVIEW_APP_KEY_COMMAND to a command that prints the App's PEM private key; neither value is printed"
      [ -z "$github_apps_one_app" ] || continue
      key_command=${LEGION_E2E_REVIEW_APP_KEY_COMMAND-}
      [[ "$key_command" =~ [^[:space:]] ]] ||
        fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND must be set to shell text that prints the review App's PEM private key on stdout; its value is not printed"
      # The input is arbitrary shell text — a `cat` of a file, an `awk` between two markers, a
      # deployment's own secret-store client — so no shape every legitimate command has exists and
      # no positive test can stand. The guard therefore refuses the common pastes of the key
      # itself where its command goes and takes every other value: one that is a PEM, one that is
      # base64 of a PEM, and one with three or more lines that are 40 or more base64 characters
      # alone. Each test reads its text with the whitespace, the surrounding quotes and a leading
      # byte-order mark taken out, and the line test one leading `>` as well, so an indented paste,
      # a quoted one, one a mail client quoted line by line, one behind a mark an editor left and
      # a key wrapped at the 76 columns base64 prints by default are the same value here. The `>`
      # earns its own strip: `sh` reads a line that starts with one as a redirection and creates
      # an empty file named after the line in the working directory, so a quoted paste is turned
      # back here rather than written to disk under names no relay can mask. One `>` is taken off,
      # not every one: a paste quoted twice (`>> ` before each line) still starts each line with a
      # `>` here, is taken, and writes its lines to disk the same way.
      # A command that names a PEM marker is still a command (`awk '/-----BEGIN/,/-----END/'
      # <file>`), and so is one carrying a long base64 word: a PEM body line is 64 base64
      # characters and a base64 line 76, and no realistic command has three such lines. A paste
      # none of these catches is run, and `sh` echoes back the lines of it that it cannot run:
      # that stderr reaches the run's transcript through app_token_redact_key, which masks a PEM's
      # armour and the body lines of a key at its usual width, but not a line of 16 characters or
      # fewer. No refusal prints any part of the value.
      key_squeezed=$(app_key_squeezed "$key_command")
      [[ "$key_squeezed" != -----BEGIN* ]] ||
        fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND must name a command that prints the review App's private key, not the key itself; its value is not printed"
      [[ ! "$key_squeezed" =~ ^[A-Za-z0-9+/=]{200,}$ ]] ||
        fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND is base64 characters and whitespace alone, which is a key pasted where its command goes (the GH_REVIEW_APP_PRIVATE_KEY_B64 form an older recipe used, in one word or wrapped), not a command that prints a key; its value is not printed"
      key_b64_lines=0
      while IFS= read -r key_line; do
        key_line=$(app_key_squeezed "$key_line")
        key_line=${key_line#>}
        [[ "$key_line" =~ ^[A-Za-z0-9+/=]{40,}$ ]] || continue
        key_b64_lines=$((key_b64_lines + 1))
        [ "$key_b64_lines" -lt 3 ] || break
      done <<<"$key_command"
      [ "$key_b64_lines" -lt 3 ] ||
        fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND has three or more lines that are 40 or more base64 characters alone, which is a key pasted where its command goes (a PEM body line is 64 such characters, a wrapped base64 line 76), not a command that prints a key; its value is not printed"
      review_app_key_command=$key_command
    else
      # The implement App is the one role whose credential is a broker secret's name, and the role
      # says so: the review App's credential is its key, whatever this deployment's shell exports.
      secret=${LEGION_E2E_IMPLEMENT_APP_SECRET-$default_implement_app_secret}
      [[ "$secret" =~ ^[A-Za-z_][A-Za-z0-9_]*$ && ${#secret} -le 64 ]] || fail "LEGION_E2E_IMPLEMENT_APP_SECRET must be the name of the secrets broker's profile of the implement App's github-app secret (letters, digits and underscores, at most 64), not a credential; its value is not printed"
      implement_app_secret=$secret
    fi
  done
  github_apps_read=("${roles_read[@]}")
  app_key_unsets=()
  # The implement App's profile names are the only names in the list below that depend on the
  # role that was read, since its releases are the only credential of a run that comes from the
  # broker: the names after them are stripped whatever roles this call read, and no variable of
  # the caller's shell is read for any of them.
  if [[ " ${roles_read[*]} " == *" implement "* ]]; then
    app_key_unsets+=(-u "$implement_app_secret" -u "${implement_app_secret}_READ")
  fi
  app_key_unsets_add_shared
}

# app_key_unsets_add_shared adds to app_key_unsets what every route strips. The implement
# default's two profiles; LEGION_REVIEW_APP, the broker secret that released the review App's
# tokens before its key replaced them; GH_REVIEW_APP_PRIVATE_KEY_B64, the variable an older
# recipe's private_key_command read that key out of; and the review role's own key command. A
# stale export of any of the first four must not reach a process the run starts, and neither must
# the fifth: the refusals above turn back the common pastes of a key, but a value that holds one
# and still runs — a one-line `printf` of a PEM — is taken, so that input may be a key itself, and
# this lib is the only thing that reads it. Then every exported variable whose name holds
# PRIVATE_KEY.
app_key_unsets_add_shared() {
  local name
  for name in "$default_implement_app_secret" "${default_implement_app_secret}_READ" LEGION_REVIEW_APP \
    GH_REVIEW_APP_PRIVATE_KEY_B64 LEGION_E2E_REVIEW_APP_KEY_COMMAND; do
    app_key_unsets+=(-u "$name")
  done
  while IFS= read -r name; do
    [[ "$name" != *PRIVATE_KEY* ]] || app_key_unsets+=(-u "$name")
  done < <(compgen -e)
}

# require_token_dir_inputs ROLE... is require_app_inputs on the minted-token route (the header),
# which require_app_inputs calls under its own `set +x` and C locale. It refuses, before it reads
# anything else and printing no value, a run whose environment holds an App key in any form this
# route can see: an exported variable whose name ends in _KEY_COMMAND, set even empty, or holds
# PRIVATE_KEY, and one whose value, read as app_key_squeezed reads a pasted key (whitespace, both
# surrounding quotes and a byte-order mark taken out), holds a private key's PEM armour anywhere
# (after openssl's Bag Attributes lines too), is a private key's DER in base64 (MII, a length,
# then the version integer, 0, as PKCS#1 and PKCS#8 both start, and 600 or more base64 characters
# in all, a key of 1024 bits or more), or is base64 that decodes to text holding a private key's
# armour (the GH_REVIEW_APP_PRIVATE_KEY_B64 form). A public key or a certificate, PEM or base64,
# is taken. A key in another shape, a raw one split across variables among them, is not seen. It
# then reads LEGION_E2E_TOKEN_DIR, which must name an existing directory by an absolute path of
# letters, digits and `_ . / -` alone, since the token command carries it in its shell text;
# LEGION_E2E_APP_ID, required, 1 to 12 digits, which it sets as every role's <role>_app_id, so
# both roles read are one App (github_apps_one_app); and LEGION_E2E_TOKEN_OWNER, defaulting to the
# login above, a lower-case login. A per-role LEGION_E2E_<ROLE>_APP_ID that is set must be that
# id, and LEGION_E2E_IMPLEMENT_APP_SECRET and the retired LEGION_E2E_REVIEW_APP_SECRET, broker
# profiles the route never asks, must be unset. It sets app_key_unsets as the other routes do,
# with no implement profile of its own.
require_token_dir_inputs() {
  local role id name entry value decoded roles_read=()
  local dir=$LEGION_E2E_TOKEN_DIR owner=${LEGION_E2E_TOKEN_OWNER-$default_token_owner}
  local why=" but LEGION_E2E_TOKEN_DIR runs the rig on the installation tokens minted into that directory, which takes no App key: unset it; its value is not printed"
  # `env -0` lists what this shell exports, each NAME=VALUE whole, newlines and all.
  while IFS= read -r -d '' entry; do
    name=${entry%%=*}
    case "$name" in
      *_KEY_COMMAND) fail "$name is set,$why" ;;
      *PRIVATE_KEY*) fail "$name names a private key,$why" ;;
    esac
    value=$(app_key_squeezed "${entry#*=}")
    case "$value" in
      *-----BEGIN*PRIVATEKEY-----*) fail "$name holds a PEM private key,$why" ;;
    esac
    [[ "$value" =~ ^[A-Za-z0-9+/=]{200,}$ ]] || continue
    [[ ! "$value" =~ ^MII[A-Za-z0-9+/]{3}IBA[A-Za-z0-9+/=]{594,}$ ]] ||
      fail "$name holds a base64 private key (its DER in base64),$why"
    decoded=$(printf '%s' "$value" | base64 -d 2>/dev/null | LC_ALL=C tr -d '\000') || true
    [[ "$decoded" != *"PRIVATE KEY-----"* ]] || fail "$name holds a base64 private key (a PEM in base64),$why"
  done < <(env -0)
  [[ "$dir" == /* && "$dir" =~ ^[A-Za-z0-9_./-]+$ && -d "$dir" ]] ||
    fail "LEGION_E2E_TOKEN_DIR must be the absolute path of the directory the App's tokens were minted into, of letters, digits and _ . / - alone, which the token command carries in its shell text; its value is not printed"
  id=${LEGION_E2E_APP_ID-}
  [[ "$id" =~ ^[1-9][0-9]*$ && ${#id} -le 12 ]] ||
    fail "LEGION_E2E_APP_ID must be the numeric id of the App whose tokens LEGION_E2E_TOKEN_DIR holds (1 to 12 digits, no leading zero), which both roles act as; its value is not printed"
  app_token_route_id LEGION_E2E_IMPLEMENT_APP_ID "${LEGION_E2E_IMPLEMENT_APP_ID+set}" "${LEGION_E2E_IMPLEMENT_APP_ID-}" "$id"
  app_token_route_id LEGION_E2E_REVIEW_APP_ID "${LEGION_E2E_REVIEW_APP_ID+set}" "${LEGION_E2E_REVIEW_APP_ID-}" "$id"
  for name in LEGION_E2E_IMPLEMENT_APP_SECRET LEGION_E2E_REVIEW_APP_SECRET; do
    [ -z "${!name+set}" ] ||
      fail "$name names a secrets broker profile, but LEGION_E2E_TOKEN_DIR takes the App's tokens from that directory and asks the broker nothing: unset it; its value is not printed"
  done
  [[ "$owner" =~ ^[a-z0-9][a-z0-9_-]{0,38}$ ]] ||
    fail "LEGION_E2E_TOKEN_OWNER must be the GitHub login, in lower case, of the account whose implement.json, review.json and read.json LEGION_E2E_TOKEN_DIR holds; its value is not printed"
  for role in "$@"; do
    case "$role" in implement | review) ;; *) fail "require_app_inputs: no App role '$role'" ;; esac
    printf -v "${role}_app_id" %s "$id"
    roles_read+=("$role")
  done
  github_apps_one_app=
  [[ " ${roles_read[*]} " != *" implement "* || " ${roles_read[*]} " != *" review "* ]] || github_apps_one_app=1
  github_apps_read=("${roles_read[@]}")
  github_apps_token_dir=$dir
  github_apps_token_owner=$owner
  app_key_unsets=()
  app_key_unsets_add_shared
}

# app_token_route_id NAME SET VALUE ID fails unless the per-role id input NAME, whose value is VALUE
# where SET is not empty, is unset or ID, the minted-token route's one App id. A malformed value is
# refused without being printed.
app_token_route_id() {
  [ -n "$2" ] || return 0
  [[ "$3" =~ ^[0-9]{1,12}$ ]] ||
    fail "$1 must be the App's numeric id (1 to 12 digits); its value is not printed"
  [ "$3" = "$4" ] ||
    fail "$1 is $3, but LEGION_E2E_TOKEN_DIR runs one App, $4, the one LEGION_E2E_APP_ID names: unset $1 or set it to that id"
}

# app_token_command NAME prints the token command that prints the release of the secrets broker's
# profile NAME, or of its read profile NAME_READ, each a profile of the implement App's github-app
# secret whose value is installations (docs/deployment.md declares both): `agent-secrets` puts the
# release in one child's environment under the profile's name, and printenv prints it to stdout,
# the daemon's pipe. It names --ttl 12h, as the deployment example does for its human-tier App: a
# deployment may hold a role's github-app secret at human tier, a human-tier request naming no
# lifetime gets 15 minutes, and the daemon renews a lease about 40 minutes after it mints one, so
# without the flag every renewal of such a run would wait for a person again. With it the approver
# reads the twelve hours on the card and decides them for one profile and target: the broker
# reuses a grant only for the same profile and target, so such a run needs one decision per profile
# and owner, up to 2N+1 every twelve hours for N owners (docs/deployment.md). The `${…}`
# expansions are the command's own, expanded by the sh the daemon runs it with:
# LEGION_GITHUB_READ_ONLY, when set, picks the read profile, and LEGION_GITHUB_OWNER, when set,
# narrows the profile to that owner's installation (--target). This command reads no
# LEGION_GITHUB_REPOSITORY, the repositories the daemon asks the token to name, so a release
# reaches every repository the installation holds. It depends on nothing but NAME.
app_token_command() {
  # shellcheck disable=SC2016 # the expansions are the token command's own, run by its sh
  printf 'P=%s${LEGION_GITHUB_READ_ONLY:+_READ}; agent-secrets "$P" --ttl 12h --reason=legion-live-proof-github-app-token ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"\n' "$1"
}

# The proxy route's two broker profiles (write_github_apps --proxy), each a proxy profile of the
# implement App: a write request gets the placeholder of GITHUB_WRITE, and a read-only request the
# placeholder of GITHUB_READ. agent-secrets puts a placeholder, never a token, in the variable of the
# profile's name, and points its command's HTTPS_PROXY and CA variables at the broker's airlock
# proxy, which puts the App's token in place of the placeholder on the --target's calls alone.
app_proxy_write_profile=GITHUB_WRITE
app_proxy_read_profile=GITHUB_READ
# github_apps_proxy is the OWNER/REPO the last write_github_apps --proxy narrowed its block to, and
# is empty after any other write_github_apps: while it is set, check_github_apps proves the App
# inside a proxy run of its own.
github_apps_proxy=

# app_proxy_reason OWNER/REPO prints the reason every proxy run of the lib gives the broker: one
# sentence with no quote in it, since the token command carries it single-quoted.
app_proxy_reason() {
  printf 'a Legion live proof (scripts/e2e) acts as its implement App on %s through the airlock proxy' "$1"
}

# app_proxy_token_command OWNER/REPO prints the proxy route's token command. For the account OWNER
# (LEGION_GITHUB_OWNER naming it, in any case, or empty for every installation) it runs a nested
# agent-secrets run of the write profile, or of the read profile where LEGION_GITHUB_READ_ONLY is
# set, narrowed to OWNER/REPO, and prints the release
# {"installations":{"OWNER":{"installation_id":1,"token":<that run's placeholder>,"expires_at":…}}};
# for any other account it prints {"installations":{}}, no installation, and asks the broker
# nothing. The daemon reads a release (internal/appauth, parseRelease) for an installation id that
# is a positive number, a token that is not empty, whatever its form, and an expires_at after now.
# In token mode the id only counts rate use and finds a stale lease, so a fixed 1 serves, and the
# App's JWT route to the real one answers 401 through the proxy. The nested grant lasts an hour and
# the release says it ends in 50 minutes, so the daemon, which renews a lease once fewer than 20
# minutes remain on it, renews it 30 minutes in, while its grant still holds. A placeholder of a run
# nested inside the daemon's own proxy run works through that outer run's proxy, also once the
# nested run has ended, so the daemon runs inside one (the caller's start of it). jq prints the
# release and reads the placeholder from its own environment, so the placeholder is in no argv, and
# a run that set none fails naming the profile rather than print a release with no token. The
# owner and the repository are a GitHub login and a repository name (write_github_apps --proxy
# holds them to that), so each is one single-quoted word of the command.
app_proxy_token_command() {
  local owner=${1%%/*}
  # shellcheck disable=SC2016 # the expansions are the token command's own, run by its sh
  printf 'owner=$(printf %%s "$LEGION_GITHUB_OWNER" | tr "[:upper:]" "[:lower:]"); case $owner in "" | %s) ;; *) echo '\''{"installations":{}}'\''; exit 0 ;; esac; P=%s; [ -z "$LEGION_GITHUB_READ_ONLY" ] || P=%s; exec agent-secrets "$P" --target '\''%s'\'' --ttl 1h --reason '\''%s'\'' -- jq -cn --arg owner '\''%s'\'' --arg p "$P" '\''{installations: {($owner): {installation_id: 1, token: ($ENV[$p] // error("agent-secrets set no " + $p)), expires_at: (now + 3000 | floor | todate)}}}'\''\n' \
    "${owner,,}" "$app_proxy_write_profile" "$app_proxy_read_profile" "$1" "$(app_proxy_reason "$1")" "$owner"
}

# app_file_token_command DIR OWNER prints the minted-token route's token command (the header) for
# the token directory DIR and the rig's own owner OWNER. It prints, in the release form appauth
# reads ({"installations":{"<login>":<entry>,…}}), the entry of each file the call chooses:
#   a call naming OWNER (LEGION_GITHUB_OWNER, in any case) gets read.json where
#   LEGION_GITHUB_READ_ONLY is set, else review.json where LEGION_GITHUB_ROLE is a role of the
#   planning, design, review, testing and controller set, and implement.json where it is a role of
#   the implementation and merger set or empty;
#   a call naming another login gets <login>.json;
#   a call naming no owner (InstalledOwners and AppLogin, which the daemon and check_github_apps
#   ask) gets one release of every owner: OWNER's entry from read.json where read-only and from
#   implement.json otherwise, which it requires, then the entry of each <login>.json DIR holds.
# The two sets are the daemon's own (internal/appauth's AppRoleFor gives the first the review App
# and the second the implement App), and the two names the daemon tells a role of the deployment
# or of a plan by (LeaseRoleFor), architect and implementer, are in them. A role of neither is
# refused with no token, since no permission set is known for it, and so is a call whose chosen
# file is missing or holds white space alone: one naming a login DIR holds no file for, or a login
# no file can be named for (implement, review or read, or one holding a character a login lacks),
# included, which the daemon reads as an owner the App is not installed on once its release of
# every owner has not named it. Each call reads its files afresh, so a mint step's rewrite reaches
# the next call. What it writes to stderr names a role, an owner or a file, never a token. It runs
# in any POSIX sh, busybox's included, with cat and tr. DIR and OWNER are one single-quoted word
# each: require_token_dir_inputs holds DIR to letters, digits and `_ . / -` and OWNER to a
# lower-case login.
app_file_token_command() {
  printf "d='%s'; own='%s'\n%s\n" "$1" "$2" "$app_file_token_body"
}
# shellcheck disable=SC2016 # the expansions are the token command's own, run by its sh
app_file_token_body='export LC_ALL=C
owner=$(printf %s "$LEGION_GITHUB_OWNER" | tr "[:upper:]" "[:lower:]")
case $LEGION_GITHUB_ROLE in
  "" | implementer | merger) file=implement ;;
  architect | planner | tester | reviewer | controller | sub-owner | acceptance) file=review ;;
  *) printf "the token command knows no role %s, so it gives no token\n" "$LEGION_GITHUB_ROLE" >&2; exit 1 ;;
esac
[ -z "$LEGION_GITHUB_READ_ONLY" ] || file=read
entry() {
  if [ -f "$1" ]; then e=$(cat -- "$1") || e=; else e=; fi
  [ -n "$(printf %s "$e" | tr -d "[:space:]")" ] || { printf "%s is missing or empty, so the token command gives no token\n" "$1" >&2; exit 1; }
}
case $owner in
  "")
    [ "$file" = read ] || file=implement
    entry "$d/$file.json"; out="\"$own\":$e"
    for f in "$d"/*.json; do
      n=${f##*/}; n=${n%.json}
      case $n in implement | review | read | "$own" | *[!a-z0-9_-]*) continue ;; esac
      entry "$f"; out="$out,\"$n\":$e"
    done ;;
  "$own") entry "$d/$file.json"; out="\"$own\":$e" ;;
  implement | review | read | *[!a-z0-9_-]*) printf "the token command has no file for the owner %s, so it gives no token\n" "$owner" >&2; exit 1 ;;
  *) entry "$d/$owner.json"; out="\"$owner\":$e" ;;
esac
printf "{\"installations\":{%s}}\n" "$out"'

# app_token_dir_ok DIR fails unless DIR is a path of letters, digits and `_ . / -` alone, since the
# path is quoted in the private_key_command field write_github_apps --key-dir writes.
app_token_dir_ok() {
  local LC_ALL=C
  [[ "$2" =~ ^[A-Za-z0-9_./-]+$ ]] ||
    fail "$1: the credential directory '$2' holds a character other than letters, digits and _ . / -, which the credential commands could not carry in their shell text"
}

# app_token_dir_made ROLE DIR makes DIR owner-only (0700). It returns 1 with
# app_token_mint_failed naming the directory when it cannot.
app_token_dir_made() {
  if ! (umask 077 && mkdir -p -- "$2" && chmod 0700 -- "$2"); then
    app_token_mint_failed="the $1 App's credential directory $2 could not be made owner-only"
    return 1
  fi
}

app_token_mint_failed=
# app_token_mint_reason STATUS explains a failing key command without printing any of its output.
app_token_mint_reason() {
  case "$1" in
    125) printf '%s' 'the key command printed nothing' ;;
    126) printf 'the key command printed more than %s bytes, which no private key is' "$app_token_release_limit" ;;
    123) printf 'the key command wrote more than %s bytes to stderr' "$app_token_release_limit" ;;
    *) printf 'the key command exited %s (124 is its 35-minute timeout); no key is printed' "$1" ;;
  esac
}
# app_token_redact_key relays the operator's key command's stderr. A value that was a key
# itself rather than a command reaches `sh` there, and `sh` echoes back the lines it cannot run,
# so this relay masks GitHub token forms (gh[opsur]_ or github_pat_ and at least 16 characters
# after it) and key material. What it masks is settled by the text of a line and not by the shape
# of the value that produced it. It also masks:
#   a PEM armour marker, -----BEGIN… or -----END…, whole or cut to its first word by the shell
#   that echoed the line;
#   a run of base64 characters too long for an ordinary message to carry: 20 or more of them when
#   the run holds an upper-case letter or a digit, as the base64 of a key does (a PEM body line is
#   64 of those characters, its last line fewer, and a `base64` line 76), and 40 or more
#   otherwise, which leaves a lower-case path in a message as it is. A `/` is a base64 character,
#   so a long path of letters, digits and slashes alone is masked too, and a path or an identifier
#   in the command's own error message can come back partly masked.
# Everything else of the line is passed on to preserve the command's diagnostic.
# What it does not mask is a run shorter than those bounds, and a key can end in one: a PEM's last
# body line is 4*ceil((DER length mod 48)/3) characters, so a key whose DER length leaves 12 bytes
# or fewer in its last group ends in a line of 16 characters or fewer, which this relay passes.
# Measured, the RSA-2048 keys GitHub issues end in 24 characters (PKCS#8) to 56 (PKCS#1), RSA-3072
# the same, RSA-4096 32 and 60, an EC P-256 key 36 (SEC1) or 56 (PKCS#8), and RSA-1024 PKCS#8 keys
# ended in 12 and in 16; a key of its own carries a DER length of its own, which moves each of
# these a few characters. A key re-wrapped below 20 columns, or broken up every 16 characters,
# passes line by line for the same reason. A fragment that short rebuilds no key, and the bound
# stays at 20 rather than dropping lower, where the mask would take the ordinary words of a message
# instead.
#
# The armour goes first, in one gsub: no other rule here can match a `-`, so no match of theirs
# overlaps one of its. What is left is walked by its runs of credential characters — one split for
# the runs, one for the text between them, which together are the line — and a run holding no `_`
# is one base64 run and is judged whole. A run holding a `_` is walked match by match for the token
# forms in it, which is quadratic in that run's length. The masked line is built whole and printed
# once, because `-W interactive` leaves mawk's output unbuffered as well as its input: a printf
# per piece of a line would be a write per piece, and a line of ordinary words is dozens of
# pieces. Building it is quadratic in the line's length too, since each piece copies what is
# already built: an ordinary line costs nothing, and a single line near the stream's 1 MiB bound
# costs up to minutes, as one megabyte-long run of `a_` does; the bound caps both. The lengths
# are counted rather than written as regex bounds: mawk, which is awk on a Debian devbox, matches
# a bracket range followed by {n,} as though the bound were a `+`.
app_token_redact_key() {
  LC_ALL=C awk "${app_token_awk_interactive[@]}" '
    function masked(run) {
      if (run ~ /^gh[opsur]_/) return length(run) >= 20 ? "[redacted]" : run
      if (run ~ /^github_pat_/) return length(run) >= 27 ? "[redacted]" : run
      if (length(run) >= 40 || (length(run) >= 20 && run ~ /[A-Z0-9]/)) return "[redacted key]"
      return run
    }
    function masked_run(piece,   out) {
      if (index(piece, "_") == 0) return masked(piece)
      out = ""
      while (match(piece, /gh[opsur]_[A-Za-z0-9]+|github_pat_[A-Za-z0-9_]+|[A-Za-z0-9+\/=]+/)) {
        out = out substr(piece, 1, RSTART - 1) masked(substr(piece, RSTART, RLENGTH))
        piece = substr(piece, RSTART + RLENGTH)
      }
      return out piece
    }
    { line = $0
      gsub(/-----(BEGIN|END)[ A-Za-z0-9]*-----|-----(BEGIN|END)[A-Za-z0-9-]*/, "[redacted key]", line)
      runs = split(line, run, /[^A-Za-z0-9+\/=_]+/)
      gaps = split(line, gap, /[A-Za-z0-9+\/=_]+/)
      n = runs > gaps ? runs : gaps
      text = ""
      if (line ~ /^[A-Za-z0-9+\/=_]/)
        for (i = 1; i <= n; i++) text = text gap[i] masked_run(run[i])
      else
        for (i = 1; i <= n; i++) text = text masked_run(run[i]) gap[i]
      print text; fflush() }'
}
# app_token_stderr_bound LIMIT MARKER passes on whole lines of its stdin while their bytes stay
# within LIMIT. Its input is cut at LIMIT+1 bytes by the caller, so the line that crosses LIMIT,
# which may end in a fragment of a token, is dropped, nothing after it is read, and MARKER is
# created to say the stream overflowed. Every line it passes is whole, so the relay after it sees
# each token, and each run of key material, whole.
app_token_stderr_bound() {
  LC_ALL=C awk "${app_token_awk_interactive[@]}" -v limit="$1" -v marker="$2" '
    { total += length($0) + 1
      if (total > limit) { printf "" > marker; exit }
      print; fflush() }'
}
# app_token_mint_command FILE COMMAND writes the review App's key to FILE atomically. COMMAND
# runs under `timeout` (35 minutes, killed 10 s after) with no stdin. Its stdout is cut at
# app_token_release_limit+1 bytes into a temporary file of FILE's own directory, which mv
# renames over FILE. Its stderr reaches the run's whole lines only, through `head -c`, the NUL
# replacement below, app_token_stderr_bound and app_token_redact_key, at most
# app_token_release_limit bytes. Each line reaches the run's stderr as it is written where
# every stage is prompt — the probes above took their flags, or the awk refused one and reads a
# line at a time anyway — and otherwise when the stage holding it fills its own buffer or the
# command exits. It returns COMMAND's non-zero status (124 when it timed out), 126 when it printed
# more than the limit, 123 when it wrote more than the limit to stderr, or 125 when it succeeded
# and printed nothing but white space. In those cases it leaves no temporary file and FILE as it
# was. What COMMAND prints passes from its stdout to the file and enters no shell variable or argv.
#
# The NUL replacement sits between the cut and the bound because mawk under `-W interactive`
# drops everything from a NUL byte to the end of its line and joins what is left to the next
# line: without it the bound counts fewer bytes than arrived and reads a line that is two lines
# joined, so a command whose stderr holds NULs writes far more than the limit with no overflow
# refusal — a megabyte of such lines counted as one short line, and the token written after
# them reached the run cut mid-word by `head -c` — and the bound's promise that every line it
# passes is whole is not kept. A credential command's stderr is not promised to be text, so
# those bytes are replaced rather than trusted to be absent, and the stage is unbuffered for the
# reason the cut before it is.
app_token_release_limit=1048576
app_token_mint_command() {
  # COMMAND may be a key itself, so a run under `bash -x` traces none of this function (`local -`).
  local -
  set +x
  local file=$1 command=$2 tmp overflow status=0
  tmp=$(umask 077 && mktemp "$(dirname -- "$file")/.mint.XXXXXXXX") || return 1
  overflow=$tmp.stderr-overflow
  (
    umask 077
    set -o pipefail
    {
      timeout --kill-after=10s 35m sh -c "$command" \
        2>&1 1>&3 3>&- </dev/null |
        "${app_token_unbuffered[@]}" head -c "$((app_token_release_limit + 1))" |
        LC_ALL=C "${app_token_unbuffered[@]}" tr '\000' '?' |
        app_token_stderr_bound "$app_token_release_limit" "$overflow" |
        app_token_redact_key >&2
    } 3>&1 | head -c "$((app_token_release_limit + 1))" >"$tmp"
  ) || status=$?
  if [ -e "$overflow" ]; then
    status=123
  elif { [ "$status" = 0 ] || [ "$status" = 141 ]; } && [ "$(wc -c <"$tmp")" -gt "$app_token_release_limit" ]; then
    status=126
  fi
  rm -f -- "$overflow"
  if [ "$status" != 0 ]; then
    rm -f -- "$tmp"
    return "$status"
  fi
  if ! LC_ALL=C grep -q '[^[:space:]]' -- "$tmp"; then
    rm -f -- "$tmp"
    return 125
  fi
  if ! mv -f -- "$tmp" "$file"; then
    rm -f -- "$tmp"
    return 1
  fi
}
# app_token_mint_key DIR writes the review App's private key, once, to DIR/review/key.pem (mode
# 0600, in a directory of mode 0700) by running the operator's LEGION_E2E_REVIEW_APP_KEY_COMMAND
# through app_token_mint_command, here on the driver in the caller's own environment, so the
# command may read the operator's HOME and their own gcloud or kubectl configuration. The daemon
# never runs it and reads this file instead. It returns 1 with app_token_mint_failed naming the App by its role
# and id, the file and what went wrong, and never a byte the command printed; the command's own
# stderr has already reached the run's stderr, through app_token_redact_key.
app_token_mint_key() {
  # It hands the key command, which may be a key itself, to app_token_mint_command, so a run under
  # `bash -x` traces none of this function (`local -`).
  local -
  set +x
  local dir=$1 file=$1/review/key.pem status=0
  app_token_mint_failed=
  app_token_dir_made review "$dir/review" || return 1
  app_token_mint_command "$file" "$review_app_key_command" || status=$?
  [ "$status" != 0 ] || return 0
  app_token_mint_failed="the review App (App $review_app_id, LEGION_E2E_REVIEW_APP_KEY_COMMAND) gave no private key for $file: $(app_token_mint_reason "$status")"
  return 1
}

# write_github_apps [--key-dir DIR | --proxy OWNER/REPO] ROLE... writes $work/github-apps.yaml,
# the `github_apps` block of legion.yaml. It fails before opening the file if the last
# require_app_inputs did not read the inputs needed for a role. Each role carries its app_id and
# exactly one credential field, which is what the daemon admits
# (packages/daemon/internal/config/stage3.go, readGitHubApp).
# Without --proxy, the implement App's token_command uses app_token_command. A call that writes
# the review role must pass --key-dir DIR, which runs LEGION_E2E_REVIEW_APP_KEY_COMMAND once, on
# the driver in the caller's own environment, into DIR/review/key.pem (mode 0600, in a directory
# of mode 0700, through app_token_mint_key). The daemon's private_key_command is
# `cat -- 'DIR/review/key.pem'` in any POSIX sh (busybox's included), not the operator's command.
# The caller's cleanup must remove DIR unconditionally on every exit, so DIR cannot be in the
# evidence directory or a workspace a failing run keeps for debugging, as for
# lib/install-key-file-model-route.sh's --key-dir.
# With --proxy OWNER/REPO there is no key file, so --key-dir is refused. Every ROLE acts as the
# implement App, whose inputs the last require_app_inputs must have read. That App's token_command
# is app_proxy_token_command's, which prints a nested agent-secrets run's placeholder narrowed to
# OWNER/REPO.
# OWNER must be a GitHub login and REPO a repository's name, since the command carries both in
# its shell text. This route sets github_apps_proxy to OWNER/REPO.
# A call that writes both roles as one App, on the proxy route or after a require_app_inputs that
# read one id for both (github_apps_one_app), writes the implement App alone and sets
# one_app_for_both_roles: true, the daemon's setting that gives the review role that App
# (stage3.go, readGitHubApps), and resolves no review key.
# On the minted-token route (github_apps_token_dir, set by require_app_inputs) the implement App's
# token_command is app_file_token_command's over that directory and owner, --key-dir is taken and
# resolves nothing, --proxy is refused, and a call must write the implement role, whose one App
# the review role is too.
# The block names commands, never a token and never a key.
# github_apps_client_preamble, when the caller sets it, is shell text each token_command runs before
# its agent-secrets: a caller whose daemon trades at a fake broker (lib/dispatch-broker.sh's
# dispatch_broker_client_preamble) gives that agent-secrets the caller's own broker back with it.
write_github_apps() {
  local LC_ALL=C
  local role id_var key_dir='' proxy='' one_app='' field command block="github_apps:"$'\n'
  while [ "${1-}" = --key-dir ] || [ "${1-}" = --proxy ]; do
    if [ "$1" = --proxy ]; then
      [ "$#" -ge 2 ] || fail "write_github_apps: --proxy names no repository"
      [[ "$2" =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}$ ]] ||
        fail "write_github_apps: --proxy $2 is no owner/repository of GitHub's: a login, a slash and a repository's name"
      proxy=$2
      shift 2
      continue
    fi
    [ -z "$key_dir" ] || fail "write_github_apps: pass --key-dir only once"
    [ "$#" -ge 2 ] || fail "write_github_apps: $1 names no directory"
    key_dir=$2
    app_token_dir_ok write_github_apps "$key_dir"
    shift 2
  done
  [ -z "$proxy" ] || [ -z "$key_dir" ] ||
    fail "write_github_apps: --proxy takes the route with no key file, so it does not take --key-dir"
  if [ -n "$github_apps_token_dir" ]; then
    [ -z "$proxy" ] ||
      fail "write_github_apps: --proxy runs agent-secrets, and LEGION_E2E_TOKEN_DIR takes the App's tokens from that directory: give no --proxy"
    [[ " $* " == *" implement "* ]] ||
      fail "write_github_apps: LEGION_E2E_TOKEN_DIR runs one App, which the implement role names: write the implement role too"
  fi
  for role in "$@"; do
    if [ -n "$proxy" ]; then
      case "$role" in implement | review) ;; *) fail "write_github_apps: no App role '$role'" ;; esac
      # Every role is the implement App here, so that role's inputs are the ones read.
      role=implement
    fi
    [[ " ${github_apps_read[*]} " == *" $role "* ]] ||
      fail "write_github_apps: the $role App's inputs are unread: require_app_inputs $role has not run"
  done
  if { [ -n "$proxy" ] || [ -n "$github_apps_one_app" ]; } && [[ " $* " == *" implement "* && " $* " == *" review "* ]]; then
    one_app=1
  fi
  if [ -z "$proxy" ] && [ -z "$one_app" ] && [[ " $* " == *" review "* ]]; then
    [ -n "$key_dir" ] ||
      fail "write_github_apps: the review App's key must be resolved into a directory the caller's cleanup removes unconditionally, on every exit: pass --key-dir DIR, which runs LEGION_E2E_REVIEW_APP_KEY_COMMAND once, here, in the caller's own environment. The daemon never runs the operator's command: the private_key_command written here is a cat of that file"
    # The key is resolved before a line of the block is written, so a key command that fails leaves
    # no block behind either.
    app_token_mint_key "$key_dir" || fail "$app_token_mint_failed"
  fi
  for role in "$@"; do
    [ -z "$one_app" ] || [ "$role" != review ] || continue
    id_var=${role}_app_id
    if [ -n "$proxy" ]; then
      # Every role is the implement App, by its id.
      id_var=implement_app_id
      field=token_command
      command=$(app_proxy_token_command "$proxy")
    elif [ "$role" = review ]; then
      field=private_key_command
      # The single quotes hold the path to one word: app_token_dir_ok admits no quote in DIR.
      command=$(printf "cat -- '%s/review/key.pem'" "$key_dir")
    elif [ -n "$github_apps_token_dir" ]; then
      field=token_command
      command=$(app_file_token_command "$github_apps_token_dir" "$github_apps_token_owner")
    else
      field=token_command
      command=$(app_token_command "$implement_app_secret")
    fi
    [ "$field" != token_command ] || command=${github_apps_client_preamble:-}$command
    # jq quotes the command as a JSON string, which YAML reads as a double-quoted scalar.
    block+=$(printf '  %s:\n    app_id: "%s"\n    %s: %s' "$role" "${!id_var}" "$field" \
      "$(printf '%s' "$command" | jq -Rs .)")$'\n'
  done
  [ -z "$one_app" ] || block+="  one_app_for_both_roles: true"$'\n'
  printf '%s' "$block" >"$work/github-apps.yaml"
  github_apps_proxy=$proxy
}

# app_key_left DIR returns 1 when DIR is still there, and 0 when it is gone. It
# removes nothing itself: DIR is the directory write_github_apps --key-dir resolved the review
# App's private key into, the only thing that writes it, and every proof calls this at the end of
# its teardown to say whether the removals that teardown makes took the directory. A private key
# never expires, so a run that leaves one behind leaves a usable credential on the driver,
# whatever else its teardown did, and fails itself for it. The failure is the proof's own line:
# `FAIL cleanup: …` on stderr.
app_key_left() {
  [ -e "$1" ] || return 0
  printf "FAIL cleanup: the review App's private key remains in %s\n" "$1" >&2
  return 1
}

# check_github_apps ROLE... proves each ROLE's App of $work/github-apps.yaml against GitHub and sets
# github_app_logins to lib/app-logins.ts's answer, {"<role>":"<slug>[bot]",…}: each App's
# credential command is run as the daemon runs it, and for the review App that is the very `cat`
# of the run's own key file the daemon will run, so no environment of the operator's stands
# between what this check proves and what the daemon loads; GraphQL's viewer under an
# installation's token names the bot, and GET /apps/<slug> must answer the App's id and the write
# permission the role's work needs: contents for implement and pull_requests for review.
# Under the proxy route (github_apps_proxy,
# set by write_github_apps --proxy) lib/app-logins.ts runs inside an `agent-secrets` run of the
# write profile narrowed to that repository, as the caller's daemon runs inside one: the
# placeholder each token_command's nested run prints works only through such a run's proxy, which
# Bun's fetch reaches by the run's HTTPS_PROXY and trust variables (measured in a Legion pod: 200).
# A command that fails, a release GitHub refuses, an answer naming another id or lacking the
# permission, or a GitHub that never answers fails the check, naming the App by its role and id and
# never a token. One of those failures has its fix in an input rather than on GitHub: the secrets
# broker refusing the implement App's github-app secret outright, UNKNOWN_SECRET (`no agent secret
# has this name`), which says this deployment's broker holds no credential under the name that
# role's input gave. app-logins.ts reads that refusal out of the run it already makes, asking the
# broker nothing of its own (a probe of a human-tier secret raises a person's approval card), and
# writes the role and the LEGION_E2E_IMPLEMENT_APP_SECRET to set on its own stderr, above the
# refusal below.
github_app_logins=
check_github_apps() {
  local roles
  local -a proxied=()
  roles=$(IFS=, && printf %s "$*")
  [ -z "$github_apps_proxy" ] ||
    proxied=(agent-secrets "$app_proxy_write_profile" --target "$github_apps_proxy" --ttl 1h
      --reason "$(app_proxy_reason "$github_apps_proxy")" --)
  github_app_logins=$("${proxied[@]}" bun "$github_apps_lib/app-logins.ts" --roles "$roles" "$work/github-apps.yaml") ||
    fail "lib/app-logins.ts could not prove the Legion role Apps against GitHub from their tokens (its reason is above)"
  note "GET /apps/<slug> answers each App's configured id under its own token: $(jq -c . <<<"$github_app_logins")"
}
