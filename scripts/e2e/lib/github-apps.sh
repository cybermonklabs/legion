# shellcheck shell=bash disable=SC2034,SC2154 # require_app_inputs sets <role>_app_* by name; the caller sets work
# Legion's two role Apps as a live proof takes them: their ids from the defaults below or a
# deployment's own inputs, each App's credential from the operator — a key command for either
# role, or, for the implement App alone, the name of a broker profile — and either App proved
# against GitHub before the run writes anything there.
#
# Sourced, never run. The caller defines fail (which exits) and note, and sets work, the run's
# scratch directory. The gated Go proofs (packages/daemon/internal/api/real_github_test.go) are
# callers too: liveProofImplementApp defines fail and reads require_app_inputs's results and
# app_token_command from stdout, so neither of those two writes anything else to stdout, and
# proveLiveProofApps defines fail and note, writes $work/github-apps.yaml itself from the block the
# proofs act with, and runs check_github_apps on it. require_app_inputs reads each role from its
# own inputs:
#   LEGION_E2E_<ROLE>_APP_ID           the App's numeric id (ROLE is IMPLEMENT or REVIEW), which
#                                      defaults to the id below
#   LEGION_E2E_<ROLE>_APP_KEY_COMMAND  shell text that prints that App's PEM private key on
#                                      stdout. The run runs it once, on the driver, in the
#                                      operator's own environment (write_github_apps --key-dir,
#                                      or mint_app_tokens where the caller passes --token-dir),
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
#                                      command, and runs — so both names are in app_key_unsets,
#                                      and no process a proof starts with that list (the
#                                      listener, Dispatch, the daemon, the bridge) inherits one.
#                                      The review App takes this input and nothing else. The
#                                      implement App takes it or the broker profile below, and a
#                                      run that sets both is refused: the two name one App's
#                                      credential two ways.
#   LEGION_E2E_IMPLEMENT_APP_SECRET    the name of the secrets broker's profile of the implement
#                                      App's github-app secret, which `agent-secrets` turns into a
#                                      release of that App's installation tokens, never its key; the
#                                      broker's profiles file declares it and its read profile, the
#                                      same name with _READ after it (docs/deployment.md), each at
#                                      agent tier, and it defaults to the name below. It is the
#                                      implement App's credential only while
#                                      LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND is unset: a run that
#                                      gives that command mints every token of that App from its
#                                      key, the daemon's and the rig's own alike, and asks the
#                                      broker for nothing.
# LEGION_E2E_REVIEW_APP_SECRET is retired, and a run that still exports it is refused when the
# review role is read: that App's tokens no longer come from the broker.
# write_github_apps writes the `github_apps` block of legion.yaml from them, one credential field
# a role, which is what the daemon admits: a private_key_command that reads the run's own key file
# with `cat` for a role whose key command was given, and, for an implement App given a broker
# secret instead, a token_command that runs `agent-secrets <secret> … -- …` (or reads the release
# file the refresher below wrote, when its caller names that directory). The operator's key
# command is never that field. It runs here instead, once, before the run writes anything, in the
# caller's own environment, and what it prints goes to a 0600 file of a directory the caller names
# and its cleanup removes unconditionally on every exit: --key-dir DIR, which write_github_apps
# resolves itself, or --token-dir DIR, which mint_app_tokens wrote the key into beside the
# releases. So the check below and the daemon can no longer disagree about that command, since
# both run the same `cat`, and a command that reads the operator's HOME or
# their own configuration is fine. Then check_github_apps proves each App from its token, whether
# its inputs came from a default or an operator: lib/app-logins.ts reads the token's bot login from
# GraphQL's viewer and refuses the run unless GitHub's GET /apps/<slug> answers the configured id
# and the write permission the role's work needs. No token and no key that a command prints
# enters this shell or an argv: each passes from its command's stdout to an owner-only file of a
# directory its caller names and removes at teardown, and the commands the block carries read
# those files. A token reaches a file
# only where the daemon can run neither agent-secrets nor a key command (the sandbox proof's
# container under bridge), through the refresher (mint_app_tokens, start_app_token_refresher,
# writing to the devbox user's tmpfs); outside the proxy route, a key command's key reaches a file.
# A third flag, --proxy OWNER/REPO, writes the proxy route's block, for a run whose broker serves
# no review App, as in a Legion issue pod, and which a caller takes where no review App key command
# is given (claude-backend-tmux.sh): both roles act as the implement App, the block sets
# one_app_for_both_roles, and each role's token_command prints a release whose token is the
# placeholder of a nested `agent-secrets GITHUB_WRITE` (GITHUB_READ for a read-only request) run
# narrowed to OWNER/REPO, in whose place only the broker's airlock proxy puts the App's token, so no
# process of the run holds a GitHub token or an App key. check_github_apps then proves the App
# inside a proxy run of its own, as the caller's daemon must run inside one. The proxy route's
# caller runs `require_app_inputs implement` alone, since both roles act as that App.
# Each caller that writes a legion.yaml includes $work/github-apps.yaml as it is
# (`$(<"$work/github-apps.yaml")` in its heredoc), never a copy or an edit, so the block the check
# proved is the block the daemon loads; Stage 4a, which
# writes no legion.yaml and acts as the implement App alone, hands its Go harness the same
# implement_app_id, implement_app_secret and app_token_command the check read. app_key_unsets is
# the `env` argument list that keeps every App credential variable out of a process the run starts.
# It is built when require_app_inputs runs, so a variable a caller exports after that call is not
# in it.

github_apps_lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)

# When a credential command's stderr reaches the operator is decided by the stages its relay
# pipeline is made of (app_token_mint_command: `head -c`, `tr`, app_token_stderr_bound, then
# app_token_redact or app_token_redact_key), because each of them can hold a line it has already
# read until its own buffer fills or its writer closes. All but app_token_redact's `sed -u` do,
# with the tools a Debian devbox and this pod have — in key mode the last stage is awk too, so
# every stage holds the line — and so a command that prints a line and then waits, a progress
# line before a slow read of a deployment's own store, reaches nobody until it exits:
#   awk        mawk, which is awk on a Debian devbox and in this pod (mawk 1.3.4), reads a pipe a
#              block at a time unless it is given `-W interactive`, which has it read a line at a
#              time and write each line out as it goes. gawk and busybox awk read a pipe a line
#              at a time already, flag or no flag.
#   head, tr   each writes its stdout through stdio, which is fully buffered on a pipe, so it
#              holds the first line until 4 KiB have gone by or its input ends, unless it is run
#              under `stdbuf -o0`.
# app_token_redact's `sed -u` is prompt already, which is what its `-u` is for. The buffers are
# in series, so one stage left buffered holds the line by itself and both flags are wanted.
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
# refused: it would be a line of noise in the run's transcript once for each awk stage of every
# mint — one in release mode, two in key mode — the channel these relays exist to keep readable.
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
# legion-reviewer Apps, and the name of the secrets broker github-app secret the implement App's
# tokens come from, which is agent tier. The review App has no default credential, since the only
# credential it takes is a key (see the header). A deployment with Apps of its own passes them
# through the inputs; no other deployment's ids or names belong here.
default_implement_app_id=5341240
default_implement_app_secret=LEGION_IMPLEMENT_APP
default_review_app_id=5341243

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
# LEGION_E2E_<ROLE>_APP_ID for each role, defaulting to the id above: 1 to 12 digits.
#
# Each role's credential is its key command, LEGION_E2E_<ROLE>_APP_KEY_COMMAND, which it sets
# <role>_app_key_command from and which has no default. For review that input is required. For
# implement it is optional: left unset, that App keeps the broker profile below, and set, it is
# that App's one credential and LEGION_E2E_IMPLEMENT_APP_SECRET set beside it is refused, since
# the two name one App's credential two ways. A key command that is set and empty or whitespace
# alone is refused for either role rather than read as a choice of the broker: an input set to an
# empty value is a command that printed nothing.
# A key command is also refused when it is one of the common pastes of the key itself where its
# command goes: with the value's whitespace, its surrounding quotes and a leading byte-order mark
# taken out, one that starts with -----BEGIN (a PEM) and one that is base64 characters alone (the
# shape `base64` prints, wrapped at 76 columns), and a value with three or more lines that are
# 40 or more base64 characters alone once a quoting `>` is off the front of each (a PEM body line
# is 64 and a `base64` line 76), each refused by its own message, which names the input and prints
# no part of the value. Every other value is taken, `awk '/-----BEGIN/,/-----END/' <file>` and a
# command carrying one long base64 word among them, since arbitrary shell text has no shape every
# legitimate command has and no positive test can stand. A paste these refusals do not catch is
# run: `sh` echoes back the lines it cannot run, and app_token_mint_command's key mode relays that
# stderr through app_token_redact_key, which masks a PEM's armour and the body lines of a key at
# its usual width, but not every shape a key can arrive in (that relay says which).
#
# Without a key command the implement role sets implement_app_secret from
# LEGION_E2E_IMPLEMENT_APP_SECRET, defaulting to the name above: letters, digits and underscores,
# so it is safe in the token command's shell text and as a variable name; with one, that variable
# is empty, since no release of this run comes from the broker. The review role also refuses a run
# that still exports the retired LEGION_E2E_REVIEW_APP_SECRET, whose broker secret that App no
# longer has.
# When this call reads both roles, one App id for both is refused, since the daemon refuses two
# roles on one App at boot. It records the roles it read for write_github_apps, and sets
# app_key_unsets: `-u NAME` for the implement App's profile name and its read profile's, when that
# role is read and takes one (a role on a key command has none), for the implement default's two,
# for LEGION_REVIEW_APP, the name of the broker secret that released the review App's tokens
# before its key replaced them, for GH_REVIEW_APP_PRIVATE_KEY_B64, the variable an older recipe's
# private_key_command read that key out of, for both LEGION_E2E_<ROLE>_APP_KEY_COMMANDs, which
# this lib alone reads and whose values may be keys themselves, and for every exported variable
# whose name holds PRIVATE_KEY, so a process the run starts inherits no App credential, the proof
# human's included.
github_apps_read=()
app_key_unsets=()
# The credential each role was read with: a key command for either role, the broker secret for an
# implement App given no key command. The one that is empty is the one this run does not take.
implement_app_key_command=
review_app_key_command=
implement_app_secret=
require_app_inputs() {
  # The key command may be a key itself, so a run under `bash -x` traces none of this function
  # (`local -`), as lib/process-tree.sh's env_of turns the trace off for every reader of a secret.
  local -
  set +x
  # The checks below use bracket ranges, which bash's =~ reads in the caller's locale: under a
  # UTF-8 locale [0-9] and [A-Za-z] admit fullwidth digits and accented letters. C keeps them ASCII.
  local LC_ALL=C
  local role upper id_var id_default id key_var key_command key_squeezed key_line key_b64_lines secret name roles_read=()
  # Each call reads every role it names, so the credentials of the last call go first: a role
  # this one does not name has none here, as it has no entry in github_apps_read.
  implement_app_key_command=
  review_app_key_command=
  implement_app_secret=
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
    key_var=LEGION_E2E_${upper}_APP_KEY_COMMAND
    key_command=${!key_var-}
    if [ "$role" = implement ] && [ -z "${!key_var+set}" ]; then
      # The implement App with no key command of its own: its credential is the name of a broker
      # secret, which `agent-secrets` turns into releases of that App's installation tokens.
      secret=${LEGION_E2E_IMPLEMENT_APP_SECRET-$default_implement_app_secret}
      [[ "$secret" =~ ^[A-Za-z_][A-Za-z0-9_]*$ && ${#secret} -le 64 ]] || fail "LEGION_E2E_IMPLEMENT_APP_SECRET must be the name of the secrets broker's profile of the implement App's github-app secret (letters, digits and underscores, at most 64), not a credential; its value is not printed"
      implement_app_secret=$secret
    else
      # The role's credential is its key, which the operator's command prints: the review App's
      # one credential, and the implement App's when the operator gives that command. Only the
      # command's text passes through this shell, and a refusal prints neither it nor the value of
      # the input it names.
      if [ "$role" = review ]; then
        [ -z "${LEGION_E2E_REVIEW_APP_SECRET+set}" ] ||
          fail "LEGION_E2E_REVIEW_APP_SECRET is retired: the review App's credential is its key, not a secrets broker release. Unset it and set LEGION_E2E_REVIEW_APP_KEY_COMMAND to a command that prints the App's PEM private key; neither value is printed"
      else
        [ -z "${LEGION_E2E_IMPLEMENT_APP_SECRET+set}" ] ||
          fail "LEGION_E2E_IMPLEMENT_APP_SECRET and LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND name the implement App's credential two ways: its key command mints every token of that App, the daemon's and the rig's own, and asks the broker for nothing. Pass one; neither value is printed"
      fi
      [[ "$key_command" =~ [^[:space:]] ]] ||
        fail "$key_var must be set to shell text that prints the $role App's PEM private key on stdout; its value is not printed"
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
        fail "$key_var must name a command that prints the $role App's private key, not the key itself; its value is not printed"
      [[ ! "$key_squeezed" =~ ^[A-Za-z0-9+/=]{200,}$ ]] ||
        fail "$key_var is base64 characters and whitespace alone, which is a key pasted where its command goes (in one word, or wrapped at the 76 columns \`base64\` prints by default, the form GH_REVIEW_APP_PRIVATE_KEY_B64 held below), not a command that prints a key; its value is not printed"
      key_b64_lines=0
      while IFS= read -r key_line; do
        key_line=$(app_key_squeezed "$key_line")
        key_line=${key_line#>}
        [[ "$key_line" =~ ^[A-Za-z0-9+/=]{40,}$ ]] || continue
        key_b64_lines=$((key_b64_lines + 1))
        [ "$key_b64_lines" -lt 3 ] || break
      done <<<"$key_command"
      [ "$key_b64_lines" -lt 3 ] ||
        fail "$key_var has three or more lines that are 40 or more base64 characters alone, which is a key pasted where its command goes (a PEM body line is 64 such characters, a wrapped base64 line 76), not a command that prints a key; its value is not printed"
      printf -v "${role}_app_key_command" %s "$key_command"
    fi
    roles_read+=("$role")
  done
  if [[ " ${roles_read[*]} " == *" implement "* && " ${roles_read[*]} " == *" review "* ]]; then
    [ "$implement_app_id" != "$review_app_id" ] ||
      fail "LEGION_E2E_IMPLEMENT_APP_ID and LEGION_E2E_REVIEW_APP_ID are both $implement_app_id: the workflow needs two Apps"
  fi
  github_apps_read=("${roles_read[@]}")
  app_key_unsets=()
  # The implement App's profile names are the only names in the list below that depend on what
  # this call read, since its releases are the only credential of a run that comes from the
  # broker: the names after them are stripped whatever roles this call read, and no variable of
  # the caller's shell is read for any of them.
  if [ -n "$implement_app_secret" ]; then
    app_key_unsets+=(-u "$implement_app_secret" -u "${implement_app_secret}_READ")
  fi
  # The implement default's two profiles; LEGION_REVIEW_APP, the broker secret that released the
  # review App's tokens before its key replaced them; GH_REVIEW_APP_PRIVATE_KEY_B64, the variable
  # an older recipe's private_key_command read that key out of; and the two roles' own key
  # commands. A stale export of any of the first four must not reach a process the run starts,
  # and neither must a key command: the refusals above turn back the common pastes of a key, but
  # a value that holds one and still runs — a one-line `printf` of a PEM — is taken, so either
  # input may be a key itself, and this lib is the only thing that reads them.
  for name in "$default_implement_app_secret" "${default_implement_app_secret}_READ" LEGION_REVIEW_APP \
    GH_REVIEW_APP_PRIVATE_KEY_B64 LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND \
    LEGION_E2E_REVIEW_APP_KEY_COMMAND; do
    app_key_unsets+=(-u "$name")
  done
  while IFS= read -r name; do
    [[ "$name" != *PRIVATE_KEY* ]] || app_key_unsets+=(-u "$name")
  done < <(compgen -e)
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
# narrows the profile to that owner's
# installation (--target). A release reaches every repository the installation holds: the daemon
# asks for no narrowing by repository. It depends on nothing but NAME.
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

# app_token_dir_ok DIR fails unless DIR is a path of letters, digits and `_ . / -` alone, since the
# credential commands carry it in their shell text. It guards every directory a credential file of
# the run goes into: mint_app_tokens' releases and key alike, and write_github_apps' --token-dir
# and --key-dir.
app_token_dir_ok() {
  local LC_ALL=C
  [[ "$2" =~ ^[A-Za-z0-9_./-]+$ ]] ||
    fail "$1: the credential directory '$2' holds a character other than letters, digits and _ . / -, which the credential commands could not carry in their shell text"
}

# app_token_dir_made ROLE DIR makes DIR, where ROLE's credential files go, owner-only: mode 0700,
# and umask 077 for whatever is written under it. It returns 1 with app_token_mint_failed naming
# the directory when it cannot. Both minters below make their role's directory through this, so
# the releases and the key are given the same directory and the same refusal.
app_token_dir_made() {
  if ! (umask 077 && mkdir -p -- "$2" && chmod 0700 -- "$2"); then
    app_token_mint_failed="the $1 App's credential directory $2 could not be made owner-only"
    return 1
  fi
}

# The refresher, for a daemon that can run neither agent-secrets nor anything else of the devbox's
# (the Claude Code sandbox proof's container under bridge). It mints, here, each App's credential
# into DIR, one directory a role:
#   DIR/implement/_all.json           the release of every installation (no owner)
#   DIR/implement/<owner>.json        OWNER's installation alone
#   DIR/implement/<owner>.read.json   OWNER's installation, read-only
#   DIR/<role>/key.pem                that role's App private key, where its key command was
#                                     given, written once by mint_app_tokens
# owner lowercased, each file 0600 and each directory 0700, which is the layout the commands
# write_github_apps --token-dir DIR writes read. A release, and the key with it, passes from its
# command's `sh` child to a temporary file of the same directory, then mv renames it over the file,
# so a reader sees the whole old file or the whole new one, and a mint that fails or prints nothing
# leaves no temporary file and the last good file as it was. No token and no key passes through
# this shell.
#
# app_token_mint DIR mints every release file of the implement App once, for the owners
# app_token_owners lists, and returns 1 at the first failure with app_token_mint_failed naming that
# App by its role and id, its github-app secret, the file and agent-secrets' exit status, never a
# token. It runs for an implement App on a broker secret alone; a role's key is
# app_token_mint_key's, minted once rather than refreshed. agent-secrets' own stderr (the request a
# grant waits on) reaches this shell's stderr as it is written and whole but for a GitHub token
# form: its relay is app_token_redact, so the approval link of a request waiting on a person is
# read where it is printed.
app_token_owners=()
# app_token_implement is set when the last mint_app_tokens minted the implement App's releases,
# which is what the refresher mints again.
app_token_implement=
app_token_mint_failed=
# app_token_mint_reason STATUS RAN WHOLE SECRET [NOTE] prints why app_token_mint_command exited
# STATUS, which is the reason both minters below name their failure with, so a new status, or a fix
# to one of these lines, reaches the release mints and the key mint alike. RAN is what was run
# (agent-secrets, the key command), WHOLE what a whole output of it is (a release, a private key),
# SECRET what it prints and this reason never does (a token, a key), and NOTE, when given, follows
# the exit status of a status not listed here. It is called for a non-zero status alone.
app_token_mint_reason() {
  local status=$1 ran=$2 whole=$3 secret=$4 note=${5-}
  case "$status" in
    125) printf '%s printed nothing' "$ran" ;;
    126) printf '%s printed more than %s bytes, which no %s is' "$ran" "$app_token_release_limit" "$whole" ;;
    123) printf '%s wrote more than %s bytes to stderr' "$ran" "$app_token_release_limit" ;;
    *) printf '%s exited %s%s; no %s is printed' "$ran" "$status" "${note:+ $note}" "$secret" ;;
  esac
}
app_token_mint() {
  local dir=$1 owner ro file status
  app_token_mint_failed=
  app_token_dir_made implement "$dir/implement" || return 1
  for owner in "" "${app_token_owners[@]}"; do
    owner=${owner,,}
    for ro in "" 1; do
      # The release of every installation is never asked read-only.
      [ -n "$owner" ] || [ -z "$ro" ] || continue
      file=$dir/implement/${owner:-_all}${ro:+.read}.json
      status=0
      app_token_mint_file "$file" "$owner" "$ro" "$implement_app_secret" || status=$?
      [ "$status" != 0 ] || continue
      app_token_mint_failed="the implement App (App $implement_app_id, github-app secret $implement_app_secret) gave no release for $file: $(app_token_mint_reason "$status" agent-secrets release token)"
      return 1
    done
  done
}
# app_token_redact copies its stdin to its stdout, line by line as it arrives, with every GitHub
# token form in it replaced by [redacted], as the daemon redacts a token command's stderr
# (internal/appauth, tokenPattern): gh[opsur]_ or github_pat_ and 16 or more characters after it,
# which is the 20 and the 27 of the key relay below. It is the relay of the implement App's
# release mints and of nothing else, and its channel is agent-secrets' own stderr: the broker's
# own words, among them what a request waits on and the link a person approves a human-tier grant
# by. Nothing of the operator's is echoed back there — what runs is app_token_command's text,
# which names a secret and never a key — so a token is all there is to mask, and the rest of the
# line, approval link and path and identifier alike, reaches the operator whole. That is what the
# channel is for: a command that failed tells the operator what went wrong in its own words alone,
# and this script names no secret store of theirs to tell them with. Key material is masked on the
# key command's relay below, which is the one channel a key can be pasted into; keeping the two
# apart is the point of the two functions.
app_token_redact() {
  LC_ALL=C sed -u -E 's/(gh[opsur]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})/[redacted]/g'
}
# app_token_redact_key is the relay of that one channel: the stderr of the operator's key command,
# which app_token_mint_key runs through app_token_mint_command's key mode. A value that was a key
# itself rather than a command reaches `sh` there, and `sh` echoes back the lines it cannot run,
# so this relay masks key material as well as the token forms above, and what it masks is settled
# by the text of a line and not by the shape of the value that produced it. Besides those forms it
# masks:
#   a PEM armour marker, -----BEGIN… or -----END…, whole or cut to its first word by the shell
#   that echoed the line;
#   a run of base64 characters too long for an ordinary message to carry: 20 or more of them when
#   the run holds an upper-case letter or a digit, as the base64 of a key does (a PEM body line is
#   64 of those characters, its last line fewer, and a `base64` line 76), and 40 or more
#   otherwise, which leaves a lower-case path in a message as it is. A `/` is a base64 character,
#   so a long path of letters, digits and slashes alone is masked too, and a path or an identifier
#   in the command's own error message can come back partly masked.
# Everything else of the line is passed on, for the reason the release relay passes every word.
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
# app_token_mint_command FILE COMMAND [MODE] writes COMMAND's stdout to FILE atomically, which is
# how a release and the review App's key alike reach a file. COMMAND runs under `timeout` (35
# minutes: agent-secrets' 30-minute approval wait and a margin; killed 10 s after) with no stdin.
# Its stdout is cut at app_token_release_limit+1 bytes into a temporary file of FILE's own
# directory, which mv renames over FILE. Its stderr reaches the run's whole lines only, through
# `head -c`, the NUL replacement below, app_token_stderr_bound and one of the two relays, at most
# app_token_release_limit bytes: app_token_redact, which masks GitHub token forms alone, or, when
# MODE is `key`, app_token_redact_key, which masks key material too. Only the key command is given
# that mode, since it is the only COMMAND an operator can paste a key into. Each line reaches the
# run's stderr as it is written where every stage is prompt — the probes above took their flags,
# or the awk refused one and reads a line at a time anyway — and otherwise when the stage holding
# it fills its own buffer or the command exits. It returns COMMAND's non-zero status (124 when it
# timed out), 126 when it printed more than the limit, 123 when it wrote more than the limit to
# stderr, or 125 when it succeeded and printed nothing but white space, such as the newline
# printenv prints for an empty variable; either way it
# leaves no temporary file and FILE as it was. What COMMAND prints passes from its stdout to the
# file and enters no shell variable and no argv.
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
  # COMMAND is a role App's key command in key mode, which may be a key itself, so a run under
  # `bash -x` traces none of this function (`local -`).
  local -
  set +x
  local file=$1 command=$2 mode=${3-} tmp overflow status=0 relay=app_token_redact
  [ "$mode" != key ] || relay=app_token_redact_key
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
        "$relay" >&2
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
# app_token_mint_file FILE OWNER READ_ONLY SECRET writes one release of the secrets broker's
# profile SECRET, or of its read profile when READ_ONLY is set, for the installation of OWNER
# (empty for every installation), through app_token_mint_command, whose status it returns.
app_token_mint_file() {
  local file=$1 owner=$2 ro=$3 secret=$4
  # The two variables are the token command's own inputs, as the daemon sets them for it: a
  # release is keyed by the owner and the read-only flag, and reaches every repository that
  # installation holds.
  LEGION_GITHUB_OWNER=$owner LEGION_GITHUB_READ_ONLY=$ro \
    app_token_mint_command "$file" "$(app_token_command "$secret")"
}
# app_token_mint_key ROLE DIR writes ROLE's App private key, once, to DIR/<role>/key.pem (mode
# 0600, in a directory of mode 0700) by running the operator's LEGION_E2E_<ROLE>_APP_KEY_COMMAND
# through app_token_mint_command in its key mode: here, on the driver, in the caller's own
# environment, so that command may read the operator's HOME and their own gcloud or kubectl
# configuration. This is the one call that asks for the key masking, because a key command is the
# one command whose input an operator can paste a key into. The daemon never runs it and reads
# this file instead, and both ways to that file come through here — mint_app_tokens, and
# write_github_apps --key-dir. It returns 1 with app_token_mint_failed naming the App by its role
# and id, the file and what went wrong, and never a byte the command printed; the command's own
# stderr has already reached the run's stderr, through app_token_redact_key.
app_token_mint_key() {
  # It hands the key command, which may be a key itself, to app_token_mint_command, so a run under
  # `bash -x` traces none of this function (`local -`).
  local -
  set +x
  local role=$1 dir=$2 file=$2/$1/key.pem command=${1}_app_key_command id=${1}_app_id status=0
  app_token_mint_failed=
  app_token_dir_made "$role" "$dir/$role" || return 1
  app_token_mint_command "$file" "${!command}" key || status=$?
  [ "$status" != 0 ] || return 0
  app_token_mint_failed="the $role App (App ${!id}, LEGION_E2E_${role^^}_APP_KEY_COMMAND) gave no private key for $file: $(app_token_mint_reason "$status" "the key command" "private key" key "(124 is its 35-minute timeout)")"
  return 1
}

# mint_app_tokens DIR OWNER... records the OWNERs the run serves (app_token_owners) and mints,
# synchronously, every release file of the implement App when the last require_app_inputs read
# that role with a broker secret (app_token_implement, the releases the refresher mints again),
# and the private key of each role that call read with a key command, once, into DIR/<role>/key.pem.
# It fails, naming the App by its role and id, at the first mint that fails or prints nothing. A
# secret whose grant waits on a person's approval waits here, as long as agent-secrets does. DIR
# must exist; the caller owns it and removes it, the files with it.
mint_app_tokens() {
  local dir=$1 owner role command
  shift
  app_token_dir_ok mint_app_tokens "$dir"
  [ -d "$dir" ] || fail "mint_app_tokens: the token directory $dir is not a directory"
  [ "${#github_apps_read[@]}" -gt 0 ] || fail "mint_app_tokens: require_app_inputs has not run"
  # An owner is a GitHub account login as the daemon reads one (ghrepo's ownerName): a letter or
  # digit, then up to 38 letters, digits, hyphens and underscores, since a managed user's login
  # ends in `_<shortcode>` (`mona-cat_octo`) and its repositories are ones a run may serve.
  for owner in "$@"; do
    [[ "$owner" =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$ ]] ||
      fail "mint_app_tokens: '$owner' is not a GitHub account login"
  done
  app_token_owners=("$@")
  # Releases are what there is to mint, and to mint again as they expire, and the implement App
  # given a broker secret is the one role that has any: a key command is run once instead, below.
  app_token_implement=
  if [[ " ${github_apps_read[*]} " == *" implement "* ]] && [ -n "$implement_app_secret" ]; then
    app_token_implement=1
    app_token_mint "$dir" || fail "$app_token_mint_failed"
  fi
  for role in "${github_apps_read[@]}"; do
    command=${role}_app_key_command
    [ -n "${!command}" ] || continue
    app_token_mint_key "$role" "$dir" || fail "$app_token_mint_failed"
  done
}

# start_app_token_refresher DIR starts the background refresher, which mints every release file of
# the last mint_app_tokens (the implement App's, for its owners, when that call minted them:
# app_token_implement and app_token_owners) again every app_token_refresh_seconds (15 minutes: an
# installation token lasts an hour, and the daemon runs its command again once fewer than 20
# minutes remain on a lease), and sets app_token_refresher to its pid. It never touches a key
# file: a private key does not expire, and a role on a key command has no broker secret to ask
# for. A
# failed mint prints one line naming the App and keeps the last good files; the next round tries
# again. Run mint_app_tokens first, so the first releases and their failures are the
# prerequisites'. stop_app_token_refresher kills it.
app_token_refresh_seconds=900
app_token_refresher=
start_app_token_refresher() {
  local dir=$1 driver=$$
  # Nothing expires when the implement role's releases were never minted, so there is nothing to
  # start.
  [ -n "$app_token_implement" ] || return 0
  (
    sleeper=
    trap '[ -z "$sleeper" ] || kill "$sleeper" 2>/dev/null; exit 0' TERM
    while :; do
      sleep "$app_token_refresh_seconds" &
      sleeper=$!
      wait "$sleeper" || true
      sleeper=
      # A driver killed without its TERM trap leaves this loop behind: stop once the driver or
      # its token directory is gone, so no orphan keeps minting tokens.
      kill -0 "$driver" 2>/dev/null && [ -d "$dir" ] || exit 0
      app_token_mint "$dir" ||
        printf '   [refresher] could not refresh: %s; the last releases stay\n' "$app_token_mint_failed" >&2
    done
  ) &
  app_token_refresher=$!
}
# stop_app_token_refresher stops the refresher, when one runs, and waits for it.
stop_app_token_refresher() {
  [ -n "$app_token_refresher" ] || return 0
  kill -TERM "$app_token_refresher" 2>/dev/null || true
  wait "$app_token_refresher" 2>/dev/null || true
  app_token_refresher=
}

# write_github_apps (--token-dir DIR | --key-dir DIR | --proxy OWNER/REPO) ROLE... writes
# $work/github-apps.yaml, the `github_apps` block of legion.yaml. It refuses a role whose inputs
# require_app_inputs did not read before opening the file. Each role carries its app_id and
# exactly one credential field, which is what the daemon admits (config's readGitHubApp).
# Outside the proxy route, a role given a key command gets a private_key_command that reads
# `cat -- 'DIR/<role>/key.pem'` in any POSIX sh, and an implement App given a broker profile gets
# app_token_command's token_command. The daemon never runs the operator's key command. A role
# with a key command needs one of these directories:
#   --key-dir DIR    this call runs that role's LEGION_E2E_<ROLE>_APP_KEY_COMMAND once, here on
#                    the driver, in the caller's own environment, into DIR/<role>/key.pem (mode
#                    0600, in a directory of mode 0700, through app_token_mint_key). An implement
#                    App on a broker profile keeps the token_command that runs agent-secrets.
#   --token-dir DIR  the directory mint_app_tokens wrote, which already holds any key files and the
#                    releases the implement App's token_command then reads instead of running
#                    agent-secrets: DIR/implement/${owner:-_all}${LEGION_GITHUB_READ_ONLY:+.read}.json
#                    with the owner lowercased, with `cat --`. That form serves what the refresher
#                    minted, which is keyed by owner and the read-only flag, as every release the
#                    daemon asks for is, and answers a token over every repository of the owner's
#                    installation: the refresher mints one release an owner.
#   --proxy OWNER/REPO  the proxy route (the header above), which has no key file: every ROLE acts
#                    as the implement App, whose inputs alone the last require_app_inputs must have
#                    read, with its app_id and app_proxy_token_command's token_command, a nested
#                    agent-secrets run's placeholder narrowed to OWNER/REPO. With both roles written
#                    the block sets one_app_for_both_roles: true, the daemon's setting that takes
#                    one App for both roles (stage3.go, readGitHubApps, which refuses two ids under
#                    it). OWNER must be a GitHub login and REPO a repository's name, since the token
#                    command carries both in its shell text. It sets github_apps_proxy to OWNER/REPO.
# The first two name one key file by two routes, so a call naming both is refused, and so is one
# naming --proxy beside either. Either DIR must be a path the caller's cleanup removes
# unconditionally, on every exit, since it can hold an App's private key: not the evidence
# directory, and not a workspace a failing run keeps for debugging — the rule
# lib/install-key-file-model-route.sh's own --key-dir states for the same reason. The block names
# commands, never a token and never a key.
write_github_apps() {
  local LC_ALL=C
  local role id_var key_command_var token_dir='' key_dir='' proxy='' key_file_dir field command block="github_apps:"$'\n'
  while [ "${1-}" = --token-dir ] || [ "${1-}" = --key-dir ] || [ "${1-}" = --proxy ]; do
    if [ "$1" = --proxy ]; then
      [ "$#" -ge 2 ] || fail "write_github_apps: --proxy names no repository"
      [[ "$2" =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}$ ]] ||
        fail "write_github_apps: --proxy $2 is no owner/repository of GitHub's: a login, a slash and a repository's name"
      proxy=$2
      shift 2
      continue
    fi
    [ "$#" -ge 2 ] || fail "write_github_apps: $1 names no directory"
    if [ -n "$token_dir" ] || [ -n "$key_dir" ]; then
      fail "write_github_apps: --token-dir and --key-dir name the Apps' key files two ways; pass one"
    fi
    case "$1" in
      --token-dir) token_dir=$2 ;;
      *) key_dir=$2 ;;
    esac
    app_token_dir_ok write_github_apps "$2"
    shift 2
  done
  [ -z "$proxy" ] || [ -z "$token_dir$key_dir" ] ||
    fail "write_github_apps: --proxy takes the route with no key file, so it takes neither --token-dir nor --key-dir"
  for role in "$@"; do
    if [ -n "$proxy" ]; then
      case "$role" in implement | review) ;; *) fail "write_github_apps: no App role '$role'" ;; esac
      # Every role is the implement App here, so that role's inputs are the ones read.
      role=implement
    fi
    [[ " ${github_apps_read[*]} " == *" $role "* ]] ||
      fail "write_github_apps: the $role App's inputs are unread: require_app_inputs $role has not run"
  done
  # The directory each key file is in: written here under --key-dir, by mint_app_tokens under
  # --token-dir, and read by the private_key_command either way.
  key_file_dir=${token_dir:-$key_dir}
  # Resolve keys before writing the block, so a failed key command leaves no block behind.
  # The proxy route uses no key files.
  for role in "$@"; do
    [ -z "$proxy" ] || break
    key_command_var=${role}_app_key_command
    [ -n "${!key_command_var}" ] || continue
    [ -n "$key_file_dir" ] ||
      fail "write_github_apps: the $role App's key must be resolved into a directory the caller's cleanup removes unconditionally, on every exit: pass --key-dir DIR, which runs LEGION_E2E_${role^^}_APP_KEY_COMMAND once, here, in the caller's own environment, or --token-dir DIR, the directory mint_app_tokens already wrote that key into. The daemon never runs the operator's command: the private_key_command written here is a cat of that file"
    [ -z "$key_dir" ] || app_token_mint_key "$role" "$key_dir" || fail "$app_token_mint_failed"
  done
  for role in "$@"; do
    id_var=${role}_app_id
    key_command_var=${role}_app_key_command
    if [ -n "$proxy" ]; then
      # Both roles are the implement App, by its id.
      id_var=implement_app_id
      field=token_command
      command=$(app_proxy_token_command "$proxy")
    elif [ -n "${!key_command_var}" ]; then
      field=private_key_command
      # The single quotes hold the path to one word: app_token_dir_ok admits no quote in DIR.
      command=$(printf "cat -- '%s/%s/key.pem'" "$key_file_dir" "$role")
    else
      field=token_command
      if [ -n "$token_dir" ]; then
        # The owner the daemon names is a lowercased login (ghrepo's ownerName): a letter or digit,
        # then up to 38 letters, digits, hyphens and underscores, since a managed user's login ends
        # in `_<shortcode>`. Nothing else names a release file: the release of every installation is
        # the empty owner's `_all.json`, which no login names, since none opens with an underscore,
        # and with no `.` or `/` admitted no owner's file lies outside the role's directory.
        # shellcheck disable=SC2016 # the expansions are the token command's own, run by its sh
        command=$(printf 'owner=$(printf %%s "$LEGION_GITHUB_OWNER" | tr "[:upper:]" "[:lower:]"); case $owner in [!a-z0-9]* | *[!a-z0-9_-]*) false ;; esac && [ "${#owner}" -le 39 ] || { echo "no release file for owner $owner" >&2; exit 2; }; cat -- '\''%s/%s/'\''"${owner:-_all}${LEGION_GITHUB_READ_ONLY:+.read}.json"' "$token_dir" "$role")
      else
        # The implement App on a broker secret is the one role whose token_command asks the
        # broker, so its secret is named here rather than reached through the role.
        command=$(app_token_command "$implement_app_secret")
      fi
    fi
    # jq quotes the command as a JSON string, which YAML reads as a double-quoted scalar.
    block+=$(printf '  %s:\n    app_id: "%s"\n    %s: %s' "$role" "${!id_var}" "$field" \
      "$(printf '%s' "$command" | jq -Rs .)")$'\n'
  done
  if [ -n "$proxy" ] && [[ " $* " == *" implement "* && " $* " == *" review "* ]]; then
    block+="  one_app_for_both_roles: true"$'\n'
  fi
  printf '%s' "$block" >"$work/github-apps.yaml"
  github_apps_proxy=$proxy
}

# app_key_left [--check-line] DIR returns 1 when DIR is still there, and 0 when it is gone. It
# removes nothing itself: DIR is the directory write_github_apps --key-dir resolved an App's
# private key into, the only thing that writes it, and every proof calls this at the end of
# its teardown to say whether the removals that teardown makes took the directory. A private key
# never expires, so a run that leaves one behind leaves a usable credential on the driver,
# whatever else its teardown did, and fails itself for it. The failure is the proof's own line:
# `FAIL cleanup: …` on stderr, as the sandbox proof's remove_app_tokens prints for the credential
# files it could not remove, or, with --check-line, the `CHECK app-key: FAIL: …` line on stdout
# that stage4b-sandbox-tree.sh writes its teardown checks in. The caller decides what the failure
# costs the run: an exit, a status, or a named teardown check.
app_key_left() {
  local check=
  [ "${1-}" != --check-line ] || { check=1; shift; }
  [ -e "$1" ] || return 0
  if [ -n "$check" ]; then
    echo "CHECK app-key: FAIL: a role App's private key remains in $1"
  else
    printf "FAIL cleanup: a role App's private key remains in %s\n" "$1" >&2
  fi
  return 1
}

# check_github_apps ROLE... proves each ROLE's App of $work/github-apps.yaml against GitHub and sets
# github_app_logins to lib/app-logins.ts's answer, {"<role>":"<slug>[bot]",…}: each App's
# credential command is run as the daemon runs it, and for a role on a key that is the very `cat`
# of the run's own key file the daemon will run, so no environment of the operator's stands
# between what this check proves and what the daemon loads; GraphQL's viewer under an
# installation's token names the bot, and GET /apps/<slug> must answer the App's id and the write
# permission the role's work needs (the implement App's contents, the review App's checks), which
# refuses an App that lacks it. Legion's own two Apps each hold both at write (GitHub's GET
# /apps/<slug> answered contents and checks at write for legion-implementer and legion-reviewer),
# so the id is what tells those two apart. Under the proxy route (github_apps_proxy,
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
