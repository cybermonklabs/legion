# shellcheck shell=bash disable=SC2034,SC2154 # require_app_inputs sets <role>_app_* by name; the caller sets work

github_apps_lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)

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

default_implement_app_id=5341240
default_implement_app_secret=LEGION_IMPLEMENT_APP
default_review_app_id=5341243

app_key_squeezed() {
  local -
  set +x
  local value=${1//[[:space:]]/}
  value=${value#$'\xEF\xBB\xBF'}
  value=${value#[\"\']}
  value=${value%[\"\']}
  printf '%s' "${value#$'\xEF\xBB\xBF'}"
}

github_apps_read=()
github_apps_one_app=
app_key_unsets=()
require_app_inputs() {
  local -
  set +x
  local LC_ALL=C
  local role upper id_var id_default id secret key_command key_squeezed key_line key_b64_lines name roles_read=()
  for role in "$@"; do
    case "$role" in implement | review) ;; *) fail "require_app_inputs: no App role '$role'" ;; esac
    upper=${role^^}
    id_var=LEGION_E2E_${upper}_APP_ID
    id_default=default_${role}_app_id
    id=${!id_var-${!id_default}}
    [[ "$id" =~ ^[1-9][0-9]*$ && ${#id} -le 12 ]] || fail "$id_var must be the $role App's numeric id (1 to 12 digits, no leading zero); its value is not printed"
    printf -v "${role}_app_id" %s "$id"
    roles_read+=("$role")
  done
  github_apps_one_app=
  if [[ " ${roles_read[*]} " == *" implement "* && " ${roles_read[*]} " == *" review "* && "$implement_app_id" == "$review_app_id" ]]; then
    [ -z "${LEGION_E2E_REVIEW_APP_KEY_COMMAND+set}" ] ||
      fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND is set, but LEGION_E2E_IMPLEMENT_APP_ID and LEGION_E2E_REVIEW_APP_ID are both $implement_app_id: one App works both roles and takes no review App key, so unset it; its value is not printed"
    github_apps_one_app=1
  fi
  for role in "${roles_read[@]}"; do
    if [ "$role" = review ]; then
      [ -z "${LEGION_E2E_REVIEW_APP_SECRET+set}" ] ||
        fail "LEGION_E2E_REVIEW_APP_SECRET is retired: the review App's credential is its key, not a secrets broker release. Unset it and set LEGION_E2E_REVIEW_APP_KEY_COMMAND to a command that prints the App's PEM private key; neither value is printed"
      [ -z "$github_apps_one_app" ] || continue
      key_command=${LEGION_E2E_REVIEW_APP_KEY_COMMAND-}
      [[ "$key_command" =~ [^[:space:]] ]] ||
        fail "LEGION_E2E_REVIEW_APP_KEY_COMMAND must be set to shell text that prints the review App's PEM private key on stdout; its value is not printed"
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
      secret=${LEGION_E2E_IMPLEMENT_APP_SECRET-$default_implement_app_secret}
      [[ "$secret" =~ ^[A-Za-z_][A-Za-z0-9_]*$ && ${#secret} -le 64 ]] || fail "LEGION_E2E_IMPLEMENT_APP_SECRET must be the name of the secrets broker's profile of the implement App's github-app secret (letters, digits and underscores, at most 64), not a credential; its value is not printed"
      implement_app_secret=$secret
    fi
  done
  github_apps_read=("${roles_read[@]}")
  if [[ " ${roles_read[*]} " == *" implement "* ]]; then
    app_credential_unsets "$implement_app_secret"
  else
    app_credential_unsets
  fi
}

app_credential_unsets() {
  local name
  app_key_unsets=()
  for name in "$@"; do
    app_key_unsets+=(-u "$name" -u "${name}_READ")
  done
  for name in "$default_implement_app_secret" "${default_implement_app_secret}_READ" LEGION_REVIEW_APP \
    GH_REVIEW_APP_PRIVATE_KEY_B64 LEGION_E2E_REVIEW_APP_KEY_COMMAND; do
    app_key_unsets+=(-u "$name")
  done
  while IFS= read -r name; do
    [[ "$name" != *PRIVATE_KEY* ]] || app_key_unsets+=(-u "$name")
  done < <(compgen -e)
}

app_token_command() {
  # shellcheck disable=SC2016 # the expansions are the token command's own, run by its sh
  printf 'P=%s${LEGION_GITHUB_READ_ONLY:+_READ}; agent-secrets "$P" --ttl 12h --reason=legion-live-proof-github-app-token ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"\n' "$1"
}

app_proxy_write_profile=GITHUB_WRITE
app_proxy_read_profile=GITHUB_READ
github_apps_proxy=

app_proxy_reason() {
  printf 'a Legion live proof (scripts/e2e) acts as its implement App on %s through the airlock proxy' "$1"
}

app_proxy_token_command() {
  local owner=${1%%/*}
  # shellcheck disable=SC2016 # the expansions are the token command's own, run by its sh
  printf 'owner=$(printf %%s "$LEGION_GITHUB_OWNER" | tr "[:upper:]" "[:lower:]"); case $owner in "" | %s) ;; *) echo '\''{"installations":{}}'\''; exit 0 ;; esac; P=%s; [ -z "$LEGION_GITHUB_READ_ONLY" ] || P=%s; half=$(($(date +%%s) / 1800)); ttl=$((3540 + half %% 4)); exec agent-secrets "$P" --target '\''%s'\'' --ttl "${ttl}s" --reason '\''%s'\'' -- jq -cn --arg owner '\''%s'\'' --arg p "$P" --argjson end "$((half * 1800 + ttl - 60))" '\''{installations: {($owner): {installation_id: 1, token: ($ENV[$p] // error("agent-secrets set no " + $p)), expires_at: ($end | todate)}}}'\''\n' \
    "${owner,,}" "$app_proxy_write_profile" "$app_proxy_read_profile" "$1" "$(app_proxy_reason "$1")" "$owner"
}

app_token_dir_ok() {
  local LC_ALL=C
  [[ "$2" =~ ^[A-Za-z0-9_./-]+$ ]] ||
    fail "$1: the credential directory '$2' holds a character other than letters, digits and _ . / -, which the credential commands could not carry in their shell text"
}

app_token_dir_made() {
  if ! (umask 077 && mkdir -p -- "$2" && chmod 0700 -- "$2"); then
    app_token_mint_failed="the $1 App's credential directory $2 could not be made owner-only"
    return 1
  fi
}

app_token_mint_failed=
app_token_mint_reason() {
  case "$1" in
    125) printf '%s' 'the key command printed nothing' ;;
    126) printf 'the key command printed more than %s bytes, which no private key is' "$app_token_release_limit" ;;
    123) printf 'the key command wrote more than %s bytes to stderr' "$app_token_release_limit" ;;
    *) printf 'the key command exited %s (124 is its 35-minute timeout); no key is printed' "$1" ;;
  esac
}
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
app_token_stderr_bound() {
  LC_ALL=C awk "${app_token_awk_interactive[@]}" -v limit="$1" -v marker="$2" '
    { total += length($0) + 1
      if (total > limit) { printf "" > marker; exit }
      print; fflush() }'
}
app_token_release_limit=1048576
app_token_mint_command() {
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
app_token_mint_key() {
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
  for role in "$@"; do
    if [ -n "$proxy" ]; then
      case "$role" in implement | review) ;; *) fail "write_github_apps: no App role '$role'" ;; esac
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
      fail "write_github_apps: the review App's key must be resolved into a directory in /dev/shm, not the evidence directory and not a workspace a failing run keeps for debugging, that the caller's cleanup removes unconditionally, on every exit: pass --key-dir DIR, which runs LEGION_E2E_REVIEW_APP_KEY_COMMAND once, here, in the caller's own environment. The daemon never runs the operator's command: the private_key_command written here is a cat of that file"
    app_token_mint_key "$key_dir" || fail "$app_token_mint_failed"
  fi
  for role in "$@"; do
    [ -z "$one_app" ] || [ "$role" != review ] || continue
    id_var=${role}_app_id
    if [ -n "$proxy" ]; then
      id_var=implement_app_id
      field=token_command
      command=$(app_proxy_token_command "$proxy")
    elif [ "$role" = review ]; then
      field=private_key_command
      command=$(printf "cat -- '%s/review/key.pem'" "$key_dir")
    else
      field=token_command
      command=$(app_token_command "$implement_app_secret")
    fi
    [ "$field" != token_command ] || command=${github_apps_client_preamble:-}$command
    block+=$(printf '  %s:\n    app_id: "%s"\n    %s: %s' "$role" "${!id_var}" "$field" \
      "$(printf '%s' "$command" | jq -Rs .)")$'\n'
  done
  [ -z "$one_app" ] || block+="  one_app_for_both_roles: true"$'\n'
  printf '%s' "$block" >"$work/github-apps.yaml"
  github_apps_proxy=$proxy
}

app_key_left() {
  [ -e "$1" ] || return 0
  printf "FAIL cleanup: the review App's private key remains in %s\n" "$1" >&2
  return 1
}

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
