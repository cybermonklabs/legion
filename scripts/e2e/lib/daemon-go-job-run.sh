#!/usr/bin/env bash
set -euo pipefail


daemon_go_inventory() {
  jq -ces '
    [.[] | select(.Action == "start") | .Package] as $packages |
    [.[] | select(.Action == "output" and (.Output | type) == "string")
      | {package: .Package, text: (.Output | rtrimstr("\n"))}] as $output |
    [$output[] | select(.text | test("^(Test|Fuzz|Example)[\\p{L}\\p{Nd}_]*$"))] as $listed |
    "legion-testwait-skip-child: " as $prefix |
    [$output[] | select(.text | startswith($prefix)) | .text |= ltrimstr($prefix)] as $children |
    ($listed | map(.text)) as $names |
    if ($packages | length) != 1 or ($packages[0] | type) != "string" or $packages[0] == "" or
       any($listed[]; .package != $packages[0]) then error("Go did not list tests for exactly one package")
    elif any($children[]; .package != $packages[0] or (.text | test("^Test[\\p{L}\\p{Nd}_]*$") | not))
      then error("Go reported an invalid child test declaration")
    elif ($names | length) != ($names | unique | length) then error("Go listed duplicate test names")
    else
      ($names - ($children | map(.text)) | sort) as $runnable |
      if ($runnable | length) == 0 then error("Go listed no tests to run")
      else {package: $packages[0], names: $runnable} end
    end'
}

daemon_go_results() {
  local log=$1 names=$2 package=${3:-} count_skips=${4:-true}
  local ci_only=${5:-'{}'} paths=${6:-'{}'}
  jq -nr -L "$(dirname "${BASH_SOURCE[0]}")" \
    --slurpfile names <(printf '%s' "$names") --arg package "$package" \
    --slurpfile ci_only <(printf '%s' "$ci_only") --slurpfile paths <(printf '%s' "$paths") \
    --argjson count_skips "$count_skips" '
    include "daemon-go-events";
    $names[0] as $names |
    $paths[0] as $paths |
    INDEX($names[]; .) as $wanted |
    def package_name: $paths[.] // .;
    (reduce classify_go_events(inputs) as $record ({results:{}, skipped:{}};
      $record.event as $event |
      if ($event | type) != "object" or ($event.Test | type) != "string" or
         (["pass", "skip", "fail"] | index($event.Action)) == null
      then .
      elif $package != "" and $event.Package != $package
      then error("Go reported a terminal event from the wrong package: \($event.Test) from \($event.Package), expected \($package)")
      elif ($event.Package | type) != "string"
      then .
      else
        $event.Package as $pkg |
        $event.Test as $test |
        ($test | split("/")[0]) as $name |
        if $wanted[$name] == null then
          if $package != "" and $test == $name
          then error("Go ran tests outside the whole-package inventory: \($test)") else . end
        else
          $record.missing_helper as $not_run |
          if $test != $name then
            if $event.Action == "fail" then .results[$name][$pkg].failed = true
            elif $not_run then .results[$name][$pkg].not_run = true
            elif $count_skips and $event.Action == "skip" then .skipped[$name] += 1
            else . end
          elif $package != "" and .results[$name][$pkg].terminal != null then
            error("Go reported a duplicate terminal event: \($test)")
          else
            (if $event.Action == "fail" then 5 elif $event.Action == "skip" then 2 else 1 end) as $rank |
            .results[$name][$pkg].terminal |= ([. // 0, $rank] | max) |
            if $not_run then .results[$name][$pkg].not_run = true else . end
          end
        end
      end)) as $out |
    $names[] as $name |
    ($out.results[$name] // {}) as $packages |
    ($ci_only[0][$name] // [] | map(.package)) as $blocked |
    ([$packages[] |
      if .failed or .terminal == 5 then 5
      elif .terminal == null then 4
      elif .not_run then 3
      else .terminal end] | max // (if $blocked == [] then 0 else 3 end)) as $rank |
    ($packages | to_entries | map(select($rank != 3 or .value.not_run) | .key | package_name)) as $ran |
    (if $ran != [] then $ran elif $rank == 3 then $blocked else ["none"] end | sort | join(",")) as $where |
    [$name, (["MISSING", "PASS", "SKIP", "NOT_RUN", "MISSING", "FAIL"][$rank]), $where, ($out.skipped[$name] // 0)] | @tsv
  ' "$log"
}

# daemon_go_batch_program is the batcher. It writes each batch as one line, a JSON object with one key,
# daemon_go_batch, whose value is the list of the batch's lines: an event as its JSON object, any other line as
# a JSON string. The key marks a batch for every reader (scripts/e2e/docs/daemon-go-job.md); no other line that
# reaches stdout has it. A batch line is at most LIMIT bytes long before its newline, and LIMIT is at most 16,383,
# because the container runtime splits a log line of 16 KiB or more; a line that does not fit in a batch of its
# own goes to stdout unchanged.
daemon_go_batch_program='
import json, os, select, signal, sys, time

head, tail = b"{\"daemon_go_batch\":[", b"]}"
line_max = 16383
limit, window = min(int(sys.argv[1]), line_max), float(sys.argv[2])
source, out = sys.stdin.fileno(), sys.stdout.buffer
frame = len(head) + len(tail)
# size is the length, without its newline, of the line that flush would write now.
batch, size, opened, pending, stopping = [], frame, None, b"", False
wake, woken = os.pipe()
os.set_blocking(wake, False)
os.set_blocking(woken, False)
signal.set_wakeup_fd(woken)
for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(number, lambda *_: None)
if len(sys.argv) > 3:
    os.write(int(sys.argv[3]), b"r")
    os.close(int(sys.argv[3]))

def write(data):
    out.write(data)
    out.flush()

def flush():
    global batch, size, opened
    if batch:
        write(head + b",".join(batch) + tail + b"\n")
    batch, size, opened = [], frame, None

# Python reads NaN and Infinity, which JSON lacks; a line that holds one is text, so each batch stays JSON.
def constant(name):
    raise ValueError(name)

def add(raw, newline=b"\n"):
    global size, opened
    text = raw.decode("utf-8", "replace")
    try:
        event = isinstance(json.loads(text, parse_constant=constant), dict)
    except Exception:
        # A line that does not parse, as one nested deeper than Python recurses, is text.
        event = False
    item = text.encode() if event else json.dumps(text).encode()
    if frame + len(item) > limit:
        flush()
        write(raw + newline)
        return
    if batch and size + 1 + len(item) > limit:
        flush()
    size += len(item) + (1 if batch else 0)
    batch.append(item)
    if opened is None:
        opened = time.monotonic()

while True:
    wait = None if opened is None else max(0.0, opened + window - time.monotonic())
    ready = select.select([source, wake], [], [], wait)[0]
    if wake in ready:
        try:
            os.read(wake, 512)
        except BlockingIOError:
            pass
        stopping = True
        flush()
    if source in ready:
        chunk = os.read(source, 1 << 16)
        if not chunk:
            break
        *lines, pending = (pending + chunk).split(b"\n")
        for line in lines:
            add(line)
        if stopping or (opened is not None and time.monotonic() - opened >= window):
            flush()
    elif not ready:
        flush()
if pending:
    add(pending, b"")
flush()
# Python sets TERM, INT and HUP back to their defaults as it finalizes; os._exit skips that, so a stop signal
# that comes after the last flush cannot end the batcher with status 143.
os._exit(0)
'

# daemon_go_wait PID waits for PID to end, through any trap that interrupts the wait, and returns its status.
# A wait that a trap interrupts returns above 128 while PID runs on; once PID has ended, bash keeps its
# status for the last wait, even when an earlier wait or its SIGCHLD handler reaped it.
daemon_go_wait() {
  while kill -0 "$1" 2>/dev/null; do wait "$1" 2>/dev/null || true; done
  wait "$1"
}

# daemon_go_pipe FIFO opens FIFO as a pipe, and sets daemon_go_pipe_r and daemon_go_pipe_w to its read and write
# ends. A FIFO that this shell holds open for reading and writing has a reader and a writer, so neither open blocks.
daemon_go_pipe() {
  local both opened=0
  exec {both}<>"$1" || return 1
  exec {daemon_go_pipe_r}<"$1" {daemon_go_pipe_w}>"$1" || opened=1
  exec {both}>&-
  return "$opened"
}

# daemon_go_stop SIGNAL is the trap of SIGNAL while daemon_go_run_tests runs: it stops go test and tells the
# batcher to write each line as soon as it reads it.
daemon_go_stop() {
  daemon_go_stopped=${daemon_go_stopped:-$1}
  [ -z "$daemon_go_producer" ] || kill -TERM "$daemon_go_producer" 2>/dev/null || true
  [ -z "$daemon_go_batcher" ] || kill -TERM "$daemon_go_batcher" 2>/dev/null || true
}

# daemon_go_run_tests LOG ERR COMMAND... runs COMMAND, appends its stdout to LOG and its stderr to ERR, writes its
# stdout to this shell's stdout in batches, and sets status to its exit status. The shell owns the three pipes,
# so no stage blocks on an open, and a stage that cannot start closes its ends as it exits. The batcher says it
# is ready only once it handles TERM, INT and HUP, and COMMAND starts only then. A batcher that ends without
# saying so leaves tee to write each line to stdout as it is, as before batching, with one warning. On one of
# those signals, the runner stops COMMAND, has the batcher flush at once and after each read, waits until tee
# and the batcher have written every line, and then raises the signal again. The runner sets no trap of its own
# for these signals, so this function leaves them at their defaults when it returns.
daemon_go_run_tests() {
  local log=$1 err=$2 pipes made=0 ready='' batcher teer='' tee_status=0 batch_status=0
  local events_r events_w batches_r batches_w ready_r ready_w
  shift 2
  status=0
  pipes=$(mktemp -d) || { echo "step could not make its pipes in ${TMPDIR:-/tmp}" >&2; return 3; }
  { mkfifo "$pipes/events" "$pipes/batches" "$pipes/ready" &&
    daemon_go_pipe "$pipes/events" && events_r=$daemon_go_pipe_r events_w=$daemon_go_pipe_w &&
    daemon_go_pipe "$pipes/batches" && batches_r=$daemon_go_pipe_r batches_w=$daemon_go_pipe_w &&
    daemon_go_pipe "$pipes/ready" && ready_r=$daemon_go_pipe_r ready_w=$daemon_go_pipe_w; } || made=$?
  rm -rf "$pipes"
  [ "$made" -eq 0 ] || { echo "step could not make its pipes in ${TMPDIR:-/tmp}" >&2; return 3; }
  daemon_go_producer='' daemon_go_batcher='' daemon_go_stopped=''
  trap 'daemon_go_stop TERM' TERM
  trap 'daemon_go_stop INT' INT
  trap 'daemon_go_stop HUP' HUP
  (exec python3 -c "$daemon_go_batch_program" 15000 1 3 <&"$batches_r" 3>&"$ready_w" \
    {events_r}<&- {events_w}>&- {batches_r}<&- {batches_w}>&- {ready_r}<&- {ready_w}>&-) &
  batcher=$!
  exec {batches_r}<&- {ready_w}>&-
  until read -r -n 1 -u "$ready_r" ready || [ "$?" -le 128 ]; do :; done
  exec {ready_r}<&-
  if [ "$ready" = r ]; then
    daemon_go_batcher=$batcher
  else
    exec {batches_w}>&-
    daemon_go_wait "$batcher" || batch_status=$?
    batcher=''
    exec {batches_w}>&1
    [ -n "$daemon_go_stopped" ] ||
      echo "the step's batcher did not start (exit $batch_status): its stdout gets each line of $log unbatched" >&2
    batch_status=0
  fi
  if [ -z "$daemon_go_stopped" ]; then
    (trap '' TERM INT HUP; exec tee -a -p "$log" <&"$events_r" >&"$batches_w" {events_r}<&- {events_w}>&- {batches_w}>&-) &
    teer=$!
    # env gives COMMAND SIGINT and SIGQUIT at their defaults, which bash ignores in a background job.
    env --default-signal=INT,QUIT "$@" >&"$events_w" 2>>"$err" <&0 {events_r}<&- {events_w}>&- {batches_w}>&- &
    daemon_go_producer=$!
  fi
  exec {events_r}<&- {events_w}>&- {batches_w}>&-
  [ -z "$daemon_go_stopped" ] || daemon_go_stop "$daemon_go_stopped"
  if [ -n "$daemon_go_producer" ]; then daemon_go_wait "$daemon_go_producer" || status=$?; fi
  daemon_go_producer=''
  [ -z "$teer" ] || daemon_go_wait "$teer" || tee_status=$?
  [ -z "$batcher" ] || daemon_go_wait "$batcher" || batch_status=$?
  daemon_go_batcher=''
  trap - TERM INT HUP
  [ "$tee_status" -eq 0 ] || echo "step could not write its log: $log" >&2
  [ "$batch_status" -eq 0 ] || echo "the step's batched stdout stopped (exit $batch_status): Cloud Logging lacks the rest of its events, which $log keeps" >&2
  if [ -n "$daemon_go_stopped" ]; then
    [ -n "$teer" ] || status=$((128 + $(kill -l "$daemon_go_stopped")))
    kill -s "$daemon_go_stopped" "$BASHPID"
  fi
  [ "$tee_status" -eq 0 ] || return 3
}

daemon_go_shared_executable() {
  local copy=$1 path=$2 fields object generation sha256
  fields=$(jq -er '[.object, .generation, .sha256] | if all(.[]; type == "string" and length > 0) then @tsv else error("invalid shared executable copy") end' <<<"$copy") || return 1
  IFS=$'\t' read -r object generation sha256 <<<"$fields"
  bash "$(dirname "${BASH_SOURCE[0]}")/daemon-go-job-shared.sh" "$object" "$generation" "$sha256" "$path.part" &&
    chmod 0555 "$path.part" && mv -f "$path.part" "$path"
}

daemon_go_prepush_strace() {
  local config=$1 path=$2 strace
  strace=$(jq -c '.prepush_strace // empty' "$config") || return 1
  [ -n "$strace" ] || return 0
  if ! daemon_go_shared_executable "$strace" "$path"; then
    echo "could not stage the prepush strace recorder of sha256 $(jq -r '.sha256' <<<"$strace") that the client read" >&2
    return 1
  fi
  export LEGION_PREPUSH_STRACE="$path"
}

daemon_go_nats_server() {
  local dir=$1 config=${2:-} copy=''
  [ -z "$config" ] || copy=$(jq -c '.nats_server // empty' "$config")
  if [ -n "$copy" ] && [ "$(uname -m)" = x86_64 ]; then
    if ! daemon_go_shared_executable "$copy" "$dir/nats-server"; then
      echo "the nats-server copy is not the binary of sha256 $(jq -r '.sha256' <<<"$copy") that the client read" >&2
      return 1
    fi
    echo "nats-server: the copy at $(jq -r '.object' <<<"$copy")"
    return 0
  fi
  daemon_go_nats_build "$dir"
}

daemon_go_nats_build() {
  local dir=$1 module=github.com/nats-io/nats-server/v2 stock=v2.15.4 copy older='' said='' status=0 version built from owner=packages/envoy
  local -a stamp=()
  case $dir in /*) ;; *) dir=$PWD/$dir ;; esac
  while [ ! -f "$owner/go.mod" ]; do
    case $owner in
      .) echo 'no owning go.mod for packages/envoy in the tested tree' >&2; return 1 ;;
      */*) owner=${owner%/*} ;;
      *) owner=. ;;
    esac
  done
  copy=$(mktemp -d) || return 1
  cp "$owner/go.mod" "$copy/go.mod" &&
    { [ ! -f "$owner/go.sum" ] || cp "$owner/go.sum" "$copy/go.sum"; } &&
    older=$(go mod edit -json "$copy/go.mod" | jq -r --arg module "$module" --arg stock "$stock" '
      def release: capture("^v(?<major>[0-9]+)\\.(?<minor>[0-9]+)\\.(?<patch>[0-9]+)(?<pre>-[^+]+)?")
        | [(.major, .minor, .patch | tonumber), (if .pre == null then 1 else 0 end)];
      select(any(.Replace[]?; .Old.Path == $module) | not)
      | ([.Require[]? | select(.Path == $module) | .Version] | first // "none")
      | select(if . == "none" then true else release < ($stock | release) end)') &&
    { [ -z "$older" ] || go mod edit -require="$module@$stock" "$copy/go.mod"; } &&
    { [ -n "$older" ] || [ ! -f packages/envoy/scripts/nats-server-stamp.sh ] ||
      mapfile -t stamp < <(packages/envoy/scripts/nats-server-stamp.sh); } &&
    said=$(CGO_ENABLED=0 GOWORK=off GOFLAGS=-mod=mod go -C "$owner" build "${stamp[@]}" -modfile="$copy/go.mod" \
      -o "$dir/nats-server" "$module" 2>&1) ||
    status=$?
  rm -rf "$copy"
  if [ "$status" -ne 0 ]; then
    [ -z "$said" ] || printf '%s\n' "$said" >&2
    echo "the nats-server $owner/go.mod names could not be built (above)" >&2
    return "$status"
  fi
  if ! version=$("$dir/nats-server" --version) ||
    ! built=$(go version -m "$dir/nats-server" | awk -v module="$module" '
      held && $1 == "=>" { line = line " => " $2 " " $3 }
      { held = 0 }
      $1 == "mod" && $2 == module { line = $2 " " $3; held = 1 }
      END { if (line == "") exit 1; print line }'); then
    echo "the nats-server built at $dir/nats-server names no version or module" >&2
    return 1
  fi
  if [ -n "$older" ]; then
    from=$older
    [ "$older" != none ] || from='no require'
    built="$built, raised from $from to the stock $stock the daemon pool accepts"
  fi
  printf '%s, built from %s/go.mod: %s\n' "$version" "$owner" "$built"
}

daemon_go_jj_matches() {
  local file=$1 sha=$2 version=$3 reported
  [ -f "$file" ] && [ -x "$file" ] || return 1
  printf '%s  %s\n' "$sha" "$file" | sha256sum --check --status || return 1
  reported=$(timeout 10s "$file" --version) || return 1
  [ "$reported" != "jj $version" ] || return 0
  [[ $reported = "jj $version-"* && ${reported#"jj $version-"} =~ ^[a-f0-9]{7,40}$ ]]
}

daemon_go_jj() {
  local pin=$1 dest=$2 dir sha version
  local -a path_dirs
  sha=$(jq -er '.sha256' <<<"$pin") || return 1
  version=$(jq -er '.version' <<<"$pin") || return 1
  IFS=: read -r -a path_dirs <<< "$PATH"
  for dir in "${path_dirs[@]}"; do
    if [ -n "$dir" ] && daemon_go_jj_matches "$dir/jj" "$sha" "$version"; then
      cp -- "$dir/jj" "$dest" || return 1
      break
    fi
  done
  if [ ! -f "$dest" ]; then
    daemon_go_shared_executable "$pin" "$dest" || return 1
  fi
  daemon_go_jj_matches "$dest" "$sha" "$version"
}

daemon_go_postgres() {
  local config=$1 key=$2 dsn=$3 setting shown identity rolsuper datcollate datctype datlocprovider problems='' i
  local endpoint=${dsn##*@}
  local -a settings=() shows=() values=()
  mapfile -t settings < <(jq -r --arg key "$key" '.[$key] // [] | .[]' "$config")
  [ "${#settings[@]}" -gt 0 ] || { echo "invalid PostgreSQL settings: the configuration names no PostgreSQL settings in $key to hold the server to" >&2; return 1; }
  for setting in "${settings[@]}"; do shows+=(-c "show ${setting%%=*}"); done
  shown=$(psql "$dsn" -XAtq -v ON_ERROR_STOP=1 "${shows[@]}") || { echo "invalid PostgreSQL settings: the server at $endpoint did not answer them" >&2; return 1; }
  mapfile -t values <<<"$shown"
  identity=$(psql "$dsn" -XAtq -v ON_ERROR_STOP=1 \
    -c 'select rolsuper, datcollate, datctype, datlocprovider from pg_roles, pg_database where rolname = current_user and datname = current_database()') ||
    { echo "invalid PostgreSQL settings: the server at $endpoint did not say who it serves" >&2; return 1; }
  IFS='|' read -r rolsuper datcollate datctype datlocprovider <<<"$identity"
  [ "$rolsuper" = t ] || problems+=" rolsuper=$rolsuper, not t;"
  server=$(jq -cn --arg rolsuper "$rolsuper" --arg datcollate "$datcollate" --arg datctype "$datctype" --arg datlocprovider "$datlocprovider" \
    '{rolsuper: ($rolsuper == "t"), settings: {}, datcollate: $datcollate, datctype: $datctype, datlocprovider: $datlocprovider}')
  for i in "${!settings[@]}"; do
    setting=${settings[$i]}
    [ "${values[$i]-}" = "${setting#*=}" ] || problems+=" ${setting%%=*}=${values[$i]-}, not ${setting#*=};"
    server=$(jq -c --arg name "${setting%%=*}" --arg value "${values[$i]-}" '.settings[$name] = $value' <<<"$server")
  done
  [ "${#problems}" -eq 0 ] || { echo "invalid PostgreSQL settings at $endpoint:${problems%;}" >&2; return 1; }
  LEGION_PG_AUTH_DSN="$dsn" daemon-go-job-auth || return 1
  printf 'PostgreSQL at %s: rolsuper=%s %s datcollate=%s datctype=%s datlocprovider=%s\n' "$endpoint" "$rolsuper" "${settings[*]}" "$datcollate" "$datctype" "$datlocprovider"
}

daemon_go_module_downloads() {
  [ -d "$1" ] || return 0
  find "$1" -type f -path '*/@v/*' \( -name '*.info' -o -name '*.mod' -o -name '*.zip' \) -printf '%P\n' |
    LC_ALL=C sort
}

# daemon_go_database_from KIND prints the setting a step's `env` takes for its database, or nothing.
daemon_go_database_from() {
  case "$1" in
    postgres | postgres_bun) ;;
    pg_stat) echo DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL ;;
    *) echo "database the Job does not run: $1" >&2; return 3 ;;
  esac
}

# daemon_go_on_database KIND BUN_DSN COMMAND... runs COMMAND with the URLs of KIND's server in its
# environment: every user of the machine can read a process's arguments.
daemon_go_on_database() {
  local kind=$1 bun_dsn=$2
  shift 2
  if [ "$kind" = postgres_bun ]; then
    LEGION_TEST_PG_DSN="$bun_dsn" DISPATCH_TEST_DATABASE_URL="$bun_dsn" BROKER_TEST_DATABASE_URL="$bun_dsn" "$@"
  else
    "$@"
  fi
}

daemon_go_setup_error() {
  local directory=$1 message=$2
  printf '%s\n' "$message" >&2
  if [ -d "$directory" ]; then
    printf '%s\n' "$message" >"$directory/notice"
    : >"$directory/setup_failed"
  fi
}

daemon_go_comparison() {
  local config=$1 directory=$2 ref base requested
  if ! ref=$(jq -er '.ref // ""' "$config"); then
    daemon_go_setup_error "$directory" "The Job could not read the tested commit from $config."
    return 3
  fi
  requested=$(jq -c '((env + (.env // {})) | {LEGION_BASE_SHA, CI_COMPARISON_KIND} | del(.[] | nulls))' "$config") ||
    return 3
  if jq -e '.LEGION_BASE_SHA != null and .LEGION_BASE_SHA != "" or has("CI_COMPARISON_KIND")' <<<"$requested" >/dev/null ||
    [ -z "$ref" ]; then
    mapfile -d '' -t comparison_env < <(jq -j 'to_entries[] | "\(.key)=\(.value)\u0000"' <<<"$requested")
    return 0
  fi
  if ! base=$(git merge-base "$ref" refs/remotes/origin/main); then
    base=''
    comparison_notice="The Job could not find a merge base with origin/main. Bazel uses no comparison base."
    printf '%s\n' "$comparison_notice" >&2
  fi
  if [ -n "$base" ] && [ "$base" != "$ref" ]; then
    comparison_env=("LEGION_BASE_SHA=$base")
  else
    comparison_env=(CI_COMPARISON_KIND=none)
  fi
}

daemon_go_fixtures() {
  local directory=$1 config=$2 daemon_helper=$3 status=0
  shift 3
  env -u OUTPUT -u INPUT "$@" python3 -u "$(dirname "$0")/scripts/e2e/lib/daemon-go-job-fixtures.py" \
    "$directory" "$config" "$daemon_helper" 2>&1 | tee "$directory/stderr" >&2 || status=$?
  if [ "$status" -ne 0 ]; then
    daemon_go_setup_error "$directory" "The fixture builder exited with an error before test selection was ready. See its output above."
    cat "$directory/notice" >>"$directory/stderr"
    return 3
  fi
  cat "$directory/notice" >>"$directory/stderr"
}

daemon_go_fixture_env() {
  local manifest=$1 env_file=$2 diagnostic env_ready=false
  local -a fixture_env=()
  if [ -f "$env_file" ] && mapfile -d '' -t fixture_env <"$env_file"; then env_ready=true; fi
  if ! diagnostic=$(jq -er --argjson ready "$env_ready" \
    --rawfile produced <(printf '%s\0' "${fixture_env[@]}") --arg path "$env_file" '
    def fixtures:
      (.required | to_entries | map("\(.key) (\(.value | join(", ")))") | join(", ")) as $required |
      if $required == "" then .labels | join(", ") else $required end;
    if (.errors | length) > 0 then
      [fixtures | select(. != "") | "Required Bazel fixtures: \(.)"] + .errors | join("\n")
    elif ($ready | not) then
      fixtures as $fixtures |
      "Could not read fixture environment \($path)\(if $fixtures == "" then "" else " for \($fixtures)" end)."
    else
      ($produced | split("\u0000") | map(
        select(contains("=")) | index("=") as $sep | {key: .[:$sep], value: .[$sep + 1:]}
      ) | from_entries) as $bindings |
      [.required | to_entries[] | select(($bindings[.key] // "") == "") |
       "Fixture environment \($path) lacks a nonempty binding for \(.key) (\(.value | join(", ")))."]
      | join("\n")
    end
  ' "$manifest"); then
    printf 'Could not read fixture preparation at %s.\n' "$manifest" >&2
    return 1
  fi
  if [ -n "$diagnostic" ]; then
    printf '%s\n' "$diagnostic" >&2
    return 1
  fi
  if [ "${#fixture_env[@]}" -ne 0 ]; then
    runfiles+=("${fixture_env[@]}")
    cat "$fixtures_dir/stderr" >>"$errors"
  fi
}

daemon_go_record_setup_error() {
  local message=$1 diagnostic=$2
  {
    printf 'Step %s stopped: %s\n' "$n" "$message"
    cat "$diagnostic"
  } >"$out/artifacts/step-$n.setup_failed" || return 3
  setup_failed_steps+=("$n")
  daemon_go_unpublished=''
  local ran
  ran=$(jq -c '.setup_failed = true' <<<"$step") || return 3
  daemon_go_step_record "$n" null null "$ran" '{}' "$out" "$scratch"
}

daemon_go_select_tests() {
  local routes=$1 names=$2
  env -u OUTPUT -u INPUT python3 "$(dirname "$0")/scripts/e2e/lib/daemon-go-job-fixtures.py" \
    --select "$routes" <<<"$names"
}

daemon_go_report_setup_errors() {
  local out=$1 fixture_notice=$2 rows=$3 n name result where stopped=''
  for n in "${setup_failed_steps[@]}"; do
    stopped+="${stopped:+, }step $n"
  done
  printf 'The Job has no test verdict. Steps stopped by a setup error: %s.\n' "$stopped" >&2
  for n in "${setup_failed_steps[@]}"; do
    cat "$out/artifacts/step-$n.setup_failed" >&2
  done
  if [ -n "$fixture_notice" ]; then printf '%s\n' "$fixture_notice" >&2; fi
  while IFS=$'\t' read -r n name result where; do
    [ "$result" != NOT_RUN ] || continue
    printf 'Step %s: %s %s in %s\n' "$n" "$name" "$result" "$where" >&2
  done <"$rows"
  jq -r --argjson with_step true -f "$(dirname "${BASH_SOURCE[0]}")/daemon-go-ci-only-report.jq" "$out/run.json" >&2
}

daemon_go_selected_runs() {
  jq -c --argjson selection "$2" '
    (.runs // [.])[] as $run |
    $selection.groups[] |
    {database: ($run.database // "postgres"),
     packages: [.packages[] | select(. as $p | $run.packages | index($p) != null)],
     tests: [.tests[] | select(. as $t | $run.tests | index($t) != null)]} |
    select((.packages | length) > 0 and (.tests | length) > 0)
  ' <<<"$1"
}

daemon_go_build_dispatch() {
  local name=$1 commit=$2 origin=$3 dir=$4 tree bin sha
  tree=$dir/$name/src bin=$dir/bin/$name
  mkdir -p "$dir/bin" && git init -q "$tree" && git -C "$tree" remote add origin "$origin" || return 1
  if ! git -C "$tree" fetch -q --depth 1 origin "$commit"; then
    echo "--build-dispatch $name: commit $commit could not be fetched from $origin" >&2
    return 1
  fi
  git -C "$tree" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD || return 1
  [ "$(git -C "$tree" rev-parse HEAD)" = "$commit" ] || {
    echo "--build-dispatch $name: the fetch of $commit checked out $(git -C "$tree" rev-parse HEAD)" >&2
    return 1
  }
  if ! GOTOOLCHAIN=auto go -C "$tree/packages/envoy" build -tags testhooks -o "$bin" ./cmd/dispatch >&2; then
    echo "--build-dispatch $name: envoy-dispatch did not build from commit $commit" >&2
    return 1
  fi
  sha=$(sha256sum "$bin") || return 1
  printf '%s\n' "${sha%% *}"
}

daemon_go_comma_list() {
  local list
  list=$(printf '%s, ' "$@")
  printf '%s' "${list%, }"
}

daemon_go_script_step() {
  local n=$1 step=$2 dsn=$3 scratch=$4 out=$5 path=$6 script tool name database database_server step_tmp receipts result=PASS
  local logged=$out/step-$n.log errors=$out/step-$n.stderr.log evidence=$out/artifacts/step-$n
  local -a tools=() cases=() received=() missing=() unseen=() undeclared=() statuses=()
  local -A declared=() reported=()
  shift 6
  if ! { : >"$logged" && : >"$errors"; }; then
    echo "step $n: could not write its logs" >&2
    return 3
  fi
  script=$(jq -er '.script' <<<"$step") || return 3
  mapfile -t tools < <(jq -r '.tools[]' <<<"$step")
  mapfile -t cases < <(jq -r '.cases[]?' <<<"$step")
  if [ "${#cases[@]}" -eq 0 ]; then
    printf 'step %s: the configuration declares no case of %s, whose receipts a run of it is judged by\n' \
      "$n" "$script" | tee -a "$logged" "$errors" >&2
    return 3
  fi
  for tool in "${tools[@]}"; do
    PATH=$path command -v "$tool" >/dev/null || missing+=("$tool")
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    printf 'step %s: %s needs %s, which the Job does not have; the Job installs no tool its tree does not pin\n' \
      "$n" "$script" "${missing[*]}" | tee -a "$logged"
    status=127
  else
    database=script_step_$n database_server=${dsn%%\?*}
    psql "$dsn" -Xq -v ON_ERROR_STOP=1 -c "CREATE DATABASE $database" 2>>"$errors" ||
      { echo "step $n: could not create its database $database" >&2; cat "$errors" >&2; return 3; }
    step_tmp=$scratch/script-tmp/step-$n
    receipts=$scratch/script-receipts/step-$n.txt
    { mkdir -p "$step_tmp" "${receipts%/*}" && : >"$receipts"; } || return 3
    set +e
    DATABASE_URL="${database_server%/*}/$database?sslmode=disable" \
      env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL -u BROKER_TEST_DATABASE_URL -u DISPATCH_PG_STAT_DATABASE_URL \
      -u LEGION_TEST_PG_DSN -u LEGION_E2E_PG_DSN -u LEGION_TEST_NATS_URL -u LEGION_TEST_NATS_MONITOR_URL -u JOB_NATS_SERVER \
      PATH="$path" TMPDIR="$step_tmp" GOTOOLCHAIN=local LEGION_E2E_CASE_RECEIPTS="$receipts" "$@" \
      bash "$script" </dev/null 2>&1 | tee -a "$logged"
    statuses=("${PIPESTATUS[@]}")
    set -e
    [ "${statuses[1]}" -eq 0 ] || { echo "step $n could not write its log: $logged" >&2; return 3; }
    status=${statuses[0]}
    if ! { mkdir -p "$evidence" && tar -C "$step_tmp" -czf "$evidence/evidence.tgz.partial" . 2>>"$errors" &&
      mv "$evidence/evidence.tgz.partial" "$evidence/evidence.tgz"; }; then
      rm -f "$evidence/evidence.tgz.partial"
      echo "step $n: its evidence directory $step_tmp could not be archived" | tee -a "$errors" >&2
    fi
    mapfile -t received < <(awk 'NF' "$receipts" | LC_ALL=C sort -u)
    for name in "${received[@]}"; do reported[$name]=1; done
    for name in "${cases[@]}"; do
      declared[$name]=1
      [ -n "${reported[$name]:-}" ] || unseen+=("$name")
    done
    for name in "${received[@]}"; do
      [ -n "${declared[$name]:-}" ] || undeclared+=("$name")
    done
    if [ "${#unseen[@]}" -gt 0 ] || [ "${#undeclared[@]}" -gt 0 ]; then
      {
        [ "${#unseen[@]}" -eq 0 ] ||
          printf 'step %s: %s reported no result for %s, which its doc declares it reports, so this run is no evidence of it\n' \
            "$n" "$script" "$(daemon_go_comma_list "${unseen[@]}")"
        [ "${#undeclared[@]}" -eq 0 ] ||
          printf 'step %s: %s reported %s, which its doc does not declare\n' \
            "$n" "$script" "$(daemon_go_comma_list "${undeclared[@]}")"
      } | tee -a "$logged" "$errors" >&2
      return 3
    fi
  fi
  [ "$status" -eq 0 ] || result=FAIL
  printf '%s\t%s\t%s\t%s\n' "$script" "$result" script 0 >"$out/step-$n.verdict"
}

daemon_go_publish_logs() {
  local n out destination
  [ -n "${daemon_go_unpublished:-}" ] || return 0
  IFS=$'\t' read -r n out destination <<<"$daemon_go_unpublished"
  daemon_go_unpublished=''
  gcloud storage cp "$out/step-$n.log" "$destination/step-$n.log" || return 3
  gcloud storage cp "$out/step-$n.stderr.log" "$destination/step-$n.stderr.log" || return 3
}

daemon_go_step_record() {
  local n=$1 code=$2 check=$3 ran=$4 ci_only=$5 out=$6 scratch=$7 name result where subtest_count
  jq -cn --argjson step "$n" --argjson code "$code" --argjson check "$check" --argjson ran "$ran" --argjson ci_only "$ci_only" \
    '{step: $step, code: $code, check: $check, ran: $ran, ci_only: $ci_only}' >>"$scratch/step-records.ndjson" || return 3
  [ "$code" != null ] || return 0
  while IFS=$'\t' read -r name result where subtest_count; do
    printf '%s\t%s\t%s\t%s\n' "$n" "$name" "$result" "$where" >>"$scratch/verdict-rows.tsv" || return 3
    [ "$subtest_count" -eq 0 ] || printf '%s\t%s\t%s\n' "$n" "$name" "$subtest_count" >>"$scratch/subtest-skips.tsv" || return 3
  done <"$out/step-$n.verdict"
}

daemon_go_main() {
  local config=$1 out=$2 destination=$3 scratch=${4:-/scratch} n=0 step dir product go_tags packages status port nats_pid='' server postgresql
  local database_kind database_from
  local -a race=() stamp=() go_flags=() go_test=() setup_failed_steps=() comparison_env=()
  local fixtures_dir=$scratch/fixtures comparison_notice=''
  # shellcheck disable=SC1091
  source "$(dirname "${BASH_SOURCE[0]}")/report-port.sh"
  # shellcheck disable=SC1091
  source "$(dirname "${BASH_SOURCE[0]}")/pinned-toolchain.sh"
  local unrecorded
  unrecorded=$(jq -r '[.steps | to_entries[] | select(.value.script == null) | .key as $index | .value |
    select(((.product | IN("envoy", "daemon", "ordinary")) and (.go_tags | type) == "array" and
      all(.packages[] as $package | .package_metadata[$package]; (.dir | type) == "string" and (.import_path | type) == "string")) | not) |
    $index + 1] | join(", ")' "$config") || return 3
  if [ -n "$unrecorded" ]; then
    echo "Go steps that lack a product, go_tags or a package's package_metadata: $unrecorded" >&2
    return 3
  fi
  if ! mkdir -p "$out/artifacts" "$scratch/bin" "$scratch/nats" "$fixtures_dir"; then
    daemon_go_setup_error "$fixtures_dir" "The Job could not create its setup directories."
    return 3
  fi
  daemon_go_comparison "$config" "$fixtures_dir" || return 3
  unset LEGION_BASE_SHA CI_COMPARISON_KIND
  local download_cache=${GOMODCACHE:-$scratch/gomod}/cache/download
  local cache_baseline=$scratch/module-downloads-before
  daemon_go_module_downloads "$download_cache" > "$cache_baseline" || cache_baseline=''
  local dsn='postgres://postgres:ci@localhost:5432/postgres?sslmode=disable'
  local pg_stat_dsn='postgres://postgres:ci@localhost:5433/postgres?sslmode=disable'
  local bun_dsn="postgres://postgres_bun:ci@${dsn##*@}"
  export DISPATCH_TEST_DATABASE_URL="$dsn" BROKER_TEST_DATABASE_URL="$dsn" LEGION_TEST_PG_DSN="$dsn" LEGION_E2E_PG_DSN="$dsn"
  export DISPATCH_PG_STAT_DATABASE_URL="$pg_stat_dsn"
  export LEGION_GO_JOB_ARTIFACTS="$out/artifacts"
  daemon_go_prepush_strace "$config" "$scratch/bin/prepush-strace" || return 3
  local jj
  jj=$(jq -c '.jj // empty' "$config")
  if [ -n "$jj" ]; then
    daemon_go_jj "$jj" "$scratch/bin/jj" ||
      { echo "could not install the tested tree's CI-pinned Jujutsu executable" >&2; return 3; }
    export PATH="$scratch/bin:$PATH"
  fi
  daemon_go_postgres "$config" postgres_settings "$dsn" || return 3
  postgresql=$(jq -c '{postgres: .}' <<<"$server")
  daemon_go_postgres "$config" postgres_pg_stat_settings "$pg_stat_dsn" || return 3
  postgresql=$(jq -c --argjson server "$server" '.postgres_pg_stat = $server' <<<"$postgresql")
  if jq -e 'any(.steps[] | (.runs // [.])[]; .database == "postgres_bun")' "$config" >/dev/null; then
    if ! psql "$dsn" -Xqw -v ON_ERROR_STOP=1 \
      -c "SET password_encryption = 'scram-sha-256'; SET scram_iterations = 4096; CREATE ROLE postgres_bun WITH LOGIN SUPERUSER PASSWORD 'ci'"; then
      echo "could not create the PostgreSQL login for Bun's SQL client" >&2
      return 3
    fi
  fi
  if ! command -v cc >/dev/null; then
    if [ "$(jq -r '.race' "$config")" = true ]; then echo 'no cc for --race' >&2; else echo 'no cc for cgo' >&2; fi
    return 3
  fi
  export CGO_ENABLED=1
  unset LEGION_TEST_IMAGE_HELPER_ABSENT
  local -a package_parallel=() runfiles=()
  local daemon_helper='' go_helper='' nats
  nats=$(jq -er '.nats | tostring' "$config") || return 3
  if [ "$nats" = true ]; then
    package_parallel=(-p 1)
    daemon_go_nats_server "$scratch/bin" "$config" || return 3
    if jq -e 'any(.steps[]; .product == "daemon")' "$config" >/dev/null; then
      daemon_helper="$scratch/bin/natsimage"
      install -m 0755 "$(dirname "$0")/daemon-go-nats-image.py" "$daemon_helper" || return 3
      export JOB_NATS_SERVER="$scratch/bin/nats-server"
    fi
    : >"$out/nats.log"
    "$scratch/bin/nats-server" -js -a 127.0.0.1 -p -1 -m -1 -sd "$scratch/nats" >>"$out/nats.log" 2>&1 &
    nats_pid=$!
    for _ in {1..120}; do
      if [ -f "$out/nats.log" ] && grep -q 'Server is ready' "$out/nats.log"; then break; fi
      kill -0 "$nats_pid" || { cat "$out/nats.log" >&2; return 3; }
      sleep 0.5
    done
    grep -q 'Server is ready' "$out/nats.log" || { cat "$out/nats.log" >&2; return 3; }
    local client_port
    reported_port "$out/nats.log" 'Listening for client connections on [^ ]*:' client_port || { cat "$out/nats.log" >&2; return 3; }
    reported_port "$out/nats.log" 'Starting http monitor on [^ ]*:' port || { cat "$out/nats.log" >&2; return 3; }
    export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client_port"
    export LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$port"
    if [ -f packages/envoy/internal/testnats/cmd/natsimage/process.go ] &&
      jq -e 'any(.steps[]; .product == "envoy")' "$config" >/dev/null; then
      local release
      release=$("$scratch/bin/nats-server" --version)
      release=${release##* v}
      go_helper="$scratch/bin/natsimage-go"
      go -C packages/envoy build -o "$go_helper" ./internal/testnats/cmd/natsimage || return 3
      [[ $release =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "invalid nats-server release: $release" >&2; return 3; }
      export "TESTNATS_SERVER_${release//./_}=$scratch/bin/nats-server"
      echo "NATS image helper: $go_helper, running nats-server $release as a process"
    fi
  fi
  local whole check step_script step_status logged errors ran ci_only
  local -a caller_env=() step_env=()
  mapfile -d '' -t caller_env < <(jq -j '(.env // {}) | del(.LEGION_BASE_SHA, .CI_COMPARISON_KIND) |
    to_entries[] | "\(.key)=\(.value)\u0000"' "$config")
  step_env=(env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL_FROM "${caller_env[@]}")
  [ "$(jq -r '.race' "$config")" != true ] || race=(-race)
  [ ! -f packages/envoy/scripts/nats-server-stamp.sh ] || mapfile -t stamp < <(packages/envoy/scripts/nats-server-stamp.sh)
  go_flags=(-count=1 -timeout "$(jq -r '.timeout' "$config")" "${package_parallel[@]}" "${race[@]}" "${stamp[@]}")
  : >"$scratch/step-records.ndjson"
  : >"$scratch/subtest-skips.tsv"
  : >"$scratch/verdict-rows.tsv"
  if jq -e 'any(.steps[]; .script == null)' "$config" >/dev/null; then
    daemon_go_fixtures "$fixtures_dir" "$config" "$daemon_helper" "${caller_env[@]}" "${comparison_env[@]}" || return 3
    if [ -n "$comparison_notice" ]; then
      printf '%s\n' "$comparison_notice" | tee -a "$fixtures_dir/notice" >>"$fixtures_dir/stderr"
    fi
  fi
  local script_path=$PATH script_toolchain=null built_dispatch='[]' build_name build_commit build_sha origin
  local -a dispatch_env=()
  if jq -e 'any(.steps[]; .script != null)' "$config" >/dev/null; then
    script_toolchain=$(install_pinned_toolchain "$scratch/script-tools") ||
      { echo 'could not install the Go and Bun the tested tree pins for its script steps' >&2; return 3; }
    script_path="$scratch/script-tools/bin:$scratch/script-tools/go/bin:$PATH"
    echo "script steps: Go $(jq -r .go <<<"$script_toolchain") and Bun $(jq -r .bun <<<"$script_toolchain"), as the tested tree pins them"
    PATH=$script_path GOTOOLCHAIN=local bun install --frozen-lockfile ||
      { echo 'bun install --frozen-lockfile failed in the tested tree' >&2; return 3; }
    origin=$(git remote get-url origin) || return 3
    while IFS=$'\t' read -r build_name build_commit; do
      [ -n "$build_name" ] || continue
      build_sha=$(PATH=$script_path daemon_go_build_dispatch "$build_name" "$build_commit" "$origin" "$scratch/build-dispatch") ||
        return 3
      dispatch_env+=("$build_name=$scratch/build-dispatch/bin/$build_name")
      built_dispatch=$(jq -c --arg name "$build_name" --arg commit "$build_commit" --arg sha256 "$build_sha" \
        '. + [{name:$name, commit:$commit, sha256:$sha256}]' <<<"$built_dispatch")
      echo "--build-dispatch $build_name: envoy-dispatch built from $build_commit, sha256 $build_sha"
    done < <(jq -r '(.build_dispatch // [])[] | [.name, .commit] | @tsv' "$config")
  fi
  trap 'daemon_go_publish_logs || true' EXIT
  while IFS= read -r step; do
    n=$((n + 1))
    daemon_go_unpublished=$n$'\t'$out$'\t'$destination
    logged=$out/step-$n.log errors=$out/step-$n.stderr.log check=null ci_only='{}' ran=$step
    step_script=$(jq -r '.script // empty' <<<"$step")
    if [ -n "$step_script" ]; then
      daemon_go_script_step "$n" "$step" "$dsn" "$scratch" "$out" "$script_path" "${caller_env[@]}" "${dispatch_env[@]}" || return 3
      step_status=$status
    else
      dir=$(jq -r '.dir' <<<"$step")
      product=$(jq -r '.product' <<<"$step")
      runfiles=()
      if [ "$product" = daemon ] && [ -n "$daemon_helper" ]; then
        runfiles=("RUNFILES_DIR=${daemon_helper%/*}" "LEGION_TEST_NATS_IMAGE_HELPER=${daemon_helper##*/}")
      elif [ "$product" = daemon ] && [ "$nats" = false ]; then
        runfiles=(LEGION_TEST_IMAGE_HELPER_ABSENT=not-run)
      elif [ "$product" = envoy ] && [ -n "$go_helper" ]; then
        runfiles=("LEGION_TEST_NATS_IMAGE_HELPER=$go_helper")
      fi
      mapfile -t packages < <(jq -r '.packages[]' <<<"$step")
      local package_paths envoy_packages names pattern pg_names pg_pattern listing inventory import_path='' recorded count_skips=true check_mode=named
      local setup_error=$scratch/step-setup.stderr
      local selection runnable_names skip_pattern
      local -a group_packages=()
      if ! jq -r '.ordinary_without_bazel[]? |
        "daemon-go-job: \(.): patch-only Go package with no Bazel BUILD. Using ordinary PostgreSQL."' \
        <<<"$step" >"$errors"; then
        echo "step $n: could not write its error log" >&2
        return 3
      fi
      if [ -s "$errors" ]; then cat "$errors" >&2; fi
      if ! daemon_go_fixture_env "$fixtures_dir/$n.fixtures.json" "$fixtures_dir/$n.env" 2>"$setup_error"; then
        daemon_go_record_setup_error "the Job could not supply the required fixtures." "$setup_error" || return 3
        continue
      fi
      go_tags=$(jq -r '.go_tags | join(",")' <<<"$step") || return 3
      go_test=(go -C "$dir" test ${go_tags:+"-tags=$go_tags"})
      : >"$logged"
      names=$(jq -c '.tests' <<<"$step")
      package_paths=$(jq -c '[.package_metadata | to_entries[] | {key: .value.import_path, value: .key}] | from_entries' <<<"$step") ||
        return 3
      database_kind=$(jq -r '.database // "postgres"' <<<"$step")
      database_from=$(daemon_go_database_from "$database_kind") || return 3
      whole=$(jq -r '.whole_package // false' <<<"$step")
      step_status=0
      if [ "$whole" = true ]; then
        if ! listing=$(daemon_go_on_database "$database_kind" "$bun_dsn" "${step_env[@]}" \
          LEGION_TEST_WAIT_LIST_CHILDREN=1 ${database_from:+"$database_from"} "${runfiles[@]}" \
          "${go_test[@]}" -json -list . "${go_flags[@]}" "${packages[@]}" 2>>"$errors"); then
          printf 'step %s: Go could not list %s tests\n%s\n' "$n" "${packages[0]}" "$listing" >&2
          cat "$errors" >&2
          return 3
        fi
        if ! inventory=$(daemon_go_inventory <<<"$listing"); then
          echo "step $n: invalid Go test inventory for ${packages[0]}" >&2
          return 3
        fi
        import_path=$(jq -r '.package' <<<"$inventory")
        recorded=$(jq -r '.package_metadata[.packages[0]].import_path' <<<"$step")
        if [ "$import_path" != "$recorded" ]; then
          echo "step $n: Go lists ${packages[0]} as $import_path, but the client recorded $recorded" >&2
          return 3
        fi
        names=$(jq -c '.names' <<<"$inventory")
      fi
      local route=$fixtures_dir/$n.routes
      if ! selection=$(daemon_go_select_tests "$route" "$names" 2>"$setup_error"); then
        daemon_go_record_setup_error "the Job could not use the test selection at $route." "$setup_error" || return 3
        continue
      fi
      ci_only=$(jq -c '.ci_only' <<<"$selection")
      runnable_names=$(jq -c '[.groups[].tests[]] | unique' <<<"$selection")
      if [ "$whole" = true ]; then
        pg_names=$(jq -c --slurpfile names <(printf '%s' "$runnable_names") '
          [.pg_stat_tests[] | select(. as $name | $names[0] | index($name) != null)] | unique' <<<"$step")
        pg_pattern=$(jq -r 'join("|")' <<<"$pg_names")
        if [ "$(jq length <<<"$pg_names")" -lt "$(jq length <<<"$runnable_names")" ]; then
          local -a skip=()
          skip_pattern=$(jq -r --slurpfile ci_only <(printf '%s' "$ci_only") '. + ($ci_only[0] | keys) | join("|")' <<<"$pg_names")
          [ -z "$skip_pattern" ] || skip=(-skip "^($skip_pattern)\$")
          daemon_go_on_database "$database_kind" "$bun_dsn" daemon_go_run_tests "$logged" "$errors" "${step_env[@]}" \
            ${database_from:+"$database_from"} "${runfiles[@]}" "${go_test[@]}" -json "${go_flags[@]}" "${skip[@]}" "${packages[@]}" || return 3
          step_status=$status
        fi
        if [ -n "$pg_pattern" ]; then
          daemon_go_run_tests "$logged" "$errors" "${step_env[@]}" DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL \
            "${runfiles[@]}" "${go_test[@]}" -json "${go_flags[@]}" -run "^($pg_pattern)\$" "${packages[@]}" || return 3
          [ "$status" -eq 0 ] || step_status=$status
        fi
      else
        local invocation invocations
        invocations=$(daemon_go_selected_runs "$step" "$selection") || return 3
        while IFS= read -r invocation; do
          [ -n "$invocation" ] || continue
          pattern=$(jq -r '.tests | join("|")' <<<"$invocation")
          mapfile -t group_packages < <(jq -r '.packages[]' <<<"$invocation")
          database_kind=$(jq -r '.database' <<<"$invocation")
          database_from=$(daemon_go_database_from "$database_kind") || return 3
          daemon_go_on_database "$database_kind" "$bun_dsn" daemon_go_run_tests "$logged" "$errors" "${step_env[@]}" \
            ${database_from:+"$database_from"} "${runfiles[@]}" "${go_test[@]}" -json "${go_flags[@]}" -run "^($pattern)\$" "${group_packages[@]}" || return 3
          [ "$status" -eq 0 ] || step_status=$status
        done <<<"$invocations"
      fi
      if [ "$product" = envoy ] && [[ -e packages/envoy/scripts/database-skips.sh || -L packages/envoy/scripts/database-skips.sh ]]; then
        count_skips=false
        if [ "$whole" = true ]; then check_mode=whole; fi
        envoy_packages=$(jq -c '[.package_metadata[] | {key: .import_path, value: .dir}] | from_entries' <<<"$step") ||
          return 3
        check=$(env "${comparison_env[@]}" python3 "$(dirname "$0")/scripts/e2e/lib/daemon-go-job-envoy.py" "$logged" "$envoy_packages" "$check_mode" \
          <<<"$runnable_names" 2>>"$errors") || { cat "$errors" >&2; return 3; }
      fi
    fi
    daemon_go_publish_logs || return 3
    if [ -z "$step_script" ]; then
      daemon_go_results "$logged" "$names" "$import_path" "$count_skips" "$ci_only" "$package_paths" > "$out/step-$n.verdict" || return 3
      ran=$(jq -c --slurpfile names <(printf '%s' "$names") '.tests = $names[0]' <<<"$step")
    fi
    daemon_go_step_record "$n" "$step_status" "$check" "$ran" "$ci_only" "$out" "$scratch" || return 3
  done < <(jq -c '.steps[]' "$config")
  [ -z "$nats_pid" ] || kill "$nats_pid" 2>/dev/null || true
  local fixture_notice=''
  [ ! -f "$fixtures_dir/notice" ] || fixture_notice=$(<"$fixtures_dir/notice")
  jq --arg job "${JOB_NAME:-}" --argjson postgresql "$postgresql" \
    --arg fixture_notice "$fixture_notice" --argjson built "$built_dispatch" --argjson toolchain "$script_toolchain" \
    --slurpfile records "$scratch/step-records.ndjson" --rawfile skips "$scratch/subtest-skips.tsv" '
      ($records | sort_by(.step)) as $records |
      if ($records | map(.step)) != [range(1; (.steps | length) + 1)]
        then error("the runner did not record each step of the configuration once") else . end |
      ($records | map(.check)) as $checks | ($records | map(.ran)) as $steps |
      del(.go_module_cache_misses, .go_module_cache_miss_count) |
      .job = $job | .steps = $steps | .step_exit_codes = ($records | map(.code)) | .postgresql = $postgresql |
      .database_skip_checks = $checks | .build_dispatch = $built |
      (if $toolchain == null then . else .script_toolchain = $toolchain end) |
      .ci_only = [$records[] | .step as $step | .ci_only | to_entries[] | .key as $test | .value[] |
        {step:$step, test:$test, package, targets}] |
      (if $fixture_notice == "" then . else .fixture_notice = $fixture_notice end) |
      .skipped_subtests = (
        [$skips | splits("\n") | select(length > 0) | split("\t") |
          {step:(.[0] | tonumber), test:.[1], count:(.[2] | tonumber)}] +
        [$checks | to_entries[] | .key as $index |
          INDEX($steps[$index].tests[]; .) as $wanted |
          [.value.tests[]? | select(.disposition != "opt-in" and (.test | contains("/"))) |
            .test | split("/")[0] | select($wanted[.] != null)] |
          group_by(.)[] | {step:($index + 1), test:.[0], count:length}]
      )
    ' "$config" > "$out/run.json"
  if [ "${#setup_failed_steps[@]}" -ne 0 ]; then
    daemon_go_report_setup_errors "$out" "$fixture_notice" "$scratch/verdict-rows.tsv"
  fi
  if ! { [ -n "$cache_baseline" ] &&
    daemon_go_module_downloads "$download_cache" > "$scratch/module-downloads-after" &&
    LC_ALL=C comm -13 "$cache_baseline" "$scratch/module-downloads-after" > "$scratch/module-downloads-added" &&
    jq --rawfile downloads "$scratch/module-downloads-added" '
      ([$downloads | splits("\n") | capture("^(?<path>.+)/@v/(?<version>[^/]+)\\.(info|mod|zip)$")
        | "\(.path)@\(.version)" | gsub("!(?<letter>[a-z])"; .letter | ascii_upcase)] | unique) as $misses |
      .go_module_cache_misses = $misses | .go_module_cache_miss_count = ($misses | length)
    ' "$out/run.json" > "$out/run-with-cache.json" &&
    mv -f "$out/run-with-cache.json" "$out/run.json"; }; then
    echo 'warning: Go module cache misses not reported' >&2
  fi
  gcloud storage cp "$out/run.json" "$destination/run.json"
  if [ -n "$(find "$out/artifacts" -type f -print -quit)" ]; then
    gcloud storage cp --recursive "$out/artifacts" "$destination/"
  fi
  tar -C "$out" -cf "$out/artifacts.tar" artifacts
  gcloud storage cp "$out/artifacts.tar" "$destination/artifacts.tar"
  [ "${#setup_failed_steps[@]}" -eq 0 ] || return 3
  cp "$scratch/verdict-rows.tsv" "$out/verdict.tsv"
  gcloud storage cp "$out/verdict.tsv" "$destination/verdict.tsv"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then daemon_go_main "$@"; fi
