# shellcheck shell=bash disable=SC2154 # work, evidence, root, base_path, build_procs, gh_bin, d_dir, d_state, d_port and the helpers named on the page are the driver's

workflow_listener_port='' workflow_dispatch_port=''

workflow_build() {
  local commit=$1 src=$work/workflow/src bin=$work/workflow/bin log=$evidence/logs/workflow-build.log
  [ ! -f "$work/workflow/built" ] || return 0
  [ ! -f "$work/workflow/build.failed" ] || fail "$(cat "$work/workflow/build.failed")"
  mkdir -p "$src" "$bin"
  command -v bun >/dev/null || fail 'the workflow services need bun on PATH, which runs the fake secrets broker'
  workflow_build_failed() { printf '%s\n' "$1" >"$work/workflow/build.failed"; fail "$1"; }
  note "building the workflow services of $commit: Dispatch, the Envoy listener, NATS, the fake secrets broker and the GitHub fixture"
  git -C "$root" archive "$commit" | tar -x -C "$src" || workflow_build_failed "git archive $commit | tar -x for the workflow services failed"
  (cd "$src" && bun install --frozen-lockfile --ignore-scripts) >>"$log" 2>&1 ||
    workflow_build_failed "bun install --frozen-lockfile --ignore-scripts in the archived $commit failed; see $log"
  mkdir -p "$src/packages/daemon/cmd/v36-github-fixture"
  cp "$root/scripts/e2e/lib/v36-github-fixture.go.txt" "$src/packages/daemon/cmd/v36-github-fixture/main.go"
  GOMAXPROCS=$build_procs go -C "$src/packages/envoy" build -tags testhooks -o "$bin/envoy-dispatch" ./cmd/dispatch >>"$log" 2>&1 ||
    workflow_build_failed "go build -tags testhooks ./cmd/dispatch at $commit failed; see $log"
  GOMAXPROCS=$build_procs go -C "$src/packages/envoy" build -o "$bin/" ./cmd/listener ./internal/testnats/cmd/natsd \
    ./internal/testnats/cmd/fixturebuckets >>"$log" 2>&1 || workflow_build_failed "go build of the listener, natsd and fixturebuckets at $commit failed; see $log"
  GOMAXPROCS=$build_procs go -C "$src/packages/daemon" build -o "$bin/v36-github-fixture" ./cmd/v36-github-fixture >>"$log" 2>&1 ||
    workflow_build_failed "go build of the GitHub fixture in the tree of $commit failed; see $log"
  jq -n --arg commit "$commit" --arg dispatch "$(sha "$bin/envoy-dispatch")" --arg listener "$(sha "$bin/listener")" \
    --arg natsd "$(sha "$bin/natsd")" --arg buckets "$(sha "$bin/fixturebuckets")" --arg github "$(sha "$bin/v36-github-fixture")" \
    --arg fixture "$(sha "$root/scripts/e2e/lib/v36-github-fixture.go.txt")" --arg broker "$(sha "$src/packages/dispatch/e2e/fake-broker.ts")" \
    '{commit: $commit, binaries: {"envoy-dispatch": $dispatch, listener: $listener, natsd: $natsd, fixturebuckets: $buckets,
      "v36-github-fixture": $github}, sources: {"scripts/e2e/lib/v36-github-fixture.go.txt": $fixture,
      "packages/dispatch/e2e/fake-broker.ts": $broker}}' >"$work/workflow/build.json"
  touch "$work/workflow/built"
}

workflow_record() {
  local pid
  pid=$(daemon_pid "$1")
  printf '%s %s %s -\n' "$pid" "${started_at[$pid]:-gone}" "$1" >>"$work/procs"
}

workflow_up() {
  local commit=$1 w=$work/workflow bin src nats broker head git_dir run_path code
  [ ! -f "$w/up.json" ] || return 0
  workflow_build "$commit"
  bin=$w/bin src=$w/src
  git_dir=$(dirname "$(command -v git)")
  run_path=$git_dir:$base_path
  [ ! -f "$w/started" ] || fail "the workflow services did not come up earlier in this run, so none is started again; see the run log"
  touch "$w/started"
  mkdir -p "$w/nats-store" "$w/dispatch-home" "$w/broker-home" "$w/git/acme" "$w/seed"
  chmod 0700 "$w/dispatch-home" "$w/broker-home"
  (
    umask 077
    for name in dispatch-token envoy-token; do od -An -tx1 -N24 /dev/urandom | tr -d ' \n' >"$w/$name"; done
    printf 'v36-forward-repair-broker-subject\n' >"$w/broker-identity"
    { printf 'Authorization: Bearer '; cat "$w/envoy-token"; printf '\n'; } >"$w/envoy-auth-header"
  )
  start_process v36_natsd env -i PATH="$base_path" LEGION_E2E_RUN="$work" \
    "$bin/natsd" -envoy-stream -a 127.0.0.1 -p -1 -m -1 -sd "$w/nats-store"
  workflow_record v36_natsd
  await_start v36_natsd "$v36_natsd_pid" 120 "natsd to provision the notification stream" \
    grep -q 'provisioned ENVOY_NOTIFICATIONS' "$evidence/logs/v36_natsd.log"
  nats=$(report_port "$evidence/logs/v36_natsd.log" 'Listening for client connections on [^ ]*:') ||
    fail "natsd logged no client port; see $evidence/logs/v36_natsd.log"
  provision_fixture_buckets "$bin/fixturebuckets" "nats://127.0.0.1:$nats" "$evidence/logs/v36_fixturebuckets.log"
  start_held v36_listener workflow_listener_port ENVOY_LISTEN_FD --setting ENVOY_API_TOKEN="$(cat "$w/envoy-token")" \
    --env PATH="$base_path" --env LEGION_E2E_RUN="$work" --env ENVOY_LISTEN_HOST=127.0.0.1 \
    --env ENVOY_MACHINE_ID=v36-forward-repair --env NATS_URLS="nats://127.0.0.1:$nats" --env 'PORT={port}' -- "$bin/listener"
  workflow_record v36_listener
  await_start v36_listener "$v36_listener_pid" 120 "the Envoy listener to answer /v1/sessions" \
    curl -fsS --max-time 2 -H @"$w/envoy-auth-header" "http://127.0.0.1:$workflow_listener_port/v1/sessions"
  start_process v36_broker env -i PATH="$(dirname "$(command -v bun)"):$base_path" HOME="$w/broker-home" LEGION_E2E_RUN="$work" \
    FAKE_BROKER_PORT='' bun "$src/packages/dispatch/e2e/fake-broker.ts"
  workflow_record v36_broker
  await_start v36_broker "$v36_broker_pid" 120 "the fake secrets broker to report its port" \
    report_port "$evidence/logs/v36_broker.log" 'fake broker listener on 127\.0\.0\.1:'
  broker=$(report_port "$evidence/logs/v36_broker.log" 'fake broker listener on 127\.0\.0\.1:')
  # shellcheck disable=SC2016 # the expansions are the sh's own, of its two arguments
  env -i PATH="$run_path" HOME="$w/seed" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null \
    GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid \
    sh -c 'set -e
      git init -q --bare --initial-branch=main "$1"
      git init -q --initial-branch=main "$2"
      printf "# widgets\n" >"$2/README.md"
      git -C "$2" add -A
      git -C "$2" commit -q -m "seed the fixture repository"
      git -C "$2" push -q "$1" main' sh "$w/git/acme/widgets" "$w/seed/widgets" >>"$evidence/logs/workflow-seed.log" 2>&1 ||
    fail "could not seed the fixture repository; see $evidence/logs/workflow-seed.log"
  head=$(git -C "$w/git/acme/widgets" rev-parse main)
  start_process v36_github env -i PATH="$run_path" LEGION_E2E_RUN="$work" "$bin/v36-github-fixture" -git-root "$w/git" \
    -repo acme/widgets -head "$head" -ca "$w/github-ca.pem" -log "$evidence/logs/v36_github-requests.log"
  workflow_record v36_github
  await_start v36_github "$v36_github_pid" 60 "the GitHub fixture to report its proxy" jq -e .proxy "$evidence/logs/v36_github.log"
  create_db v36_dispatch
  cd "$src/packages/envoy" || fail "no directory $src/packages/envoy"
  start_held v36_dispatch workflow_dispatch_port DISPATCH_LISTEN_FD \
    --setting DATABASE_URL="$(dsn_of v36_dispatch)" --setting DISPATCH_AGENT_TOKEN="$(cat "$w/dispatch-token")" \
    --setting ENVOY_TOKEN="$(cat "$w/envoy-token")" \
    --env PATH="$base_path" --env HOME="$w/dispatch-home" --env XDG_CONFIG_HOME="$w/dispatch-home/.config" --env LEGION_E2E_RUN="$work" \
    --env DISPATCH_IDENTITY=header:X-Dispatch-User --env DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    --env NATS_URLS="nats://127.0.0.1:$nats" --env DISPATCH_LISTEN_HOST=127.0.0.1 \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
    --env ENVOY_URL="http://127.0.0.1:$workflow_listener_port" \
    --env DISPATCH_AGENT_SECRETS_URL="http://127.0.0.1:$broker" \
    --env DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$src/packages/dispatch/e2e/fake-broker-account-token" -- "$bin/envoy-dispatch"
  cd "$work" || fail "no directory $work"
  workflow_record v36_dispatch
  await_start v36_dispatch "$v36_dispatch_pid" 1800 "Dispatch to migrate its database and serve" \
    curl -fsS --max-time 2 "http://127.0.0.1:$workflow_dispatch_port/api/v1"
  jq -n --argjson nats "$nats" --argjson listener "$workflow_listener_port" --argjson broker "$broker" \
    --argjson dispatch "$workflow_dispatch_port" --arg head "$head" --arg gitPath "$git_dir" \
    --arg proxy "$(jq -r .proxy "$evidence/logs/v36_github.log")" --arg ca "$w/github-ca.pem" \
    '{nats: $nats, listener: $listener, broker: $broker, dispatch: $dispatch, repositoryHead: $head, gitPath: $gitPath,
      githubProxy: $proxy, githubCA: $ca, dispatchDatabase: "v36_dispatch"}' >"$w/up.json"
  code=$(workflow_person POST /api/v1/projects '{"key":"PROOF","name":"Proof"}' "$w/project.json")
  [ "$code" = 201 ] || fail "Dispatch answered POST /api/v1/projects for PROOF $code: $(head -c 300 "$w/project.json")"
  code=$(workflow_person PUT /api/v1/projects/PROOF/default-repository '{"repo":"acme/widgets"}' "$w/repository.json")
  [ "$code" = 200 ] || fail "Dispatch answered PUT /api/v1/projects/PROOF/default-repository $code: $(head -c 300 "$w/repository.json")"
}

workflow_value() { jq -r ".$1" "$work/workflow/up.json"; }

workflow_person() {
  local -a body=()
  [ -z "$3" ] || body=(-H 'Content-Type: application/json' --data-binary "$3")
  curl -sS --max-time 60 -o "$4" -w '%{http_code}' -X "$1" -H 'X-Dispatch-User: v36-person' ${body[@]+"${body[@]}"} \
    "http://127.0.0.1:$(workflow_value dispatch)$2" || printf '000'
}

workflow_daemon_yaml() {
  local port=$1 d=$2 w=$work/workflow expires role
  expires=$(date -u -d '+12 hour' +%Y-%m-%dT%H:%M:%SZ)
  for role in implement review; do
    jq -cn --arg token "ghs_${role}_fixture" --arg expires "$expires" \
      '{installations: {acme: {installation_id: 77, token: $token, expires_at: $expires}}}' >"$d/github-$role.json"
  done
  cat <<EOF
daemon_url: "http://127.0.0.1:$port"
dispatch_url: "http://127.0.0.1:$(workflow_value dispatch)"
dispatch_token_file: $w/dispatch-token
dispatch_token_broker: true
envoy_url: "http://127.0.0.1:$(workflow_value listener)"
envoy_token_file: $w/envoy-token
nats_urls: ["nats://127.0.0.1:$(workflow_value nats)"]
admission_cap: 4
projects: {PROOF: {}}
github_apps:
  implement: {app_id: "1", token_command: "cat $d/github-implement.json"}
  review: {app_id: "2", token_command: "cat $d/github-review.json"}
EOF
}

workflow_daemon_env() {
  local proxy
  proxy=$(workflow_value githubProxy)
  printf '%s\n' "LEGION_GH_PATH=$gh_bin" "HTTPS_PROXY=$proxy" "https_proxy=$proxy" \
    "NO_PROXY=127.0.0.0/8,localhost,::1" "no_proxy=127.0.0.0/8,localhost,::1" \
    "SSL_CERT_FILE=$(workflow_value githubCA)" "GIT_SSL_CAINFO=$(workflow_value githubCA)" \
    "AGENT_SECRETS_URL=http://127.0.0.1:$(workflow_value broker)" "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes" \
    "AGENT_SECRETS_MACHINE_TOKEN_FILE=$work/workflow/broker-identity"
}

workflow_grant() {
  local name=$1 issue=$2 token=$3 out=$4 file code
  file=$(find "${d_state[$name]}" -name 'standin-*.json' -type f -exec jq -r --arg t "$token" 'select(.claimToken == $t) | input_filename' {} + 2>/dev/null | tail -n 1)
  [ -n "$file" ] || fail "$name: no stand-in of $token wrote its registration, so no grant can be asked as its session"
  code=$(jq -c --arg i "$issue" '{sessionId, secret, tree: $i, issue: $i}' "$file" | (umask 077 && post "$name" /legion/v1/grants "$out" none)) || code=000
  driven "POST /legion/v1/grants {sessionId: <$token's session>, secret: <its registration secret>, tree: $issue, issue: $issue} -> $code; the grant it answers is withheld"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/grants as $token answered $code: $(jq -c '{code, error}' "$out" 2>/dev/null)"
}

claim_running() {
  local row
  row=$(claim_row "${d_db[$1]}" "$2") || return 1
  jq -e --argjson running "$running_states" '. != null and .locator != null and (.state as $s | any($running[]; . == $s))' <<<"$row" >/dev/null &&
    standin_alive "$1" "$2"
}

await_running() {
  local name=$1 token=$2 began=${spawn_at[$2]:-$EPOCHREALTIME}
  poll "$launch_seconds" claim_running "$name" "$token" ||
    fail "$name: $token did not run with a live stand-in within $launch_seconds s: $(claim_row "${d_db[$name]}" "$token")"
  calibrate "$name: $token from the workflow's start to a registered stand-in" "$(seconds_since "$began")"
}

workflow_steps() {
  sql "$1" "select jsonb_build_object(
    'issues', coalesce((select jsonb_agg(jsonb_build_object('key', j->'key', 'phase', j->'phase', 'status', j->'status',
      'generation', j->'generation', 'hold_reason', j->'hold_reason') order by j->>'key') from (select to_jsonb(i) as j from issues i) s), '[]'::jsonb),
    'plan_tasks', coalesce((select jsonb_agg(jsonb_build_object('issue', j->'issue', 'generation', j->'generation', 'task', j->'task',
      'state', j->'state', 'hold_reason', j->'hold_reason') order by j->>'issue', j->>'task') from (select to_jsonb(t) as j from plan_tasks t) s), '[]'::jsonb),
    'claims', coalesce((select jsonb_agg(jsonb_build_object('token', j->'token', 'state', j->'state', 'session_agent', j->'session_agent',
      'suspended_by', j->'suspended_by', 'retired_at_write_mark', j->'retired_at_write_mark') order by j->>'token') from (select to_jsonb(c) as j from claims c) s), '[]'::jsonb))"
}

workflow_owns_step() {
  workflow_steps "$1" | jq --arg issue "$2" --arg token "$3" '
    ([.issues[] | select(.key == $issue)][0]) as $i | ([.claims[] | select(.token == $token)][0]) as $c |
    $i != null and $c != null and $i.phase == "implementing" and
    any(.plan_tasks[]; .issue == $issue and .generation == $i.generation and .state == "running") and
    (($c.session_agent // "") | startswith("step:"))'
}

workflow_plan() {
  local issue=$1 name=$2 d arch code plan
  d=${d_dir[$name]}
  code=$(workflow_person POST /api/v1/issues "$(jq -cn --arg t "Fixture issue $issue" \
    '{project: "PROOF", title: $t, spec: "Make the fixture change."}')" "$d/issue-$issue.json")
  driven "Dispatch POST /api/v1/issues {project: PROOF, title: Fixture issue $issue, spec: <fixture spec>} as the person -> $code $(jq -r .key "$d/issue-$issue.json" 2>/dev/null)"
  [ "$code" = 201 ] && [ "$(jq -r .key "$d/issue-$issue.json")" = "$issue" ] ||
    fail "Dispatch answered POST /api/v1/issues $code with key $(jq -r .key "$d/issue-$issue.json" 2>/dev/null), want $issue"
  arch=$(token_of PROOF "$issue" architect)
  spawn_at["$arch"]=$EPOCHREALTIME
  code=$(workflow_person PATCH "/api/v1/issues/$issue" '{"status":"todo","labels":["legion"]}' "$d/todo-$issue.json")
  driven "Dispatch PATCH /api/v1/issues/$issue {status: todo, labels: [legion]} as the person -> $code"
  [ "$code" = 200 ] || fail "Dispatch answered PATCH /api/v1/issues/$issue $code: $(head -c 300 "$d/todo-$issue.json")"
  await_running "$name" "$arch"
  code=$(workflow_person POST "/api/v1/issues/$issue/artifacts" "$(jq -cn --arg c ':::plan_task{#a steps="implementer tester"}
Make the change the issue asks for.
:::
' '{name: "plan.md", content: $c}')" "$d/plan-$issue.json")
  plan=$(jq -r '.artifact.id // ""' "$d/plan-$issue.json")
  driven "Dispatch POST /api/v1/issues/$issue/artifacts {name: plan.md, content: one plan_task a with steps \"implementer tester\"} as the person -> $code $plan"
  [ "$code" = 201 ] && [ -n "$plan" ] || fail "Dispatch answered the plan upload of $issue $code: $(head -c 300 "$d/plan-$issue.json")"
  workflow_grant "$name" "$issue" "$arch" "$d/grant.json"
  code=$(jq -c --arg i "$issue" --arg a "$plan" '{grantId, issue: $i, artifactId: $a, version: 1}' "$d/grant.json" |
    post "$name" /legion/v1/plans/register "$d/register-plan-$issue.json" none) || code=000
  driven "POST /legion/v1/plans/register {grantId: <architect grant>, issue: $issue, artifactId: $plan, version: 1} -> $code $(head -c 300 "$d/register-plan-$issue.json")"
  [ "$code" = 200 ] || fail "$name: register_plan of $issue answered $code: $(head -c 400 "$d/register-plan-$issue.json")"
}

workflow_gate() {
  local issue=$1 name=$2 d arch code spec
  d=${d_dir[$name]}
  arch=$(token_of PROOF "$issue" architect)
  code=$(workflow_person GET "/api/v1/issues/$issue/summary" '' "$d/summary-$issue.json")
  spec=$(jq -r '[.documents[] | select(.slug == "spec") | .id][0] // ""' "$d/summary-$issue.json" 2>/dev/null)
  [ "$code" = 200 ] && [ -n "$spec" ] || fail "Dispatch's summary of $issue ($code) names no spec document"
  code=$(workflow_person POST "/api/v1/artifacts/$spec/reviews" '{"state":"approved"}' "$d/review-$issue.json")
  driven "Dispatch POST /api/v1/artifacts/$spec/reviews {state: approved} as the person -> $code"
  [ "$code" = 201 ] || fail "Dispatch answered the spec approval of $issue $code: $(head -c 300 "$d/review-$issue.json")"
  workflow_grant "$name" "$issue" "$arch" "$d/grant.json"
  code=$(jq -c --arg i "$issue" --arg a "$spec" '{grantId, issue: $i, artifactId: $a, version: 1}' "$d/grant.json" |
    post "$name" /legion/v1/gates/register "$d/register-gate-$issue.json" none) || code=000
  driven "POST /legion/v1/gates/register {grantId: <architect grant>, issue: $issue, artifactId: $spec, version: 1} -> $code"
  [ "$code" = 200 ] || fail "$name: register_gate of $issue answered $code: $(head -c 400 "$d/register-gate-$issue.json")"
}

workflow_open_step() {
  local issue=$1 name=$2 impl
  impl=$(token_of PROOF "$issue" implementer)
  workflow_plan "$issue" "$name"
  spawn_at["$impl"]=$EPOCHREALTIME
  workflow_gate "$issue" "$name"
  await_running "$name" "$impl"
  poll "$launch_seconds" workflow_step_owned "${d_db[$name]}" "$issue" "$impl" ||
    fail "$issue's implementer did not come to own its open step: $(workflow_steps "${d_db[$name]}")"
  poll "$launch_seconds" workflow_task_taken "${d_db[$name]}" "$impl" ||
    fail "$impl did not take its phase task within $launch_seconds s"
}

workflow_task_taken() {
  [ "$(sql "$1" "select count(*) from pending_task_deliveries where claim_token = '$(sql_text "$2")' and phase <> '' and confirmed_at is not null")" -gt 0 ]
}

workflow_step_owned() { [ "$(workflow_owns_step "$1" "$2" "$3")" = true ]; }
