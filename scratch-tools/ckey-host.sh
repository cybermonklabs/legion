#!/usr/bin/env bash
# Scratch (INFRA-8856, Verification v19 c-key, changed inputs): in one job, run one host browser
# target before and after each change of one input, each run with its own BEP and compact execution
# log, and compare each with the run before the changes by `bazel-cache ran --diff`. After a change
# of a host file it runs platform-identity.sh again and exports its LEGION_PLATFORM, which test:ci
# passes to every test (bazel/rc/ci-test-env.bazelrc), as a new job's setup would. Each change is
# undone before the next.
set -uo pipefail
target=//packages/dispatch:e2e_embedder
out=$RUNNER_TEMP/ckey
mkdir -p "$out"
summary=$out/summary.txt
: > "$summary"
base=$(bazel info --config=ci output_base)
bazel build --config=ci //tools/bazelci/cmd/bazel-cache
bc="$(bazel info --config=ci execution_root)/$(bazel cquery --config=ci --output=files //tools/bazelci/cmd/bazel-cache)"
cp "$bc" "$out/bazel-cache"
bc=$out/bazel-cache
logs=$(bazel info --config=ci bazel-testlogs)/packages/dispatch/e2e_embedder

# refresh_runner: after a host-file change, the runner key, and the two repositories whose
# host-runtime.json records host files, fetched again before the after-run.
refresh_runner() {
  local line
  line=$(.github/scripts/platform-identity.sh | grep '^LEGION_PLATFORM=') || { echo "platform-identity.sh failed" >&2; return 1; }
  export "${line?}"
  echo "LEGION_PLATFORM now ${LEGION_PLATFORM:0:40}..."
  bazel fetch --config=ci --force --repo=@playwright_chromium_linux_amd64 --repo=@dispatch_e2e_host
}

# run <name> [bazel option...]: one run of the target into $out/<name>, keeping its log and report.
run() {
  local name=$1 status
  shift
  mkdir -p "$out/$name"
  bazel test --config=ci --test_env=LC_ALL --test_env=LANG --nozip_undeclared_test_outputs \
    --build_event_json_file="$out/$name/bep.json" \
    --execution_log_compact_file="$out/$name/execution-log.binpb.zst" "$@" "$target" \
    > "$out/$name/bazel.log" 2>&1
  status=$?
  "$bc" ran "$out/$name" > "$out/$name/ran.txt" 2>&1
  echo "run $name: bazel exited $status; ran: $(tr '\n' ' ' < "$out/$name/ran.txt")" | tee -a "$summary"
  cp "$logs/test.log" "$out/$name/test.log" 2>/dev/null || true
  cp "$logs/test.outputs/playwright-report.json" "$out/$name/playwright-report.json" 2>/dev/null || true
}

# compare <name> <want>: the test spawn's key against the run before the changes; want is
# `differs` or `same`.
# The test spawn is the TestRunner spawn whose outputs hold test.outputs; a block for it that names
# a missing or extra input key means one of the two runs has no such spawn, which proves nothing.
compare() {
  local name=$1 want=$2 got block
  "$bc" ran --diff "$out/before" "$out/$name" > "$out/$name/diff.txt" 2>&1
  block=$(awk '/^target "\/\/packages\/dispatch:e2e_embedder" spawn "TestRunner" outputs \[.*test\.outputs"/ {on=1; print; next} /^target / {on=0} on' "$out/$name/diff.txt")
  if [ -z "$block" ]; then
    got=same
  elif grep -qE '^  (missing|extra) input_key' <<< "$block"; then
    got="no test spawn on one side"
  else
    got=differs
  fi
  local verdict=PASS
  [ "$got" = "$want" ] || verdict=FAIL
  echo "$verdict $name: the test spawn's key $got (want $want)" | tee -a "$summary"
  [ -z "$block" ] || head -c 3000 <<< "$block" | cut -c1-400 | sed -n 2,6p >> "$summary"
}

# host_change <name> <file> <how> ...: change a host file, run, compare, undo.
append_byte() { sudo cp -p -- "$1" "$out/saved-$(basename "$1")" && printf '\0' | sudo tee -a -- "$1" > /dev/null; }
restore() { sudo cp -p -- "$out/saved-$(basename "$1")" "$1"; }

run before
chromium=$(ls -d "$base"/external/*+playwright_chromium_linux_amd64)
cp "$chromium/host-runtime.json" "$out/host-runtime-before.json"

# The browser archive: the repository with one byte of one of its files changed.
copy=$out/chromium-copy
cp -RL "$chromium" "$copy"
about=$(find "$copy" -path '*/chrome-linux64/ABOUT' | head -1)
[ -n "$about" ] || { echo "FAIL archive: no chrome-linux64/ABOUT in $chromium" | tee -a "$summary"; }
printf '\n' >> "$about"
run archive --override_repository="$(basename "$chromium")=$copy"
compare archive differs

# The postgresql_server tree: the repository with one byte of one of its files changed.
pgcopy=$out/postgres-copy
postgres=$(ls -d "$base"/external/*+postgresql_x86_64)
cp -RL "$postgres" "$pgcopy"
printf '\n' >> "$(find "$pgcopy/share" -name '*.sample' | head -1)"
run postgres --override_repository="$(basename "$postgres")=$pgcopy"
compare postgres differs

# A host file of each kind.
lib=$(jq -r '.libraries | keys[]' "$out/host-runtime-before.json" | grep 'libXdamage' | head -1)
dl=$(jq -r '.opened | to_entries[] | select(.value != null) | .value' "$out/host-runtime-before.json" | head -1)
font=$(jq -r '.fonts | keys[]' "$out/host-runtime-before.json" | grep -E '\.(ttf|otf)$' | head -1)
zone=$(readlink -f /usr/share/zoneinfo/UTC)
for spec in "ldd-library:$lib" "dlopen-library:$dl" "font:$font" "font-config:/etc/fonts/fonts.conf" "zone:$zone"; do
  name=${spec%%:*}
  file=${spec#*:}
  if [ -z "$file" ] || [ ! -f "$file" ]; then
    echo "FAIL $name: no such host file ($file)" | tee -a "$summary"
    continue
  fi
  echo "change $name: $file" | tee -a "$summary"
  if [ "$name" = font-config ]; then
    sudo cp -p -- "$file" "$out/saved-$(basename "$file")"
    echo '<!-- c-key probe -->' | sudo tee -a -- "$file" > /dev/null
  else
    append_byte "$file"
  fi
  refresh_runner
  run "$name"
  compare "$name" differs
  restore "$file"
done

# A new font file under a root bazel/chromium.bzl keys whole (find -L, watch_tree): the key changes,
# which it would not if the root's key held only the files present when it was written.
newfont=/usr/share/fonts/truetype/c-key-probe/c-key-probe.ttf
echo "change new font: $newfont" | tee -a "$summary"
sudo mkdir -p "$(dirname "$newfont")"
sudo cp -- "$font" "$newfont"
printf '\0' | sudo tee -a -- "$newfont" > /dev/null
refresh_runner
jq -r '.fonts | keys[]' "$chromium/host-runtime.json" | grep -c -- "$newfont" | sed 's/^/the new font in host-runtime.json: /' | tee -a "$summary"
run new-font
compare new-font differs
sudo rm -rf -- "$(dirname "$newfont")"
refresh_runner

# The locale data: one more file under /usr/lib/locale.
echo "change locale: /usr/lib/locale/C.utf8/LC_PROBE" | tee -a "$summary"
sudo cp /usr/lib/locale/C.utf8/LC_IDENTIFICATION /usr/lib/locale/C.utf8/LC_PROBE
refresh_runner
run locale
compare locale differs
sudo rm -f /usr/lib/locale/C.utf8/LC_PROBE

# One spec file and one file of the web build, in the checkout.
cp packages/dispatch/e2e/search-tiers.e2e.ts "$out/saved-spec"
printf '\n// c-key probe\n' >> packages/dispatch/e2e/search-tiers.e2e.ts
run spec
compare spec differs
cp "$out/saved-spec" packages/dispatch/e2e/search-tiers.e2e.ts

cp packages/dispatch/web/public/favicon.svg "$out/saved-favicon"
printf '<!-- c-key probe -->\n' >> packages/dispatch/web/public/favicon.svg
run web
compare web differs
cp "$out/saved-favicon" packages/dispatch/web/public/favicon.svg

# A file the harness's host-runtime file keys (@dispatch_e2e_host, bazel/host_files.bzl).
echo "change harness file: /etc/ssl/openssl.cnf" | tee -a "$summary"
sudo cp -p /etc/ssl/openssl.cnf "$out/saved-openssl.cnf"
printf '# c-key probe\n' | sudo tee -a /etc/ssl/openssl.cnf > /dev/null
refresh_runner
run harness-file
compare harness-file differs
sudo cp -p "$out/saved-openssl.cnf" /etc/ssl/openssl.cnf

# A declared name file own-network.sh binds over /etc/hosts.
cp packages/dispatch/e2e/own-network.hosts "$out/saved-hosts"
printf '127.0.0.2 c-key-probe\n' >> packages/dispatch/e2e/own-network.hosts
run declared-hosts
compare declared-hosts differs
cp "$out/saved-hosts" packages/dispatch/e2e/own-network.hosts

# A package.json in a directory above the output base, which Bun's resolver reads on its walk to the
# sandbox and which @dispatch_e2e_host's host-runtime.json records: the key changes.
above=$(dirname "$base")/package.json
echo "change ancestor name: $above" | tee -a "$summary"
printf '{"name":"c-key-probe"}\n' > "$above"
refresh_runner
run ancestor-package-json
python3 -c 'import json, sys; [print(json.dumps(a)) for a in json.load(open(sys.argv[1]))["ancestors"] if a["dir"] == sys.argv[2]]' \
  "$(ls -d "$base"/external/*+dispatch_e2e_host)/host-runtime.json" "$(dirname "$base")" | tee -a "$summary"
compare ancestor-package-json differs
rm -f -- "$above"
refresh_runner

# The host's own /etc/hosts, which the namespace never reads: the key stays the same.
echo "change host copy of /etc/hosts" | tee -a "$summary"
sudo cp -p /etc/hosts "$out/saved-etc-hosts"
printf '127.0.0.3 c-key-host-probe\n' | sudo tee -a /etc/hosts > /dev/null
refresh_runner
run host-hosts --nocache_test_results
compare host-hosts same
sudo cp -p "$out/saved-etc-hosts" /etc/hosts

# The control: a host file no target reads.
unread=/usr/share/doc/bash/README
[ -f "$unread" ] || unread=$(find /usr/share/doc -type f -name 'copyright' | head -1)
echo "change unread host file: $unread" | tee -a "$summary"
append_byte "$unread"
refresh_runner
run unread --nocache_test_results
compare unread same
restore "$unread"

cat "$summary"
! grep -q '^FAIL' "$summary"
