#!/usr/bin/env bash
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
# The p checks drive the roles of three issue pods, a, b and c, each an implementer whose gh files
# and launch environment the daemon's own writer makes: TestPodAirlockProjection
# (packages/daemon/internal/runtime/sandbox/pod_airlock_live_test.go, built with -tags e2e) launches
# the role under the github_airlock switch's implement profile POD_GITHUB_WRITE, refreshes its gh
# files with writeSlotCredential over leases the implement App's key mints at the stand, and lays
# them out under the role's own directory as its pod projects them. Each role enrols a session of
# its own in a slot of the stack's pod, as the daemon enrols each role, with that session's renewer
# beside it as the shim runs one. The compiled `legion gh-airlock keep --once` is the role's keeper,
# and each `legion gh` runs below a stand-in of the role's worker shim, on whose standard error, a
# pipe, it writes its call line (`legion_gh_calls`, with route, marked and armed).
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
#   p1  Role a's keeper releases its owner's grant: the mirror holds the grant's id and an end
#       equal, to the second, to the one `agent-secrets self` prints, and records the attempt ok.
#       Roles b and c are held to the same at p3c and p7b.
#   p2  a's `legion gh api repos/acme/widget` exits 0 on the airlock route; a broker's call line
#       names that read, under a's enrollment and grant, with its upstream status; and the stand
#       recorded it under a scope token a broker minted, neither a's placeholder nor a's lease.
#   p3  Once each broker's scope token is past the 30 s it is served for, a reads four times, each
#       read a connection of its own, so the front alternates the brokers: one token of each
#       broker, under each one charged 200 at the stand and then 304s, every validator the stand
#       was sent one it gave that very token, and each broker's line of a later read
#       cache=revalidated, upstream_status=304.
#   p3b The rotation: once those tokens are past their 30 s, a's next four reads hold p3 again,
#       each under a token newer than p3's.
#   p3c b's first release, within those tokens' 30 s, logs reason=release-cache on a broker.
#   p3d The share across pods: b's two reads, one through each broker, are each a 304 at the stand
#       under p3b's tokens and cache=revalidated, upstream_status=304 on that broker's line. The
#       control re-renders b's files for acme/widget and acme/other: the same two reads then fail
#       the check with charged 200s under tokens of the new scope.
#   p4  a's read of a job's log follows the 302 to S directly: S answers it, and no broker logged
#       a call to S's address, while the read of the log's API path went through the airlock.
#   p5  The rollback: a's files re-rendered by a daemon restarted with the switch removed carry no
#       marker; one keeper tick takes the owner out of the mirror; and a's read goes direct
#       (route direct, marked false, armed true) under its projection's lease, with no broker line.
#   p6  b's `legion gh auth token` and `gh auth status --show-token` print its projection's lease,
#       and `gh repo clone acme/widget` clones with no broker line for github.com.
#   p7  With both brokers stopped, b's read exits 0 on direct-fallback under its lease; once they
#       are started again, b's next read is on the airlock route and a broker's line names it.
#   p7b Role c, enrolled before the brokers stop: its keeper's first attempt records failed, its
#       read exits 0 on direct-fallback with armed true in under 2 s, and once the brokers are
#       back its keeper's next attempt is ok and its read goes through the airlock.
#   p8  a's key directory is a 1 MiB tmpfs. Its files re-rendered for three owners (acme, globex,
#       initech), its keeper's ticks under --ttl 70m --renew-before 69m release each owner, renew
#       globex's and initech's grants with --replaces a minute later, and release acme's again
#       for a changed target set; every tick exits 0, the directory uses at most 16 KiB, holds no
#       capture's directory, and `agent-secrets self` still answers.
#   p9  Control: a's acme release taken out of its mirror by hand. `legion gh` still exits 0, on
#       direct-fallback, and p2's check of a broker's line fails for that read, so p2 reads the
#       broker, not the route the relay reports about itself.
#
# It needs sudo, and restores each change in its exit trap: it lets an unprivileged user bind
# port 443 (net.ipv4.ip_unprivileged_port_start), since every stand a kind binds listens there; it
# appends the three names to /etc/hosts; it adds the stands' authority to the system store
# (update-ca-certificates); and it mounts a 1 MiB tmpfs at role a's key directory (p8). It installs
# gh 2.98.0, the worker image's ARG GH_TOOL, from cli/cli's release archive held to its sha256, and
# builds legion and the projection driver, all before GitHub's names point at the stand.
#
# It runs on a GitHub-hosted runner alone, where GITHUB_ACTIONS=true and
# RUNNER_ENVIRONMENT=github-hosted, and exits 2 anywhere else before it changes anything:
#   gh workflow run e2e.yaml --ref <branch> -f script=pod-airlock
# The runner has bash, go, git, curl, jq, psql, setsid and sudo. DEV_BROKER_POSTGRES_URL, when set,
# wins over LEGION_TEST_PG_DSN. POD_AIRLOCK_EVIDENCE (default a fresh directory under TMPDIR,
# printed) keeps the transcript, each check's observations, the brokers' logs, the stand's calls,
# and each role's call lines, keeper logs and renders. No file there holds a token: the stand's
# calls (/calls/github) name each credential by its SHA-256, the brokers mask every placeholder,
# and the roles' gh files and mirrors stay in the work directory, which the exit trap removes. The
# stand-in service under the stand keeps each request's headers whole, Authorization among them,
# at GET <records URL>/records/<stand> on loopback, and the proof copies none of that into the
# evidence.
#
# It exits 0 when every check passed, 1 when one failed, 2 when it is not on a GitHub-hosted
# runner, and 3 (UNKNOWN) when the stack never came up or a step a check rests on could not be
# taken; a stack that never came up first leaves every listener on port 443, with its process, in
# the evidence (listeners-443.txt). A cold hosted runner spends about twelve minutes on the builds
# and about eight on the checks, two of them waits a token's 30 s or a renewal's minute asks for;
# timeout_minutes is 45.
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
# The p checks' own: legion and the projection driver, each role's directory (its gh files, key
# directory, mirror and homes, which hold tokens and stay out of the evidence), each call's output,
# the build's process, each role's session renewer, and the tmpfs role a's key directory is.
bin=$work/bin
roles=$work/roles
outputs=$work/calls
build_pid=""
renewers=()
mounted=""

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
  if [ -n "$build_pid" ]; then
    kill "$build_pid" 2>/dev/null || true
  fi
  for pid in "${renewers[@]+"${renewers[@]}"}"; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ -n "${AIRLOCK_DIR:-}" ]; then
    cp "$AIRLOCK_DIR"/broker*.log "$evidence/" 2>/dev/null || true
  fi
  cp "$stack_log" "$evidence/stack.log" 2>/dev/null || true
  for calls in "$roles"/*/calls.jsonl; do
    [ -f "$calls" ] && cp "$calls" "$evidence/calls-$(basename "$(dirname "$calls")").jsonl"
  done
  if [ -n "$mounted" ]; then
    sudo umount "$mounted" && echo "pod-airlock: role a's key directory is unmounted"
  fi
  rm -rf "$work/gh-config" "$work/repository" "$work/gh" "$roles" "$outputs" "$work/clone"
  echo "pod-airlock: evidence kept at $evidence"
  exit "$status"
}
trap cleanup EXIT

unknown() { # <what could not be done>
  echo "UNKNOWN: $1; no check after it was read" >&2
  exit 3
}

# stack_failed <what>: the stack did not come up. The last lines of its log, and every listener on
# port 443 with its process (ss as root, so a process of another user is named too), go to standard
# error and into the evidence (listeners-443.txt) before the run exits UNKNOWN: a stand that could
# not bind its address then names what held it.
stack_failed() {
  tail -n 60 "$stack_log" >&2
  {
    echo "pod-airlock: the listeners on port 443 when the stack failed, at $(date -u +%FT%TZ):"
    sudo ss -ltnp 'sport = :443' 2>&1 || echo "pod-airlock: ss could not list them (exit $?)"
  } | tee "$evidence/listeners-443.txt" >&2
  unknown "$1"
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
# legion and the projection driver build beside the stack's own six builds, and both are done
# before GitHub's names point at the stand, since a module a build fetches may come from github.com.
mkdir -p "$bin"
(go -C "$root/packages/daemon" build -o "$bin/legion" ./cmd/legion &&
  go -C "$root/packages/daemon" test -c -tags e2e -o "$bin/projection.test" ./internal/runtime/sandbox) >"$work/build.log" 2>&1 &
build_pid=$!
for _ in $(seq 1 1500); do
  rig_banner_complete "$stack_log" "${DEV_AIRLOCK_BANNER[@]}" && break
  kill -0 "$stack_pid" 2>/dev/null || stack_failed "dev-airlock.sh exited before it was ready"
  sleep 1
done
rig_banner_complete "$stack_log" "${DEV_AIRLOCK_BANNER[@]}" || stack_failed "dev-airlock.sh was not ready within 25 minutes"
rig_banner_export "$stack_log" "${DEV_AIRLOCK_BANNER[@]}"
[ "${AIRLOCK_GITHUB_PROXIED_ADDRESS:-}" = 127.0.0.7 ] || unknown "the stack serves no proxied GitHub (AIRLOCK_GITHUB_PROXIED_ADDRESS=${AIRLOCK_GITHUB_PROXIED_ADDRESS:-})"
[ "${AIRLOCK_POD_GITHUB_PROFILE:-}" = POD_GITHUB_WRITE ] || unknown "the stack's pod profile is ${AIRLOCK_POD_GITHUB_PROFILE:-unnamed}, and this proof asks for POD_GITHUB_WRITE"
brokers=("$AIRLOCK_DIR"/broker1.log "$AIRLOCK_DIR"/broker2.log)
for log in "${brokers[@]}"; do [ -f "$log" ] || unknown "the stack wrote no broker log at $log"; done
echo "pod-airlock: the stack is up (API $AGENT_SECRETS_URL, proxy $AIRLOCK_PROXY_URL)"
wait "$build_pid" || { tail -n 40 "$work/build.log" >&2; unknown "legion or the projection driver (TestPodAirlockProjection) did not build"; }
build_pid=""
cp "$work/build.log" "$evidence/build.log"
# The image's gh beside legion (packages/daemon/docker/gh): a role's PATH starts at legion's
# directory, and `legion gh` runs only below that wrapper.
printf "#!/bin/sh\nexec '%s' gh \"\$@\"\n" "$bin/legion" >"$bin/gh"
chmod 0755 "$bin/gh"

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
      'fromjson? | select(.message == "broker: a token was minted for a call" and .secret == $secret) | {broker: $broker, time, reason, sha256, grant, enrollment, repositories}' \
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

# --- The roles. Each is an implementer of an issue pod of its own (a LEGION-301, b LEGION-302, c
# LEGION-303) whose gh files and launch environment the daemon's own writer makes, under its own
# directory, which holds the pod's three roots: run (the launcher's fixed root: its gh files,
# state, mirror and key directory), home and tree (its XDG homes and TMPDIR). ---
agent_secrets_bin=$(command -v agent-secrets) || unknown "the stack put no agent-secrets on PATH"
mkdir -p "$roles" "$outputs" "$work/shim"
declare -A enrollments
renders=0
rendered=""

# render <role> <issue> <repositories> [1]: the role's gh files and launch environment, written by
# the daemon's own writer (TestPodAirlockProjection) for an implementer of the issue working those
# repositories, under the switch's implement profile, the stack's pod profile; with 1, refreshed by a
# daemon restarted with the switch removed. rendered is what its files say of their markers.
render() {
  renders=$((renders + 1))
  local log=$evidence/render-$renders-$1.log
  (cd "$root/packages/daemon/internal/runtime/sandbox" &&
    LEGION_E2E_POD_AIRLOCK_OUT=$roles/$1 LEGION_E2E_POD_AIRLOCK_ISSUE=$2 LEGION_E2E_POD_AIRLOCK_REPOSITORIES=$3 \
      LEGION_E2E_POD_AIRLOCK_PROFILE=$AIRLOCK_POD_GITHUB_PROFILE LEGION_E2E_POD_AIRLOCK_ROLLBACK=${4:-0} \
      LEGION_E2E_POD_AIRLOCK_APP_ID=$AIRLOCK_GITHUB_APP_ID LEGION_E2E_POD_AIRLOCK_APP_KEY_FILE=$AIRLOCK_GITHUB_APP_KEY_FILE \
      LEGION_E2E_POD_AIRLOCK_BROKER_URL=$AGENT_SECRETS_URL LEGION_E2E_POD_AIRLOCK_LEGION=$bin/legion \
      LEGION_E2E_POD_AIRLOCK_GH=$work/gh/bin/gh LEGION_E2E_POD_AIRLOCK_AGENT_SECRETS=$agent_secrets_bin \
      "$bin/projection.test" -test.run '^TestPodAirlockProjection$' -test.count=1 -test.v) >"$log" 2>&1 ||
    unknown "the daemon's writer did not render role $1's gh files (see $(basename "$log"))"
  rendered=$(sed -nE 's/^ *pod_airlock_live_test\.go:[0-9]+: (.* carries .*)$/\1/p' "$log" | paste -sd ';' -)
}

# role_var <role> <NAME>: the value the role's launch environment gives NAME; status 1 where it
# gives none.
role_var() {
  local pair
  while IFS= read -r -d '' pair; do
    if [ "${pair%%=*}" = "$2" ]; then
      printf '%s' "${pair#*=}"
      return 0
    fi
  done <"$roles/$1/env"
  return 1
}

# as_role <role> <command...>: the command under the role's launch environment alone, with its
# home, as the role's shim runs its children.
as_role() {
  local role=$1 vars
  shift
  mapfile -d '' -t vars <"$roles/$role/env"
  env -i "${vars[@]}" HOME="$roles/$role/home" "$@"
}

# start_role <role> <issue> <repositories> [tmpfs size]: the role's files (render), the directories
# its launch names, and a session of its own: a key made in its key directory, enrolled at the API
# front in the slot <issue>-implementer-g1 of the stack's pod as the daemon enrols each role of a pod
# (dev-airlock-stands enroll-pod), its id written beside the key, and the session's renewer, as the
# shim runs one. A size mounts a tmpfs of it at the key directory first, as a pod's 1 MiB memory
# volume.
start_role() {
  local role=$1 issue=$2 name dir key_dir thumbprint enrollment
  render "$role" "$issue" "$3"
  for name in XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME XDG_STATE_HOME TMPDIR LEGION_STATE_DIR; do
    dir=$(role_var "$role" "$name") || unknown "role $role's launch names no $name"
    mkdir -p "$dir"
  done
  mkdir -p "$roles/$role/home"
  role_var "$role" LEGION_GH_AIRLOCK_DIR >/dev/null || unknown "role $role's launch names no LEGION_GH_AIRLOCK_DIR, so it is not armed"
  key_dir=$(role_var "$role" AGENT_SECRETS_KEY_DIR) || unknown "role $role's launch names no AGENT_SECRETS_KEY_DIR, so it enrols nothing"
  mkdir -p "$key_dir"
  if [ -n "${4:-}" ]; then
    sudo mount -t tmpfs -o "size=$4,mode=0700,uid=$(id -u),gid=$(id -g)" pod-airlock-keys "$key_dir" ||
      unknown "no tmpfs of $4 could be mounted at role $role's key directory"
    mounted=$key_dir
  fi
  thumbprint=$("$agent_secrets_bin" keygen --out "$key_dir") || unknown "agent-secrets keygen made no key for role $role"
  enrollment=$(dev-airlock-stands enroll-pod --url "$AGENT_SECRETS_URL" --token-file "$AIRLOCK_REGISTRAR_TOKEN_FILE" \
    --pod-token-file "$AIRLOCK_POD_TOKEN_FILE" --pod-uid "$AIRLOCK_POD_UID" --thumbprint "$thumbprint" \
    --slot "$(tr '[:upper:]' '[:lower:]' <<<"$issue")-implementer-g1" | jq -er .enrollment_id) ||
    unknown "role $role's session was not enrolled"
  printf '%s\n' "$enrollment" >"$key_dir/enrollment"
  enrollments[$role]=$enrollment
  (
    mapfile -d '' -t vars <"$roles/$role/env"
    exec env -i "${vars[@]}" HOME="$roles/$role/home" "$agent_secrets_bin" renew --pod-token-file "$AIRLOCK_POD_TOKEN_FILE"
  ) >>"$evidence/renew-$role.log" 2>&1 &
  renewers+=("$!")
  echo "pod-airlock: role $role enrolled as $enrollment; its gh files: $rendered"
}

# keep <role> [keep flags...]: one tick of the role's keeper, `legion gh-airlock keep --once` as the
# role's shim starts it; its status in keep_status, its output in the role's keeper log.
keep() {
  local role=$1
  shift
  echo "--- $(date -u +%FT%TZ) keep --once $*" >>"$evidence/keeper-$role.log"
  if as_role "$role" legion gh-airlock keep --once --agent-secrets-bin "$agent_secrets_bin" "$@" >>"$evidence/keeper-$role.log" 2>&1; then
    keep_status=0
  else
    keep_status=$?
  fi
}

# A stand-in of the role's worker shim. `legion gh` writes its call line on the standard error of
# the nearest process above it whose first argument is worker-shim, where that is a pipe
# (ghContainerLog): in a pod, the role's stream of the container's log. This one is such a process,
# `bash worker-shim`, whose standard error is a pipe into the role's calls file, and which runs its
# command with the command's own standard error apart.
cat >"$work/shim/worker-shim" <<'SHIM'
# worker-shim <stderr file> <command...>
err=$1
shift
"$@" 2>"$err"
SHIM

# gh_as <role> <name> <legion gh arguments...>: one `legion gh` call as the role, below the stand-in
# shim, each a process of its own and so a connection of its own. Its output stays in the work
# directory ($outputs/<name>.out and .err, never the evidence: some print a token); gh_status is its
# status, gh_ms its milliseconds, and gh_line its final call line.
gh_as() {
  local role=$1 name=$2 before start calls
  shift 2
  calls=$roles/$role/calls.jsonl
  touch "$calls"
  before=$(wc -l <"$calls")
  start=$(date +%s%N)
  (
    cd "$work/shim"
    if as_role "$role" bash worker-shim "$outputs/$name.err" legion gh "$@" >"$outputs/$name.out"; then
      echo 0
    else
      echo "$?"
    fi >"$outputs/$name.status"
  ) 2>&1 | cat >>"$calls"
  gh_ms=$((($(date +%s%N) - start) / 1000000))
  gh_status=$(cat "$outputs/$name.status")
  gh_line=$(tail -n "+$((before + 1))" "$calls" | jq -Rc 'fromjson? | select(.msg == "legion_gh_calls" and .final)' | tail -n 1)
}
said() { # what gh_as's call said of itself
  jq -r '"exit \(.status), route \(.route), marked \(.marked), armed \(.armed), fallback_requests \(.fallback_requests // 0)"' <<<"${gh_line:-null}"
}
route_of() { jq -r '.route // "none"' <<<"${gh_line:-null}"; }
gh_err() { tr '\n' ' ' <"$outputs/$1.err" | cut -c1-400; }

# The role's mirror (LEGION_GH_AIRLOCK_DIR): a field of the owner's release in the version in
# force, and the keeper's latest attempt for it, each "" where there is none.
mirror_of() { role_var "$1" LEGION_GH_AIRLOCK_DIR; }
release_field() { # <role> <owner> <jq expression>
  local file
  file="$(mirror_of "$1")/current/$2.json"
  if [ -f "$file" ]; then jq -r "$3 // empty" "$file"; fi
}
attempt_of() { # <role> <owner>
  local file
  file="$(mirror_of "$1")/attempts/$2.json"
  if [ -f "$file" ]; then jq -c '{outcome, at, reason}' "$file"; fi
}

# The SHA-256 the stand records a credential by: the lease the role's gh files hold for the owner,
# and the placeholder of its release.
sha() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
lease_of() { awk '$1 == "oauth_token:" { print $2; exit }' "$roles/$1/run/gh/${2:-$OWNER}/hosts.yml"; }
lease_sha() { sha "$(lease_of "$@")"; }
placeholder_sha() {
  local placeholder
  placeholder=$(release_field "$1" "${2:-$OWNER}" .placeholder)
  if [ -n "$placeholder" ]; then sha "$placeholder"; fi
}

# Marks: how many calls the stand has answered, and how many lines each broker has logged, as
# "<broker 1> <broker 2>". A restarted broker logs on in its own log, so a mark stays good.
broker_marks() { echo "$(wc -l <"${brokers[0]}") $(wc -l <"${brokers[1]}")"; }
# reads_between <from> [to]: the stand's GETs of repos/acme/widget between two of its marks, as a
# JSON array.
reads_between() {
  calls | jq -c --argjson from "$1" --argjson to "${2:-null}" --arg path "/repos/$OWNER/$REPOSITORY" \
    '[.[$from:($to // length)][] | select(.method == "GET" and .path == $path)]'
}
reads_brief() { jq -c 'map({status, minted, token: (.token_sha256 // "")[0:12], validator: .if_none_match})' <<<"$1"; }
# broker_calls_between <from marks> [to marks] [path]: each broker's call lines between two marks,
# for path where one is given, with the broker's number, as a JSON array.
broker_calls_between() {
  local n from to
  read -r -a from <<<"$1"
  read -r -a to <<<"${2:-}"
  for n in 1 2; do
    tail -n "+$((from[n - 1] + 1))" "${brokers[n - 1]}" | awk -v last="$((${to[n - 1]:-1000000000} - from[n - 1]))" 'NR <= last' |
      jq -Rc --arg path "${3:-}" --argjson broker "$n" 'fromjson? | select(.message == "airlock proxy: a call to a bound host" and ($path == "" or .path == $path))
        | {broker: $broker, time, host, path, enrollment, grant, status, upstream_status, cache}'
  done | jq -sc .
}
lines_brief() { jq -c 'map({broker, host, enrollment: (.enrollment // "")[0:12], cache, upstream_status})' <<<"$1"; }
tokens_of() { jq -c '[.[].token_sha256 | select(. != null)] | unique' <<<"$1"; }

# carried_why <reads> <lines> <role> [grant]: why one read of repos/acme/widget did not go through
# the airlock under the role's grant, and nothing where it did: a broker logged its call line under
# the role's enrollment and grant with an upstream status, and the stand recorded it under a scope
# token a broker minted, neither the role's lease nor its placeholder. The broker's line is read
# first, so a read that went direct fails here on the broker (p9). grant is the one to look for
# where the role's mirror no longer holds it.
carried_why() {
  jq -nr --argjson reads "$1" --argjson lines "$2" --argjson mints "$(mint_lines | jq -sc .)" \
    --arg enrollment "${enrollments[$3]}" --arg grant "${4:-$(release_field "$3" "$OWNER" .grant_id)}" \
    --argjson forbidden "$(jq -nc --arg lease "$(lease_sha "$3")" --arg placeholder "$(placeholder_sha "$3")" '[$lease, $placeholder]')" '
    [$lines[] | select(.host == "api.github.com" and .enrollment == $enrollment and .grant == $grant)] as $mine
    | if ($mine | length) != 1 then "no broker logged one call line for the read under the role'"'"'s enrollment and grant (\($mine | length) did)"
      elif $mine[0].upstream_status == null then "the broker'"'"'s call line for the read names no upstream_status"
      elif ($reads | length) != 1 then "the stand recorded \($reads | length) reads of it; want one"
      elif $reads[0].minted != true then "the stand recorded the read under a credential it never minted"
      elif ($forbidden | index($reads[0].token_sha256)) != null then "the stand recorded the read under the role'"'"'s own lease or placeholder"
      elif ([$mints[] | select(.sha256 == $reads[0].token_sha256)] | length) == 0 then "no broker logged minting the token the stand recorded the read under"
      else "" end'
}

# shared_why <reads> <lines> <count> <fresh|shared> <tokens> <role>: why the reads of repos/acme/widget
# were not served from cipher's conditional cache as the share promises, and nothing where they were.
# The reads were count, under one scope token of each broker (by the broker whose mint line names
# it), neither a placeholder nor a lease of the role; every validator the stand was sent one it gave
# that very token (a 304); and on each broker's call lines every read but a fresh token's first was
# cache=revalidated, upstream_status=304. fresh: each token is new (none of tokens) and its first read
# is the one charged 200 under it. shared: each token is one of tokens, and the stand recorded no 200.
shared_why() {
  jq -nr --argjson reads "$1" --argjson lines "$2" --argjson count "$3" --arg mode "$4" --argjson tokens "$5" \
    --argjson mints "$(mint_lines | jq -sc .)" \
    --argjson forbidden "$(jq -nc --arg lease "$(lease_sha "$6")" --arg placeholder "$(placeholder_sha "$6")" '[$lease, $placeholder]')" '
    def broker_of($t): [$mints[] | select(.sha256 == $t) | .broker] | first;
    [$reads | map(.token_sha256) | unique | .[] as $t | {token: $t, broker: broker_of($t), statuses: [$reads[] | select(.token_sha256 == $t) | .status]}] as $per
    | [$lines[] | select(.host == "api.github.com")] as $hosted
    | ($mode == "fresh") as $fresh
    | if ($reads | length) != $count then "the stand recorded \($reads | length) reads of repos/acme/widget; want \($count)"
      elif any($reads[]; .minted != true) then "a read reached the stand under a credential it never minted"
      elif any($reads[]; .token_sha256 as $t | $forbidden | index($t) != null) then "a read reached the stand under the role'"'"'s own lease or placeholder"
      elif any($reads[]; (.if_none_match // "") != "" and .status != 304) then
        "a read carried the validator \([$reads[] | select((.if_none_match // "") != "" and .status != 304)][0].if_none_match), which the stand answered \([$reads[] | select((.if_none_match // "") != "" and .status != 304)][0].status): an ETag it never gave that token"
      elif ($fresh | not) and any($reads[]; .status != 304) then "the stand recorded a charged 200 under \([$reads[] | select(.status != 304)][0].token_sha256[0:12])..., so a read was not revalidated under a shared token"
      elif ($fresh | not) and any($per[]; .token as $t | $tokens | index($t) == null) then "a read went under a token none of the earlier reads used"
      elif any($per[]; .broker == null) then "a read reached the stand under a token no broker logged minting"
      elif ($per | length) != 2 or ($per | map(.broker) | unique | length) != 2 then
        "the reads went under \($per | length) tokens, of brokers \($per | map(.broker) | unique | map(tostring) | join(" and ")); want one token of each broker"
      elif $fresh and any($per[]; .token as $t | $tokens | index($t) != null) then "a read went under a token an earlier read used, so no broker minted its scope a new one"
      elif $fresh and any($per[]; .statuses != ([200] + [range(1; .statuses | length) | 304])) then
        "under a token the stand answered \([$per[] | select(.statuses != ([200] + [range(1; .statuses | length) | 304]))][0].statuses | map(tostring) | join(", ")); want one charged 200, then 304s"
      elif ($hosted | length) != $count then "the brokers logged \($hosted | length) call lines for the reads; want \($count)"
      elif ($hosted | map(.broker) | unique | length) != 2 then "one broker logged every call line of the reads"
      elif $fresh and any($hosted | group_by(.broker)[]; .[0].upstream_status != 200 or any(.[1:][]; .cache != "revalidated" or .upstream_status != 304)) then
        "a broker logged its reads as \($hosted | map("\(.broker): \(.cache)/\(.upstream_status)") | join(", ")); want each broker'"'"'s first upstream_status=200 and each later cache=revalidated, upstream_status=304"
      elif ($fresh | not) and any($hosted[]; .cache != "revalidated" or .upstream_status != 304) then
        "a broker logged its reads as \($hosted | map("\(.broker): \(.cache)/\(.upstream_status)") | join(", ")); want every one cache=revalidated, upstream_status=304"
      else "" end'
}

# await_new_scope_tokens: waits until every scope token either broker minted of the pod profile is
# more than 30 s old: a token of 5m30s is served only while 5 minutes of it remain, so the next read
# through each broker mints its scope a new one. It prints how long it waited.
await_new_scope_tokens() {
  local last now
  last=$(mint_lines | jq -rs '[.[] | select(.reason != "release-cache") | .time | sub("\\.[0-9]+"; "") | fromdateiso8601] | max // 0')
  now=$(date -u +%s)
  if [ $((last + 32)) -gt "$now" ]; then
    sleep $((last + 32 - now))
    echo "$((last + 32 - now))"
  else
    echo 0
  fi
}

# released_as_self <role> <owner>: why the role's mirror does not hold the owner's grant as the
# broker does, and nothing where it does: the keeper's latest attempt ok, the grant one of the
# session's live grants (agent-secrets self), and the mirror's end that grant's own, to the second.
released_as_self() {
  local grant end self
  grant=$(release_field "$1" "$2" .grant_id)
  end=$(release_field "$1" "$2" .expires_at)
  if [ -z "$grant" ]; then
    echo "role $1's mirror holds no release of $2"
    return
  fi
  if ! self=$(as_role "$1" "$agent_secrets_bin" self --json 2>/dev/null); then
    echo "agent-secrets self failed under role $1's session"
    return
  fi
  jq -r --arg grant "$grant" --arg end "$end" --argjson attempt "$(attempt_of "$1" "$2" | jq -sc 'first')" '
    def second: if . == null or . == "" then null else sub("\\.[0-9]+"; "") | fromdateiso8601 end;
    ([.grants[]? | select(.grant_id == $grant)] | first) as $live
    | if ($attempt.outcome // "") != "ok" then "the keeper'"'"'s latest attempt is \($attempt); want ok"
      elif $live == null then "the session'"'"'s live grants name no \($grant)"
      elif ($live.expires_at | second) != ($end | second) then "the mirror'"'"'s end \($end) is not the grant'"'"'s \($live.expires_at)"
      else "" end' <<<"$self"
}

start_role a LEGION-301 "$OWNER/$REPOSITORY" 1m
start_role b LEGION-302 "$OWNER/$REPOSITORY"

# --- p1 ---
begin p1
keep a
p1_why=$(released_as_self a "$OWNER")
observe p1 "role a's gh files: $rendered"
observe p1 "a's keeper exited $keep_status; its attempt: $(attempt_of a "$OWNER")"
observe p1 "a's mirror: grant $(release_field a "$OWNER" .grant_id), end $(release_field a "$OWNER" .expires_at), targets $(release_field a "$OWNER" '.targets | join(" ")'), enrollment $(release_field a "$OWNER" .enrollment)"
if [ "$keep_status" != 0 ]; then
  fail p1 "a's keeper exited $keep_status"
elif [ -n "$p1_why" ]; then
  fail p1 "$p1_why"
else
  ok p1
fi

# --- p2 ---
begin p2
p2_stand=$(calls_count)
p2_marks=$(broker_marks)
gh_as a p2 api "repos/$OWNER/$REPOSITORY"
p2_name=$(jq -r '.full_name // empty' "$outputs/p2.out" 2>/dev/null || true)
p2_reads=$(reads_between "$p2_stand")
p2_lines=$(broker_calls_between "$p2_marks" "" "/repos/$OWNER/$REPOSITORY")
p2_why=$(carried_why "$p2_reads" "$p2_lines" a)
observe p2 "a's legion gh answered full_name=${p2_name:-nothing} in $gh_ms ms; its call line: $(said); its stderr: $(gh_err p2)"
observe p2 "the brokers' call lines of the read: $(lines_brief "$p2_lines")"
p2_lease=$(lease_sha a)
observe p2 "the stand's reads: $(reads_brief "$p2_reads"); a's lease ${p2_lease:0:12}..., its placeholder $(placeholder_sha a | cut -c1-12)..."
if [ "$gh_status" != 0 ] || [ "$p2_name" != "$OWNER/$REPOSITORY" ]; then
  fail p2 "a's legion gh exited $gh_status and answered ${p2_name:-nothing}; want 0 and $OWNER/$REPOSITORY"
elif [ "$(route_of)" != airlock ]; then
  fail p2 "a's call line says route $(route_of); want airlock"
elif [ -n "$p2_why" ]; then
  fail p2 "$p2_why"
else
  ok p2
fi

# --- p3 ---
begin p3
observe p3 "waited $(await_new_scope_tokens) s for each broker's scope token to pass the 30 s it is served for"
p3_stand=$(calls_count)
p3_marks=$(broker_marks)
p3_known=$(tokens_of "$(reads_between 0)")
p3_exits=""
for i in 1 2 3 4; do
  gh_as a "p3-$i" api "repos/$OWNER/$REPOSITORY"
  p3_exits+="$gh_status/$(route_of) "
done
p3_reads=$(reads_between "$p3_stand")
p3_lines=$(broker_calls_between "$p3_marks" "" "/repos/$OWNER/$REPOSITORY")
p3_why=$(shared_why "$p3_reads" "$p3_lines" 4 fresh "$p3_known" a)
observe p3 "a's four reads exited and took the routes: $p3_exits"
observe p3 "the stand's reads: $(reads_brief "$p3_reads")"
observe p3 "the brokers' call lines: $(lines_brief "$p3_lines")"
if [ "$p3_exits" != "0/airlock 0/airlock 0/airlock 0/airlock " ]; then
  fail p3 "a's reads exited and took the routes $p3_exits; want 0 and airlock each"
elif [ -n "$p3_why" ]; then
  fail p3 "$p3_why"
else
  ok p3
fi

# --- p3b, p3c and p3d: the rotation, then b's first release and b's two reads, all inside the 30 s
# the rotation's new tokens are served for, so each is read after the three are done. ---
p3b_waited=$(await_new_scope_tokens)
p3b_stand=$(calls_count)
p3b_marks=$(broker_marks)
p3b_known=$(tokens_of "$(reads_between 0)")
p3b_start=$(date +%s)
p3b_exits=""
for i in 1 2 3 4; do
  gh_as a "p3b-$i" api "repos/$OWNER/$REPOSITORY"
  p3b_exits+="$gh_status/$(route_of) "
done
p3b_end=$(calls_count)
p3b_end_marks=$(broker_marks)
keep b
p3c_kept=$keep_status
p3d_stand=$(calls_count)
p3d_marks=$(broker_marks)
p3d_exits=""
for i in 1 2; do
  gh_as b "p3d-$i" api "repos/$OWNER/$REPOSITORY"
  p3d_exits+="$gh_status/$(route_of) "
done
p3b_span=$(($(date +%s) - p3b_start))

begin p3b
p3b_reads=$(reads_between "$p3b_stand" "$p3b_end")
p3b_lines=$(broker_calls_between "$p3b_marks" "$p3b_end_marks" "/repos/$OWNER/$REPOSITORY")
p3b_tokens=$(tokens_of "$p3b_reads")
p3b_why=$(shared_why "$p3b_reads" "$p3b_lines" 4 fresh "$p3b_known" a)
observe p3b "waited $p3b_waited s for p3's tokens to pass their 30 s; the four reads, b's release and b's two reads took $p3b_span s"
observe p3b "a's four reads exited and took the routes: $p3b_exits"
observe p3b "the stand's reads: $(reads_brief "$p3b_reads")"
observe p3b "the brokers' call lines: $(lines_brief "$p3b_lines")"
observe p3b "the brokers' mint lines since p3b began: $(mint_lines | jq -sc --argjson since "$p3b_start" '[.[] | select((.time | sub("\\.[0-9]+"; "") | fromdateiso8601) >= $since) | {broker, reason, sha: (.sha256 // "")[0:12], enrollment: (.enrollment // "")[0:12]}]')"
if [ "$p3b_exits" != "0/airlock 0/airlock 0/airlock 0/airlock " ]; then
  fail p3b "a's reads exited and took the routes $p3b_exits; want 0 and airlock each"
elif [ -n "$p3b_why" ]; then
  fail p3b "$p3b_why"
else
  ok p3b
fi

# --- p3c ---
begin p3c
p3c_first=$(mint_lines | jq -sc --arg enrollment "${enrollments[b]}" '[.[] | select(.enrollment == $enrollment)] | first')
p3c_why=$(released_as_self b "$OWNER")
observe p3c "b's keeper exited $p3c_kept; its attempt: $(attempt_of b "$OWNER")"
observe p3c "b's first mint line: $(jq -c '{broker, reason, sha: (.sha256 // "")[0:12], repositories}' <<<"$p3c_first")"
observe p3c "b's mirror: grant $(release_field b "$OWNER" .grant_id), end $(release_field b "$OWNER" .expires_at)"
if [ "$p3c_kept" != 0 ]; then
  fail p3c "b's keeper exited $p3c_kept"
elif [ "$(jq -r '.reason // "none"' <<<"$p3c_first")" != release-cache ]; then
  fail p3c "b's first release logged reason=$(jq -r '.reason // "none"' <<<"$p3c_first"); want release-cache, the scope's token a's reads had a broker mint"
elif [ -n "$p3c_why" ]; then
  fail p3c "$p3c_why"
else
  ok p3c
fi

# --- p3d ---
begin p3d
p3d_reads=$(reads_between "$p3d_stand")
p3d_lines=$(broker_calls_between "$p3d_marks" "" "/repos/$OWNER/$REPOSITORY")
p3d_why=$(shared_why "$p3d_reads" "$p3d_lines" 2 shared "$p3b_tokens" b)
observe p3d "b's two reads exited and took the routes: $p3d_exits"
observe p3d "the stand's reads: $(reads_brief "$p3d_reads"), p3b's tokens $(jq -c 'map(.[0:12])' <<<"$p3b_tokens")"
observe p3d "the brokers' call lines: $(lines_brief "$p3d_lines")"
# The control: b's gh files rendered for a second repository, so its keeper releases a grant of
# another scope, and the same two reads.
render b LEGION-302 "$OWNER/$REPOSITORY $OWNER/other"
keep b
control_kept=$keep_status
control_stand=$(calls_count)
control_marks=$(broker_marks)
control_exits=""
for i in 1 2; do
  gh_as b "p3d-control-$i" api "repos/$OWNER/$REPOSITORY"
  control_exits+="$gh_status/$(route_of) "
done
control_reads=$(reads_between "$control_stand")
control_lines=$(broker_calls_between "$control_marks" "" "/repos/$OWNER/$REPOSITORY")
control_why=$(shared_why "$control_reads" "$control_lines" 2 shared "$p3b_tokens" b)
observe p3d "control: b's gh files: $rendered; its keeper exited $control_kept; its release's targets $(release_field b "$OWNER" '.targets | join(" ")')"
observe p3d "control: b's two reads exited and took the routes: $control_exits; the stand's reads: $(reads_brief "$control_reads"); the brokers' call lines: $(lines_brief "$control_lines")"
observe p3d "control: the check says: ${control_why:-nothing failed}"
if [ "$p3d_exits" != "0/airlock 0/airlock " ]; then
  fail p3d "b's reads exited and took the routes $p3d_exits; want 0 and airlock each"
elif [ -n "$p3d_why" ]; then
  fail p3d "$p3d_why"
elif [ "$control_kept" != 0 ] || [ "$control_exits" != "0/airlock 0/airlock " ] ||
  [ "$(release_field b "$OWNER" '.targets | join(" ")')" != "$OWNER/other $OWNER/$REPOSITORY" ]; then
  fail p3d "the control's keeper exited $control_kept and its reads $control_exits under targets $(release_field b "$OWNER" '.targets | join(" ")'); want 0, two airlock reads, and $OWNER/other $OWNER/$REPOSITORY"
elif [[ "$control_why" != "the stand recorded a charged 200 under "* ]]; then
  fail p3d "the control did not fail for a charged 200 under a new scope token, so p3d's check cannot tell a shared token from another (${control_why:-it passed})"
else
  ok p3d
fi

# --- p4 ---
begin p4
p4_marks=$(broker_marks)
p4_s=$(curl -fsS "$AIRLOCK_S_RECORDS" | jq length)
gh_as a p4 api "repos/$OWNER/$REPOSITORY/actions/jobs/1/logs"
p4_body=$(cat "$outputs/p4.out")
p4_at_s=$(curl -fsS "$AIRLOCK_S_RECORDS" | jq -c --argjson from "$p4_s" '[.[$from:][] | {method, path}]')
p4_lines=$(broker_calls_between "$p4_marks")
observe p4 "a's legion gh exited $gh_status and printed [$p4_body]; its call line: $(said); its stderr: $(gh_err p4)"
observe p4 "S was sent: $p4_at_s"
observe p4 "the brokers' call lines: $(jq -c 'map({broker, host, path, upstream_status})' <<<"$p4_lines")"
if [ "$gh_status" != 0 ] || [ "$p4_body" != "the s stand-in answered" ]; then
  fail p4 "a's legion gh exited $gh_status and printed [$p4_body]; want 0 and S's own body"
elif [ "$(jq --arg path "/logs/$OWNER/$REPOSITORY/1" '[.[] | select(.method == "GET" and .path == $path)] | length' <<<"$p4_at_s")" != 1 ]; then
  fail p4 "S was sent $p4_at_s; want the one GET of the log"
elif [ "$(jq '[.[] | select(.host != "api.github.com" and .host != "github.com" and .host != "uploads.github.com")] | length' <<<"$p4_lines")" != 0 ]; then
  fail p4 "a broker logged a call to a host of none of GitHub's names, which is S"
elif [ "$(jq --arg path "/repos/$OWNER/$REPOSITORY/actions/jobs/1/logs" '[.[] | select(.path == $path and .upstream_status == 302)] | length' <<<"$p4_lines")" != 1 ]; then
  fail p4 "no broker logged the log's API read with upstream_status 302, so the read did not go through the airlock"
else
  ok p4
fi

# --- p5 ---
begin p5
render a LEGION-301 "$OWNER/$REPOSITORY" 1
p5_rendered=$rendered
keep a
p5_kept=$keep_status
p5_stand=$(calls_count)
p5_marks=$(broker_marks)
gh_as a p5 api "repos/$OWNER/$REPOSITORY"
p5_reads=$(reads_between "$p5_stand")
p5_lines=$(broker_calls_between "$p5_marks" "" "/repos/$OWNER/$REPOSITORY")
p5_lease=$(lease_sha a)
observe p5 "a's gh files after the rollback: $p5_rendered; its keeper exited $p5_kept"
observe p5 "a's mirror holds for $OWNER: release [$(release_field a "$OWNER" .grant_id)], attempt [$(attempt_of a "$OWNER")]"
observe p5 "a's legion gh: $(said); the stand's reads: $(reads_brief "$p5_reads"); the lease ${p5_lease:0:12}...; the brokers' call lines: $(lines_brief "$p5_lines")"
if [ "$p5_kept" != 0 ] || [[ "$p5_rendered" != *"carries no marker"* ]] || [[ "$p5_rendered" == *"carries the marker"* ]]; then
  fail p5 "the rollback left the gh files [$p5_rendered] and the keeper exited $p5_kept; want no marker and 0"
elif [ -n "$(release_field a "$OWNER" .grant_id)" ] || [ -n "$(attempt_of a "$OWNER")" ]; then
  fail p5 "a's mirror still holds $OWNER after the keeper's tick"
elif [ "$gh_status" != 0 ] || [ "$(jq -r '"\(.route) \(.marked) \(.armed)"' <<<"${gh_line:-null}")" != "direct false true" ]; then
  fail p5 "a's legion gh said $(said); want exit 0, route direct, marked false, armed true"
elif [ "$(jq -c 'map(.token_sha256)' <<<"$p5_reads")" != "[\"$p5_lease\"]" ] || [ "$(jq length <<<"$p5_lines")" != 0 ]; then
  fail p5 "the read reached the stand as $(reads_brief "$p5_reads") with $(jq length <<<"$p5_lines") broker lines; want one read under the projection's lease and none"
else
  ok p5
fi

# --- p6 ---
begin p6
p6_lease=$(lease_of b)
gh_as b p6-token auth token
p6_token_status=$gh_status
p6_token=$(tr -d '\n' <"$outputs/p6-token.out")
gh_as b p6-status auth status --show-token
p6_status_status=$gh_status
# gh prints the status on standard output or on standard error by its version; both are read here,
# and neither is kept.
p6_shown=no
if grep -qF -- "$p6_lease" "$outputs/p6-status.out" "$outputs/p6-status.err"; then p6_shown=yes; fi
p6_marks=$(broker_marks)
p6_stand=$(calls_count)
gh_as b p6-clone repo clone "$OWNER/$REPOSITORY" "$work/clone"
p6_clone_status=$gh_status
p6_head=$(git -C "$work/clone" rev-parse HEAD 2>/dev/null || true)
p6_lines=$(broker_calls_between "$p6_marks")
p6_git=$(calls_since "$p6_stand" | jq -sc --arg lease "$(sha "$p6_lease")" '[.[] | select(.host == "github.com") | {path, status, lease: (.token_sha256 == $lease)}]')
observe p6 "b's auth token exited $p6_token_status and printed a token whose SHA-256 is $(sha "$p6_token" | cut -c1-12)...; b's lease is $(sha "$p6_lease" | cut -c1-12)..."
observe p6 "b's auth status --show-token exited $p6_status_status and printed the lease: $p6_shown"
observe p6 "b's repo clone exited $p6_clone_status, HEAD ${p6_head:-none}; its stderr: $(gh_err p6-clone)"
observe p6 "the stand's calls to github.com: $p6_git; the brokers' call lines: $(jq -c 'map({broker, host, path, upstream_status})' <<<"$p6_lines")"
if [ "$p6_token_status" != 0 ] || [ "$(sha "$p6_token")" != "$(sha "$p6_lease")" ]; then
  fail p6 "auth token exited $p6_token_status and printed another token than b's projection's lease"
elif [ "$p6_status_status" != 0 ] || [ "$p6_shown" != yes ]; then
  fail p6 "auth status --show-token exited $p6_status_status and printed the lease: $p6_shown; want 0 and yes"
elif [ "$p6_clone_status" != 0 ] || [ -z "$p6_head" ]; then
  fail p6 "repo clone exited $p6_clone_status with HEAD ${p6_head:-none}; want 0 and the repository's commit"
elif [ "$(jq '[.[] | select(.host == "github.com")] | length' <<<"$p6_lines")" != 0 ]; then
  fail p6 "a broker logged a call to github.com, so gh's git went through the airlock"
elif [ "$(jq '[.[] | select(.lease)] | length' <<<"$p6_git")" = 0 ]; then
  fail p6 "the stand recorded no git call under b's lease"
else
  ok p6
fi

# --- p7 and p7b: role c is enrolled while the brokers serve, then both brokers stop. ---
start_role c LEGION-303 "$OWNER/$REPOSITORY"
# drill <stop|start>: the stack's brokers' drill (dev-airlock.sh), waited for by its own log line.
drill() {
  local signal=USR1 line="dev-airlock: drill: every broker stopped" before
  if [ "$1" = start ]; then signal=USR2 line="dev-airlock: drill: every broker started again"; fi
  before=$(grep -cF -- "$line" "$stack_log" || true)
  kill "-$signal" "$stack_pid"
  for _ in $(seq 1 180); do
    [ "$(grep -cF -- "$line" "$stack_log" || true)" -gt "$before" ] && return 0
    kill -0 "$stack_pid" 2>/dev/null || unknown "the stack ended during its brokers' drill"
    sleep 1
  done
  unknown "the stack's brokers' drill did not $1 them within three minutes"
}
# b's gh files are refreshed, as the daemon's refresh tick refreshes them, so p7's direct read
# below goes under a lease well inside its 5m30s however long role c's start took.
render b LEGION-302 "$OWNER/$REPOSITORY $OWNER/other"
drill stop
keep c
p7b_down_kept=$keep_status
p7b_down_attempt=$(attempt_of c "$OWNER")
p7_stand=$(calls_count)
gh_as b p7-down api "repos/$OWNER/$REPOSITORY"
p7_down="$gh_status $(said)"
p7_down_route=$(route_of)
p7_down_reads=$(reads_between "$p7_stand")
gh_as c p7b-down api "repos/$OWNER/$REPOSITORY"
p7b_down="$gh_status $(said) in $gh_ms ms"
p7b_down_ok=no
if [ "$gh_status" = 0 ] && [ "$(jq -r '"\(.route) \(.armed)"' <<<"${gh_line:-null}")" = "direct-fallback true" ] && [ "$gh_ms" -lt 2000 ]; then p7b_down_ok=yes; fi
drill start
p7_stand=$(calls_count)
p7_marks=$(broker_marks)
gh_as b p7-up api "repos/$OWNER/$REPOSITORY"
p7_up="$gh_status $(said)"
p7_up_route=$(route_of)
p7_up_why=$(carried_why "$(reads_between "$p7_stand")" "$(broker_calls_between "$p7_marks" "" "/repos/$OWNER/$REPOSITORY")" b)
keep c
p7b_up_kept=$keep_status
p7b_up_attempt=$(attempt_of c "$OWNER")
p7b_stand=$(calls_count)
p7b_marks=$(broker_marks)
gh_as c p7b-up api "repos/$OWNER/$REPOSITORY"
p7b_up="$gh_status $(said)"
p7b_up_route=$(route_of)
p7b_up_why=$(carried_why "$(reads_between "$p7b_stand")" "$(broker_calls_between "$p7b_marks" "" "/repos/$OWNER/$REPOSITORY")" c)

begin p7
observe p7 "with both brokers stopped, b's legion gh: $p7_down; the stand's reads: $(reads_brief "$p7_down_reads"), b's lease $(lease_sha b | cut -c1-12)..."
observe p7 "once they were started again: $p7_up; the check of its broker line says: ${p7_up_why:-it holds}"
if [ "${p7_down%% *}" != 0 ] || [ "$p7_down_route" != direct-fallback ]; then
  fail p7 "with both brokers stopped b's read said $p7_down; want exit 0 and route direct-fallback"
elif [ "$(jq -c 'map(.token_sha256)' <<<"$p7_down_reads")" != "[\"$(lease_sha b)\"]" ]; then
  fail p7 "with both brokers stopped the stand recorded $(reads_brief "$p7_down_reads"); want one read under b's lease"
elif [ "${p7_up%% *}" != 0 ] || [ "$p7_up_route" != airlock ] || [ -n "$p7_up_why" ]; then
  fail p7 "once the brokers were back b's read said $p7_up (${p7_up_why:-}); want exit 0 through the airlock"
else
  ok p7
fi

begin p7b
observe p7b "role c's gh files: $(sed -nE 's/^ *pod_airlock_live_test\.go:[0-9]+: (.* carries .*)$/\1/p' "$evidence"/render-*-c.log | paste -sd ';' -)"
observe p7b "with both brokers stopped, c's keeper exited $p7b_down_kept with the attempt $p7b_down_attempt; c's legion gh: $p7b_down"
observe p7b "once they were started again, c's keeper exited $p7b_up_kept with the attempt $p7b_up_attempt; c's legion gh: $p7b_up; the check of its broker line says: ${p7b_up_why:-it holds}"
p7b_why=$(released_as_self c "$OWNER")
if [ "$(jq -r '.outcome // "none"' <<<"${p7b_down_attempt:-null}")" != failed ]; then
  fail p7b "with both brokers stopped c's keeper exited $p7b_down_kept with the attempt ${p7b_down_attempt:-none}; want the attempt recorded failed"
elif [ "$p7b_down_ok" != yes ]; then
  fail p7b "with both brokers stopped c's read said $p7b_down; want exit 0, direct-fallback, armed true, in under 2000 ms"
elif [ "$p7b_up_kept" != 0 ] || [ -n "$p7b_why" ]; then
  fail p7b "once the brokers were back c's keeper exited $p7b_up_kept (${p7b_why:-}); want 0, the release held as the broker holds it"
elif [ "${p7b_up%% *}" != 0 ] || [ "$p7b_up_route" != airlock ] || [ -n "$p7b_up_why" ]; then
  fail p7b "once the brokers were back c's read said $p7b_up (${p7b_up_why:-}); want exit 0 through the airlock"
else
  ok p7b
fi

# --- p8 ---
begin p8
p8_keys=$(role_var a AGENT_SECRETS_KEY_DIR)
p8_owners="$OWNER/$REPOSITORY globex/gadget initech/thing"
render a LEGION-301 "$p8_owners"
observe p8 "a's gh files for three owners: $rendered"
p8_kept=""
p8_tick() { # <what>: one keeper tick of a's under the forced renewal, and each owner's release after it
  keep a --ttl 70m --renew-before 69m
  p8_kept+="$keep_status "
  local owner
  for owner in "$OWNER" globex initech; do
    observe p8 "$1: $owner's release $(release_field a "$owner" '"\(.grant_id) until \(.expires_at), targets \(.targets | join(" "))"'), attempt $(attempt_of a "$owner")"
  done
}
p8_tick "the first tick"
p8_first_globex=$(release_field a globex .grant_id)
p8_first_initech=$(release_field a initech .grant_id)
p8_first_end=$(release_field a globex .expires_at)
p8_first_acme=$(release_field a "$OWNER" .grant_id)
sleep 61
p8_tick "a minute later, under 69 minutes of 70 left"
render a LEGION-301 "$OWNER/$REPOSITORY $OWNER/other globex/gadget initech/thing"
p8_tick "after acme's targets changed"
p8_used=$(df -k --output=used "$p8_keys" | tail -n 1 | tr -d ' ')
p8_self=0
as_role a "$agent_secrets_bin" self >/dev/null 2>&1 || p8_self=$?
p8_listing=$(find "$p8_keys" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | paste -sd ' ' -)
observe p8 "the ticks exited $p8_kept; the key directory uses $p8_used KiB and holds [$p8_listing]; agent-secrets self exited $p8_self"
if [ "$p8_kept" != "0 0 0 " ]; then
  fail p8 "a's keeper ticks exited $p8_kept; want 0 each"
elif [ -z "$p8_first_globex" ] || [ -z "$p8_first_initech" ] || [ -z "$p8_first_acme" ]; then
  fail p8 "the first tick left a's mirror without a release of each of the three owners"
elif [ "$(release_field a globex .grant_id)" = "$p8_first_globex" ] || [ "$(release_field a initech .grant_id)" = "$p8_first_initech" ] ||
  [ "$(jq -rn --arg a "$(release_field a globex .expires_at)" --arg b "$p8_first_end" '($a | sub("\\.[0-9]+"; "") | fromdateiso8601) > ($b | sub("\\.[0-9]+"; "") | fromdateiso8601)')" != true ]; then
  fail p8 "globex's or initech's grant was not renewed by a successor that ends later"
elif [ "$(release_field a "$OWNER" '.targets | join(" ")')" != "$OWNER/other $OWNER/$REPOSITORY" ] || [ "$(release_field a "$OWNER" .grant_id)" = "$p8_first_acme" ]; then
  fail p8 "acme's release did not follow its targets' change to $OWNER/other and $OWNER/$REPOSITORY"
elif [ "$p8_used" -gt 16 ] || [[ "$p8_listing" == *.capture-* ]]; then
  fail p8 "the key directory uses $p8_used KiB and holds [$p8_listing]; want at most 16 KiB and no capture's directory"
elif [ "$p8_self" != 0 ]; then
  fail p8 "agent-secrets self exited $p8_self in a's session after the ticks"
else
  ok p8
fi

# --- p9: the control of p2. ---
begin p9
p9_grant=$(release_field a "$OWNER" .grant_id)
[ -n "$p9_grant" ] || unknown "a's mirror holds no $OWNER release for p9 to take out"
rm "$(mirror_of a)/current/$OWNER.json"
p9_stand=$(calls_count)
p9_marks=$(broker_marks)
gh_as a p9 api "repos/$OWNER/$REPOSITORY"
p9_why=$(carried_why "$(reads_between "$p9_stand")" "$(broker_calls_between "$p9_marks" "" "/repos/$OWNER/$REPOSITORY")" a "$p9_grant")
observe p9 "with a's $OWNER release taken out of its mirror, a's legion gh: $(said); p2's check says: ${p9_why:-it holds}"
if [ "$gh_status" != 0 ] || [ "$(route_of)" != direct-fallback ]; then
  fail p9 "a's legion gh said $(said); want exit 0 on direct-fallback"
elif [[ "$p9_why" != "no broker logged one call line for the read"* ]]; then
  fail p9 "p2's check did not fail on the broker's line for a read that went direct (${p9_why:-it held}), so it reads the route the relay reports and not the broker"
else
  ok p9
fi

calls >"$evidence/github-calls.json" || true
if [ "$failures" -ne 0 ]; then
  echo "pod-airlock: $failures of 17 checks failed"
  exit 1
fi
echo "pod-airlock: all 17 checks passed"
