#!/usr/bin/env bash
# Exercises airlock-check.sh's usage before it creates a work directory or starts a stack: a
# stand-in mktemp stops an accepted run at that boundary, without network calls or builds. Then,
# under fakes, the run's result line, the broker start every control of a check uses, the approval
# a human-tier name waits for, and k47's readers, each read out of airlock-check.sh.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/airlock-check-test.XXXXXX")"
approve_stand=""
# One EXIT trap for the whole test: it stops the approval page's stand-in, where one was started,
# by its PID and waits for it, then removes the work directory.
trap '[[ -z "$approve_stand" ]] || { kill "$approve_stand" 2>/dev/null || true; wait "$approve_stand" 2>/dev/null || true; }; rm -rf "$work"' EXIT
mkdir -p "$work/bin"
cat >"$work/bin/mktemp" <<'EOF'
#!/usr/bin/env bash
echo 'airlock-check-test: reached work directory creation' >&2
exit 93
EOF
chmod +x "$work/bin/mktemp"

failed=0
run_check() {
  status=0
  output="$(PATH="$work/bin:$PATH" bash "$script_dir/airlock-check.sh" "$@" 2>&1)" || status=$?
}
check() {
  if "$@"; then
    printf 'PASS: %s\n' "$label"
  else
    printf 'FAIL: %s (exit %s): %s\n' "$label" "$status" "$output"
    failed=$((failed + 1))
  fi
}

# --- Usage: the two checks this script holds, and a refusal for everything else, each before a
# work directory is made. ---
run_check --help
label='--help prints the usage and exits 0'; check test "$status" -eq 0
label='the usage names the two checks the script runs'; check test "${output#*'<id>           k9 or k47'}" != "$output"
run_check
label='a run that names no check is refused with 2'; check test "$status" -eq 2
label='that refusal asks for the check to run'; check test "${output#*'name the check to run'}" != "$output"
run_check k1
label='a check this script no longer runs is refused with 2'; check test "$status" -eq 2
label='that refusal names the checks it does hold'; check test "${output#*'it holds k9 and k47'}" != "$output"
run_check --no-such-option k9
label='an unexpected option is refused with 2'; check test "$status" -eq 2
label='that refusal names the option'; check test "${output#*'unexpected option --no-such-option'}" != "$output"
run_check k9 k47
label='two check ids at once are refused with 2'; check test "$status" -eq 2
for id in k9 k47; do
  run_check "$id"
  label="$id passes the argument check and reaches setup"; check test "$status" -eq 93
  label="the accepted $id run reaches the work directory boundary"
  check test "${output#*'airlock-check-test: reached work directory creation'}" != "$output"
done

# --- The result, read out of airlock-check.sh and run on its own: a run that asserted nothing
# proved nothing, so report says UNKNOWN and fails; one property of two failing fails by count. Its
# pass, fail, judge and report run in a subshell, apart from this test's own check.
airlock_report() { # <judge status>...: report's exit status and its last line
  (
    for name in pass fail judge report; do
      definition="$(sed -n "/^${name}() {/,/^}/p" "$script_dir/airlock-check.sh")"
      [[ -n "$definition" ]] || { echo "airlock-check.sh defines no ${name}()"; exit 0; }
      eval "$definition"
    done
    # shellcheck disable=SC2034 # report reads each
    CHECK_ID=test EXPECTED=() OBSERVED=() CONTROL=() VERDICTS=() PASSED=0 TOTAL=0 NOT_JUDGED=0
    for verdict in "$@"; do judge "$verdict" "a property" "seen"; done
    verdict=0
    report >"$work/report.out" || verdict=$?
    echo "$verdict:$(tail -n1 "$work/report.out")"
  )
}
status=0
output="$(airlock_report)"
label="airlock-check.sh's report says UNKNOWN and fails when the run judged no property"
check test "$output" = "3:check test: UNKNOWN: no property was judged, so nothing passed"
output="$(airlock_report 0 1)"
label="airlock-check.sh's report fails a run with one property of two failing"
check test "$output" = "1:check test: failed (1 of 2)"
output="$(airlock_report 0 0)"
label="airlock-check.sh's report passes a run whose every property passed"
check test "$output" = "0:check test: passed"

# --- The extra-broker start, read out of airlock-check.sh and run on its own: broker_env copies
# the environment of a stand-in for the stack's broker, whose BROKER_DATABASE_URL holds a password,
# and start_extra_broker starts a stand-in broker on it. Every argument list of that start (a
# stand-in env first on PATH records its own, as env -i would have carried the copy) and the
# stand-in broker's own arguments hold no password, and the stand-in broker's environment is
# exactly the copy and the overrides, no variable of this test's own among them.
start_dir="$work/broker-start"
mkdir -p "$start_dir/bin"
real_env="$(command -v env)"
cat >"$start_dir/bin/env" <<EOF
#!/usr/bin/env bash
printf 'env %s\n' "\$*" >>"$start_dir/argv"
exec ${real_env} "\$@"
EOF
cat >"$start_dir/broker" <<EOF
#!/usr/bin/env bash
tr '\0' ' ' </proc/\$\$/cmdline >"$start_dir/broker-cmdline"
tr '\0' '\n' </proc/\$\$/environ | sed 's/=.*//' | sort >"$start_dir/broker-environ"
echo '{"message":"broker listening","addr":"127.0.0.1:1"}'
echo '{"message":"airlock proxy listening","addr":"127.0.0.1:2"}'
exec sleep 60
EOF
chmod +x "$start_dir/bin/env" "$start_dir/broker"
# The stand-in's environment is exactly these three; the real env starts it, not the recording one.
"$real_env" -i PATH="$start_dir/bin:/usr/bin:/bin" BROKER_DATABASE_URL='postgres://broker:not-a-secret@127.0.0.1:5999/db' \
  STAND_IN=1 sleep 60 &
stand_in=$!
# broker_env reads the stand-in's environment once it is sleep's, not env's before it execs sleep;
# a stand-in that is not sleep by the end of the wait ends the test, naming what it is.
stand_in_cmdline() { tr '\0' ' ' <"/proc/$stand_in/cmdline" 2>/dev/null; }
for _ in $(seq 1 50); do
  [[ "$(stand_in_cmdline)" == sleep* ]] && break
  sleep 0.1
done
[[ "$(stand_in_cmdline)" == sleep* ]] ||
  { printf 'FAIL: the stand-in broker is not sleep after 5 s: %s\n' "$(stand_in_cmdline)"; exit 1; }
# with_broker_env is lib/exec-env.sh's, which airlock-check.sh sources, as this test does.
# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$script_dir/lib/exec-env.sh"
for function in await logged_addr broker_env start_extra_broker; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/airlock-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: airlock-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
# shellcheck disable=SC2034 # WORK_DIR and BROKER_BIN are read by start_extra_broker, eval'd above
STACK_LOG="$start_dir/stack.log" WORK_DIR="$start_dir" BROKER_BIN="$start_dir/broker" EXTRA_BROKER_PIDS=()
printf '  broker 1: api 127.0.0.1:1, proxy 127.0.0.1:2, pid %s, log x\n' "$stand_in" >"$STACK_LOG"
status=0
PATH="$start_dir/bin:$PATH" start_extra_broker test BROKER_JUDGE_MODEL= || status=$?
for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
kill "$stand_in" 2>/dev/null || true
output="$(cat "$start_dir/argv" "$start_dir/broker-cmdline" 2>/dev/null || true)"
label="the extra-broker start puts the stack broker's password in no process's arguments"
passed=false
[[ "$status" -eq 0 && -s "$start_dir/broker-cmdline" ]] && ! grep -q not-a-secret "$start_dir/broker-cmdline" &&
  ! grep -qs not-a-secret "$start_dir/argv" && passed=true
check "$passed"
output="$(cat "$start_dir/broker-environ" 2>/dev/null || true)"
want_environ="$(printf '%s\n' BROKER_AIRLOCK_LISTEN_ADDR BROKER_DATABASE_URL BROKER_JUDGE_MODEL BROKER_LISTEN_ADDR BROKER_METRICS_LISTEN_ADDR PATH STAND_IN | sort)"
label="the extra-broker start gives the broker exactly the stack broker's environment and its overrides"
check test "$output" = "$want_environ"
label="the extra-broker start answers the addresses the broker logged"
output="${EXTRA_API_ADDR:-} ${EXTRA_PROXY_ADDR:-}"
check test "$output" = "127.0.0.1:1 127.0.0.1:2"

# --- approve_record, read out of airlock-check.sh and run on its own against a stand-in of the
# broker's approval page. The stand-in signs the approver in as the stack's issuer does (a
# redirect, a sign-in cookie, a session cookie), prints a form for two records with two printed
# fields and two profile_digest fields on one line, as the broker's record.html prints them, and
# holds the POST to the broker's own rules for them: every printed record must come back, or the
# page token's MAC is refused 403 (approval.pageMAC), and every fingerprint must come back, or the
# answer is 403 "Profile changed" (approval.profilesMoved); nothing is decided either way, else
# 303. The controls run the same helper with its profile_digest fields taken out, and with its
# printed fields taken out, each of which the stand-in must answer 403.
approve_dir="$work/approve"
mkdir -p "$approve_dir"
cat >"$approve_dir/stand.py" <<'PY'
import http.server, sys, urllib.parse
REC = "ab" * 32
PRINTED = [REC, "cd" * 32]
DIGESTS = [REC + " AIRLOCK_ANTHROPIC_NARROWED " + "1f" * 32, PRINTED[1] + " AIRLOCK_OTHER " + "2e" * 32]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def send(self, code, headers=(), body=b""):
        self.send_response(code)
        for k, v in headers: self.send_header(k, v)
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_GET(self):
        base = "http://127.0.0.1:%d" % self.server.server_port
        cookie = self.headers.get("Cookie", "")
        if self.path == "/approve/" + REC and "__Host-broker-session=s" not in cookie:
            return self.send(302, [("Location", base + "/authorize"), ("Set-Cookie", "__Host-broker-signin=i; Secure")])
        if self.path == "/authorize":
            return self.send(302, [("Location", base + "/callback")])
        if self.path == "/callback" and "__Host-broker-signin=i" in cookie:
            return self.send(302, [("Location", base + "/approve/" + REC), ("Set-Cookie", "__Host-broker-session=s; Secure")])
        if self.path == "/approve/" + REC:
            fields = "".join('<input type="hidden" name="printed" value="%s">' % p for p in PRINTED)
            fields += "".join('<input type="hidden" name="profile_digest" value="%s">' % d for d in DIGESTS)
            fields += '<input type="hidden" name="token" value="tok"><input type="hidden" name="expires" value="9">'
            fields += '<input type="hidden" name="record" value="%s">' % REC
            return self.send(200, [("Content-Type", "text/html")], ("<form>" + fields + "</form>").encode())
        self.send(404)
    def do_POST(self):
        form = urllib.parse.parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode(), keep_blank_values=True)
        signed_in = ("__Host-broker-session=s" in self.headers.get("Cookie", "") and self.headers.get("Origin")
                     and form.get("decision") == ["approve"] and form.get("record") == [REC] and form.get("token") == ["tok"])
        if not signed_in or sorted(form.get("printed", [])) != sorted(PRINTED):
            return self.send(403, body=b"Page token invalid")
        if sorted(form.get("profile_digest", [])) != sorted(DIGESTS):
            return self.send(403, body=b"Profile changed")
        self.send(303)
s = http.server.HTTPServer(("127.0.0.1", 0), H)
print(s.server_port, flush=True)
s.serve_forever()
PY
python3 "$approve_dir/stand.py" >"$approve_dir/port" &
approve_stand=$!
for _ in $(seq 1 50); do [[ -s "$approve_dir/port" ]] && break; sleep 0.1; done
definition="$(sed -n '/^approve_record() {/,/^}/p' "$script_dir/airlock-check.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: airlock-check.sh defines no approve_record()\n'; exit 1; }
approve_once() { # <the helper's definition> <work dir>
  eval "$1"
  WORK_DIR="$2" AGENT_SECRETS_URL="http://127.0.0.1:$(cat "$approve_dir/port")" approve_record "$(printf 'ab%.0s' $(seq 1 32))"
  cat "$2/approve/decisions"
}
status=0
output="$(approve_once "$definition" "$approve_dir/with" 2>&1)" || status=$?
label="approve_record posts back each printed record and each profile_digest the page printed, and the approval is decided (303)"
check test "$output" = 303
# shellcheck disable=SC2016 # the pattern is the helper's own text, with its "$value" unexpanded
without="${definition//'digests+=(--data-urlencode "profile_digest=$value")'/:}"
[[ "$without" != "$definition" ]] || { printf 'FAIL: the control could not take profile_digest out of approve_record\n'; exit 1; }
output="$(approve_once "$without" "$approve_dir/without" 2>&1)" || status=$?
label="control: the same helper without its profile_digest fields is refused 403 Profile changed"
check test "$output" = 403
# shellcheck disable=SC2016 # the pattern is the helper's own text, with its "$value" unexpanded
unprinted="${definition//'printed+=(--data-urlencode "printed=$value")'/:}"
[[ "$unprinted" != "$definition" ]] || { printf 'FAIL: the control could not take printed out of approve_record\n'; exit 1; }
output="$(approve_once "$unprinted" "$approve_dir/unprinted" 2>&1)" || status=$?
label="control: the same helper without its printed fields is refused 403, its page token's records unnamed"
check test "$output" = 403

# --- This file's own EXIT trap, read out of it and run in a shell of its own under set -euo
# pipefail, as this test runs: with a stand-in process to stop, still running or already exited,
# the shell must end with the status its last command left - 0 after a pass, 1 after a failure -
# must have stopped the stand-in, and must remove its work directory either way. A trap whose wait
# on the killed stand-in ends the shell under set -e answers 143 and leaves the directory, which is
# how CI read a test that passed as a failure; one whose kill of a stand-in that already exited
# ends it answers 1; and one that stops nothing leaves the stand-in running after the shell ends.
trap_line="$(grep -m1 '^trap .*approve_stand.* EXIT$' "${BASH_SOURCE[0]}")"
[[ -n "$trap_line" ]] || { printf 'FAIL: this file has no EXIT trap that stops approve_stand\n'; exit 1; }
for stand in running exited; do
  for want in 0 1; do
    trap_work="$(mktemp -d "$work/trap.XXXXXX")/work"
    mkdir -p "$trap_work"
    status=0
    # The child writes its stand-in's PID beside the work directory, which the trap does not
    # remove, so the test can ask after the child has exited whether that process still runs.
    # shellcheck disable=SC2016 # the script is the child shell's, expanded there
    bash -c 'set -euo pipefail; work="$1"; sleep 60 & approve_stand=$!; printf "%s\n" "$approve_stand" >"$1.pid"; if [[ "$4" == exited ]]; then kill "$approve_stand"; wait "$approve_stand" || true; fi; eval "$2"; exit "$3"' \
      _ "$trap_work" "$trap_line" "$want" "$stand" >/dev/null 2>&1 || status=$?
    stand_pid="$(cat "$trap_work.pid" 2>/dev/null || true)"
    stopped=unknown
    if [[ -n "$stand_pid" ]]; then
      stopped=stopped
      if kill -0 "$stand_pid" 2>/dev/null; then
        stopped=running
        kill "$stand_pid" 2>/dev/null || true
      fi
    fi
    label="this file's EXIT trap, with a stand-in that is $stand, ends the shell with its own status $want, stops the stand-in and removes the work directory"
    output="status $status; left: $([[ -e "$trap_work" ]] && echo "$trap_work" || echo nothing); stand-in: $stopped"
    check test "$output" = "status $want; left: nothing; stand-in: stopped"
  done
done

# --- k47's readers, read out of airlock-check.sh and run on fixtures of the shapes the stack writes:
# the kind of dev-airlock.sh's profiles file, broker log lines, the Admin API stand's records, the
# token exchange stand's records and lists, and the field reader every judgement of k47 goes
# through. Each has a control in which the fixture is wrong in the one way the reader is there to
# see, and the reader must say so.
for function in k47_kind k47_lines k47_api k47_exchanges k47_hits k47_secrets_json k47_field k47_control_edit; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/airlock-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: airlock-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
eval "$(grep -m1 '^K47_KIND_WANT=' "$script_dir/airlock-check.sh")"
k47="$work/k47"
mkdir -p "$k47"
allow3='[{"method":"GET","pathPrefix":"/v1/organizations/"},{"method":"POST","pathPrefix":"/v1/organizations/"},{"method":"DELETE","pathPrefix":"/v1/organizations/"}]'
# The kind as dev-airlock.sh writes it, read out of that script's own heredoc so a change there
# reaches this row.
kind_line="$(sed -n '/^  {"name": "anthropic"/{s/^  {"name": "anthropic", \(.*\)$/\1/p;n;s/^ *\(.*\)}$/\1/p}' "$script_dir/dev-airlock.sh" | tr '\n' ' ')"
kind_json="{\"name\": \"anthropic\", ${kind_line}}"
kind_json="${kind_json//\$ANTHROPIC_HOST/api.anthropic.com}"
kind_json="${kind_json//\$ANTHROPIC_MAX_GRANT/1h}"
kind_json="${kind_json//\$ANTHROPIC_ALLOW/$allow3}"
printf '{"kinds": [%s], "profiles": []}\n' "$kind_json" >"$k47/profiles.json"
output="$(k47_kind "$k47/profiles.json")"
label="k47_kind reads dev-airlock.sh's anthropic kind as the spec's: $K47_KIND_WANT"
check test "$output" = "$K47_KIND_WANT"
jq '(.kinds[0].allow) = [{"method":"GET","pathPrefix":"/v1/organizations/"}]' "$k47/profiles.json" >"$k47/get-only.json"
output="$(k47_kind "$k47/get-only.json")"
label="control: a kind that allows GET alone is not read as the spec's"
check test "$output" != "$K47_KIND_WANT"
output="$(k47_kind <(printf '{"kinds": [], "profiles": []}'))"
label="control: a file with no anthropic kind reads as nothing"
check test -z "$output"

# Broker lines: three carried calls naming the way mint, three refusals naming an allow rule, one
# mint line with a hash, and lines of another secret and another host the reader must leave out.
n=AIRLOCK_ANTHROPIC_NARROWED
hash="$(printf '%s' 'sk-ant-oat01-fix-not-a-secret' | sha256sum | cut -d' ' -f1)"
{
  for m in GET POST DELETE; do
    printf '{"message":"airlock proxy: a call to a bound host","secret":"%s","host":"api.anthropic.com","method":"%s","path":"/v1/organizations/workspaces","allowed":true,"way":"mint","grant":"g1"}\n' "$n" "$m"
  done
  for p in "POST /v1/oauth/token" "POST /v1/messages" "PUT /v1/organizations/workspaces/w1"; do
    printf '{"message":"broker: answer refused","caller_class":"airlock","host":"api.anthropic.com","secrets":["%s"],"method":"%s","path":"%s","reason":"not allowed by rule"}\n' "$n" "${p%% *}" "${p#* }"
  done
  printf '{"message":"broker: a token was minted for a call","secret":"%s","way":"mint","sha256":"%s"}\n' "$n" "$hash"
  printf '{"message":"airlock proxy: a call to a bound host","secret":"OTHER","host":"api.anthropic.com","allowed":true,"way":"mint"}\n'
  printf '{"message":"airlock proxy: a call to a bound host","secret":"%s","host":"s.airlock.test","allowed":true,"way":"mint"}\n' "$n"
  printf 'not a JSON line\n'
} >"$k47/log.jsonl"
lines="$(k47_lines "$n" <"$k47/log.jsonl")"
output="$lines"
label="k47_lines counts one secret's six lines at api.anthropic.com, three carried by mint, three refused naming the rule, and its one hashed mint line"
check test "$(k47_field "$lines" lines) $(k47_field "$lines" allowed) $(k47_field "$lines" allowed_mint) $(k47_field "$lines" refused) $(k47_field "$lines" refused_rule) $(k47_field "$lines" mints) $(k47_field "$lines" mints_hashed) $(k47_field "$lines" mint_hashes)" = "6 3 3 3 3 1 1 $hash"
label="k47_field reads a value that holds spaces whole: the refused methods and paths"
check test "$(k47_field "$lines" refused_methods)" = "POST /v1/oauth/token,POST /v1/messages,PUT /v1/organizations/workspaces/w1"
sed 's/,"way":"mint","grant":"g1"/,"grant":"g1"/' "$k47/log.jsonl" | sed '2s/"reason":"[^"]*"/"reason":"host not bound"/' >"$k47/log-control.jsonl"
lines="$(k47_lines "$n" <"$k47/log-control.jsonl")"
output="$lines"
label="control: carried lines that name no way and a refusal that names no allow rule are not counted as such"
check test "$(k47_field "$lines" allowed_mint) $(k47_field "$lines" refused_rule)" = "0 3"

# The Admin API stand's records and the exchange's list: three allowed requests carrying one token
# the exchange answered for svac_x, against a placeholder and a refused request reaching the stand.
printf '[{"access_token":"sk-ant-oat01-fix-not-a-secret","expires_in":3600,"service_account_id":"svac_x"},{"access_token":"sk-ant-oat01-oth-not-a-secret","expires_in":3600,"service_account_id":"svac_y"}]\n' >"$k47/tokens.json"
jq -n '[("GET /v1/organizations/workspaces"), ("POST /v1/organizations/workspaces"), ("DELETE /v1/organizations/workspaces/w1")]
  | map(split(" ") | {method: .[0], path: .[1], query: "", host: "api.anthropic.com", header: {Authorization: ["Bearer sk-ant-oat01-fix-not-a-secret"]}, body: ""})' >"$k47/api.json"
api="$(k47_api "$k47/api.json" "$k47/tokens.json" svac_x)"
output="$api"
label="k47_api counts three allowed records carrying the token the exchange answered for the secret, one value, no placeholder and no refused request"
check test "$(k47_field "$api" allowed) $(k47_field "$api" token_ok) $(k47_field "$api" distinct) $(k47_field "$api" placeholders) $(k47_field "$api" refused_reached)" = "3 3 1 0 0"
api="$(k47_api "$k47/api.json" "$k47/tokens.json" svac_y)"
output="$api"
label="control: the same records read against another secret's tokens carry none of its tokens"
check test "$(k47_field "$api" token_ok)" = 0
jq '. + [{method: "POST", path: "/v1/messages", query: "", host: "api.anthropic.com", header: {Authorization: ["Bearer agent-secrets-placeholder-not-a-secret"]}, body: ""}]' "$k47/api.json" >"$k47/api-control.json"
api="$(k47_api "$k47/api-control.json" "$k47/tokens.json" svac_x)"
output="$api"
label="control: a refused request that reached the stand with a placeholder is counted as both"
check test "$(k47_field "$api" refused_reached) $(k47_field "$api" placeholders)" = "1 1"

# The exchange's records against the iam stand's list.
printf '[{"account":"a@p.iam.gserviceaccount.com","audience":"https://api.anthropic.com","token":"idt-1"}]\n' >"$k47/identities.json"
jq -n '[{method: "POST", path: "/v1/oauth/token", body: ({grant_type: "g", assertion: "idt-1", organization_id: "org", federation_rule_id: "fdrl_r", service_account_id: "svac_x", workspace_id: "wrkspc_w"} | tojson)}]' >"$k47/exchange.json"
exchanges="$(k47_exchanges "$k47/exchange.json" "$k47/identities.json" a@p.iam.gserviceaccount.com svac_x org fdrl_r wrkspc_w)"
output="$exchanges"
label="k47_exchanges reads one exchange with the reader's token and the stored value's ids"
check test "$(k47_field "$exchanges" exchanges) $(k47_field "$exchanges" matching) $(k47_field "$exchanges" identity_tokens) $(k47_field "$exchanges" other_audiences)" = "1 1 1 0"
exchanges="$(k47_exchanges "$k47/exchange.json" "$k47/identities.json" a@p.iam.gserviceaccount.com svac_x other-org fdrl_r wrkspc_w)"
output="$exchanges"
label="control: an exchange that names another organization is not read as matching"
check test "$(k47_field "$exchanges" matching)" = 0

# The token search, and the list the rules test reads tags from.
printf 'X=sk-ant-oat01-a\n' >"$k47/env-with.txt"
printf 'X=agent-secrets-placeholder-a\n' >"$k47/env-without.txt"
output="$(k47_hits "$k47/env-with.txt") / $(k47_hits "$k47/env-without.txt") / $(k47_hits "$k47/nothing-here")"
label="k47_hits finds the token where it is, not where it is not, and a file it could not read is zero bytes, never a clean search"
check test "$output" = "hits=1 bytes=17 / hits=0 bytes=30 / hits=0 bytes=0"
printf '{"secrets":[{"name":"example/agent-secrets/airlock-anthropic-narrowed","tags":{"proxy":"anthropic","proxy-narrowed":"true"},"value":"v"}]}\n' >"$k47/fake.json"
output="$(k47_secrets_json "$k47/fake.json" | jq -c .)"
label="k47_secrets_json lists each fake secret as gcloud lists it, its tags as its annotations, and no value"
check test "$output" = '[{"name":"projects/000000000000/secrets/agent-secrets-airlock-anthropic-narrowed","annotations":{"proxy":"anthropic","proxy-narrowed":"true"}}]'

# The two control edits, on copies of the files they edit: each takes its text out of this tree's
# file, and refuses a file it has already been made on, whose build would be the stack's own.
envoy_dir="$(cd "$script_dir/.." && pwd)"
for defect in kind-allow lifetime; do
  ctl="$work/ctl-$defect"
  mkdir -p "$ctl/internal/cipher/proxyrules" "$ctl/internal/cipher/secrets"
  cp "$envoy_dir/internal/cipher/proxyrules/airlock.go" "$ctl/internal/cipher/proxyrules/"
  cp "$envoy_dir/internal/cipher/secrets/anthropicfederation.go" "$ctl/internal/cipher/secrets/"
  status=0
  k47_control_edit "$ctl" "$defect" || status=$?
  output="status $status"
  label="k47's $defect edit applies to this tree's file and takes its text out"
  check test "$status" -eq 0
  status=0
  k47_control_edit "$ctl" "$defect" || status=$?
  output="status $status"
  label="control: the $defect edit refuses a file that no longer holds its text"
  check test "$status" -ne 0
done

# --- The verdict: a property this head does not build is no pass, and a run that judged nothing
# is no pass either.
for function in pass fail unknown deferred report; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/airlock-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: airlock-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
verdict() { # <steps...>: runs them on fresh counters, answers report's last line and exit status
  local step out
  EXPECTED=() OBSERVED=() CONTROL=() VERDICTS=() PASSED=0 TOTAL=0 NOT_JUDGED=0 CHECK_ID=kx
  for step in "$@"; do $step what slice seen; done
  out="$(report)"
  printf '%s %s' "$?" "$(printf '%s' "$out" | tail -n 1)"
}
output="$(verdict pass)"; label="a run whose every property passed passes"; check test "${output%% *}" = 0
output="$(verdict pass unknown)"; label="a run with an UNKNOWN property exits 3, not 0"; check test "${output%% *}" = 3
output="$(verdict pass deferred)"; label="a run with a DEFERRED property exits 3, not 0"; check test "${output%% *}" = 3
output="$(verdict)"; label="a run that judged nothing exits 3, not 0"; check test "${output%% *}" = 3
output="$(verdict pass fail unknown)"; label="a run with a failed property exits 1"; check test "${output%% *}" = 1

if [[ "$failed" -ne 0 ]]; then
  printf 'airlock-check test: failed (%s checks)\n' "$failed"
  exit 1
fi
echo 'airlock-check test: passed'
