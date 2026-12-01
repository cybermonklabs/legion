#!/usr/bin/env bash
# packages/envoy/scripts/dev-airlock.test.sh
#
# Proves what dev-airlock.sh's own shell driver decides, with no real Postgres, no real network
# bind and no Go build: fakes `psql`, `curl` and `go` on PATH, where the fake `go build -o
# <path> ./cmd/<pkg>` installs a stub at <path> rather than compiling. The stubs stand in for
# every process the stack starts - dev-oidc-issuer, the broker, agent-secrets and
# dev-airlock-stands in its three modes - and each records what it was given, so the assertions
# below read the stack's own decisions rather than a broker's behaviour. The broker's own
# airlock lives in Go and has its own rows; what lives in this script is which processes are
# started, with which settings, behind which address, and what is stopped at the end.
#
# dev-airlock.sh runs scripts/dev-broker.sh for Postgres, the issuer and the binaries, so that
# script runs here too, against the same fakes and under DEV_BROKER_POSTGRES_URL (its no-Docker
# branch, the one a Legion pod takes). `jq` is real: the stack reads the stands' JSON report
# with it, and a fake would prove nothing about that reading.
#
# It asserts, one PASS line each: that the run's work directory, and dev-broker.sh's own, are
# under TMPDIR; that it builds no binary of its own, running the dev-airlock-stands that
# dev-broker.sh built instead; that two broker processes are started, each with the
# whole BROKER_AIRLOCK_* block and both on one database; that every broker is given the model
# judge - the six BROKER_JUDGE_* settings and the metadata host its own credential is minted at;
# that the judge's five human-tier secrets are in the store, tagged as they must be for it to
# decide three of them, leave the fourth and refuse the administrator's fifth; that the profiles
# file is in the kinds form - every kind with a host, no profile with a proxy object, every
# secret but the plain github-app source behind a kind of the file by its proxy tag - and holds
# every github-app secret's profile with a github block on each; that the anthropic kind is the
# spec's, its two anthropic-federation secrets tagged and bound as k47 reads them, the minter
# pointed at the iam and token exchange stands and the Admin API stand on api.anthropic.com; that
# the banner exports the stands' records, the route a check sets the model's answer at, the two
# issues the Dispatch stand holds and the anthropic stands' routes; that every broker,
# dev-broker.sh's own included, binds its metrics on a port the system picks; that a run in a pod
# starts its airlock brokers with
# KUBERNETES_SERVICE_HOST empty, as local processes outside the pod's cluster;
# that one front stands over the two API ports and one over the two proxy ports, and that both
# brokers name those fronts as their public and proxy URLs; that --keep-values, --no-kind,
# --idle-seconds and --judge-skip-checks reach the brokers' environment and --one-broker starts
# one; that the pod session's enrolment id is written beside its key where
# AGENT_SECRETS_KEY_DIR names it; that the session's renewer runs against the API front with that
# key directory and the pod's token file; that --slack-limit gives both brokers the Dispatch
# stand's project-access settings and the person's pod operator, serves the stands the
# project-access file and the Slack stand and the store the Slack token, enrols and renews the
# person's pod naming PRIV, mints that pod's token again when the minter's sleep ends, and leaves
# no process of its own behind, while a run without it does none of that even when its
# environment holds the three broker settings the flag sets; that a usage error exits 2; that the
# cleanup stops every process the run started, the renewer among them, and drops the database it
# created; and that the password DEV_BROKER_POSTGRES_URL carries reaches every psql call in
# PGPASSWORD alone, in no argument, and no banner line.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
readonly driver="${project_root}/packages/envoy/scripts/dev-airlock.sh"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
readonly fake_bin_dir="${temporary_dir}/bin"
# The TMPDIR each run is given: every directory the stack makes must be under it.
readonly run_tmpdir="${temporary_dir}/tmp"
mkdir -p "$fake_bin_dir" "$run_tmpdir"

driver_pid=""
cleanup() {
  if [[ -n "$driver_pid" ]] && kill -0 "$driver_pid" 2>/dev/null; then
    kill -TERM "$driver_pid" 2>/dev/null || true
    wait "$driver_pid" 2>/dev/null || true
  fi
  # A stub that outlived its run would hold a port and a process slot for the next one.
  if [[ -f "${temporary_dir}/pids" ]]; then
    while read -r pid; do
      kill -KILL "$pid" 2>/dev/null || true
    done <"${temporary_dir}/pids"
  fi
  rm -rf "$temporary_dir"
}
trap cleanup EXIT

# --- Fake psql: records every call to DEV_AIRLOCK_TEST_PSQL_CALLS, which both dev-broker.sh's
# and dev-airlock.sh's admin calls land in, and the PGPASSWORD each call was given, one line per
# call, to DEV_AIRLOCK_TEST_PSQL_PASSWORDS when that is set, and answers `select
# current_database()` with the database the URL in its first argument connects to, as libpq
# does. ---
cat >"${fake_bin_dir}/psql" <<'EOF'
#!/usr/bin/env bash
printf 'psql %s\n' "$*" >>"${DEV_AIRLOCK_TEST_PSQL_CALLS:?}"
if [[ -n "${PGPASSWORD+set}" ]]; then
  printf 'PGPASSWORD=%s\n' "$PGPASSWORD"
else
  printf 'PGPASSWORD unset\n'
fi >>"${DEV_AIRLOCK_TEST_PSQL_PASSWORDS:-/dev/null}"
if [[ -n "${DEV_AIRLOCK_TEST_DROP_FAILS:-}" && "$*" == *"drop database"* ]]; then
  echo 'psql: error: connection to server failed: Connection refused' >&2
  exit 2
fi
if [[ "$*" == *"select current_database()"* ]]; then
  url=$1
  path=${url%%\?*}
  printf '%s\n' "${path##*/}"
fi
exit 0
EOF
chmod +x "${fake_bin_dir}/psql"

# --- Fake curl: dev-broker.sh registers its exchange pod and polls its own /healthz, and
# dev-airlock.sh polls the API front's. Record each URL and answer at once, so no readiness loop
# ever opens a socket. The issuer's mint route, which --slack-limit asks for the person's pod
# token, answers a token as the real one does. ---
cat >"${fake_bin_dir}/curl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${DEV_AIRLOCK_TEST_CURL_CALLS:?}"
if [[ "$*" == */_dev/mint* ]]; then
  printf '{"token": "fake-token-for-the-person-pod"}\n'
fi
exit 0
EOF
chmod +x "${fake_bin_dir}/curl"

# --- Fake go: "go build -o <path> ./cmd/<pkg>" installs a stub at <path>. Each stub that stays
# alive writes its own PID to DEV_AIRLOCK_TEST_PIDS first, which is how the cleanup assertion
# below knows what the run started. ---
cat >"${fake_bin_dir}/go" <<'EOF'
#!/usr/bin/env bash
out=""
pkg=""
prev=""
for arg in "$@"; do
  if [[ "$prev" == "-o" ]]; then
    out="$arg"
  fi
  pkg="$arg"
  prev="$arg"
done
case "$pkg" in
  */cipher-helper|*/cipher-devrelay)
    cat >"$out" <<'NOTHING'
#!/usr/bin/env bash
exit 0
NOTHING
    ;;
  */cipher)
    # The stack runs two forms: `keygen --out <dir>`, which makes the session key and prints its
    # thumbprint, which the enrolment sends; and `renew --pod-token-file <file>`, the session's
    # renewer, which records what it was started with and stays alive until it is stopped.
    cat >"$out" <<'AGENTSECRETS'
#!/usr/bin/env bash
case "${1:-}" in
  keygen)
    dir=""
    while [[ $# -gt 0 ]]; do
      if [[ "$1" == --out ]]; then dir="$2"; shift; fi
      shift
    done
    mkdir -p "$dir"
    printf 'a fake session key\n' >"$dir/key.pem"
    printf 'the-session-key-thumbprint\n'
    ;;
  renew)
    printf '%s\n' "$$" >>"${DEV_AIRLOCK_TEST_PIDS:?}"
    printf '%s\n' "$* url=${AGENT_SECRETS_URL:-} key_dir=${AGENT_SECRETS_KEY_DIR:-}" >>"${DEV_AIRLOCK_TEST_RENEW_CALLS:?}"
    exec sleep 999999
    ;;
  *)
    echo "fake agent-secrets: unexpected form $*" >&2
    exit 2
    ;;
esac
AGENTSECRETS
    ;;
  */dev-oidc-issuer)
    # Writes each --token file and logs the line dev-airlock.sh reads each account, the
    # broker's audience and the pod's uid out of, then its own URL, as the real one does. Each
    # --actions-token's request token file is written too, with the line dev-broker.sh reads that
    # run's request URL out of.
    cat >"$out" <<'ISSUER'
#!/usr/bin/env bash
printf '%s\n' "$$" >>"${DEV_AIRLOCK_TEST_PIDS:?}"
actions_runs=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --token)
      spec="$2"
      audience="${spec%%=*}"
      rest="${spec#*=}"
      account="${rest%%=*}"
      file="${rest#*=}"
      printf 'fake-token-for-%s\n' "$account" >"$file"
      echo "dev-oidc-issuer: $file holds $account's token for audience $audience (pod pod-uid-of-${account##*:})" >&2
      ;;
    --code-flow|--sign-in-as) ;;
    --actions-token)
      actions_runs=$((actions_runs + 1))
      repository="${2%%=*}"
      rest="${2#*=}"
      workflow="${rest%%=*}"
      rest="${rest#*=}"
      ref="${rest%%=*}"
      file="${rest#*=}"
      printf 'fake-request-token\n' >"$file"
      echo "dev-oidc-issuer: $file holds the request token of $repository/$workflow@$ref's Actions run (request URL http://127.0.0.1:$$/_actions/token/${actions_runs}?api-version=2.0)" >&2
      ;;
    *)
      echo "fake dev-oidc-issuer: unexpected argument $1" >&2
      exit 2
      ;;
  esac
  shift 2 || exit 2
done
echo "dev-oidc-issuer: issuer listening url=http://127.0.0.1:$$" >&2
exec sleep 999999
ISSUER
    ;;
  */cipherd)
    # Logs the whole of what it was configured with, the model judge's settings included, then
    # the JSON lines the stack reads its addresses from, as the real broker writes them: the
    # API port always, the proxy port only with a profiles file, exactly as the real broker binds a
    # proxy port only for a deployment that has one, and the metrics port always, after both.
    cat >"$out" <<'BROKER'
#!/usr/bin/env bash
printf '%s\n' "$$" >>"${DEV_AIRLOCK_TEST_PIDS:?}"
echo "fake broker: pid=$$ db=${BROKER_DATABASE_URL:-} public=${BROKER_PUBLIC_URL:-} services=${BROKER_SERVICES:-} logins=${BROKER_SERVICE_LOGINS:-} fake_secrets=${BROKER_MEMORY_SECRETS_FILE:-} azure_secret=${BROKER_AZURE_LOGIN_SECRET:-} machine_login=${BROKER_MACHINE_LOGIN_URL:-} metrics=${BROKER_METRICS_LISTEN_ADDR:-}" >&2
echo "fake broker airlock: pid=$$ profiles=${BROKER_PROFILES_FILE:-} proxy_url=${BROKER_AIRLOCK_PROXY_URL:-} ca_cert=${BROKER_AIRLOCK_CA_CERT_FILE:-} ca_key=${BROKER_AIRLOCK_CA_KEY_FILE:-} listen=${BROKER_AIRLOCK_LISTEN_ADDR:-} idle=${BROKER_AIRLOCK_IDLE_SECONDS:-} keep_values=${BROKER_AIRLOCK_TEST_KEEP_VALUES:-} no_kind=${BROKER_AIRLOCK_TEST_NO_KIND:-} github=${BROKER_AIRLOCK_TEST_GITHUB_API_BASE:-} google=${BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL:-} anthropic=${BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL:-} iam=${BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL:-} service_accounts=[${BROKER_SERVICE_ACCOUNT_SECRETS:-}] upstream_ca=${BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE:-} azure_authority=${BROKER_AIRLOCK_TEST_AZURE_AUTHORITY:-} dial_allow=[${BROKER_AIRLOCK_TEST_DIAL_ALLOW:-}] resolve=[${BROKER_AIRLOCK_TEST_RESOLVE:-}] kubernetes_service_host=[${KUBERNETES_SERVICE_HOST-unset}]" >&2
echo "fake broker proxy: pid=$$ profiles=${BROKER_PROFILES_FILE:-} pool=${BROKER_PROXY_CA_POOL:-} test_ca_url=${BROKER_PROXY_TEST_CA_URL:-} clock_file=${BROKER_PROXY_TEST_CLOCK_OFFSET_FILE:-} margin=${BROKER_PROXY_TEST_RENEWAL_MARGIN-unset} release_roots=${BROKER_PROXY_RELEASE_ROOTS_FILE-unset}" >&2
echo "fake broker judge: pid=$$ model_url=${BROKER_JUDGE_MODEL_URL:-} model=${BROKER_JUDGE_MODEL:-} protocol=${BROKER_JUDGE_MODEL_PROTOCOL:-} audience=${BROKER_JUDGE_MODEL_AUDIENCE:-} dispatch=${BROKER_JUDGE_DISPATCH_URL:-} token_file=${BROKER_JUDGE_DISPATCH_TOKEN_FILE:-} skip_checks=${BROKER_JUDGE_TEST_SKIP_CHECKS:-} metadata_host=${GCE_METADATA_HOST:-}" >&2
echo "fake broker projects: pid=$$ profiles=${BROKER_PROFILES_FILE:-} project_access_url=[${BROKER_PROJECT_ACCESS_URL-unset}] project_access_token_file=[${BROKER_PROJECT_ACCESS_TOKEN_FILE-unset}] pod_operators=[${BROKER_POD_OPERATORS-unset}] logins=[${BROKER_SERVICE_LOGINS-}]" >&2
printf '{"time":"2026-01-01T00:00:00Z","severity":"INFO","message":"broker listening","addr":"127.0.0.1:%s"}\n' "$$" >&2
if [[ -n "${BROKER_PROFILES_FILE:-}" ]]; then
  printf '{"time":"2026-01-01T00:00:00Z","severity":"INFO","message":"airlock proxy listening","addr":"127.0.0.1:1%s"}\n' "$$" >&2
  printf '{"time":"2026-01-01T00:00:00Z","severity":"INFO","message":"proxy intermediate","serial":"%x","names":"s.airlock.test"}\n' "$$" >&2
fi
printf '{"time":"2026-01-01T00:00:00Z","severity":"INFO","message":"broker metrics listening","addr":"127.0.0.1:2%s"}\n' "$$" >&2
exec sleep 999999
BROKER
    ;;
  */dev-proxy-stands)
    # The three modes the stack drives: the stands, which write the files and the JSON report
    # it reads; the front, which reports the address it bound; and the enrolment, which
    # answers an enrollment id and records what it was asked to enrol.
    cat >"$out" <<'STANDS'
#!/usr/bin/env bash
case "${1:-}" in
  front)
    printf '%s\n' "$$" >>"${DEV_AIRLOCK_TEST_PIDS:?}"
    printf '%s\n' "front $*" >>"${DEV_AIRLOCK_TEST_STANDS_CALLS:?}"
    printf '{"address": "127.0.0.1:%s", "url": "http://127.0.0.1:%s"}\n' "$$" "$$"
    echo "dev-airlock-stands: front listening addr=127.0.0.1:$$" >&2
    exec sleep 999999
    ;;
  enroll-pod)
    printf '%s\n' "enroll-pod $*" >>"${DEV_AIRLOCK_TEST_STANDS_CALLS:?}"
    enrollment="the-pod-enrollment"
    if [[ "$*" == *"--service airlock-person "* ]]; then enrollment="the-person-pod-enrollment"; fi
    printf '{"credential_id": "the-launcher-credential", "enrollment_id": "%s", "lease_expires_at": "2100-01-01T00:00:00Z"}\n' "$enrollment"
    exit 0
    ;;
esac
printf '%s\n' "$$" >>"${DEV_AIRLOCK_TEST_PIDS:?}"
printf '%s\n' "stands $*" >>"${DEV_AIRLOCK_TEST_STANDS_CALLS:?}"
dir=""
prev=""
for arg in "$@"; do
  if [[ "$prev" == --dir ]]; then dir="$arg"; fi
  prev="$arg"
done
mkdir -p "$dir"
printf 'a fake authority certificate\n' >"$dir/ca.crt"
printf 'a fake authority key\n' >"$dir/ca.key"
printf 'a fake proxy test root\n' >"$dir/proxy-root.crt"
printf -- '-----BEGIN RSA PRIVATE KEY-----\na fake GitHub App key\n-----END RSA PRIVATE KEY-----\n' >"$dir/github-app.pem"
cat <<REPORT
{
  "dir": "$dir",
  "ca_cert_file": "$dir/ca.crt",
  "ca_key_file": "$dir/ca.key",
  "proxy_root_file": "$dir/proxy-root.crt",
  "records_url": "http://127.0.0.1:$$",
  "aws_key_id": "AKIASTANDINKEY000000",
  "aws_secret_key": "the-stand-in-aws-secret-access-key",
  "github_app_id": "123456",
  "github_app_key_file": "$dir/github-app.pem",
  "github_commit_sha": "5fd1c0a5a4e3b2c1d0e9f8a7b6c5d4e3f2a1b0c9",
  "model_answer_url": "http://127.0.0.1:$$/answers/model",
  "anthropic_answer_url": "http://127.0.0.1:$$/answers/anthropic",
  "anthropic_tokens_url": "http://127.0.0.1:$$/tokens/anthropic",
  "iam_tokens_url": "http://127.0.0.1:$$/tokens/iam",
  "dispatch_open_issue": "ACME-1353",
  "dispatch_done_issue": "ACME-1200",
  "dispatch_answered_ask": "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b",
  "dispatch_ask_answered_by": "approver@example.test",
  "stands": {
    "s": {"address": "127.0.0.1:1001", "url": "https://127.0.0.1:1001", "records_url": "http://127.0.0.1:$$/records/s"},
    "t": {"address": "127.0.0.1:1002", "url": "https://127.0.0.1:1002", "records_url": "http://127.0.0.1:$$/records/t"},
    "github": {"address": "127.0.0.1:1003", "url": "http://127.0.0.1:1003", "records_url": "http://127.0.0.1:$$/records/github"},
    "github-tls": {"address": "127.0.0.1:1010", "url": "https://127.0.0.1:1010", "records_url": "http://127.0.0.1:$$/records/github-tls"},
    "google": {"address": "127.0.0.1:1004", "url": "http://127.0.0.1:1004", "records_url": "http://127.0.0.1:$$/records/google"},
    "microsoft": {"address": "127.0.0.1:1005", "url": "https://127.0.0.1:1005", "records_url": "http://127.0.0.1:$$/records/microsoft"},
    "aws": {"address": "127.0.0.1:1006", "url": "https://127.0.0.1:1006", "records_url": "http://127.0.0.1:$$/records/aws"},
    "model": {"address": "127.0.0.1:1007", "url": "http://127.0.0.1:1007", "records_url": "http://127.0.0.1:$$/records/model"},
    "dispatch": {"address": "127.0.0.1:1008", "url": "http://127.0.0.1:1008", "records_url": "http://127.0.0.1:$$/records/dispatch"},
    "metadata": {"address": "127.0.0.1:1009", "url": "http://127.0.0.1:1009", "records_url": "http://127.0.0.1:$$/records/metadata"},
    "ca": {"address": "127.0.0.1:1013", "url": "http://127.0.0.1:1013", "records_url": "http://127.0.0.1:$$/records/ca"},
    "anthropic": {"address": "127.0.0.6:443", "url": "https://127.0.0.6:443", "records_url": "http://127.0.0.1:$$/records/anthropic"},
    "anthropic-token": {"address": "127.0.0.1:1011", "url": "http://127.0.0.1:1011", "records_url": "http://127.0.0.1:$$/records/anthropic-token"},
    "iam": {"address": "127.0.0.1:1012", "url": "http://127.0.0.1:1012", "records_url": "http://127.0.0.1:$$/records/iam"}
  }
}
REPORT
echo "dev-airlock-stands: stands listening records=http://127.0.0.1:$$" >&2
exec sleep 999999
STANDS
    ;;
  *)
    echo "fake go: unhandled build target $pkg" >&2
    exit 1
    ;;
esac
chmod +x "$out"
EOF
chmod +x "${fake_bin_dir}/go"

# The server every run is told to use, with a password in its query string: every psql call must
# name the server without it and carry it in PGPASSWORD, and no banner line may print it.
readonly admin_url='postgres://tester@127.0.0.1:5999/postgres?sslmode=disable&password=s3cret%40canary'
readonly log="${temporary_dir}/run.log"
readonly psql_calls="${temporary_dir}/psql-calls"
readonly psql_passwords="${temporary_dir}/psql-passwords"
readonly curl_calls="${temporary_dir}/curl-calls"
readonly stands_calls="${temporary_dir}/stands-calls"
readonly renew_calls="${temporary_dir}/renew-calls"
readonly pids_file="${temporary_dir}/pids"

# run_stack starts dev-airlock.sh in the background with every call file emptied, and sets the
# global driver_pid (never in a subshell: the EXIT trap's kill must see this assignment). It runs
# the stack as a Legion pod does, with the KUBERNETES_SERVICE_HOST Kubernetes sets in every
# container, which the stack's brokers must not inherit.
run_stack() {
  : >"$log"
  : >"$psql_calls"
  : >"$psql_passwords"
  : >"$curl_calls"
  : >"$stands_calls"
  : >"$renew_calls"
  : >"$pids_file"
  PATH="${fake_bin_dir}:${PATH}" TMPDIR="$run_tmpdir" DEV_BROKER_POSTGRES_URL="$admin_url" \
    DEV_AIRLOCK_TEST_PSQL_CALLS="$psql_calls" DEV_AIRLOCK_TEST_PSQL_PASSWORDS="$psql_passwords" \
    DEV_AIRLOCK_TEST_CURL_CALLS="$curl_calls" \
    DEV_AIRLOCK_TEST_STANDS_CALLS="$stands_calls" DEV_AIRLOCK_TEST_PIDS="$pids_file" \
    KUBERNETES_SERVICE_HOST=34.118.224.1 \
    DEV_AIRLOCK_TEST_RENEW_CALLS="$renew_calls" \
    bash "$driver" "$@" >"$log" 2>&1 &
  driver_pid=$!
}

wait_for_ready() {
  for _ in $(seq 1 300); do
    grep -q '^dev-airlock: ready\.$' "$log" 2>/dev/null && return 0
    kill -0 "$driver_pid" 2>/dev/null || break
    sleep 0.1
  done
  cat "$log" >&2
  echo "FAIL: dev-airlock.sh never reached ready" >&2
  exit 1
}

# stop_stack sends the run the signal a Ctrl-C sends it and waits for it to go.
stop_stack() {
  kill -TERM "$driver_pid" 2>/dev/null || true
  for _ in $(seq 1 100); do
    kill -0 "$driver_pid" 2>/dev/null || break
    sleep 0.1
  done
  wait "$driver_pid" 2>/dev/null || true
  driver_pid=""
}

# exported reads one "export NAME=value" line of dev-airlock.sh's own banner: the last such
# line in the log, since dev-broker.sh's banner, printed first, exports some of the same names
# for its own broker.
exported() {
  grep -oE "export $1=[^[:space:]]+" "$log" | tail -n1 | cut -d= -f2- || true
}

# --- The default run: two brokers. The caller's environment holds the three settings
# --slack-limit gives the brokers, as an operator's shell may: a run without the flag must keep
# them off its brokers all the same. ---
BROKER_PROJECT_ACCESS_URL=http://inherited.invalid BROKER_PROJECT_ACCESS_TOKEN_FILE=/inherited/token \
  BROKER_POD_OPERATORS=inherited@example.invalid=system:serviceaccount:inherited:pod run_stack
wait_for_ready

airlock_dir="$(exported AIRLOCK_DIR)"
dev_broker_dir="$(exported DEV_BROKER_DIR)"
if [[ "$airlock_dir" != "$run_tmpdir"/* || "$dev_broker_dir" != "$run_tmpdir"/* ]]; then
  echo "FAIL: the work directories are $airlock_dir and $dev_broker_dir; want both under TMPDIR ($run_tmpdir)" >&2
  exit 1
fi
printf 'PASS: the run keeps its own work directory (%s) and dev-broker.sh'"'"'s (%s) under TMPDIR, never /tmp\n' \
  "$airlock_dir" "$dev_broker_dir"

# The stands binary: dev-broker.sh builds it with the other five, and this run reads that one
# from dev-broker.sh's own bin directory ($BASE_BIN_DIR) rather than compiling the same source
# a second time.
if grep -q 'dev-airlock: building' "$log"; then
  grep 'dev-airlock: building' "$log" >&2
  echo "FAIL: the run builds a binary of its own; dev-broker.sh built all six" >&2
  exit 1
fi
printf 'PASS: the run builds nothing of its own and runs dev-broker.sh'"'"'s dev-airlock-stands (%s)\n' \
  "$dev_broker_dir/bin/dev-airlock-stands"

# Each broker logs one "fake broker airlock:" line naming every BROKER_AIRLOCK_* setting it was
# started with. The airlock stack's brokers are the ones whose profiles file is the one the
# banner exports; dev-broker.sh's own broker reads a profiles file of its own, which is what
# keeps it out of these counts.
profiles_file="$(exported AIRLOCK_PROFILES_FILE)"
mapfile -t airlock_lines < <(grep -o 'fake broker airlock: .*' "$log" | grep -F "profiles=$profiles_file ")
if [[ -z "$profiles_file" || "${#airlock_lines[@]}" -ne 2 ]]; then
  cat "$log" >&2
  echo "FAIL: ${#airlock_lines[@]} broker(s) were started with the airlock's profiles file (${profiles_file:-none exported}); want 2" >&2
  exit 1
fi
stands_ca_cert="$(exported PROXY_STANDS_CA_CERT_FILE)"
proxy_front_url="$(exported AIRLOCK_PROXY_URL)"
api_front_url="$(exported AGENT_SECRETS_URL)"
for line in "${airlock_lines[@]}"; do
  # No mounted authority: each broker takes its intermediate from the ca stand (below).
  for want in "proxy_url=$proxy_front_url" "ca_cert= " "ca_key= " \
    "listen=127.0.0.1:0" "idle=300" "upstream_ca=$stands_ca_cert " "keep_values=false" "no_kind=false" \
    "azure_authority=microsoft.airlock.test "; do
    if [[ "$line" != *"$want"* ]]; then
      echo "FAIL: a broker was started without $want: $line" >&2
      exit 1
    fi
  done
  for want in 's.airlock.test:443' 't.airlock.test:443' 'microsoft.airlock.test:443' \
    'azure-resource.airlock.test:443' 'aws.airlock.test:443' 'api.anthropic.com:443'; do
    if [[ "$line" != *"dial_allow="*"$want"* ]]; then
      echo "FAIL: a broker may not dial the stand-in at $want: $line" >&2
      exit 1
    fi
  done
  for want in 's.airlock.test=127.0.0.2' 'api.anthropic.com=127.0.0.6'; do
    if [[ "$line" != *'resolve='*"$want"* ]]; then
      echo "FAIL: a broker is not told $want: $line" >&2
      exit 1
    fi
  done
done
printf 'PASS: two broker processes are started, each with the profiles file and the whole BROKER_AIRLOCK_* block (proxy URL, no mounted authority, idle limit, the stand-ins, the token authority the azure exchange is held to and the addresses it may dial, the Admin API stand at api.anthropic.com among them)\n'

# The proxy's chain: each broker names the pool, sends its requests to the ca stand the report
# names, and dates its certificates by the clock file, which holds 0s, with no renewal margin of
# its own and no release roots; the stand reads the same clock file; the stand's policy, applied
# before the brokers start, names every bound host of the profiles file; and the file a client
# trusts holds the proxy's test root and the stands' authority.
ca_url="$(exported PROXY_CA_URL)"
clock_file="$(exported PROXY_CLOCK_OFFSET_FILE)"
mapfile -t proxy_lines < <(grep -o 'fake broker proxy: .*' "$log" | grep -F "profiles=$profiles_file ")
if [[ "${#proxy_lines[@]}" -ne 2 || "$ca_url" != http://127.0.0.1:1013 ]]; then
  echo "FAIL: ${#proxy_lines[@]} broker(s) logged their proxy settings and the ca stand is exported as ${ca_url:-nothing}; want 2 and http://127.0.0.1:1013" >&2
  exit 1
fi
for line in "${proxy_lines[@]}"; do
  for want in "pool=$(exported PROXY_CA_POOL) " "test_ca_url=$ca_url " "clock_file=$clock_file " "margin=unset " "release_roots=unset"; do
    if [[ "$line" != *"$want"* ]]; then
      echo "FAIL: a broker's proxy was started without $want: $line" >&2
      exit 1
    fi
  done
done
if [[ "$(cat "$clock_file" 2>/dev/null)" != 0s ]] || ! grep -q -- "--clock-offset-file $clock_file" "$stands_calls"; then
  echo "FAIL: the clock file $clock_file holds [$(cat "$clock_file" 2>/dev/null)] and the stands were started [$(grep '^stands ' "$stands_calls")]; want 0s, read by the stands too" >&2
  exit 1
fi
policy_call="$(grep -F "$ca_url/policy" "$curl_calls" || true)"
for want in '"names":["api.anthropic.com","aws.airlock.test","azure-resource.airlock.test","microsoft.airlock.test","s.airlock.test"]' '-X POST'; do
  if [[ "$policy_call" != *"$want"* ]]; then
    echo "FAIL: the ca stand's policy call is [${policy_call:-none}]; want it to carry $want" >&2
    exit 1
  fi
done
trust="$(cat "$(exported AIRLOCK_CA_CERT_FILE)" 2>/dev/null || true)"
if [[ "$trust" != *'a fake proxy test root'* || "$trust" != *'a fake authority certificate'* || "$(exported PROXY_ROOT_FILE)" != */proxy-root.crt ]]; then
  echo "FAIL: AIRLOCK_CA_CERT_FILE holds [$trust] and PROXY_ROOT_FILE is $(exported PROXY_ROOT_FILE); want both roots in the one and the test root alone in the other" >&2
  exit 1
fi
printf 'PASS: each broker takes its intermediate from the ca stand (pool, stand URL and the clock file at 0s, which the stand reads too), the stand'"'"'s policy names every bound host before the brokers start, and a client of the stack trusts both roots\n'

# The profiles file, in the kinds form: no profile carries a proxy object (this stack holds no
# dpop capability), every kind names a host (the broker refuses one that names none), and every
# secret of the store is behind the proxy by a proxy tag naming a kind of the file but one, the
# plain github-app source a control needs released as its value. Every github-app secret of the
# store is a profile's (the broker refuses one no profile names), each with a github block of the
# account its github-owners tag names: AIRLOCK_GITHUB_APP's own, behind the proxy by its source's
# tag, and AIRLOCK_PLAIN_GITHUB, whose source has no tag.
store_file="$(exported AIRLOCK_MEMORY_SECRETS_FILE)"
github_profiles="$(jq -r --slurpfile store "$store_file" '
  ($store[0].secrets | map({key: (.name | sub("^example/agent-secrets/"; "")), value: (.tags.proxy // "no-proxy")}) | from_entries) as $tag
  | [.profiles[] | select(.github != null)
     | "\(.name) \(.source // .name) \(.github.accounts | join(",")) \($tag[(.source // .name) | ascii_downcase | gsub("_"; "-")] // "no-proxy")"]
  | join("; ")' "$profiles_file" 2>/dev/null || true)"
proxy_objects="$(jq -r '[.profiles[] | select(has("proxy")) | .name] | join(" ")' "$profiles_file" 2>/dev/null || echo unread)"
hostless="$(jq -r '[(.kinds // [])[] | select((.hosts // []) | length == 0) | .name] | join(" ")' "$profiles_file" 2>/dev/null || echo unread)"
undeclared="$(jq -r --slurpfile profiles "$profiles_file" '($profiles[0].kinds | map(.name)) as $kinds
  | [.secrets[] | select(.tags.proxy != null) | select(.tags.proxy as $k | $kinds | index($k) | not) | .name | sub("^.*/"; "")] | join(" ")' "$store_file" 2>/dev/null || echo unread)"
untagged="$(jq -r '[.secrets[] | select(.tags.proxy == null) | .name | sub("^.*/"; "")] | join(" ")' "$store_file" 2>/dev/null || echo unread)"
store_apps="$(jq -r '[.secrets[] | select(.tags.type == "github-app") | .name | sub("^example/agent-secrets/"; "")] | join(" ")' "$store_file" 2>/dev/null || true)"
if [[ "$github_profiles" != "AIRLOCK_GITHUB_APP AIRLOCK_GITHUB_APP acme-org ghapp; AIRLOCK_PLAIN_GITHUB AIRLOCK_PLAIN_GITHUB_APP acme-org no-proxy" ]] \
  || [[ "$store_apps" != "airlock-github-app airlock-plain-github-app" ]] || [[ -n "$proxy_objects" ]] || [[ -n "$hostless" ]] \
  || [[ -n "$undeclared" ]] || [[ "$untagged" != "airlock-plain-github-app" ]]; then
  echo "FAIL: the profiles file's GitHub profiles are [${github_profiles:-unread}] for the store's github-app secrets [${store_apps:-none}]; profiles with a proxy object [${proxy_objects}], host-less kinds [${hostless}], secrets whose proxy tag names no kind of the file [${undeclared}], secrets with no proxy tag [${untagged}]; want AIRLOCK_GITHUB_APP's own behind kind ghapp and AIRLOCK_PLAIN_GITHUB of the untagged airlock-plain-github-app, no proxy object, every kind with a host, and every secret but airlock-plain-github-app tagged with a kind of the file" >&2
  exit 1
fi
printf 'PASS: the profiles file is in the kinds form: every kind names a host, no profile has a proxy object, every secret but the plain github-app source is behind a kind of the file by its proxy tag, and the github-app secret is served as its own profile behind kind ghapp and as AIRLOCK_PLAIN_GITHUB with no proxy\n'

# The run above was started as a pod's, with KUBERNETES_SERVICE_HOST set. A broker with an airlock
# that sees it is a broker in a cluster and refuses to start without that cluster's ranges, which a
# pod cannot read; the stack's brokers are local processes, so each is started with it empty.
for line in "${airlock_lines[@]}"; do
  if [[ "$line" != *'kubernetes_service_host=[]'* ]]; then
    echo "FAIL: a broker of the stack was not started with KUBERNETES_SERVICE_HOST empty: $line" >&2
    exit 1
  fi
done
printf 'PASS: a run in a pod starts both brokers with KUBERNETES_SERVICE_HOST empty, as local processes outside its cluster\n'

# The model judge, on every broker that has an airlock: the six settings and the metadata host,
# each the address or the name the banner exported. dev-broker.sh's own broker configures no
# judge, which is what its empty model_url keeps out of these lines.
mapfile -t judge_lines < <(grep -o 'fake broker judge: .*' "$log" | grep -v 'model_url= ')
if [[ "${#judge_lines[@]}" -ne 2 ]]; then
  cat "$log" >&2
  echo "FAIL: ${#judge_lines[@]} broker(s) were started with a model judge; want 2" >&2
  exit 1
fi
model_url="$(exported AIRLOCK_MODEL_URL)"
model_answer_url="$(exported AIRLOCK_MODEL_ANSWER_URL)"
dispatch_url="$(exported AIRLOCK_DISPATCH_URL)"
dispatch_token_file="$(exported AIRLOCK_DISPATCH_TOKEN_FILE)"
judge_model="$(exported AIRLOCK_JUDGE_MODEL)"
judge_audience="$(exported AIRLOCK_JUDGE_AUDIENCE)"
metadata_url="$(exported AIRLOCK_METADATA_URL)"
for line in "${judge_lines[@]}"; do
  for want in "model_url=$model_url" "model=$judge_model" "protocol=anthropic-messages" \
    "audience=$judge_audience" "dispatch=$dispatch_url" "token_file=$dispatch_token_file" \
    "skip_checks=false" "metadata_host=${metadata_url#http://}"; do
    if [[ "$line" != *"$want"* ]]; then
      echo "FAIL: a broker's judge was started without $want: $line" >&2
      exit 1
    fi
  done
done
if [[ ! -s "$dispatch_token_file" ]]; then
  echo "FAIL: the judge's Dispatch token file ($dispatch_token_file) is empty; the judge reads it at call time, never at boot" >&2
  exit 1
fi
printf 'PASS: every broker is given the model judge (model %s at %s, Dispatch %s, its token file, and the metadata server its own credential is minted at)\n' \
  "$judge_model" "$model_url" "$dispatch_url"

# The judged secrets: their judge tags give the judge seconds of four of them and nothing of the
# fifth, no proxy block names a judge any more, and the memory store holds all five at human tier -
# four the approver's and one owned by nobody - so each waits for a person unless the judge
# decides it first. One of the approver's four is an administrator's secret, which the judge must
# refuse although its judge tag gives it the same seconds: the stack writes that tag on purpose,
# so a check can see the refusal come from the broker and not from a key that left the judge out.
judged_secret="$(exported AIRLOCK_JUDGED_SECRET)"
unjudged_secret="$(exported AIRLOCK_UNJUDGED_SECRET)"
shared_secret="$(exported AIRLOCK_SHARED_SECRET)"
admin_secret="$(exported AIRLOCK_ADMIN_SECRET)"
second_judged_secret="$(exported AIRLOCK_SECOND_JUDGED_SECRET)"
admin_max_grant="$(exported AIRLOCK_ADMIN_MAX_GRANT)"
judge_seconds="$(exported AIRLOCK_JUDGE_SECONDS)"
second_judge_seconds="$(exported AIRLOCK_SECOND_JUDGE_SECONDS)"
fake_secrets="$(exported AIRLOCK_MEMORY_SECRETS_FILE)"
approver="$(exported AIRLOCK_APPROVER)"
for want in "airlock-judged-token=$judge_seconds" "airlock-second-judged-token=$second_judge_seconds" \
  "airlock-shared-token=$judge_seconds" "airlock-admin-token=$judge_seconds" "airlock-unjudged-token=null"; do
  name="${want%=*}"
  seconds="${want#*=}"
  got="$(jq -r --arg name "$name" '.secrets[] | select(.name | endswith($name)) | .tags.judge // "null"' "$fake_secrets")"
  if [[ -z "$seconds" || "$got" != "$seconds" ]]; then
    echo "FAIL: the store's judge tag of $name is ${got:-nothing}; want ${seconds:-a value the banner exported}" >&2
    exit 1
  fi
done
proxy_judges="$(jq -r '[((.kinds // []) + (.profiles // []))[] | select(has("judge") or has("guidance") or ((.proxy | type) == "object" and (.proxy | has("judge") or has("guidance")))) | .name] | join(" ")' "$profiles_file" 2>/dev/null || echo unread)"
if [[ -n "$proxy_judges" ]]; then
  echo "FAIL: the profiles file still sets judge or guidance on [$proxy_judges], which is the key's own tag and which the broker refuses in the file" >&2
  exit 1
fi
guidances="$(jq -r '[.secrets[] | select(.tags.guidance != null) | .name | sub("^.*/"; "")] | join(" ")' "$fake_secrets")"
if [[ "$guidances" != "airlock-judged-token airlock-second-judged-token" ]]; then
  echo "FAIL: the store's guidance tags are on [$guidances]; want the two judge keys of the approver's alone" >&2
  exit 1
fi
for want in "airlock-judged-token=$approver" "airlock-second-judged-token=$approver" "airlock-unjudged-token=$approver" \
  "airlock-shared-token=shared" "airlock-admin-token=$approver"; do
  name="${want%=*}"
  owner="${want#*=}"
  got="$(jq -r --arg name "$name" '.secrets[] | select(.name | endswith($name)) | "\(.tags.owner) \(.tags.tier) \(.tags.type // "none") \(.tags.proxy // "untagged") \(.value | length > 0)"' "$fake_secrets")"
  if [[ "$got" != "$owner human none judged true" ]]; then
    echo "FAIL: the store holds $name as [$got]; want it owned by $owner at human tier, with no type, behind the judged kind and with a value" >&2
    exit 1
  fi
done
# The admin secret's own three tags. The policy refuses an administrator's secret that is not
# human tier, names no requesters or caps no grant (policy.TagRules), so a stack that wrote any
# of them wrong would not serve the name at all and the check that reads the judge's refusal
# would be reading a missing secret instead. The list has to name the service the brokers
# themselves register (BROKER_SERVICES), since that is who the enrolled pod acts for, so the
# name is read off a broker's own line rather than spelled again here.
service="$(grep -o 'fake broker: .*' "$log" | grep -o 'services=[^= ]*' | head -n 1 | cut -d= -f2)"
admin_tags="$(jq -r --arg name "airlock-admin-token" '.secrets[] | select(.name | endswith($name)) | "\(.tags.admin) \(.tags.requesters) \(.tags["max-grant"])"' "$fake_secrets")"
if [[ "$admin_tags" != "true $approver $service $admin_max_grant" ]]; then
  echo "FAIL: the store holds the admin secret's tags as [$admin_tags]; want admin true, requesters naming $approver and the stack's service, and a max-grant of $admin_max_grant" >&2
  exit 1
fi
printf 'PASS: the judge has %s, %s and %s to decide (%s seconds each) and %s (%s seconds), each by its own judge tag, and %s to leave alone, all five human tier, one of them owned by nobody and one of them an administrator'"'"'s secret the judge must refuse (admin true, requesters %s %s, max-grant %s)\n' \
  "$judged_secret" "$shared_secret" "$admin_secret" "$judge_seconds" "$second_judged_secret" "$second_judge_seconds" "$unjudged_secret" \
  "$approver" "$service" "$admin_max_grant"

# The anthropic kind's check (k47) reads this stack: the kind exactly as the spec writes it, the
# two anthropic-federation secrets of an administrator behind it, each bound to its own account,
# the narrowed one with proxy-narrowed=true and one profile of the kind's three rows and the other
# with neither, the minter pointed at the iam and token exchange stands, the Admin API stand on
# its own loopback address under api.anthropic.com's name, and every route a check reads exported.
records_url="$(exported AIRLOCK_RECORDS_URL)"
anthropic_kind="$(jq -c '.kinds[] | select(.name == "anthropic") | {hosts, headers, variables, ways, max_grant, allow}' "$profiles_file" 2>/dev/null || true)"
anthropic_allow='[{"method":"GET","pathPrefix":"/v1/organizations/"},{"method":"POST","pathPrefix":"/v1/organizations/"},{"method":"DELETE","pathPrefix":"/v1/organizations/"}]'
want_kind='{"hosts":["api.anthropic.com"],"headers":["Authorization"],"variables":["ANTHROPIC_ADMIN_TOKEN"],"ways":["mint"],"max_grant":"1h","allow":'"$anthropic_allow"'}'
narrowed="$(exported AIRLOCK_ANTHROPIC_NARROWED_SECRET)"
kind_secret="$(exported AIRLOCK_ANTHROPIC_KIND_SECRET)"
narrowed_account="$(exported AIRLOCK_ANTHROPIC_NARROWED_ACCOUNT)"
kind_account="$(exported AIRLOCK_ANTHROPIC_KIND_ACCOUNT)"
narrowed_profiles="$(jq -c --arg n "$narrowed" '[.profiles[] | select(.name == $n or .source == $n) | .allow]' "$profiles_file" 2>/dev/null || true)"
kind_profiles="$(jq -c --arg n "$kind_secret" '[.profiles[] | select(.name == $n or .source == $n)] | length' "$profiles_file" 2>/dev/null || true)"
anthropic_tags() { # <store slug>
  jq -r --arg name "$1" '.secrets[] | select(.name | endswith("/" + $name))
    | "\(.tags.owner) \(.tags.tier) \(.tags.type) \(.tags.admin) \(.tags["max-grant"]) \(.tags.proxy) \(.tags["proxy-narrowed"] // "none") \(.tags.requesters) \(.value | fromjson | .service_account)"' "$fake_secrets"
}
narrowed_tags="$(anthropic_tags airlock-anthropic-narrowed)"
kind_tags="$(anthropic_tags airlock-anthropic-kind)"
if [[ -z "$anthropic_kind" || "$anthropic_kind" != "$want_kind" ]] || [[ "$narrowed_profiles" != "[$anthropic_allow]" ]] || [[ "$kind_profiles" != 0 ]] \
  || [[ "$narrowed_tags" != "$approver human anthropic-federation true 1h anthropic true $approver $service $narrowed_account" ]] \
  || [[ "$kind_tags" != "$approver human anthropic-federation true 1h anthropic none $approver $service $kind_account" ]]; then
  echo "FAIL: the anthropic kind is [${anthropic_kind:-none}], want [$want_kind]; $narrowed's profiles' allow lists are [${narrowed_profiles:-unread}], want one of the kind's three rows; $kind_secret has ${kind_profiles:-unread} profiles, want 0; their tags are [$narrowed_tags] and [$kind_tags]" >&2
  exit 1
fi
anthropic_token_url="$(exported AIRLOCK_ANTHROPIC_TOKEN_URL)"
iam_url="$(exported AIRLOCK_IAM_URL)"
for line in "${airlock_lines[@]}"; do
  for want in "anthropic=$anthropic_token_url " "iam=$iam_url " \
    "service_accounts=[$narrowed=$narrowed_account $kind_secret=$kind_account]"; do
    if [[ -z "$anthropic_token_url" || -z "$iam_url" || "$line" != *"$want"* ]]; then
      echo "FAIL: a broker was started without $want: $line" >&2
      exit 1
    fi
  done
done
for want in "AIRLOCK_ANTHROPIC_URL=https://api.anthropic.com" "AIRLOCK_ANTHROPIC_ADDRESS=127.0.0.6" \
  "AIRLOCK_ANTHROPIC_RECORDS=$records_url/records/anthropic" \
  "AIRLOCK_ANTHROPIC_TOKEN_URL=http://127.0.0.1:1011/v1/oauth/token" \
  "AIRLOCK_ANTHROPIC_TOKEN_RECORDS=$records_url/records/anthropic-token" \
  "AIRLOCK_ANTHROPIC_TOKENS_URL=$records_url/tokens/anthropic" \
  "AIRLOCK_ANTHROPIC_ANSWER_URL=$records_url/answers/anthropic" \
  "AIRLOCK_IAM_URL=http://127.0.0.1:1012" "AIRLOCK_IAM_RECORDS=$records_url/records/iam" \
  "AIRLOCK_IAM_TOKENS_URL=$records_url/tokens/iam" \
  "AIRLOCK_ANTHROPIC_NARROWED_SECRET=AIRLOCK_ANTHROPIC_NARROWED" "AIRLOCK_ANTHROPIC_KIND_SECRET=AIRLOCK_ANTHROPIC_KIND"; do
  if [[ "$(exported "${want%%=*}")" != "${want#*=}" ]]; then
    echo "FAIL: the banner exports ${want%%=*}=$(exported "${want%%=*}"); want ${want#*=}" >&2
    exit 1
  fi
done
if ! grep -qE '^stands .*--address anthropic=127\.0\.0\.6:443 --host anthropic=api\.anthropic\.com( |$)' "$stands_calls"; then
  cat "$stands_calls" >&2
  echo "FAIL: the stands were not started with the Admin API stand on 127.0.0.6:443 under api.anthropic.com" >&2
  exit 1
fi
printf 'PASS: the anthropic kind is the spec'"'"'s (api.anthropic.com, Authorization, ANTHROPIC_ADMIN_TOKEN, mint, 1h, three rows under /v1/organizations/), %s and %s are an administrator'"'"'s anthropic-federation secrets behind it, each bound to its own account, %s alone proxy-narrowed with one profile of the three rows, the minter points at the iam and exchange stands, and the stand routes are exported\n' \
  "$narrowed" "$kind_secret" "$narrowed"

# What a check needs to drive the judge: the three stands' records, the answer route, the two
# issues the Dispatch stand holds and the answered ask on the open one.
records_url="$(exported AIRLOCK_RECORDS_URL)"
for want in "AIRLOCK_MODEL_RECORDS=$records_url/records/model" \
  "AIRLOCK_DISPATCH_RECORDS=$records_url/records/dispatch" \
  "AIRLOCK_METADATA_RECORDS=$records_url/records/metadata" \
  "AIRLOCK_MODEL_ANSWER_URL=$model_answer_url" \
  "AIRLOCK_DISPATCH_OPEN_ISSUE=ACME-1353" "AIRLOCK_DISPATCH_DONE_ISSUE=ACME-1200" \
  "AIRLOCK_DISPATCH_ANSWERED_ASK=4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b"; do
  if [[ "$(exported "${want%%=*}")" != "${want#*=}" ]]; then
    echo "FAIL: the banner exports ${want%%=*}=$(exported "${want%%=*}"); want ${want#*=}" >&2
    exit 1
  fi
done
printf 'PASS: the banner exports the three stands'"'"' records, the route a check sets the model'"'"'s answer at (%s), the two issues the Dispatch stand holds and the ask its approver answered\n' \
  "$model_answer_url"

mapfile -t broker_lines < <(grep -o 'fake broker: .*' "$log")
airlock_dbs=()
for line in "${broker_lines[@]}"; do
  pid="$(printf '%s' "$line" | sed -E 's/.*pid=([0-9]+).*/\1/')"
  for airlock_line in "${airlock_lines[@]}"; do
    if [[ "$airlock_line" == *"pid=$pid "* ]]; then
      airlock_dbs+=("$(printf '%s' "$line" | sed -E 's/.*db=([^ ]+).*/\1/')")
      if [[ "$line" != *"public=$api_front_url "* ]]; then
        echo "FAIL: a broker's public URL is not the API front ($api_front_url): $line" >&2
        exit 1
      fi
    fi
  done
done
if [[ "${#airlock_dbs[@]}" -ne 2 || "${airlock_dbs[0]}" != "${airlock_dbs[1]}" ]]; then
  echo "FAIL: the airlock's brokers are on ${airlock_dbs[*]}; want one database for both" >&2
  exit 1
fi
if [[ "${airlock_dbs[0]}" != *"/dev_airlock_"* ]]; then
  echo "FAIL: the airlock's brokers are on ${airlock_dbs[0]}; want a dev_airlock_ database of this run's own" >&2
  exit 1
fi
printf 'PASS: both brokers read one database of this run'"'"'s own (%s) and answer as one public URL (%s)\n' \
  "${airlock_dbs[0]}" "$api_front_url"

# Every broker the run starts, dev-broker.sh's own and the airlock's two, binds its metrics on a
# port the system picks: three brokers on one machine, and the fixed default is a port only one of
# them could hold. Each also names the machine-login page (BROKER_MACHINE_LOGIN_URL), the
# placeholder dev-broker.sh gives its own, so every broker serves the device grant and boots as a
# broker a person can log a machine in through.
if [[ "${#broker_lines[@]}" -ne 3 ]]; then
  printf '%s\n' "${broker_lines[@]}" >&2
  echo "FAIL: ${#broker_lines[@]} broker(s) were started; want dev-broker.sh's own and the airlock's two" >&2
  exit 1
fi
for line in "${broker_lines[@]}"; do
  if [[ "$line" != *" metrics=127.0.0.1:0" ]]; then
    echo "FAIL: a broker was started without BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0: $line" >&2
    exit 1
  fi
  if [[ "$line" != *" machine_login=http://127.0.0.1/credentials/machine "* ]]; then
    echo "FAIL: a broker was started without BROKER_MACHINE_LOGIN_URL=http://127.0.0.1/credentials/machine, so it serves no device grant: $line" >&2
    exit 1
  fi
done
printf 'PASS: all three brokers bind their metrics on a port the system picks and name the machine-login page\n'

# The two fronts: each bound before the brokers and given its backends afterwards, through the
# file it rereads. Each front's backends file must hold both brokers' own ports.
api_backends="$airlock_dir/api-backends"
proxy_backends="$airlock_dir/proxy-backends"
api_count="$(grep -c . "$api_backends" || true)"
proxy_count="$(grep -c . "$proxy_backends" || true)"
if [[ "$api_count" -ne 2 || "$proxy_count" -ne 2 ]]; then
  echo "FAIL: the fronts stand over $api_count API and $proxy_count proxy addresses; want 2 each" >&2
  cat "$api_backends" "$proxy_backends" >&2
  exit 1
fi
for line in "${airlock_lines[@]}"; do
  pid="$(printf '%s' "$line" | sed -E 's/.*pid=([0-9]+).*/\1/')"
  if ! grep -qxF "127.0.0.1:$pid" "$api_backends"; then
    echo "FAIL: broker $pid's API port is not behind the API front" >&2
    exit 1
  fi
  if ! grep -qxF "127.0.0.1:1$pid" "$proxy_backends"; then
    echo "FAIL: broker $pid's proxy port is not behind the proxy front" >&2
    exit 1
  fi
done
if ! grep -q "front .*--backends-file $api_backends" "$stands_calls" ||
  ! grep -q "front .*--backends-file $proxy_backends" "$stands_calls"; then
  cat "$stands_calls" >&2
  echo "FAIL: the two fronts were not started over those backends files" >&2
  exit 1
fi
printf 'PASS: one front stands over both brokers'"'"' API ports and one over both proxy ports\n'

# The enrolment: made against the API front, with the registrar's token and the pod's own, and
# its id written beside the session key AGENT_SECRETS_KEY_DIR names.
key_dir="$(exported AGENT_SECRETS_KEY_DIR)"
enroll_call="$(grep -m1 '^enroll-pod ' "$stands_calls" || true)"
for want in "--url $api_front_url" "--token-file $dev_broker_dir/registrar-token" \
  "--pod-token-file $dev_broker_dir/pod-token" "--pod-uid pod-uid-of-" "--thumbprint the-session-key-thumbprint"; do
  if [[ "$enroll_call" != *"$want"* ]]; then
    echo "FAIL: the pod enrolment was made without $want: $enroll_call" >&2
    exit 1
  fi
done
if [[ "$(cat "$key_dir/enrollment" 2>/dev/null)" != "the-pod-enrollment" || ! -s "$key_dir/key.pem" ]]; then
  echo "FAIL: $key_dir holds no key.pem and enrollment for the pod session" >&2
  exit 1
fi
printf 'PASS: a pod session is enrolled at the API front under the registrar account, and its id is written beside the key in AGENT_SECRETS_KEY_DIR (%s)\n' "$key_dir"

# The renewer: the session's lease is renewed for as long as the run lasts, by one
# `agent-secrets renew` against the API front, with the key directory the enrolment wrote into
# and the pod's own token file, which is how the Legion worker shim renews a pod's.
mapfile -t renewals <"$renew_calls"
if [[ "${#renewals[@]}" -ne 1 || "${renewals[0]}" != "renew --pod-token-file $dev_broker_dir/pod-token url=$api_front_url key_dir=$key_dir" ]]; then
  printf 'FAIL: the run started %d renewers, want one started as "%s"; it started: %s\n' \
    "${#renewals[@]}" "renew --pod-token-file $dev_broker_dir/pod-token url=$api_front_url key_dir=$key_dir" "${renewals[*]:-none}" >&2
  exit 1
fi
if ! grep -q "session renewer: .*agent-secrets renew --pod-token-file $dev_broker_dir/pod-token" "$log"; then
  echo "FAIL: the banner names no session renewer" >&2
  exit 1
fi
printf 'PASS: the session'"'"'s lease is renewed by one agent-secrets renew against the API front, with its key directory and the pod'"'"'s token file (%s)\n' \
  "$dev_broker_dir/pod-token"

# Without --slack-limit the stack asks no Dispatch about projects and maps no pod to a person:
# none of the three settings reaches any broker of the run, dev-broker.sh's and the airlock's two,
# though this run's environment holds each (run_stack above); no Slack secret is served; and no
# person's pod is enrolled.
mapfile -t project_lines < <(grep -o 'fake broker projects: .*' "$log")
if [[ "${#project_lines[@]}" -ne 3 ]]; then
  echo "FAIL: ${#project_lines[@]} broker(s) logged their project settings; want 3, dev-broker.sh's and the airlock's two" >&2
  exit 1
fi
for line in "${project_lines[@]}"; do
  if [[ "$line" != *"project_access_url=[unset]"* || "$line" != *"project_access_token_file=[unset]"* ||
    "$line" != *"pod_operators=[unset]"* || "$line" == *"airlock-person="* ]]; then
    echo "FAIL: a run without --slack-limit gave a broker a project or person setting: $line" >&2
    exit 1
  fi
done
store_file="$(exported AIRLOCK_MEMORY_SECRETS_FILE)"
if [[ ! -s "$store_file" ]]; then
  echo "FAIL: UNKNOWN: the banner exports no readable AIRLOCK_MEMORY_SECRETS_FILE ('$store_file'), so the store cannot be read for a Slack token" >&2
  exit 1
fi
if jq -e '.kinds[] | select(.name == "slack")' "$profiles_file" >/dev/null ||
  jq -e '.secrets[] | select(.name | endswith("airlock-slack-token"))' "$store_file" >/dev/null ||
  grep -q -- '--service airlock-person' "$stands_calls" || grep -q -- '--project-access-file' "$stands_calls" ||
  [[ -n "$(exported AIRLOCK_PERSON_POD_KEY_DIR)" ]]; then
  echo "FAIL: a run without --slack-limit served the Slack token, the project-access file or a person's pod" >&2
  exit 1
fi
printf 'PASS: a run without --slack-limit gives its brokers none of BROKER_PROJECT_ACCESS_URL, BROKER_PROJECT_ACCESS_TOKEN_FILE and BROKER_POD_OPERATORS, though its environment holds all three, serves no Slack token and enrols no person'"'"'s pod\n'

# The cleanup: every process this run started is gone, and the database it created is dropped.
mapfile -t started_pids <"$pids_file"
if [[ "${#started_pids[@]}" -lt 4 ]]; then
  echo "FAIL: the run started only ${#started_pids[@]} processes; want the issuer, three brokers, two fronts and the stands" >&2
  exit 1
fi
airlock_db="${airlock_dbs[0]##*/}"
airlock_db="${airlock_db%%\?*}"
stop_stack
still_running=()
for pid in "${started_pids[@]}"; do
  if kill -0 "$pid" 2>/dev/null; then
    still_running+=("$pid")
  fi
done
if [[ "${#still_running[@]}" -ne 0 ]]; then
  echo "FAIL: ${#still_running[@]} of the run's processes are still running after it stopped: ${still_running[*]}" >&2
  exit 1
fi
if ! grep -qF "drop database if exists ${airlock_db};" "$psql_calls"; then
  cat "$psql_calls" >&2
  echo "FAIL: the run did not drop the database it created ($airlock_db)" >&2
  exit 1
fi
if ! grep -qF "dev-airlock: dropped this instance's database ${airlock_db}" "$log"; then
  cat "$log" >&2
  echo "FAIL: the run dropped its database ($airlock_db) and did not say so" >&2
  exit 1
fi
printf 'PASS: stopping the run stops every one of the %d processes it started and drops the database it created (%s)\n' \
  "${#started_pids[@]}" "$airlock_db"

# The URL's password reached every psql call, dev-broker.sh's and this run's own, in PGPASSWORD
# alone: each call names the server without it - this run's create and drop of its own database
# among them - and was given it in PGPASSWORD, and no argument of any call the run recorded holds
# it in either spelling. Both banners name their database without it.
psql_count="$(grep -c '^psql ' "$psql_calls" || true)"
bare_count="$(grep -c '^psql postgres://tester@127\.0\.0\.1:5999/[a-z0-9_]*?sslmode=disable -' "$psql_calls" || true)"
own_count="$(grep -cxE "psql postgres://tester@127\.0\.0\.1:5999/postgres\?sslmode=disable -v ON_ERROR_STOP=1 -q -c (create database|drop database if exists) ${airlock_db};" "$psql_calls" || true)"
password_count="$(grep -cxF 'PGPASSWORD=s3cret@canary' "$psql_passwords" || true)"
if [[ "$psql_count" -eq 0 || "$bare_count" -ne "$psql_count" || "$own_count" -ne 2 || "$password_count" -ne "$psql_count" ]] ||
  grep -q 's3cret' "$psql_calls" "$curl_calls" "$stands_calls" "$renew_calls"; then
  cat "$psql_calls" "$psql_passwords" >&2
  echo "FAIL: the URL's password must reach each psql call in PGPASSWORD alone and no argument of any call (${psql_count} psql calls, ${bare_count} naming the server without it, ${own_count} of this run's create and drop, ${password_count} given it in PGPASSWORD)" >&2
  exit 1
fi
printf 'PASS: the URL'"'"'s password reaches each of the %d psql calls, dev-broker.sh'"'"'s and this run'"'"'s own, in PGPASSWORD alone, and no argument of any call\n' \
  "$psql_count"
database_lines="$(grep -c '^  database: ' "$log" || true)"
leaking_lines="$(grep -c '^  database: .*s3cret' "$log" || true)"
if [[ "$database_lines" -ne 2 || "$leaking_lines" -ne 0 ]]; then
  grep '^  database: ' "$log" >&2 || true
  echo "FAIL: the two banners must each name their database without the URL's password (${database_lines} database lines, ${leaking_lines} holding it)" >&2
  exit 1
fi
printf 'PASS: both banners, dev-broker.sh'"'"'s and this run'"'"'s, name their database without the URL'"'"'s password\n'

# --- The negative controls and the idle limit, which the checks turn on from the command line. ---
# The drops of this run fail, as they do when the server is gone before the cleanup runs: each
# cleanup must say it could not drop its database, and never claim a drop that did not happen.
export DEV_AIRLOCK_TEST_DROP_FAILS=1
run_stack --keep-values --no-kind --idle-seconds 60 --one-broker --judge-skip-checks
wait_for_ready
mapfile -t airlock_lines < <(grep -o 'fake broker airlock: .*' "$log" | grep -F "profiles=$(exported AIRLOCK_PROFILES_FILE) ")
if [[ "${#airlock_lines[@]}" -ne 1 ]]; then
  echo "FAIL: --one-broker started ${#airlock_lines[@]} brokers with an airlock; want 1" >&2
  exit 1
fi
for want in "keep_values=true" "no_kind=true" "idle=60"; do
  if [[ "${airlock_lines[0]}" != *"$want"* ]]; then
    echo "FAIL: the broker was started without $want: ${airlock_lines[0]}" >&2
    exit 1
  fi
done
judge_line="$(grep -o 'fake broker judge: .*' "$log" | grep -v 'model_url= ' | head -n1)"
if [[ "$judge_line" != *"skip_checks=true"* ]]; then
  echo "FAIL: --judge-skip-checks did not reach the broker: $judge_line" >&2
  exit 1
fi
stop_stack
unset DEV_AIRLOCK_TEST_DROP_FAILS
printf 'PASS: --keep-values, --no-kind, --idle-seconds 60 and --judge-skip-checks reach the broker as BROKER_AIRLOCK_TEST_KEEP_VALUES, BROKER_AIRLOCK_TEST_NO_KIND, BROKER_AIRLOCK_IDLE_SECONDS and BROKER_JUDGE_TEST_SKIP_CHECKS, and --one-broker starts one\n'
failed_db=$(grep -o 'drop database if exists dev_airlock_[a-z0-9]*' "$psql_calls" | head -n 1 | awk '{print $NF}')
if [[ -z "$failed_db" ]] || grep -q "dropped this instance's database" "$log" \
  || ! grep -qF "dev-airlock: could not drop this instance's database ${failed_db}" "$log"; then
  cat "$log" "$psql_calls" >&2
  echo "FAIL: a run whose drops failed must say it could not drop ${failed_db:-its database}, and never that it dropped one" >&2
  exit 1
fi
printf 'PASS: a run whose drop database fails says so and names the database left behind (%s)\n' "$failed_db"

# --- --slack-limit: the stack the Slack limit's check runs on. Both brokers ask the Dispatch
# stand about projects with a token of their own and map the person's pod account to its person;
# the stands serve the project-access file and the Slack stand; the Slack token is served behind
# the proxy; and the person's pod is enrolled naming PRIV and renewed. ---
BROKER_PROJECT_ACCESS_URL=http://inherited.invalid BROKER_PROJECT_ACCESS_TOKEN_FILE=/inherited/token \
  BROKER_POD_OPERATORS=inherited@example.invalid=system:serviceaccount:inherited:pod run_stack --slack-limit
wait_for_ready
profiles_file="$(exported AIRLOCK_PROFILES_FILE)"
dispatch_url="$(exported AIRLOCK_DISPATCH_URL)"
airlock_dir="$(exported AIRLOCK_DIR)"
dev_broker_dir="$(exported DEV_BROKER_DIR)"
api_front_url="$(exported AGENT_SECRETS_URL)"
records_url="$(exported AIRLOCK_RECORDS_URL)"
readonly person_account="system:serviceaccount:airlock:person-pod"
mapfile -t project_lines < <(grep -o 'fake broker projects: .*' "$log" | grep -F "profiles=$profiles_file ")
if [[ "${#project_lines[@]}" -ne 2 ]]; then
  echo "FAIL: ${#project_lines[@]} airlock broker(s) logged their project settings under --slack-limit; want 2" >&2
  exit 1
fi
access_file="$(grep -o -- '--project-access-file [^ ]*' "$stands_calls" | head -n 1 | cut -d' ' -f2)"
access_bearer="$(jq -r '.token // ""' "$access_file" 2>/dev/null || true)"
for line in "${project_lines[@]}"; do
  token_file="$(printf '%s' "$line" | sed -n 's/.*project_access_token_file=\[\([^]]*\)\].*/\1/p')"
  if [[ "$line" != *"project_access_url=[$dispatch_url]"* || "$line" != *"pod_operators=[person@airlock.test=$person_account]"* ||
    "$line" != *"airlock-person=$person_account"* || -z "$access_bearer" || "$(cat "$token_file" 2>/dev/null)" != "$access_bearer" ]]; then
    echo "FAIL: under --slack-limit a broker was not given the Dispatch stand ($dispatch_url), the project-access token file, the person's pod operator and its login: $line" >&2
    exit 1
  fi
done
# dev-broker.sh's own broker is given none of the three under --slack-limit either, though this
# run's environment holds each: only the airlock's brokers take the flag's own.
mapfile -t bootstrap_lines < <(grep -o 'fake broker projects: .*' "$log" | grep -v -F "profiles=$profiles_file ")
if [[ "${#bootstrap_lines[@]}" -ne 1 || "${bootstrap_lines[0]}" != *"project_access_url=[unset]"* ||
  "${bootstrap_lines[0]}" != *"project_access_token_file=[unset]"* || "${bootstrap_lines[0]}" != *"pod_operators=[unset]"* ]]; then
  printf 'FAIL: under --slack-limit dev-broker.sh'"'"'s broker logged its project settings as: %s; want one line with all three unset\n' "${bootstrap_lines[*]:-nothing}" >&2
  exit 1
fi
printf 'PASS: --slack-limit gives both airlock brokers BROKER_PROJECT_ACCESS_URL (the Dispatch stand), a token file holding the bearer the stand takes, and BROKER_POD_OPERATORS mapping %s, which BROKER_SERVICE_LOGINS logs in as airlock-person, in place of the three this run'"'"'s environment holds, and dev-broker.sh'"'"'s broker none of them\n' "$person_account"

# The airlock stack's own stands, not dev-broker.sh's, which bind no S.
stands_call="$(grep -m1 '^stands .*--address s=' "$stands_calls" || true)"
rows="$(jq -r '.rows.PRIV | "\(.visibility) \(.owner) \(.listed | join(",")) \(.slack_channels | join(","))"' "$access_file" 2>/dev/null || true)"
if [[ "$stands_call" != *"--address slack=127.0.0.7:443"* || "$stands_call" != *"--host slack=slack.airlock.test"* ||
  "$rows" != "private owner@airlock.test person@airlock.test C0ALLOWED1" ||
  "$(jq -r '.people["person@airlock.test"] // ""' "$access_file")" != full ]]; then
  echo "FAIL: under --slack-limit the stands were started as '$stands_call' with PRIV '$rows'; want the Slack stand on 127.0.0.7:443 under slack.airlock.test and PRIV private, owned by owner@airlock.test, listing person@airlock.test, a full member, with one channel" >&2
  exit 1
fi
# Each bound stand takes port 443 of an address no other stand of the run takes: two on one would
# leave the second unable to bind, and the stack would not start.
mapfile -t bound_addresses < <(grep -oE -- '--address [a-z-]+=[0-9.]+:[0-9]+' <<<"$stands_call" | cut -d= -f2)
if [[ "${#bound_addresses[@]}" -lt 6 || "$(printf '%s\n' "${bound_addresses[@]}" | sort | uniq -d)" != "" ]]; then
  echo "FAIL: under --slack-limit the stands bind ${bound_addresses[*]:-nothing}; want six or more addresses, no two the same" >&2
  exit 1
fi
mapfile -t airlock_lines < <(grep -o 'fake broker airlock: .*' "$log" | grep -F "profiles=$profiles_file ")
if [[ "${#airlock_lines[@]}" -ne 2 ]]; then
  echo "FAIL: ${#airlock_lines[@]} airlock broker(s) logged their airlock settings under --slack-limit; want 2" >&2
  exit 1
fi
for line in "${airlock_lines[@]}"; do
  if [[ "$line" != *"dial_allow=["*"slack.airlock.test:443"*"]"* || "$line" != *"resolve=["*"slack.airlock.test=127.0.0.7"*"]"* ]]; then
    echo "FAIL: under --slack-limit a broker may not reach the Slack stand: $line" >&2
    exit 1
  fi
done
slack_kind="$(jq -r '.kinds[] | select(.name == "slack") | "\(.hosts | join(",")) \(.ways | join(","))"' "$profiles_file")"
slack_tags="$(jq -r '.secrets[] | select(.name | endswith("airlock-slack-token")) | "\(.tags.owner) \(.tags.tier) \(.tags.proxy) \(.tags["project-channels"])"' "$(exported AIRLOCK_MEMORY_SECRETS_FILE)")"
if [[ "$slack_kind" != "slack.airlock.test swap" || "$slack_tags" != "shared agent slack slack" ]]; then
  echo "FAIL: under --slack-limit the slack kind is '$slack_kind' and AIRLOCK_SLACK_TOKEN's store tags are '$slack_tags'; want slack.airlock.test swap, and shared agent, proxy slack, project-channels slack" >&2
  exit 1
fi
printf 'PASS: --slack-limit serves the stands PRIV'"'"'s project-access file, the Slack stand on 127.0.0.7:443 the brokers may dial, and AIRLOCK_SLACK_TOKEN, tagged project-channels=slack, behind the proxy on slack.airlock.test by the slack kind its proxy tag names\n'

person_key_dir="$(exported AIRLOCK_PERSON_POD_KEY_DIR)"
person_token_file="$airlock_dir/person-pod-token"
person_enroll="$(grep '^enroll-pod ' "$stands_calls" | grep -F -- '--service airlock-person ' || true)"
mint_call="$(grep -F '/_dev/mint' "$curl_calls" || true)"
for want in "--url $api_front_url" "--token-file $person_token_file" "--pod-token-file $person_token_file" "--pod-uid " "--projects PRIV"; do
  if [[ "$person_enroll" != *"$want"* ]]; then
    echo "FAIL: the person's pod was enrolled without $want: ${person_enroll:-no enrolment}" >&2
    exit 1
  fi
done
if [[ "$mint_call" != *"$person_account"* || "$(cat "$person_token_file" 2>/dev/null)" != fake-token-for-the-person-pod ||
  "$(cat "$person_key_dir/enrollment" 2>/dev/null)" != the-person-pod-enrollment || ! -s "$person_key_dir/key.pem" || "$person_key_dir" != "$airlock_dir"/* ]]; then
  echo "FAIL: the person's pod token was minted as '$mint_call', or $person_key_dir holds no key.pem and its enrollment" >&2
  exit 1
fi
# Both renewers record themselves when they start, each in a process of its own, so the two
# records may land in either order and after the banner: wait for both, then compare them whole.
want_renewals="$(printf '%s\n' \
  "renew --pod-token-file $dev_broker_dir/pod-token url=$api_front_url key_dir=$(exported AGENT_SECRETS_KEY_DIR)" \
  "renew --pod-token-file $person_token_file url=$api_front_url key_dir=$person_key_dir" | sort)"
for _ in $(seq 1 100); do
  [[ "$(wc -l <"$renew_calls")" -ge 2 ]] && break
  sleep 0.1
done
renewals="$(sort "$renew_calls")"
if [[ "$renewals" != "$want_renewals" ]]; then
  printf 'FAIL: under --slack-limit the run started the renewers:\n%s\nwant the stack pod'"'"'s and the person'"'"'s pod'"'"'s, each with its own token file and key directory:\n%s\n' \
    "${renewals:-none}" "$want_renewals" >&2
  exit 1
fi
for want in "AIRLOCK_SLACK_URL=https://slack.airlock.test" "AIRLOCK_SLACK_RECORDS=$records_url/records/slack"; do
  if [[ "$(exported "${want%%=*}")" != "${want#*=}" ]]; then
    echo "FAIL: under --slack-limit the banner does not export $want" >&2
    exit 1
  fi
done
printf 'PASS: --slack-limit enrols the person'"'"'s pod naming PRIV under a token the issuer minted for its own account, renews its lease, and exports the Slack stand, its records and the pod'"'"'s key directory (%s)\n' "$person_key_dir"

# Stopping the run stops what --slack-limit adds too: the person's pod's renewer, and its token
# minter with the sleep it waits in, which are the driver's child and grandchild and write no pid
# of their own. The minter is found by its sleep (`sleep` of the driver's
# PERSON_TOKEN_REFRESH_SECONDS); a sleep that ends must make it mint again and wait in a new one;
# and no descendant of the driver, read before the stop, may outlive it.
descendants() {
  local child
  for child in $(cat /proc/"$1"/task/*/children 2>/dev/null); do
    printf '%s\n' "$child"
    descendants "$child"
  done
}
refresh_seconds="$(sed -n 's/^PERSON_TOKEN_REFRESH_SECONDS=\([0-9][0-9]*\)$/\1/p' "$driver")"
if [[ -z "$refresh_seconds" ]]; then
  echo "FAIL: UNKNOWN: read no PERSON_TOKEN_REFRESH_SECONDS from $driver, so the token minter's sleep cannot be named" >&2
  exit 1
fi
minter_sleeps() {
  local pid
  for pid in $(descendants "$driver_pid"); do
    if [[ "$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline")" == "sleep $refresh_seconds " ]]; then
      printf '%s\n' "$pid"
    fi
  done
}
mapfile -t sleeps < <(minter_sleeps)
if [[ "${#sleeps[@]}" -ne 1 ]]; then
  echo "FAIL: under --slack-limit ${#sleeps[@]} descendants of the driver run sleep $refresh_seconds; want one, the person's pod's token minter's" >&2
  exit 1
fi
first_sleep="${sleeps[0]}"
mints_before="$(grep -c -F '/_dev/mint' "$curl_calls" || true)"
kill "$first_sleep"
next_sleep=""
mints_after="$mints_before"
for _ in $(seq 1 100); do
  mints_after="$(grep -c -F '/_dev/mint' "$curl_calls" || true)"
  mapfile -t sleeps < <(minter_sleeps)
  if [[ "$mints_after" -gt "$mints_before" && "${#sleeps[@]}" -eq 1 && "${sleeps[0]}" != "$first_sleep" ]]; then
    next_sleep="${sleeps[0]}"
    break
  fi
  sleep 0.1
done
if [[ -z "$next_sleep" ]]; then
  echo "FAIL: ending the token minter's sleep (pid $first_sleep) left $mints_after mint call(s) where there were $mints_before and ${#sleeps[@]} sleep(s); want one more mint and one new sleep" >&2
  exit 1
fi
minter_pid="$(awk '{print $4}' "/proc/$next_sleep/stat" 2>/dev/null)"
printf 'PASS: when the token minter'"'"'s sleep ends it mints the person'"'"'s pod'"'"'s token again (%s mint calls, then %s) and waits in a new sleep\n' "$mints_before" "$mints_after"
mapfile -t before_stop < <(descendants "$driver_pid")
if [[ "${#before_stop[@]}" -lt 2 || -z "$minter_pid" || " ${before_stop[*]} " != *" $minter_pid "* || " ${before_stop[*]} " != *" $next_sleep "* ]]; then
  echo "FAIL: UNKNOWN: read ${#before_stop[@]} descendants of the driver (pid $driver_pid) from /proc, the token minter (${minter_pid:-unread}) and its sleep ($next_sleep) among them or not; want both among them, to show none outlives the stop" >&2
  exit 1
fi
stop_stack
still_running=()
for pid in "${before_stop[@]}"; do
  if kill -0 "$pid" 2>/dev/null; then
    still_running+=("$pid $(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline")")
  fi
done
if [[ "${#still_running[@]}" -ne 0 ]]; then
  printf 'FAIL: under --slack-limit these outlived the run: %s\n' "${still_running[*]}" >&2
  exit 1
fi
printf 'PASS: stopping a --slack-limit run stops each of the %d processes it started, the person'"'"'s pod'"'"'s renewer, its token minter (pid %s) and the minter'"'"'s sleep (pid %s) among them\n' \
  "${#before_stop[@]}" "$minter_pid" "$next_sleep"

# --- The person's pod's token minter, read out of dev-airlock.sh and run in a shell of its own with
# a mint that only counts: a stop must end and reap its sleep however the stop lands. The normal
# case stops it while it waits; the boundary case sends the TERM from a DEBUG hook immediately
# before the line that records the sleep's pid, after the sleep has started, which is where a stop
# whose trap only reads that pid would leave the sleep running for its whole length. ---
minter_definition="$(sed -n '/^person_token_minter() {/,/^}/p' "$driver")"
if [[ -z "$minter_definition" ]]; then
  echo "FAIL: UNKNOWN: $driver defines no person_token_minter(), so its stop cannot be driven" >&2
  exit 1
fi
minter_dir="$run_tmpdir/minter"
mkdir -p "$minter_dir"
# run_minter <case> [hook]: starts the minter, in a script of its own with the hook (if any) set
# before it runs, and leaves its pid in minter_pid.
run_minter() {
  local case_dir="$minter_dir/$1"
  mkdir -p "$case_dir"
  {
    printf '%s\n' 'set -euo pipefail' 'PERSON_TOKEN_REFRESH_SECONDS=2880' 'PERSON_ACCOUNT=minter-test'
    printf 'mint_person_token() { printf "mint\\n" >>%q; }\n' "$case_dir/mints"
    printf '%s\n' "$minter_definition"
    printf '%s\n' "${2:-}" 'person_token_minter'
  } >"$case_dir/minter.sh"
  bash "$case_dir/minter.sh" &
  minter_pid=$!
}
# minter_gone <pid>: waits up to 10 s for the minter to exit and reaps it; false if it is still up.
minter_gone() {
  local _
  for _ in $(seq 1 100); do
    if ! kill -0 "$1" 2>/dev/null; then
      wait "$1" 2>/dev/null || true
      return 0
    fi
    sleep 0.1
  done
  return 1
}
# The normal case: TERM while the minter waits in its sleep.
run_minter normal
minter_sleep=""
for _ in $(seq 1 100); do
  minter_sleep="$(cat /proc/"$minter_pid"/task/*/children 2>/dev/null | tr -s ' ' '\n' | sed -n '1p')"
  [[ -n "$minter_sleep" ]] && break
  sleep 0.1
done
if [[ -z "$minter_sleep" ]]; then
  kill "$minter_pid" 2>/dev/null || true
  echo "FAIL: UNKNOWN: the minter (pid $minter_pid) started no sleep within 10 s" >&2
  exit 1
fi
kill -TERM "$minter_pid"
if ! minter_gone "$minter_pid" || kill -0 "$minter_sleep" 2>/dev/null; then
  kill "$minter_pid" "$minter_sleep" 2>/dev/null || true
  echo "FAIL: a TERM while the minter waits left the minter (pid $minter_pid) or its sleep (pid $minter_sleep) running" >&2
  exit 1
fi
# The boundary case: the TERM between the sleep's start and the line that records its pid.
# shellcheck disable=SC2016 # the hook expands in the minter's own shell
run_minter boundary 'set -T; trap '"'"'if [[ "$BASH_COMMAND" == "child=\$!" ]]; then trap - DEBUG; printf "%s\n" "$!" >'"$minter_dir"'/boundary/sleep; kill -TERM "$BASHPID"; fi'"'"' DEBUG'
if ! minter_gone "$minter_pid"; then
  kill "$minter_pid" 2>/dev/null || true
  echo "FAIL: the minter (pid $minter_pid) did not stop within 10 s of a TERM sent between its sleep's start and the line that records its pid" >&2
  exit 1
fi
boundary_sleep="$(cat "$minter_dir/boundary/sleep" 2>/dev/null || true)"
if [[ -z "$boundary_sleep" ]]; then
  echo "FAIL: UNKNOWN: the DEBUG hook recorded no sleep, so the TERM was not sent between the sleep's start and its pid's line" >&2
  exit 1
fi
if kill -0 "$boundary_sleep" 2>/dev/null; then
  kill "$boundary_sleep" 2>/dev/null || true
  echo "FAIL: a TERM between the minter's sleep's start and the line that records its pid left that sleep (pid $boundary_sleep) running" >&2
  exit 1
fi
printf 'PASS: the token minter stops and leaves no sleep behind on a TERM while it waits (sleep %s) and on one sent between its sleep'"'"'s start and the line that records its pid (sleep %s)\n' "$minter_sleep" "$boundary_sleep"

# --- A usage error exits 2 and starts nothing. ---
for args in "--nope" "--idle-seconds" "--idle-seconds five" "--idle-seconds 5"; do
  : >"$psql_calls"
  status=0
  # shellcheck disable=SC2086
  PATH="${fake_bin_dir}:${PATH}" TMPDIR="$run_tmpdir" DEV_BROKER_POSTGRES_URL="$admin_url" \
    DEV_AIRLOCK_TEST_PSQL_CALLS="$psql_calls" DEV_AIRLOCK_TEST_CURL_CALLS="$curl_calls" \
    DEV_AIRLOCK_TEST_STANDS_CALLS="$stands_calls" DEV_AIRLOCK_TEST_PIDS="$pids_file" \
    bash "$driver" $args >"$log" 2>&1 || status=$?
  if [[ "$status" -ne 2 ]]; then
    cat "$log" >&2
    echo "FAIL: dev-airlock.sh $args exited $status; want 2" >&2
    exit 1
  fi
  if [[ -s "$psql_calls" ]]; then
    echo "FAIL: dev-airlock.sh $args created something before it refused" >&2
    exit 1
  fi
done
printf 'PASS: a usage error exits 2 and creates nothing (--nope, --idle-seconds with no number, with a word, and below the broker'"'"'s own bound)\n'

# --- --help prints the usage and exits 0. ---
help_status=0
PATH="${fake_bin_dir}:${PATH}" TMPDIR="$run_tmpdir" bash "$driver" --help >"$log" 2>&1 || help_status=$?
if [[ "$help_status" -ne 0 ]] || ! grep -q 'usage: dev-airlock.sh' "$log"; then
  cat "$log" >&2
  echo "FAIL: --help exited $help_status without printing the usage" >&2
  exit 1
fi
printf 'PASS: --help prints the usage and exits 0\n'
