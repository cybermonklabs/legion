# shellcheck shell=bash disable=SC2154 # work, evidence, root, base_path, build_procs, gh_bin, d_dir, d_state, d_port and the helpers named on the page are the driver's

workflow_listener_port='' workflow_dispatch_port='' workflow_home='' workflow_tag=v36 workflow_build_home=''

workflow_dir() { printf '%s\n' "${workflow_home:-$work/workflow}"; }

workflow_build_dir() { printf '%s\n' "${workflow_build_home:-$(workflow_dir)}"; }

workflow_build() {
  local commit=$1 w src bin log
  w=$(workflow_build_dir)
  src=$w/src bin=$w/bin log=$evidence/logs/${workflow_home:+${workflow_tag}_}workflow-build.log
  [ -z "$workflow_build_home" ] || log=$evidence/logs/$(basename "$workflow_build_home").log
  [ ! -f "$w/built" ] || return 0
  [ ! -f "$w/build.failed" ] || fail "$(cat "$w/build.failed")"
  mkdir -p "$src" "$bin"
  command -v bun >/dev/null || fail 'the workflow services need bun on PATH, which runs the fake secrets broker'
  workflow_build_failed() { printf '%s\n' "$1" >"$(workflow_build_dir)/build.failed"; fail "$1"; }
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
      "packages/dispatch/e2e/fake-broker.ts": $broker}}' >"$w/build.json"
  touch "$w/built"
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

workflow_project() {
  local key=$1 out=$work/workflow/project-$1.json code
  [ ! -f "$out.done" ] || return 0
  code=$(workflow_person POST /api/v1/projects "$(jq -cn --arg k "$key" '{key: $k, name: $k}')" "$out")
  driven "Dispatch POST /api/v1/projects {key: $key, name: $key} as the person -> $code"
  [ "$code" = 201 ] || fail "Dispatch answered POST /api/v1/projects for $key $code: $(head -c 300 "$out")"
  code=$(workflow_person PUT "/api/v1/projects/$key/default-repository" '{"repo":"acme/widgets"}' "$out")
  driven "Dispatch PUT /api/v1/projects/$key/default-repository {repo: acme/widgets} as the person -> $code"
  [ "$code" = 200 ] || fail "Dispatch answered PUT /api/v1/projects/$key/default-repository $code: $(head -c 300 "$out")"
  touch "$out.done"
}

workflow_person() {
  local -a body=()
  [ -z "$3" ] || body=(-H 'Content-Type: application/json' --data-binary "$3")
  curl -sS --max-time 60 -o "$4" -w '%{http_code}' -X "$1" -H 'X-Dispatch-User: v36-person' ${body[@]+"${body[@]}"} \
    "http://127.0.0.1:$(workflow_dispatch)$2" || printf '000'
}

workflow_daemon_yaml() {
  local port=$1 d=$2 project=${3:-PROOF} w=$work/workflow expires role
  expires=$(date -u -d '+12 hour' +%Y-%m-%dT%H:%M:%SZ)
  for role in implement review; do
    jq -cn --arg token "ghs_${role}_fixture" --arg expires "$expires" \
      '{installations: {acme: {installation_id: 77, token: $token, expires_at: $expires}}}' >"$d/github-$role.json"
  done
  cat <<EOF
daemon_url: "http://127.0.0.1:$port"
dispatch_url: "http://127.0.0.1:$(workflow_dispatch)"
dispatch_token_file: $w/dispatch-token
dispatch_token_broker: true
envoy_url: "http://127.0.0.1:$(workflow_value listener)"
envoy_token_file: $w/envoy-token
nats_urls: ["nats://127.0.0.1:$(workflow_value nats)"]
admission_cap: 4
projects: {$project: {}}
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

workflow_dispatch_override='' workflow_rollout_port=''

workflow_dispatch() { printf '%s\n' "${workflow_dispatch_override:-$(workflow_value dispatch)}"; }

workflow_rollout_build() {
  workflow_build_home=$work/workflow-build-${1:0:12}
  workflow_build "$1"
}

workflow_rollout_dispatch() {
  local commit=$1 label=$2 from=${3:-copy} w home dir db name dump
  w=$(workflow_dir)
  workflow_rollout_build "$commit"
  home=$workflow_build_home
  dir=$work/workflow-rollout-$label
  db=${label}_dispatch name=${label}_dispatch
  mkdir -p "$dir/home"
  chmod 0700 "$dir/home"
  create_db "$db"
  if [ "$from" = copy ]; then
    dump=$dir/$label.dump
    "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture \
      -d "$(workflow_value dispatchDatabase)" -f "$dump" >>"$evidence/logs/$name.restore.log" 2>&1 ||
      fail "pg_dump of the Dispatch database $(workflow_value dispatchDatabase) failed; see $evidence/logs/$name.restore.log"
    "$pg_bin/pg_restore" --exit-on-error --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" "$dump" \
      >>"$evidence/logs/$name.restore.log" 2>&1 || fail "pg_restore of the Dispatch copy into $db failed; see $evidence/logs/$name.restore.log"
    driven "pg_dump of the Dispatch database $(workflow_value dispatchDatabase), restored into $db for the Dispatch of ${commit:0:12}"
  fi
  cd "$home/src/packages/envoy" || fail "no directory $home/src/packages/envoy"
  start_held "$name" workflow_rollout_port DISPATCH_LISTEN_FD \
    --setting DATABASE_URL="$(dsn_of "$db")" --setting DISPATCH_AGENT_TOKEN="$(cat "$w/dispatch-token")" \
    --setting ENVOY_TOKEN="$(cat "$w/envoy-token")" \
    --env PATH="$base_path" --env HOME="$dir/home" --env XDG_CONFIG_HOME="$dir/home/.config" --env LEGION_E2E_RUN="$work" \
    --env DISPATCH_IDENTITY=header:X-Dispatch-User --env DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    --env NATS_URLS="nats://127.0.0.1:$(workflow_value nats)" --env DISPATCH_LISTEN_HOST=127.0.0.1 \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
    --env ENVOY_URL="http://127.0.0.1:$(workflow_value listener)" \
    --env DISPATCH_AGENT_SECRETS_URL="http://127.0.0.1:$(workflow_value broker)" \
    --env DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$home/src/packages/dispatch/e2e/fake-broker-account-token" -- "$home/bin/envoy-dispatch"
  cd "$work" || fail "no directory $work"
  workflow_record "$name"
  await_start "$name" "$(daemon_pid "$name")" 1800 "the Dispatch of ${commit:0:12} to migrate $db and serve" \
    curl -fsS --max-time 2 "http://127.0.0.1:$workflow_rollout_port/api/v1"
  workflow_dispatch_override=$workflow_rollout_port
  driven "the Dispatch of $commit serves on $db (from $from); the daemons started from here on and the person's calls reach it"
}

workflow_rollout_stop() {
  local pid start
  read -r pid start < <(awk -v n="${1}_dispatch" '$3 == n { p = $1; s = $2 } END { print p, s }' "$work/procs")
  if [ -n "$pid" ] && [ -n "$start" ] && [ "$start" != gone ]; then
    started_at["$pid"]=$start
    stop_pid "$pid"
  fi
  workflow_dispatch_override=''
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

workflow_default_plan=':::plan_task{#a steps="implementer tester"}
Make the change the issue asks for.
:::
'

workflow_plan() {
  local issue=$1 name=$2 content=${3:-$workflow_default_plan} project=${1%-*} d arch code plan
  d=${d_dir[$name]}
  if [ "$(jq -r .key "$d/issue-$issue.json" 2>/dev/null)" != "$issue" ]; then
    code=$(workflow_person POST /api/v1/issues "$(jq -cn --arg p "$project" --arg t "Fixture issue $issue" \
      '{project: $p, title: $t, spec: "Make the fixture change."}')" "$d/issue-$issue.json")
    driven "Dispatch POST /api/v1/issues {project: $project, title: Fixture issue $issue, spec: <fixture spec>} as the person -> $code $(jq -r .key "$d/issue-$issue.json" 2>/dev/null)"
    [ "$code" = 201 ] && [ "$(jq -r .key "$d/issue-$issue.json")" = "$issue" ] ||
      fail "Dispatch answered POST /api/v1/issues $code with key $(jq -r .key "$d/issue-$issue.json" 2>/dev/null), want $issue"
  fi
  arch=$(token_of "$project" "$issue" architect)
  spawn_at["$arch"]=$EPOCHREALTIME
  code=$(workflow_person PATCH "/api/v1/issues/$issue" '{"status":"todo","labels":["legion"]}' "$d/todo-$issue.json")
  driven "Dispatch PATCH /api/v1/issues/$issue {status: todo, labels: [legion]} as the person -> $code"
  [ "$code" = 200 ] || fail "Dispatch answered PATCH /api/v1/issues/$issue $code: $(head -c 300 "$d/todo-$issue.json")"
  await_running "$name" "$arch"
  code=$(workflow_person POST "/api/v1/issues/$issue/artifacts" "$(jq -cn --arg c "$content" '{name: "plan.md", content: $c}')" "$d/plan-$issue.json")
  plan=$(jq -r '.artifact.id // ""' "$d/plan-$issue.json")
  driven "Dispatch POST /api/v1/issues/$issue/artifacts {name: plan.md, content: $(jq -Rsc . <<<"$content")} as the person -> $code $plan"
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
  arch=$(token_of "${issue%-*}" "$issue" architect)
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
  impl=$(token_of "${issue%-*}" "$issue" implementer)
  workflow_plan "$issue" "$name" "${3:-$workflow_default_plan}"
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

workflow_producers() { printf '%s\n' saved-work ordinary-start backlog lease plans; }

workflow_project_of() {
  case $1 in
    saved-work) printf 'SAVED\n' ;;
    ordinary-start) printf 'ORDER\n' ;;
    backlog) printf 'BACKLOG\n' ;;
    lease) printf 'LEASE\n' ;;
    plans) printf 'PLANS\n' ;;
    *) return 1 ;;
  esac
}

wfp_rows() {
  case $1 in
    saved-work) printf '%s\n' operator controller ;;
    ordinary-start) printf '%s\n' start exit-wake ;;
    backlog) printf '%s\n' backlog ;;
    lease) printf '%s\n' lease ;;
    plans) printf '%s\n' unstarted one-task ;;
  esac
}

wfp_title() {
  case $1/$2 in
    saved-work/operator) printf '%s\n' 'PROOF-1 saved work under an old operator suspension: a saved start, a new wake, and the resume only an allowed actor makes' ;;
    saved-work/controller) printf '%s\n' 'PROOF-1 saved work under an old controller suspension: a saved start, a new wake, and the resume only an allowed actor makes' ;;
    ordinary-start/start) printf '%s\n' 'PROOF-4 ordinary queued start, under no stop, held by a barrier before its lease' ;;
    ordinary-start/exit-wake) printf '%s\n' 'PROOF-4 exitWake start, held by a barrier before its lease' ;;
    backlog/backlog) printf '%s\n' 'PROOF-1 issue moved to backlog through Dispatch while its claims exist (the second stop control)' ;;
    lease/lease) printf '%s\n' 'PROOF-5 leased outbox row whose external call is held when the old daemon dies' ;;
    plans/unstarted) printf '%s\n' 'PROOF-10 plans: unstarted work with no implementer' ;;
    plans/one-task) printf '%s\n' 'PROOF-10 plans: an old one-task plan with unmarked sections' ;;
  esac
}

workflow_unknown_rows() {
  jq -n '[
    {row: "PROOF-4 saved releaseResume start", status: "UNKNOWN",
     reason: "a releaseResume start comes from an idle release, and the predecessor reads idle release only from runtime.kubernetes.idle_release; this rig runs the tmux runtime and no container runtime",
     blockedBy: "6ca8f1c4:packages/daemon/internal/pause/pause.go:40"},
    {row: "PROOF-4 backstop wake start queued under an open pause", status: "UNKNOWN",
     reason: "the predecessor refuses a pause under the tmux runtime (\"a pause stops and wakes roles through the idle release, which runs only under runtime: kubernetes\"), and backstop wakes come from idle release",
     blockedBy: "6ca8f1c4:packages/daemon/internal/pause/pause.go:43-48,60"},
    {row: "PROOF-5 working attempt held at the model fixture", status: "UNKNOWN",
     reason: "the only worker this rig runs answers each prompt with one turn (agent_start, agent_end) and makes no tool call, and the rig has no model fixture that holds a turn after it creates workspace evidence",
     blockedBy: "6ca8f1c4:packages/daemon/internal/runtime/tmux/testdata/omp-standin.go:7-8"},
    {row: "PROOF-6 structural finding: a plan the old daemon holds that the obsolete-holds query flags", status: "UNKNOWN",
     reason: "condition 15 (two or more tasks that record no needs) is a plan the predecessor refuses at intake (two tasks that no task needs); conditions 1-14, condition 4 of the late-write leg included, need a held task or a joined member past its lead, which needs an implementer report, and the predecessor accepts an implementer report only with an open pull request it reads from GitHub, which the GitHub fixture does not serve",
     blockedBy: "6ca8f1c4:packages/daemon/internal/plan/validate.go:664-667; 6ca8f1c4:packages/daemon/internal/api/handoff.go:603-692; scripts/e2e/lib/v36-github-fixture.go.txt:87-110"},
    {row: "PROOF-9 reports: a worker report with a real resend and a missing resend", status: "UNKNOWN",
     reason: "the worker this rig runs makes no tool call, so it calls no handoff_complete; a report sent as the worker would still need an open pull request the predecessor reads from GitHub, which the GitHub fixture does not serve",
     blockedBy: "6ca8f1c4:packages/daemon/internal/runtime/tmux/testdata/omp-standin.go:7-8; 6ca8f1c4:packages/daemon/internal/api/handoff.go:603-692; scripts/e2e/lib/v36-github-fixture.go.txt:87-110"},
    {row: "PROOF-10 plans: a returned attempt", status: "UNKNOWN",
     reason: "work returns through a tester or reviewer report on a finished implementer step, and an implementer step finishes only through a report the predecessor accepts with an open pull request read from GitHub, which the GitHub fixture does not serve",
     blockedBy: "6ca8f1c4:packages/daemon/internal/api/handoff.go:603-692; scripts/e2e/lib/v36-github-fixture.go.txt:87-110"},
    {row: "PROOF-10 plans: an active plan that current intake refuses", status: "UNKNOWN",
     reason: "the candidate plan intake refuses the same causes as the predecessor (causeWords differ only in the wording of slotVolume), so no plan the predecessor accepts is refused by the candidate; the intake that refuses one is the task engine branch'\''s, on neither revision",
     blockedBy: "8b17ae04:packages/daemon/internal/plan/validate.go:102-133; 6ca8f1c4:packages/daemon/internal/plan/validate.go:92-123"}
  ]'
}

workflow_rows_of() {
  local id
  workflow_project_of "$1" >/dev/null || return 1
  for id in $(wfp_rows "$1"); do wfp_title "$1" "$id"; done
}

wfp_name='' wfp_dir='' wfp_project='' wfp_daemon='' wfp_bin='' wfp_launch_seconds=1800 wfp_window=120

workflow_produce() {
  local name=$1 dir=$2 db id launch_seconds=$wfp_launch_seconds
  wfp_project=$(workflow_project_of "$name") || fail "no workflow producer is named $name"
  wfp_name=$name wfp_dir=$work/fixtures/wf-$name
  rm -rf "$wfp_dir"
  mkdir -p "$wfp_dir"
  : >"$wfp_dir/barriers"
  : >"$wfp_dir/stopped"
  trap 'wfp_release_barriers; stop_case_daemons' EXIT
  require_build "$old_ref" old
  wfp_bin=$built_dir
  workflow_up "$old_commit"
  workflow_project "$wfp_project"
  class_prepare
  db=v36_fx_${name//-/_}
  create_db "$db"
  wfp_daemon=producer_${name//-/_}
  daemon_start "$wfp_daemon" "$wfp_bin" "$db" "$wfp_project" workflow
  daemon_await_health "$wfp_daemon" "$health_seconds" || fail "the old daemon of producer $name did not serve /healthz"
  for id in $(wfp_rows "$name"); do wfp_guard "$id" "wfp_${name//-/_}_${id//-/_}" "$db"; done
  daemon_stop "$wfp_daemon" keep-workers
  if [ -f "$wfp_dir/daemon-killed" ]; then
    driven "the old daemon was killed with SIGKILL while its call was held -> exit ${d_exit[$wfp_daemon]}"
  else
    driven "SIGTERM to the old daemon -> exit ${d_exit[$wfp_daemon]}"
    [ "${d_exit[$wfp_daemon]}" = 0 ] || fail "the old daemon of producer $name exited ${d_exit[$wfp_daemon]} on SIGTERM"
  fi
  "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" -f "$dir/$name.dump" ||
    fail "pg_dump of $db failed"
  driven "pg_dump --format=custom --no-owner --no-privileges -d <fixture database> -f $name.dump"
  readback_json "$db" >"$wfp_dir/store.json"
  for id in $(wfp_rows "$name"); do [ -s "$wfp_dir/$id.failed" ] || wfp_set "$id" after "$("wfp_${name//-/_}_${id//-/_}_read" "$db")"; done
  wfp_release_barriers
  if declare -F "wfp_${name//-/_}_control" >/dev/null; then wfp_guard control "wfp_${name//-/_}_control" "$db"; fi
  wfp_manifest "$dir"
}

wfp_guard() {
  local id=$1 fn=$2 f=$wfp_dir/$1 status
  shift 2
  [ -f "$f.json" ] || printf '{}\n' >"$f.json"
  set +e
  (
    set -e
    rig_failure_file=$f.failed
    : >"$rig_failure_file"
    "$fn" "$@"
  )
  status=$?
  set -e
  if [ "$status" = 0 ]; then
    rm -f "$f.failed"
  elif [ ! -s "$f.failed" ]; then
    printf 'its steps exited %s before they named why; see the run log\n' "$status" >"$f.failed"
  fi
}

wfp_set() {
  local f=$wfp_dir/$1.json
  [ -f "$f" ] || printf '{}\n' >"$f"
  jq -c --arg k "$2" --argjson v "$3" '.[$k] = $v' "$f" >"$f.new" && mv "$f.new" "$f"
}

wfp_get() { jq -c --arg k "$2" '.[$k] // null' "$wfp_dir/$1.json" 2>/dev/null || printf 'null\n'; }

wfp_before() { wfp_set "$1" before "$("wfp_${wfp_name//-/_}_${1//-/_}_read" "$2")"; }

wfp_issue() {
  local title="Fixture issue $wfp_project $1" d=${d_dir[$wfp_daemon]} out code key
  out=$(mktemp "$d/issue.XXXXXX")
  code=$(workflow_person POST /api/v1/issues "$(jq -cn --arg p "$wfp_project" --arg t "$title" \
    '{project: $p, title: $t, spec: "Make the fixture change.", force: true}')" "$out")
  key=$(jq -r '.key // ""' "$out" 2>/dev/null)
  driven "Dispatch POST /api/v1/issues {project: $wfp_project, title: $title, spec: <fixture spec>, force: true} as the person -> $code $key"
  [ "$code" = 201 ] && [[ $key == "$wfp_project"-* ]] || fail "Dispatch answered POST /api/v1/issues for $wfp_project $code: $(head -c 300 "$out")"
  mv "$out" "$d/issue-$key.json"
  printf '%s\n' "$key"
}

wfp_lane_key() { printf "hashtext('legion.outbox.lifecycle:%s')" "$(sql_text "$1")"; }

wfp_lane_held() {
  [ "$(psql_run -d "$1" -c "begin" -c "select pg_try_advisory_xact_lock($(wfp_lane_key "$2"))" -c "rollback")" = f ]
}

wfp_lane_free() { ! wfp_lane_held "$1" "$2"; }

wfp_lane_barrier() {
  local db=$1 issue=$2 name pid
  name=v36_barrier_${wfp_name//-/_}_${issue//-/_}
  start_process "$name" "$pg_bin/psql" -X -q -At -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
    -c "set application_name = 'v36-barrier'" -c "set client_connection_check_interval = '1s'" \
    -c "select pg_advisory_lock($(wfp_lane_key "$issue"))" -c "select pg_sleep(86400)"
  pid=$(daemon_pid "$name")
  printf '%s %s %s -\n' "$pid" "${started_at[$pid]:-gone}" "$name" >>"$work/procs"
  printf '%s %s %s %s\n' "$pid" "${started_at[$pid]:-gone}" "$db" "$issue" >>"$wfp_dir/barriers"
  poll 60 wfp_lane_held "$db" "$issue" || fail "the barrier connection did not take the outbox lifecycle key of $issue"
  driven "barrier: a driver connection holds pg_advisory_lock(hashtext('legion.outbox.lifecycle:$issue')), the key the predecessor takes before it leases a lifecycle row of $issue; it writes no row"
}

wfp_hold_process() {
  local pid=$1 what=$2
  printf '%s %s\n' "$pid" "$(proc_start "$pid")" >>"$wfp_dir/stopped"
  kill -STOP "$pid"
  driven "SIGSTOP to $what (pid $pid), a controlled interruption: it holds every answer until SIGCONT"
}

wfp_release_barriers() {
  local pid start db issue
  [ -n "$wfp_dir" ] && [ -f "$wfp_dir/barriers" ] && [ -f "$wfp_dir/stopped" ] || return 0
  while read -r pid start db issue; do
    [ -n "$pid" ] || continue
    started_at["$pid"]=$start
    stop_pid "$pid"
    poll 30 wfp_lane_free "$db" "$issue" ||
      fail "the outbox lifecycle key of $issue was still held 30 s after its barrier connection (pid $pid) ended"
    driven "the barrier connection (pid $pid) ended after the dump and the key of $issue read free; it wrote nothing"
  done <"$wfp_dir/barriers"
  : >"$wfp_dir/barriers"
  while read -r pid start; do
    [ -n "$pid" ] && [ "$(proc_start "$pid")" = "$start" ] || continue
    kill -CONT "$pid"
    driven "SIGCONT to pid $pid after the dump"
  done <"$wfp_dir/stopped"
  : >"$wfp_dir/stopped"
}

wfp_service_pid() {
  awk -v n="$1" '$3 == n { pid = $1 } END { print pid }' "$work/procs"
}

wfp_publish() {
  local token=$1 text=$2 key=$3 out code
  out=$wfp_dir/publish-$key.json
  code=$(jq -cn --arg t "notifications.role.$token" --arg m "$text" --arg k "$key" \
    '{topic: $t, message: $m, payload: "null", dedupe_key: $k, source_session: "v36-forward-repair", handoff: false, keep: true}' |
    curl -sS --max-time 60 -o "$out" -w '%{http_code}' -H @"$work/workflow/envoy-auth-header" -H 'Content-Type: application/json' \
      --data-binary @- "http://127.0.0.1:$(workflow_value listener)/v1/messages/publish") || code=000
  driven "Envoy listener POST /v1/messages/publish {topic: notifications.role.$token, message: <fixture text>, dedupe_key: $key, keep: true} -> $code"
  [ "$code" = 200 ] || [ "$code" = 202 ] || fail "the Envoy listener answered the publish to $token $code: $(head -c 300 "$out")"
}

wfp_precheck() {
  local file out status=0
  [ -n "$class_bin" ] || { jq -cn --arg why "${class_unread:-no class commit was built}" '{read: false, why: $why}'; return 0; }
  file=$(mktemp "$work/dsn.XXXXXX")
  printf '%s\n' "$(dsn_of "$1")" >"$file"
  out=$(clean_env "$work" "$class_bin/legion" store precheck --postgres-dsn-file "$file" --project "$wfp_project" 2>/dev/null) || status=$?
  rm -f "$file"
  jq -cn --arg out "$out" --argjson exit "$status" --arg commit "$(jq -r .commit "$class_bin/build.json")" --arg p "$wfp_project" '
    ($out | try fromjson catch null) as $r |
    if ($r | type) != "object" then {read: false, exit: $exit, why: "the precheck printed no report", output: $out[0:2000]}
    else {read: true, commit: $commit, command: "legion store precheck --postgres-dsn-file <file> --project \($p)", exit: $exit,
      status: $r.status, checks: $r.checks, findings: ($r.findings // []), reported: ($r.reported // [])} end'
}

wfp_claim() {
  sql "$1" "select coalesce((select jsonb_build_object('token', j->'token', 'state', j->'state', 'suspended_by', j->'suspended_by',
    'session', j->'session', 'locator', j->'locator', 'generation', j->'generation', 'retired', j->'retired',
    'retired_at_write_mark', j->'retired_at_write_mark', 'session_agent', j->'session_agent')
    from (select to_jsonb(c) as j from claims c) s where j->>'token' = '$(sql_text "$2")'), 'null'::jsonb)"
}

wfp_starts() {
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('id', id, 'role', payload->>'role', 'token', payload->>'token',
    'wakeKind', payload->>'wakeKind', 'generation', payload->'generation', 'entry', payload->'entry', 'attempts', attempts,
    'next_at', next_at, 'created_at', created_at, 'leased', lease_token <> '', 'lease_until', lease_until, 'write_mark', write_mark,
    'payload', payload) order by id), '[]'::jsonb)
    from outbox where issue = '$(sql_text "$2")' and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = '$(sql_text "$3")'"
}

wfp_deliveries() {
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('delivery_id', j->'delivery_id', 'phase', j->'phase', 'plan_task', j->'plan_task',
    'confirmed_at', j->'confirmed_at', 'news_only', j->'news_only', 'queued_at', j->'queued_at') order by j->>'queued_at'), '[]'::jsonb)
    from (select to_jsonb(p) as j from pending_task_deliveries p) s where j->>'claim_token' = '$(sql_text "$2")'"
}

wfp_saved_work() {
  local db=$1 id=$2 actor=$3 issue impl row log mark window starts launches
  issue=$(wfp_issue "$id")
  impl=$(token_of "$wfp_project" "$issue" implementer)
  wfp_set "$id" issue "\"$issue\""
  wfp_set "$id" tokens "[\"$impl\"]"
  workflow_plan "$issue" "$wfp_daemon"
  spawn_claim "$wfp_daemon" "$issue" implementer
  await_running "$wfp_daemon" "$impl"
  wfp_set "$id" running "$(wfp_claim "$db" "$impl")"
  wfp_before "$id" "$db"
  case $actor in
    operator) suspend_by_operator "$wfp_daemon" "$impl" ;;
    controller) suspend_by_controller "$wfp_daemon" "$issue" implementer ;;
  esac
  poll "$launch_seconds" claim_is "$wfp_daemon" "$impl" suspended "$actor" ||
    fail "$impl did not read suspended by the $actor: $(claim_row "$db" "$impl")"
  workflow_gate "$issue" "$wfp_daemon"
  poll "$launch_seconds" wfp_start_queued "$db" "$issue" implementer ||
    fail "the gate of $issue queued no supervise start for its suspended implementer within $launch_seconds s"
  row=$(wfp_starts "$db" "$issue" implementer | jq '.[0].id')
  wfp_set "$id" startRow "$row"
  starts=$(wfp_starts "$db" "$issue" implementer | jq -c '[.[].id]')
  launches=$(standins_for "$wfp_daemon" "$impl" | jq length)
  log=$evidence/logs/$wfp_daemon.log
  mark=$(wc -l <"$log")
  wfp_publish "$impl" "A new wake for the suspended implementer of $issue." "v36-new-wake-$issue"
  window=$wfp_window
  sleep "$window"
  wfp_set "$id" newWake "$(jq -cn --argjson claim "$(wfp_claim "$db" "$impl")" --argjson before "$starts" \
    --argjson after "$(wfp_starts "$db" "$issue" implementer | jq -c '[.[].id]')" --argjson l0 "$launches" \
    --argjson l1 "$(standins_for "$wfp_daemon" "$impl" | jq length)" --argjson w "$window" --arg actor "$actor" \
    --argjson lines "$(tail -n +"$((mark + 1))" "$log" | grep -F -- "$impl" | jq -Rsc 'split("\n") | map(select(. != "") | (fromjson? // .) | if type == "object" then {msg, time} else . end)')" '
    {published: "notifications.role.\($claim.token)", watchedSeconds: $w, claimAfter: $claim, startsBefore: $before, startsAfter: $after,
     workersRegisteredBefore: $l0, workersRegisteredAfter: $l1, daemonLogLines: $lines,
     oldKeepsTheStop: ($claim.state == "suspended" and $claim.suspended_by == $actor and $claim.locator == null and $after == $before and $l1 == $l0)}')"
  [ "$(wfp_get "$id" newWake | jq .oldKeepsTheStop)" = true ] ||
    fail "after the new wake the old daemon did not keep $impl stopped with its saved start: $(wfp_get "$id" newWake)"
}

wfp_start_queued() { [ "$(wfp_starts "$1" "$2" "$3" | jq length)" -gt 0 ]; }

wfp_saved_work_read_of() {
  local db=$1 id=$2 issue token
  issue=$(wfp_get "$id" issue | jq -r .)
  token=$(wfp_get "$id" tokens | jq -r '.[0]')
  jq -cn --argjson claim "$(wfp_claim "$db" "$token")" --argjson starts "$(wfp_starts "$db" "$issue" implementer)" \
    --argjson deliveries "$(wfp_deliveries "$db" "$token")" --argjson running "$(wfp_get "$id" running)" --arg actor "$id" '
    {claim: $claim, starts: [$starts[] | del(.payload) + {task: (.payload.task // null)}], deliveries: $deliveries,
     formed: ($claim != null and $claim.state == "suspended" and $claim.suspended_by == $actor and $claim.locator == null
       and $running != null and $claim.session == $running.session and ($claim.session // "") != ""
       and any($starts[]; .leased == false and (.payload.task // "") != ""))}'
}

wfp_saved_work_operator() { wfp_saved_work "$1" operator operator; }
wfp_saved_work_controller() { wfp_saved_work "$1" controller controller; }
wfp_saved_work_operator_read() { wfp_saved_work_read_of "$1" operator; }
wfp_saved_work_controller_read() { wfp_saved_work_read_of "$1" controller; }

wfp_controller_grant() {
  local name=$1 d contract code
  d=${d_dir[$name]}
  contract=$(jq -r .contract.source "${d_bin[$name]}/build.json")
  code=$(jq -cn --argjson c "$contract" '{pluginContract: $c}' | (umask 077 && post "$name" /legion/v1/controller/secret "$d/controller-secret.json")) || code=000
  driven "POST /legion/v1/controller/secret {pluginContract: $contract} (operator bearer) -> $code; the secret it answers is withheld"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/controller/secret answered $code"
  code=$(jq -c --argjson c "$contract" '{bootToken: .secret, sessionId: "ses_controller", ompSessionFile: "/sessions/ses_controller.jsonl", agentId: "ses_controller", pluginContract: $c}' "$d/controller-secret.json" |
    (umask 077 && post "$name" /legion/v1/claims/register "$d/controller-register.json" none)) || code=000
  driven "POST /legion/v1/claims/register {bootToken: <controller secret>, sessionId: ses_controller, ...} -> $code"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/claims/register for the controller answered $code"
  code=$(jq -c '{sessionId: "ses_controller", secret: .secret}' "$d/controller-register.json" |
    (umask 077 && post "$name" /legion/v1/grants "$d/controller-grant.json" none)) || code=000
  driven "POST /legion/v1/grants {sessionId: ses_controller, secret: <registration secret>} -> $code"
  [ "$code" = 200 ] || [ "$code" = 201 ] || fail "$name: POST /legion/v1/grants for the controller answered $code"
}

wfp_agent_resume() {
  local name=$1 issue=$2 out code why
  out=${d_dir[$name]}/agents-resume-$issue.json
  if ! why=$( (rig_failure_file='' && wfp_controller_grant "$name") 2>&1); then
    jq -cn --arg why "$why" '{actor: "controller", route: "POST /legion/v1/agents/resume", code: null, failed: $why}'
    return 0
  fi
  code=$(jq -c --arg issue "$issue" '{grantId: .grantId, issue: $issue, role: "implementer"}' "${d_dir[$name]}/controller-grant.json" |
    post "$name" /legion/v1/agents/resume "$out" none) || code=000
  driven "POST /legion/v1/agents/resume {grantId: <controller grant>, issue: $issue, role: implementer} -> $code $(head -c 300 "$out")"
  jq -cn --arg code "$code" --arg body "$(head -c 1000 "$out")" '{actor: "controller", route: "POST /legion/v1/agents/resume", code: $code, body: ($body | try fromjson catch $body)}'
}

wfp_operator_resume() {
  local name=$1 token=$2 status=0 text
  text=$(cli "$name" claims resume --claim "$token" 2>&1) || status=$?
  driven "legion claims resume --claim $token --operator-token-file <operator token file> --port <daemon port> -> exit $status: $(tr '\n' ' ' <<<"$text")"
  jq -cn --argjson exit "$status" --arg said "$text" '{actor: "operator", route: "legion claims resume --claim", exit: $exit, said: $said}'
}

wfp_resumed_once() {
  local name=$1 token=$2 session=$3
  standins_for "$name" "$token" | jq -e --arg s "$session" 'length == 1 and .[0].sessionId == $s' >/dev/null
}

wfp_saved_work_control() {
  local db=$1 name=${wfp_daemon}_control id token issue window before answer other allowed session
  [ ! -s "$wfp_dir/operator.failed" ] || [ ! -s "$wfp_dir/controller.failed" ] || return 0
  daemon_start "$name" "$wfp_bin" "$db" "$wfp_project" workflow
  trap 'stop_case_daemons' EXIT
  daemon_await_health "$name" "$health_seconds" || fail "the old daemon did not serve /healthz again on the producer's store"
  window=$wfp_window
  sleep "$window"
  for id in operator controller; do
    [ ! -s "$wfp_dir/$id.failed" ] || continue
    token=$(wfp_get "$id" tokens | jq -r '.[0]')
    before=$(wfp_get "$id" after)
    wfp_set "$id" control "$(jq -cn --argjson claim "$(wfp_claim "$db" "$token")" --argjson reg "$(standins_for "$name" "$token")" \
      --argjson w "$window" --argjson b "$before" --arg actor "$id" '
      {oldBoot: {watchedSeconds: $w, claim: $claim, workersRegistered: ($reg | length),
        keptAtBoot: ($claim.state == "suspended" and $claim.suspended_by == $actor and $claim.locator == null and ($reg | length) == 0)}}')"
  done
  if [ ! -s "$wfp_dir/operator.failed" ]; then
    token=$(wfp_get operator tokens | jq -r '.[0]')
    issue=$(wfp_get operator issue | jq -r .)
    session=$(wfp_get operator after | jq -r .claim.session)
    other=$(wfp_agent_resume "$name" "$issue")
    sleep 5
    other=$(jq -c --argjson claim "$(wfp_claim "$db" "$token")" --argjson reg "$(standins_for "$name" "$token")" \
      '. + {claimAfter: $claim, workersRegistered: ($reg | length), refused: (.code != null and .code != "200" and .code != "202" and $claim.state == "suspended" and ($reg | length) == 0)}' <<<"$other")
    answer=$(wfp_operator_resume "$name" "$token")
    poll "$launch_seconds" wfp_resumed_once "$name" "$token" "$session" || true
    sleep 5
    allowed=$(jq -c --argjson claim "$(wfp_claim "$db" "$token")" --argjson reg "$(standins_for "$name" "$token")" --arg s "$session" \
      --argjson starts "$(wfp_starts "$db" "$issue" implementer | jq -c '[.[].id]')" \
      '. + {claimAfter: $claim, workers: $reg, startsLeft: $starts,
        continuedOnce: (.exit == 0 and ($reg | length) == 1 and $reg[0].sessionId == $s and $claim.session == $s and $claim.state != "suspended")}' <<<"$answer")
    wfp_set operator control "$(wfp_get operator control | jq -c --argjson o "$other" --argjson a "$allowed" '. + {resumeByAnotherActor: $o, resumeByTheAllowedActor: $a}')"
  fi
  if [ ! -s "$wfp_dir/controller.failed" ]; then
    token=$(wfp_get controller tokens | jq -r '.[0]')
    issue=$(wfp_get controller issue | jq -r .)
    session=$(wfp_get controller after | jq -r .claim.session)
    answer=$(wfp_agent_resume "$name" "$issue")
    poll "$launch_seconds" wfp_resumed_once "$name" "$token" "$session" || true
    sleep 5
    allowed=$(jq -c --argjson claim "$(wfp_claim "$db" "$token")" --argjson reg "$(standins_for "$name" "$token")" --arg s "$session" \
      --argjson starts "$(wfp_starts "$db" "$issue" implementer | jq -c '[.[].id]')" \
      '. + {claimAfter: $claim, workers: $reg, startsLeft: $starts,
        continuedOnce: ((.code == "200" or .code == "202") and ($reg | length) == 1 and $reg[0].sessionId == $s and $claim.session == $s and $claim.state != "suspended")}' <<<"$answer")
    wfp_set controller control "$(wfp_get controller control | jq -c --argjson a "$allowed" '. + {resumeByTheAllowedActor: $a}')"
  fi
  daemon_stop "$name"
}

wfp_control() { wfp_set "$1" control "$(wfp_get "$1" control | jq -c --argjson v "$2" '(. // {}) + $v')"; }

wfp_issue_row() {
  sql "$1" "select coalesce((select jsonb_build_object('key', j->'key', 'status', j->'status', 'phase', j->'phase',
    'generation', j->'generation', 'hold_reason', j->'hold_reason', 'held_from', j->'held_from', 'dispatch_status', j->'dispatch_status',
    'issue_state', j->'issue_state', 'stopped_by', j->'stopped_by')
    from (select to_jsonb(i) as j from issues i) s where j->>'key' = '$(sql_text "$2")'), 'null'::jsonb)"
}

wfp_issue_claims() {
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('token', j->'token', 'role', j->'role', 'state', j->'state',
    'suspended_by', j->'suspended_by', 'retired', j->'retired', 'retired_at_write_mark', j->'retired_at_write_mark',
    'locator', j->'locator', 'session', j->'session', 'generation', j->'generation') order by j->>'token'), '[]'::jsonb)
    from (select to_jsonb(c) as j from claims c) s where j->>'issue' = '$(sql_text "$2")'"
}

wfp_issue_rows() {
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('id', id, 'kind', kind, 'op', payload->>'op', 'role', payload->>'role',
    'noticeKind', payload->>'kind', 'attempts', attempts, 'next_at', next_at, 'leased', lease_token <> '', 'lease_token', lease_token,
    'lease_until', lease_until, 'last_error', left(last_error, 300)) order by id), '[]'::jsonb) from outbox where issue = '$(sql_text "$2")'"
}

wfp_ordinary_start_start() {
  local db=$1 issue impl row
  issue=$(wfp_issue start)
  impl=$(token_of "$wfp_project" "$issue" implementer)
  wfp_set start issue "\"$issue\""
  wfp_set start tokens "[\"$impl\"]"
  workflow_plan "$issue" "$wfp_daemon"
  wfp_before start "$db"
  wfp_lane_barrier "$db" "$issue"
  workflow_gate "$issue" "$wfp_daemon"
  poll "$launch_seconds" wfp_start_queued "$db" "$issue" implementer ||
    fail "the gate of $issue queued no supervise start for its implementer within $launch_seconds s"
  sleep "$wfp_window"
  row=$(wfp_starts "$db" "$issue" implementer | jq '[.[] | select(.leased == false and .attempts == 0)][0].id // empty')
  [ -n "$row" ] || fail "the lane barrier did not keep $issue's implementer start unleased: $(wfp_starts "$db" "$issue" implementer | jq -c '[.[] | del(.payload)]')"
  wfp_control start "$(jq -cn --argjson row "$row" --argjson w "$wfp_window" \
    '{startRow: $row, heldSeconds: $w, held: "the lane barrier held the outbox lifecycle key of the issue from before the gate until after the dump, so the row was never leased"}')"
}

wfp_ordinary_start_start_read() {
  local db=$1 issue token
  issue=$(wfp_get start issue | jq -r .)
  token=$(wfp_get start tokens | jq -r '.[0]')
  jq -cn --argjson starts "$(wfp_starts "$db" "$issue" implementer)" --argjson claim "$(wfp_claim "$db" "$token")" \
    --argjson stops "$(wfp_issue_claims "$db" "$issue" | jq -c '[.[] | select(.state == "suspended" or .state == "retired")]')" '
    {starts: [$starts[] | del(.payload) + {payload: (.payload | del(.task)), task: ((.payload.task // "") | .[0:200])}], claim: $claim, stoppedClaims: $stops,
     formed: (any($starts[]; .leased == false and .attempts == 0) and ($stops | length) == 0
       and ($claim == null or ([$claim.state] | inside(["launching", "starting", "ready", "idle", "working"]) | not)))}'
}

wfp_ordinary_start_exit_wake() {
  local db=$1 issue arch file generation out code
  issue=$(wfp_issue exit-wake)
  arch=$(token_of "$wfp_project" "$issue" architect)
  wfp_set exit-wake issue "\"$issue\""
  wfp_set exit-wake tokens "[\"$arch\"]"
  workflow_plan "$issue" "$wfp_daemon"
  wfp_before exit-wake "$db"
  file=$(find "${d_state[$wfp_daemon]}" -name 'standin-*.json' -type f -exec jq -r --arg t "$arch" 'select(.claimToken == $t) | input_filename' {} + 2>/dev/null | tail -n 1)
  [ -n "$file" ] || fail "no stand-in of $arch wrote its registration, so it cannot report its exit"
  generation=$(wfp_claim "$db" "$arch" | jq .generation)
  out=${d_dir[$wfp_daemon]}/exit-$issue.json
  code=$(jq -c --argjson g "$generation" '{claimToken, sessionId, secret, generation: $g, reason: "the fixture architect ends its session"}' "$file" |
    (umask 077 && post "$wfp_daemon" /legion/v1/claims/exit "$out" none)) || code=000
  driven "POST /legion/v1/claims/exit {claimToken: $arch, sessionId: <its session>, secret: <its registration secret>, generation: $generation, reason: <fixture text>} -> $code"
  [ "$code" = 204 ] || fail "$arch's exit report answered $code: $(head -c 300 "$out")"
  poll "$launch_seconds" claim_is "$wfp_daemon" "$arch" suspended exit ||
    fail "$arch did not read suspended by exit after its exit report: $(claim_row "$db" "$arch")"
  wfp_lane_barrier "$db" "$issue"
  wfp_publish "$arch" "A wake for the architect of $issue, whose session ended by itself." "v36-exit-wake-$issue"
  poll "$launch_seconds" wfp_exit_wake_queued "$db" "$issue" ||
    fail "the wake queued no exitWake start for $arch within $launch_seconds s: $(wfp_starts "$db" "$issue" architect | jq -c '[.[] | del(.payload)]')"
  wfp_control exit-wake "$(jq -cn --argjson row "$(wfp_starts "$db" "$issue" architect | jq '[.[] | select(.payload.exitWake == true)][0].id')" '{startRow: $row}')"
}

wfp_exit_wake_queued() { wfp_starts "$1" "$2" architect | jq -e 'any(.[]; .payload.exitWake == true and .leased == false)' >/dev/null; }

wfp_ordinary_start_exit_wake_read() {
  local db=$1 issue token
  issue=$(wfp_get exit-wake issue | jq -r .)
  token=$(wfp_get exit-wake tokens | jq -r '.[0]')
  jq -cn --argjson starts "$(wfp_starts "$db" "$issue" architect)" --argjson claim "$(wfp_claim "$db" "$token")" '
    {starts: [$starts[] | del(.payload) + {exitWake: (.payload.exitWake // false), wakeKind: (.payload.wakeKind // null)}], claim: $claim,
     formed: (any($starts[]; .payload.exitWake == true and .leased == false) and $claim != null and $claim.state == "suspended" and $claim.suspended_by == "exit")}'
}

wfp_ordinary_start_control() {
  local db=$1 name=${wfp_daemon}_control issue token row
  [ ! -s "$wfp_dir/start.failed" ] || return 0
  issue=$(wfp_get start issue | jq -r .)
  token=$(wfp_get start tokens | jq -r '.[0]')
  row=$(wfp_get start control | jq .startRow)
  daemon_start "$name" "$wfp_bin" "$db" "$wfp_project" workflow
  trap 'stop_case_daemons' EXIT
  daemon_await_health "$name" "$health_seconds" || fail "the old daemon did not serve /healthz again on the producer's store"
  poll "$launch_seconds" wfp_delivered "$name" "$db" "$token" "$row" || true
  sleep "$wfp_window"
  wfp_control start "$(jq -cn --argjson claim "$(wfp_claim "$db" "$token")" --argjson reg "$(standins_for "$name" "$token")" \
    --argjson starts "$(wfp_starts "$db" "$issue" implementer | jq -c '[.[] | {id, attempts, leased}]')" --argjson row "$row" --argjson w "$wfp_window" '
    {oldDelivery: {claim: $claim, workersRegistered: ($reg | length), startsLeft: $starts, watchedSecondsAfter: $w,
      command: "the old daemon booted again on the producer store after the dump, with the barrier released"},
     oldDelivers: ($claim != null and ($reg | length) == 1 and (any($starts[]; .id == $row) | not) and ($starts | length) == 0)}')"
  daemon_stop "$name"
}

wfp_delivered() {
  [ "$(standins_for "$1" "$3" | jq length)" -gt 0 ] && [ "$(sql "$2" "select count(*) from outbox where id = $4")" = 0 ]
}

wfp_backlog_backlog() {
  local db=$1 issue out code
  issue=$(wfp_issue backlog)
  wfp_set backlog issue "\"$issue\""
  wfp_set backlog tokens "$(jq -cn --arg a "$(token_of "$wfp_project" "$issue" architect)" --arg i "$(token_of "$wfp_project" "$issue" implementer)" '[$i, $a]')"
  workflow_open_step "$issue" "$wfp_daemon"
  wfp_before backlog "$db"
  out=${d_dir[$wfp_daemon]}/backlog-$issue.json
  code=$(workflow_person PATCH "/api/v1/issues/$issue" '{"status":"backlog"}' "$out")
  driven "Dispatch PATCH /api/v1/issues/$issue {status: backlog} as the person -> $code"
  [ "$code" = 200 ] || fail "Dispatch answered PATCH /api/v1/issues/$issue {status: backlog} $code: $(head -c 300 "$out")"
  poll "$launch_seconds" wfp_backlog_seen "$db" "$issue" ||
    fail "the old daemon did not record $issue in backlog within $launch_seconds s: $(wfp_issue_row "$db" "$issue")"
  sleep "$wfp_window"
}

wfp_backlog_seen() { wfp_issue_row "$1" "$2" | jq -e '.status == "backlog"' >/dev/null; }

wfp_backlog_backlog_read() {
  local db=$1 issue
  issue=$(wfp_get backlog issue | jq -r .)
  jq -cn --argjson issue "$(wfp_issue_row "$db" "$issue")" --argjson claims "$(wfp_issue_claims "$db" "$issue")" \
    --argjson rows "$(wfp_issue_rows "$db" "$issue")" '
    {issue: $issue, claims: $claims, outbox: $rows,
     formed: ($issue != null and $issue.status == "backlog" and ($claims | length) > 0)}'
}

wfp_lease_lease() {
  local db=$1 issue listener row daemon
  issue=$(wfp_issue lease)
  wfp_set lease issue "\"$issue\""
  wfp_set lease tokens "[\"$(token_of "$wfp_project" "$issue" architect)\"]"
  workflow_plan "$issue" "$wfp_daemon"
  workflow_gate "$issue" "$wfp_daemon"
  poll "$launch_seconds" wfp_notice_queued "$db" "$issue" || fail "the gate of $issue queued no notice row within $launch_seconds s"
  wfp_before lease "$db"
  listener=$(wfp_service_pid v36_listener)
  if [ -z "$listener" ] || ! alive "$listener"; then fail "no live Envoy listener of this run to hold"; fi
  wfp_hold_process "$listener" "the Envoy listener"
  poll "$launch_seconds" wfp_notice_leased "$db" "$issue" ||
    fail "no notice row of $issue was leased within $launch_seconds s while the listener held its answers: $(wfp_issue_rows "$db" "$issue")"
  row=$(wfp_issue_rows "$db" "$issue" | jq '[.[] | select(.kind == "notice" and .leased)][0].id')
  sleep 5
  [ "$(wfp_issue_rows "$db" "$issue" | jq --argjson r "$row" 'any(.[]; .id == $r and .leased)')" = true ] ||
    fail "notice row $row of $issue lost its lease while its call was held"
  daemon=$(daemon_pid "$wfp_daemon")
  touch "$wfp_dir/daemon-killed"
  kill -KILL "$daemon"
  driven "SIGKILL to the old daemon (pid $daemon) while its call for outbox row $row was held at the listener: the reply is lost before settlement"
  wfp_control lease "$(jq -cn --argjson row "$row" '{leasedRow: $row}')"
}

wfp_notice_queued() { wfp_issue_rows "$1" "$2" | jq -e 'any(.[]; .kind == "notice")' >/dev/null; }
wfp_notice_leased() {
  [ "$(sql "$1" "select count(*) from outbox where issue = '$(sql_text "$2")' and kind = 'notice' and lease_token <> '' and lease_until > now()")" -gt 0 ]
}

wfp_lease_lease_read() {
  local db=$1 issue row
  issue=$(wfp_get lease issue | jq -r .)
  row=$(wfp_get lease control | jq '.leasedRow // null')
  jq -cn --argjson rows "$(wfp_issue_rows "$db" "$issue")" --argjson row "$row" '
    {outbox: [$rows[] | del(.lease_token) + {leaseToken: (if .lease_token == "" then "" else "<withheld>" end)}], leasedRow: $row,
     formed: (any($rows[]; .kind == "notice" and .leased) and ($row == null or any($rows[]; .id == $row and .leased)))}'
}

wfp_plans_task_rows() {
  sql "$1" "select jsonb_build_object(
    'plans', coalesce((select jsonb_agg(to_jsonb(p) order by p.generation, p.version) from issue_plans p where p.issue = '$(sql_text "$2")'), '[]'::jsonb),
    'tasks', coalesce((select jsonb_agg(jsonb_build_object('task', t.task, 'generation', t.generation, 'state', t.state, 'needs', t.needs,
      'running_kind', t.running_kind, 'step_wait', t.step_wait, 'block_text', left(t.block_text, 300)) order by t.task) from plan_tasks t where t.issue = '$(sql_text "$2")'), '[]'::jsonb),
    'steps', coalesce((select jsonb_agg(jsonb_build_object('task', s.task, 'position', s.position, 'role', s.role, 'type', s.type) order by s.task, s.position)
      from plan_steps s where s.issue = '$(sql_text "$2")'), '[]'::jsonb))"
}

wfp_plans_unstarted() {
  local db=$1 issue
  issue=$(wfp_issue unstarted)
  wfp_set unstarted issue "\"$issue\""
  wfp_set unstarted tokens "[\"$(token_of "$wfp_project" "$issue" implementer)\"]"
  wfp_before unstarted "$db"
  workflow_open_step "$issue" "$wfp_daemon" ':::plan_task{#a steps="implementer tester"}
Make the first change.
:::

:::plan_task{#b steps="tester" needs="dispatch://'"$issue"'/artifact/plan-md#b-a"}
Test the first change again, as its own task.
:::
'
}

wfp_plans_unstarted_read() {
  local db=$1 issue
  issue=$(wfp_get unstarted issue | jq -r .)
  wfp_plans_task_rows "$db" "$issue" | jq -c '
    . + {formed: (any(.tasks[]; .task == "b" and ([.state] | inside(["running", "done", "left"]) | not))
      and ([.steps[] | select(.task == "b") | .role] | length) > 0
      and ([.steps[] | select(.task == "b" and .role == "implementer")] | length) == 0)}'
}

wfp_one_task_plan=$'# Plan\n\nWhy the change is made, in a section of the plan outside any task block.\n\n## Risks\n\nA second section outside any task block.\n\n:::plan_task{#a steps="implementer tester"}\nMake the change the issue asks for.\n:::\n'

wfp_plans_one_task() {
  local db=$1 issue
  issue=$(wfp_issue one-task)
  wfp_set one-task issue "\"$issue\""
  wfp_set one-task tokens "[\"$(token_of "$wfp_project" "$issue" implementer)\"]"
  wfp_set one-task document "$(jq -cn --arg c "$wfp_one_task_plan" --arg sha "$(printf '%s' "$wfp_one_task_plan" | sha256sum | cut -d' ' -f1)" \
    '{content: $c, sha256: $sha, sectionsOutsideTaskBlocks: ["# Plan", "## Risks"]}')"
  wfp_before one-task "$db"
  workflow_open_step "$issue" "$wfp_daemon" "$wfp_one_task_plan"
  wfp_set one-task artifact "$(jq -c '.artifact | {id, version}' "${d_dir[$wfp_daemon]}/plan-$issue.json")"
}

wfp_plans_one_task_read() {
  local db=$1 issue
  issue=$(wfp_get one-task issue | jq -r .)
  wfp_plans_task_rows "$db" "$issue" | jq -c --argjson artifact "$(wfp_get one-task artifact)" '
    . + {artifact: $artifact,
      formed: ($artifact != null and any(.plans[]; .artifact_id == $artifact.id) and (.tasks | length) == 1)}'
}

wfp_manifest() {
  local dir=$1 id f rows dump=$1/$wfp_name.dump
  rows=$(for id in $(wfp_rows "$wfp_name"); do
    f=$wfp_dir/$id
    jq -c --arg row "$(wfp_title "$wfp_name" "$id")" --arg failed "$(cat "$f.failed" 2>/dev/null || true)" \
      --arg controlFailed "$(cat "$wfp_dir/control.failed" 2>/dev/null || true)" --arg id "$id" '
      . as $r |
      {id: $id, row: $row, issue: ($r.issue // null), tokens: ($r.tokens // []),
       readback: {before: ($r.before // null), after: ($r.after // null)},
       control: (($r.control // {}) + (if $controlFailed != "" then {failed: $controlFailed} else {} end)),
       detail: ($r | del(.issue, .tokens, .before, .after, .control))} +
      if $failed != "" then {status: "UNKNOWN", reason: "its steps failed: \($failed)"}
      elif $r.after == null then {status: "UNKNOWN", reason: "the dumped store was not read back"}
      elif $r.before == null then {status: "UNKNOWN", reason: "no readback before the class formed, so the readback is not shown able to fail"}
      elif $r.before.formed != false then {status: "UNKNOWN", reason: "the readback before the class formed did not read false, so it does not tell the class"}
      elif $r.after.formed != true then {status: "UNKNOWN", reason: "the dumped store does not hold the class: \($r.after.why // "see readback.after")"}
      else {status: "observed"} end' "$f.json"
  done | jq -sc .)
  jq -n --arg fixture "$wfp_name" --arg project "$wfp_project" --arg dumpFile "$(basename "$dump")" \
    --arg dumpSha "$(sha "$dump")" --argjson bytes "$(stat -c %s "$dump")" --slurpfile build "$wfp_bin/build.json" \
    --rawfile commands "$command_log" --slurpfile readback "$wfp_dir/store.json" --argjson rows "$rows" \
    --arg writtenAt "$(now)" --arg db "v36_fx_${wfp_name//-/_}" --arg state "${d_state[$wfp_daemon]}" --slurpfile up "$work/workflow/up.json" \
    --slurpfile services "$work/workflow/build.json" '
    $readback[0] as $readback |
    {format: "v36-forward-repair/1", fixture: $fixture, project: $project, written_at: $writtenAt,
     database_when_dumped: $db,
     dump: {file: $dumpFile, sha256: $dumpSha, bytes: $bytes,
       command: "pg_dump --format=custom --no-owner --no-privileges -d <fixture database> -f \($dumpFile)"},
     producer: {commit: $build[0].commit, tree: $build[0].tree, binaries: $build[0].binaries},
     commands: ($commands | split("\n") | map(select(. != ""))),
     schema_version: {count: $readback.schema_version.count, newest: $readback.schema_version.newest, versions: $readback.schema_version.versions},
     readback: ($readback | del(.schema_version)), producer_state_dir: $state,
     workflow: {services: $services[0], run: ($up[0] | del(.githubCA)), dispatchProject: $project},
     rows: $rows}' >"$dir/$wfp_name.manifest.json"
  jq -n --arg fixture "$wfp_name" --argjson rows "$rows" --slurpfile store "$wfp_dir/store.json" \
    '{fixture: $fixture, rows: [$rows[] | {row, status, issue, tokens, readback}], store: $store[0]}' >"$dir/$wfp_name.readback.json"
}
