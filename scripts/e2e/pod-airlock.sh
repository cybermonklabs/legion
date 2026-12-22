#!/usr/bin/env bash
# On demand, never in CI: it needs root (/etc/hosts, port 443, the system's trusted authorities) on a
# throwaway machine. Run it by hand as scripts/e2e/README.md's "On-demand proofs" says.
# scripts/e2e/pod-airlock.sh
#
# The proof of the path a pod's gh calls take through the secrets broker, and the stand-ins it
# rests on. It starts packages/envoy/scripts/dev-airlock.sh with DEV_AIRLOCK_PROXIED_GITHUB=1, so
# two brokers sit behind one API front and one proxy front and the stand-in GitHub answers
# github.com, api.github.com and uploads.github.com on 127.0.0.7:443, with each installation token
# lasting 5m30s (DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME). It then points those three names at that
# address for the whole machine (/etc/hosts), so a direct call and a call through the brokers reach
# one stand and nothing leaves the machine, and trusts the stands' authority in the system store,
# as a pod trusts GitHub's.
#
# Each check prints `== <name>`, then what it observed, then `ok <name>` or `FAIL <name>: <why>`:
#
#   c1  The stand serves git (an ls-remote over smart HTTP) and the REST read of repos/acme/widget
#       only to a token it minted, and refuses a token it never minted; it answers a job's log as
#       GitHub does, 403 to a token of contents alone and 302 to a token of actions at read, whose
#       redirect names S by its address, which answers there directly.
#   c2  Control on today's path: agent-secrets POD_GITHUB_WRITE=GH_TOKEN --target acme/widget --
#       gh api repos/acme/widget exits 0; a broker's call line names that request with its
#       upstream status; and the stand recorded a token it minted, never the placeholder.
#   c3  Control: the same placeholder sent straight to api.github.com draws the stand's 401,
#       recorded under the placeholder's SHA-256 as no token the stand minted.
#   c4  Every gh call of a 100-second run exits 0, and each broker mints the scope's token again
#       within about a minute of its first: a token lasts 5m30s, and a broker serves a scope's
#       token only while 5 minutes of it remain.
#
# It needs sudo, and restores each change in its exit trap: it lets an unprivileged user bind
# port 443 (net.ipv4.ip_unprivileged_port_start), since every stand a kind binds listens there; it
# appends the three names to /etc/hosts; and it adds the stands' authority to the system store
# (update-ca-certificates). It installs gh 2.98.0, the worker image's ARG GH_TOOL, from cli/cli's
# release archive held to its sha256, before GitHub's names point at the stand.
#
# It runs on a GitHub-hosted runner alone, where GITHUB_ACTIONS=true and
# RUNNER_ENVIRONMENT=github-hosted, and exits 2 anywhere else before it changes anything:
#   gh workflow run e2e.yaml --ref <branch> -f script=pod-airlock
# The runner has bash, go, git, curl, jq, psql, setsid and sudo. DEV_BROKER_POSTGRES_URL, when set,
# wins over LEGION_TEST_PG_DSN. POD_AIRLOCK_EVIDENCE (default a fresh directory under TMPDIR,
# printed) keeps the transcript, each check's observations, the brokers' logs and the stand's
# calls. No file there holds a token: the stand's calls (/calls/github) name each credential by its
# SHA-256 and the brokers mask every placeholder. The stand-in service under the stand keeps each
# request's headers whole, Authorization among them, at GET <records URL>/records/<stand> on
# loopback, and the proof copies none of that into the evidence.
#
# It exits 0 when every check passed, 1 when one failed, 2 when it is not on a GitHub-hosted
# runner, and 3 (UNKNOWN) when the stack never came up or a step every check rests on could not be
# taken. A cold hosted runner spends about ten minutes on the stack's six Go builds and about three
# on the checks; timeout_minutes is 30.
set -euo pipefail

# For the run, every process on the machine that calls GitHub reaches the stand, under an
# authority the machine trusts, and the stand-in service keeps the token it sends. A hosted runner
# is a fresh machine with no credential but the job's, thrown away after it; another machine can
# hold a process whose token that would take.
if [ "${GITHUB_ACTIONS:-}" != true ] || [ "${RUNNER_ENVIRONMENT:-}" != github-hosted ]; then
  echo "pod-airlock: refusing to run: it points GitHub's names at a stand-in for the whole" \
    "machine, so it runs only on a GitHub-hosted runner" \
    "(GITHUB_ACTIONS=true and RUNNER_ENVIRONMENT=github-hosted); here" \
    "GITHUB_ACTIONS=${GITHUB_ACTIONS:-unset} and RUNNER_ENVIRONMENT=${RUNNER_ENVIRONMENT:-unset}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../.." && pwd -P)
envoy_scripts=$root/packages/envoy/scripts
work=$(mktemp -d "${TMPDIR:-/tmp}/pod-airlock.XXXXXX")
evidence=${POD_AIRLOCK_EVIDENCE:-$work/evidence}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
. "$root/packages/envoy/scripts/lib/rig-banner.sh"
echo "pod-airlock: evidence $evidence, work $work"

readonly GH_VERSION=2.98.0
readonly GH_SHA256=3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de
readonly GITHUB_NAMES="github.com api.github.com uploads.github.com"
readonly OWNER=acme REPOSITORY=widget
stack_log=$work/stack.log
stack_pid=""
hosts_saved=""
ca_installed=""
port_start_saved=""

cleanup() {
  local status=$?
  if [ -n "$stack_pid" ] && kill -0 "$stack_pid" 2>/dev/null; then
    kill -TERM -- "-$stack_pid" 2>/dev/null || kill -TERM "$stack_pid" 2>/dev/null || true
    for _ in $(seq 1 100); do kill -0 "$stack_pid" 2>/dev/null || break; sleep 0.1; done
    kill -KILL -- "-$stack_pid" 2>/dev/null || true
  fi
  if [ -n "$hosts_saved" ]; then
    sudo cp "$hosts_saved" /etc/hosts && echo "pod-airlock: /etc/hosts restored"
  fi
  if [ -n "$ca_installed" ]; then
    sudo rm -f "$ca_installed" && sudo update-ca-certificates --fresh >/dev/null 2>&1 &&
      echo "pod-airlock: the stands' authority left the system store"
  fi
  if [ -n "$port_start_saved" ]; then
    sudo sysctl -q -w "net.ipv4.ip_unprivileged_port_start=$port_start_saved" &&
      echo "pod-airlock: net.ipv4.ip_unprivileged_port_start restored to $port_start_saved"
  fi
  if [ -n "${AIRLOCK_DIR:-}" ]; then
    cp "$AIRLOCK_DIR"/broker*.log "$evidence/" 2>/dev/null || true
  fi
  cp "$stack_log" "$evidence/stack.log" 2>/dev/null || true
  rm -rf "$work/gh-config" "$work/repository" "$work/gh"
  echo "pod-airlock: evidence kept at $evidence"
  exit "$status"
}
trap cleanup EXIT

unknown() { # <what could not be done>
  echo "UNKNOWN: $1; no check was read" >&2
  exit 3
}

failures=0
begin() { echo "== $1"; }
ok() { echo "ok $1"; }
fail() { # <check> <why>
  echo "FAIL $1: $2"
  failures=$((failures + 1))
}
# observe <check> <text>: one observation, printed and kept in the check's evidence file.
observe() {
  printf '%s\n' "$2"
  printf '%s\n' "$2" >>"$evidence/$1.txt"
}

for tool in sudo go git curl jq psql setsid sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || unknown "$tool is not on PATH"
done
sudo -n true 2>/dev/null || unknown "sudo asks for a password, and this proof edits /etc/hosts, the system store and a sysctl"
export DEV_BROKER_POSTGRES_URL="${DEV_BROKER_POSTGRES_URL:-${LEGION_TEST_PG_DSN:-}}"
[ -n "$DEV_BROKER_POSTGRES_URL" ] || unknown "neither DEV_BROKER_POSTGRES_URL nor LEGION_TEST_PG_DSN names a PostgreSQL server"

# --- gh, before GitHub's names point at the stand. ---
gh_archive=$work/gh.tar.gz
curl -fsSL --retry 3 -o "$gh_archive" \
  "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz" ||
  unknown "gh ${GH_VERSION}'s release archive could not be downloaded"
echo "$GH_SHA256  $gh_archive" | sha256sum -c --quiet - || unknown "gh ${GH_VERSION}'s archive is not the one its sha256 names"
mkdir -p "$work/gh"
tar -xzf "$gh_archive" -C "$work/gh" --strip-components=1 "gh_${GH_VERSION}_linux_amd64/bin/gh"
rm "$gh_archive"
export PATH="$work/gh/bin:$PATH"
gh --version | sed -n 1p

# --- The stack. Every stand a kind binds listens on port 443 of a loopback address. ---
port_start_saved=$(sysctl -n net.ipv4.ip_unprivileged_port_start)
sudo sysctl -q -w net.ipv4.ip_unprivileged_port_start=443
echo "pod-airlock: starting dev-airlock.sh (two brokers, GitHub's names on 127.0.0.7:443, tokens of 5m30s)..." >&2
DEV_AIRLOCK_PROXIED_GITHUB=1 DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME=5m30s \
  setsid bash "$envoy_scripts/dev-airlock.sh" >"$stack_log" 2>&1 &
stack_pid=$!
for _ in $(seq 1 1500); do
  rig_banner_complete "$stack_log" "${DEV_AIRLOCK_BANNER[@]}" && break
  kill -0 "$stack_pid" 2>/dev/null || { tail -n 60 "$stack_log" >&2; unknown "dev-airlock.sh exited before it was ready"; }
  sleep 1
done
rig_banner_complete "$stack_log" "${DEV_AIRLOCK_BANNER[@]}" || { tail -n 60 "$stack_log" >&2; unknown "dev-airlock.sh was not ready within 25 minutes"; }
rig_banner_export "$stack_log" "${DEV_AIRLOCK_BANNER[@]}"
[ "${AIRLOCK_GITHUB_PROXIED_ADDRESS:-}" = 127.0.0.7 ] || unknown "the stack serves no proxied GitHub (AIRLOCK_GITHUB_PROXIED_ADDRESS=${AIRLOCK_GITHUB_PROXIED_ADDRESS:-})"
[ "${AIRLOCK_POD_GITHUB_PROFILE:-}" = POD_GITHUB_WRITE ] || unknown "the stack's pod profile is ${AIRLOCK_POD_GITHUB_PROFILE:-unnamed}, and this proof asks for POD_GITHUB_WRITE"
brokers=("$AIRLOCK_DIR"/broker1.log "$AIRLOCK_DIR"/broker2.log)
for log in "${brokers[@]}"; do [ -f "$log" ] || unknown "the stack wrote no broker log at $log"; done
echo "pod-airlock: the stack is up (API $AGENT_SECRETS_URL, proxy $AIRLOCK_PROXY_URL)"

# --- GitHub's names, for the whole machine, and the stands' authority in its store. ---
sudo cp /etc/hosts "$work/hosts.orig" || unknown "/etc/hosts could not be saved, so it was left as it is"
hosts_saved=$work/hosts.orig
echo "$AIRLOCK_GITHUB_PROXIED_ADDRESS $GITHUB_NAMES" | sudo tee -a /etc/hosts >/dev/null
ca_installed=/usr/local/share/ca-certificates/pod-airlock-stands.crt
sudo cp "$PROXY_STANDS_CA_CERT_FILE" "$ca_installed"
sudo update-ca-certificates >/dev/null 2>&1 || unknown "the system store would not take the stands' authority"
export GH_CONFIG_DIR=$work/gh-config GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1
mkdir -p "$GH_CONFIG_DIR"

# calls_since <index>: the stand's calls from that index on, as JSON lines.
calls() { curl -fsS "$AIRLOCK_GITHUB_CALLS_URL"; }
calls_count() { calls | jq length; }
calls_since() { calls | jq -c --argjson from "$1" '.[$from:][]'; }
# call_lines <path>: each broker's call lines for that path, as compact JSON with the broker's
# number, so a check names which broker carried a call.
call_lines() {
  local n
  for n in 1 2; do
    jq -Rc --arg path "$1" --argjson broker "$n" \
      'fromjson? | select(.message == "airlock proxy: a call to a bound host" and .path == $path) | {broker: $broker, time, host, path, secret, status, upstream_status, cache}' \
      "${brokers[n - 1]}"
  done
}
# mint_lines: each broker's mint lines of the pod profile's scope token, with the broker's number.
mint_lines() {
  local n
  for n in 1 2; do
    jq -Rc --arg secret "$AIRLOCK_POD_GITHUB_PROFILE" --argjson broker "$n" \
      'fromjson? | select(.message == "broker: a token was minted for a call" and .secret == $secret) | {broker: $broker, time, reason, sha256, grant}' \
      "${brokers[n - 1]}"
  done
}
# mint <permission> <repository...>: a token the stand mints for acme's installation, holding that
# permission and metadata at read and cut to those repositories, as the broker's minter asks for
# one.
mint() {
  jq -nc --arg permission "$1" --args '{repositories: $ARGS.positional, permissions: {($permission): "read", metadata: "read"}}' "${@:2}" |
    curl -fsS -X POST -H 'Content-Type: application/json' --data @- \
      "$AIRLOCK_GITHUB_URL/app/installations/$AIRLOCK_POD_GITHUB_INSTALLATION/access_tokens" | jq -er .token
}
status_of() { # <token> <url>: the HTTP status of one GET, with no redirect followed
  printf 'Authorization: Bearer %s' "$1" | curl -sS -o /dev/null -w '%{http_code}' -H @- "$2"
}

# --- c1 ---
begin c1
minted=$(mint contents "$REPOSITORY") || unknown "the stand minted no token for $OWNER/$REPOSITORY"
log_reader=$(mint actions "$REPOSITORY") || unknown "the stand minted no token of actions for $OWNER/$REPOSITORY"
seed=$work/repository
git init -q -b main "$seed"
git -C "$seed" -c user.name=pod-airlock -c user.email=pod-airlock@example.test commit -q --allow-empty -m first
git clone -q --bare "$seed" "$AIRLOCK_GITHUB_GIT_ROOT/$OWNER/$REPOSITORY.git"
ls_remote() { # <token or "">: whether git's ls-remote of the repository over github.com, as x-access-token with that token, lists main
  local helper=()
  # shellcheck disable=SC2016 # the helper's own shell expands these, not this one
  [ -z "$1" ] || helper=(-c 'credential.helper=!f() { if [ "$1" = get ]; then printf "username=x-access-token\npassword=%s\n" "$LS_REMOTE_TOKEN"; fi; }; f')
  LS_REMOTE_TOKEN=$1 GIT_TERMINAL_PROMPT=0 git -c credential.helper= "${helper[@]}" ls-remote "https://github.com/$OWNER/$REPOSITORY.git" 2>/dev/null | grep -q 'refs/heads/main'
}
c1_mark=$(calls_count)
c1_git_minted=no c1_git_unminted=no c1_git_none=no
ls_remote "$minted" && c1_git_minted=yes
ls_remote ghs_minted_by_nobody && c1_git_unminted=yes
ls_remote "" && c1_git_none=yes
c1_read_minted=$(status_of "$minted" "https://api.github.com/repos/$OWNER/$REPOSITORY")
c1_read_unminted=$(status_of ghs_minted_by_nobody "https://api.github.com/repos/$OWNER/$REPOSITORY")
c1_log_contents=$(status_of "$minted" "https://api.github.com/repos/$OWNER/$REPOSITORY/actions/jobs/1/logs")
c1_log_actions=$(status_of "$log_reader" "https://api.github.com/repos/$OWNER/$REPOSITORY/actions/jobs/1/logs")
c1_log_unminted=$(status_of ghs_minted_by_nobody "https://api.github.com/repos/$OWNER/$REPOSITORY/actions/jobs/1/logs")
c1_location=$(printf 'Authorization: Bearer %s' "$log_reader" | curl -sS -o /dev/null -w '%{redirect_url}' -H @- \
  "https://api.github.com/repos/$OWNER/$REPOSITORY/actions/jobs/1/logs")
c1_target=$(curl -sS "$c1_location" 2>&1 || true)
c1_refused=$(calls_since "$c1_mark" | jq -s '[.[] | select(.minted == false and .status == 401)] | length')
observe c1 "git ls-remote: minted token lists main=$c1_git_minted, unminted token=$c1_git_unminted, no token=$c1_git_none"
observe c1 "GET repos/$OWNER/$REPOSITORY: minted token $c1_read_minted, unminted token $c1_read_unminted"
observe c1 "GET a job's log: token of contents $c1_log_contents, token of actions $c1_log_actions to $c1_location, unminted token $c1_log_unminted; the target answered: $c1_target"
observe c1 "the stand recorded $c1_refused refused calls of an unminted token or none"
if [ "$c1_git_minted/$c1_git_unminted/$c1_git_none" != yes/no/no ]; then
  fail c1 "git served the repository to minted=$c1_git_minted unminted=$c1_git_unminted none=$c1_git_none; want yes/no/no"
elif [ "$c1_read_minted/$c1_read_unminted/$c1_log_contents/$c1_log_actions/$c1_log_unminted" != 200/401/403/302/401 ]; then
  fail c1 "the read and the log answered $c1_read_minted/$c1_read_unminted/$c1_log_contents/$c1_log_actions/$c1_log_unminted; want 200/401/403/302/401"
elif [ "$c1_location" != "https://127.0.0.2:443/logs/$OWNER/$REPOSITORY/1" ] || [ "$c1_target" != "the s stand-in answered" ]; then
  fail c1 "the log redirected to [$c1_location], which answered [$c1_target]; want S by its address, answering its own body"
elif [ "$c1_refused" -lt 4 ]; then
  fail c1 "the stand recorded $c1_refused refusals of an unminted credential; want at least the four made"
else
  ok c1
fi

# --- c2 ---
begin c2
c2_mark=$(calls_count)
c2_status=0
c2_out=$(agent-secrets POD_GITHUB_WRITE=GH_TOKEN --target "$OWNER/$REPOSITORY" --reason "pod-airlock c2" -- \
  gh api "repos/$OWNER/$REPOSITORY" 2>"$work/c2.err") || c2_status=$?
c2_name=$(printf '%s' "$c2_out" | jq -r '.full_name // empty' 2>/dev/null || true)
c2_calls=$(call_lines "/repos/$OWNER/$REPOSITORY" | jq -sc '[.[] | select(.host == "api.github.com")]')
c2_stand=$(calls_since "$c2_mark" | jq -sc '[.[] | select(.path == "/repos/'"$OWNER/$REPOSITORY"'") | {host, minted, status}]')
observe c2 "agent-secrets exited $c2_status; gh answered full_name=${c2_name:-nothing}; its stderr: $(tr '\n' ' ' <"$work/c2.err")"
observe c2 "the brokers' call lines for the read: $c2_calls"
observe c2 "the stand's calls of the read: $c2_stand"
if [ "$c2_status" != 0 ] || [ "$c2_name" != "$OWNER/$REPOSITORY" ]; then
  fail c2 "agent-secrets exited $c2_status and gh answered ${c2_name:-nothing}; want 0 and $OWNER/$REPOSITORY"
elif [ "$(jq '[.[] | select(.upstream_status == 200)] | length' <<<"$c2_calls")" -lt 1 ]; then
  fail c2 "no broker logged a call line for the read with upstream_status 200"
elif [ "$(jq '[.[] | select(.minted == true and .status == 200)] | length' <<<"$c2_stand")" -lt 1 ] ||
  [ "$(jq '[.[] | select(.minted == false)] | length' <<<"$c2_stand")" -ne 0 ]; then
  fail c2 "the stand recorded $c2_stand; want the read under a token it minted and none under the placeholder"
else
  ok c2
fi

# --- c3 ---
begin c3
c3_mark=$(calls_count)
c3_status=0
# shellcheck disable=SC2016 # the child shell agent-secrets runs expands these, not this one
agent-secrets POD_GITHUB_WRITE=GH_TOKEN --target "$OWNER/$REPOSITORY" --reason "pod-airlock c3" -- \
  sh -c 'printf %s "$GH_TOKEN" | sha256sum | cut -d" " -f1 >"$1"; exec env -u HTTPS_PROXY -u https_proxy -u ALL_PROXY -u all_proxy -u SSL_CERT_FILE -u SSL_CERT_DIR gh api "repos/$2"' \
  c3 "$work/c3.sha256" "$OWNER/$REPOSITORY" >/dev/null 2>"$work/c3.err" || c3_status=$?
c3_sha=$(cat "$work/c3.sha256" 2>/dev/null || true)
c3_stand=$(calls_since "$c3_mark" | jq -sc '[.[] | select(.path == "/repos/'"$OWNER/$REPOSITORY"'") | {host, minted, status, token_sha256}]')
observe c3 "gh, given the placeholder with no proxy, exited $c3_status; its stderr: $(tr '\n' ' ' <"$work/c3.err")"
observe c3 "the placeholder's SHA-256 is ${c3_sha:0:12}...; the stand's calls of the read: $(jq -c 'map(.token_sha256 |= .[0:12])' <<<"$c3_stand")"
if [ "$c3_status" = 0 ]; then
  fail c3 "gh exited 0 with the placeholder sent straight to GitHub; want GitHub's refusal"
elif [ -z "$c3_sha" ] || [ "$(jq --arg sha "$c3_sha" '[.[] | select(.token_sha256 == $sha and .minted == false and .status == 401 and .host == "api.github.com")] | length' <<<"$c3_stand")" -ne 1 ]; then
  fail c3 "the stand recorded $c3_stand; want one 401 under the placeholder's SHA-256, a credential it never minted"
else
  ok c3
fi

# --- c4 ---
begin c4
c4_start=$(date -u +%s)
c4_status=0
# One gh process every ten seconds for 100 seconds: each opens a connection of its own, so the
# proxy front sends the calls to both brokers in turn, and the calls outlast the 30 seconds in
# which a 5m30s token keeps more than 5 minutes.
# shellcheck disable=SC2016 # the child shell agent-secrets runs expands these, not this one
agent-secrets POD_GITHUB_WRITE=GH_TOKEN --target "$OWNER/$REPOSITORY" --reason "pod-airlock c4" -- \
  sh -c 'for _ in 1 2 3 4 5 6 7 8 9 10 11; do gh api "repos/$1" >/dev/null || exit 1; sleep 10; done' c4 "$OWNER/$REPOSITORY" \
  2>"$work/c4.err" || c4_status=$?
observe c4 "agent-secrets exited $c4_status; its stderr: $(tr '\n' ' ' <"$work/c4.err")"
c4_mints=$(mint_lines | jq -sc '[.[] | select(.reason == "release-minted") | {broker, time, sha: .sha256[0:12]}]')
observe c4 "the scope's mints, by broker: $c4_mints"
c4_ok=yes
for n in 1 2; do
  gap=$(jq -r --argjson n "$n" '[.[] | select(.broker == $n)] | unique_by(.sha) | sort_by(.time)
    | if length < 2 then "none" else ((.[1].time | sub("\\.[0-9]+"; "") | fromdateiso8601) - (.[0].time | sub("\\.[0-9]+"; "") | fromdateiso8601)) end' <<<"$c4_mints")
  observe c4 "broker $n minted its second scope token $gap seconds after its first"
  if [ "$gap" = none ] || [ "$gap" -gt 120 ]; then
    c4_ok=no
  fi
done
observe c4 "the run took $(($(date -u +%s) - c4_start)) seconds"
if [ "$c4_status" != 0 ]; then
  fail c4 "agent-secrets exited $c4_status: a gh call of the run failed"
elif [ "$c4_ok" = yes ]; then
  ok c4
else
  fail c4 "a broker minted no second scope token, or minted it more than 120 seconds after its first"
fi

calls >"$evidence/github-calls.json" || true
if [ "$failures" -ne 0 ]; then
  echo "pod-airlock: $failures of 4 checks failed"
  exit 1
fi
echo "pod-airlock: all 4 checks passed"
