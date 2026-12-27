# shellcheck shell=bash disable=SC2154 # root, work and evidence are the caller's to set, and fail its to define

released_control=''
released_assertion=''

released_arguments() {
  case "$#:${1:-}" in
    0:) ;;
    2:--control) released_control=$2 ;;
    *)
      echo "usage: $0 [--control <name>]" >&2
      exit 2
      ;;
  esac
}

released_control_fails() {
  RELEASED_PLUGINS_ONLY=${RELEASED_PLUGINS_ONLY:-$1}
  released_assertion=$2
}

released_overlay() {
  local listener=packages/envoy/cmd/listener copy=$work/control file
  local patch=$root/scripts/e2e/controls/released-plugins/$released_control.patch
  mkdir -p "$copy/$listener"
  cp "$root/$listener/session_hand_on.go" "$root/$listener/delivery_report.go" "$copy/$listener/"
  patch --batch --forward --fuzz=0 -p1 -d "$copy" <"$patch" >"$evidence/control.log" 2>&1 ||
    fail "the control $released_control does not apply; see $evidence/control.log"
  cp "$patch" "$evidence/control.patch"
  for file in session_hand_on.go delivery_report.go; do
    jq -n --arg from "$root/$listener/$file" --arg to "$copy/$listener/$file" '{($from): $to}'
  done | jq -s '{Replace: add}' >"$work/overlay.json"
}

released_listener_build() {
  local overlay=()
  if [ -n "$released_control" ]; then
    [ -z "${RELEASED_PLUGINS_LISTENER:-}" ] || fail 'a control builds its own listener: unset RELEASED_PLUGINS_LISTENER'
    released_overlay
    overlay=(-overlay "$work/overlay.json")
  fi
  if [ -z "${RELEASED_PLUGINS_LISTENER:-}" ]; then
    RELEASED_PLUGINS_LISTENER=$work/bin/envoy-listener
    go -C "$root/packages/envoy" build -buildvcs=false "${overlay[@]}" -o "$RELEASED_PLUGINS_LISTENER" ./cmd/listener ||
      fail 'the listener did not build'
  fi
  export RELEASED_PLUGINS_LISTENER
}

released_fetch() {
  curl -fsSL --retry 3 --max-time 300 -o "$2" "$1" || fail "could not download $1"
  [ "sha512-$(openssl dgst -sha512 -binary "$2" | openssl base64 -A)" = "$3" ] ||
    fail "$1 has not the integrity that its pin names"
}

released_packages() {
  local package version integrity name
  while IFS=$'\t' read -r package version integrity; do
    name=${package#@*/}
    released_fetch "https://registry.npmjs.org/$package/-/$name-$version.tgz" "$work/$name.tgz" "$integrity"
    mkdir -p "$work/plugins/$name"
    tar -xzf "$work/$name.tgz" -C "$work/plugins/$name" --strip-components=1 || fail "could not unpack $name"
    [ "$(jq -r '"\(.name)@\(.version)"' "$work/plugins/$name/package.json")" = "$package@$version" ] ||
      fail "the archive of $package@$version holds another package"
    printf '%s@%s %s\n' "$package" "$version" "$integrity" >>"$evidence/versions.txt"
  done < <(jq -r '.[] | [.package, .version, .integrity] | @tsv' "$root/scripts/e2e/released-plugins/pins.json")
}

released_integrity() {
  awk -v rule="name = \"$1\"" -v key="\"$2\": \"" '
    index($0, rule) { found = 1 }
    found && /integrity = \{/ {
      at = index($0, key)
      if (at > 0) { rest = substr($0, at + length(key)); sub(/".*/, "", rest); print rest }
      exit
    }' "$root/bazel/tools/tools.MODULE.bazel"
}

released_program() {
  local variable=$1 rule=$2 url=$3 version=$4 file=$5 integrity
  if [ -z "${!variable:-}" ]; then
    integrity=$(released_integrity "$rule" "$version")
    [ -n "$integrity" ] || fail "bazel/tools/tools.MODULE.bazel pins no $rule at $version; name the program in $variable"
    mkdir -p "$work/programs/$rule"
    released_fetch "$url" "$work/programs/$rule.tgz" "$integrity"
    tar -xzf "$work/programs/$rule.tgz" -C "$work/programs/$rule" --strip-components=1 || fail "could not unpack $rule"
    printf -v "$variable" '%s' "$work/programs/$rule/$file"
  fi
  [ -x "${!variable}" ] || fail "$variable names ${!variable}, which is no program"
  export "${variable?}"
  printf '%s %s %s\n' "$variable" "$("${!variable}" --version 2>/dev/null | head -n 1)" "$(sha256sum "${!variable}")" \
    >>"$evidence/versions.txt"
}

released_programs() {
  local claude codex registry=https://registry.npmjs.org
  claude=$(<"$root/.claude-code-pin")
  read -r codex _ <"$root/.codex-pin"
  LEGION_TEST_OMP=${LEGION_TEST_OMP:-/opt/omp/bin/omp}
  released_program LEGION_TEST_OMP omp '' '' ''
  released_program LEGION_TEST_CLAUDE claude_code_linux_amd64 \
    "$registry/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-$claude.tgz" "$claude" claude
  released_program LEGION_TEST_CODEX codex_linux_amd64 \
    "$registry/@openai/codex/-/codex-$codex-linux-x64.tgz" "$codex" vendor/x86_64-unknown-linux-musl/bin/codex
}

released_builds() {
  [ -d "$root/node_modules" ] || (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/install.log" 2>&1 ||
    fail "bun install failed; see $evidence/install.log"
  mkdir -p "$work/bin"
  released_listener_build
  go -C "$root/packages/envoy" test -c -tags e2e,testhooks -o "$work/bin/released.test" ./cmd/dispatch ||
    fail 'the rows did not build'
}

released_dispatch_builds() {
  if [ -z "${RELEASED_PLUGINS_DISPATCH:-}" ]; then
    RELEASED_PLUGINS_DISPATCH=$work/bin/envoy-dispatch
    go -C "$root/packages/envoy" build -buildvcs=false -tags testhooks -o "$RELEASED_PLUGINS_DISPATCH" ./cmd/dispatch ||
      fail 'Dispatch did not build'
  fi
  if [ -z "${RELEASED_PLUGINS_WEB_DIST:-}" ]; then
    (cd "$root/packages/dispatch" && bun run build:web) >"$evidence/build-web.log" 2>&1 ||
      fail "the dashboard did not build; see $evidence/build-web.log"
    RELEASED_PLUGINS_WEB_DIST=$root/packages/dispatch/web/dist
  fi
  RELEASED_PLUGINS_CHROMIUM=${RELEASED_PLUGINS_CHROMIUM:-/usr/local/bin/chromium}
  if [ ! -x "$RELEASED_PLUGINS_CHROMIUM" ]; then
    RELEASED_PLUGINS_CHROMIUM=$(cd "$root/packages/dispatch" &&
      bun -e 'const { chromium } = await import("@playwright/test"); console.log(chromium.executablePath())') || RELEASED_PLUGINS_CHROMIUM=''
    [ -x "$RELEASED_PLUGINS_CHROMIUM" ] || fail 'no Chromium: name one in RELEASED_PLUGINS_CHROMIUM'
  fi
  RELEASED_PLUGINS_PAGE=$root/scripts/e2e/released-plugins/page.ts
  export RELEASED_PLUGINS_DISPATCH RELEASED_PLUGINS_WEB_DIST RELEASED_PLUGINS_CHROMIUM RELEASED_PLUGINS_PAGE
}

released_failure() {
  grep -E '_test\.go:[0-9]+: ' "$1" | cut -c1-1500 || true
  echo "--- the last 40 lines of $1"
  tail -n 40 "$1" | cut -c1-600
}

released_rows() {
  local test=$1 case plugin row log status ran=0 failed=0
  shift
  export RELEASED_PLUGINS_DIR=$work/plugins RELEASED_PLUGINS_HOST=$root/scripts/e2e/released-plugins/host.ts
  export DISPATCH_TEST_LAZY_TEMPLATES=1
  for case in "$@"; do
    for plugin in pi-envoy claude-envoy codex-envoy; do
      row=${case%%-*}/$plugin
      case ",${RELEASED_PLUGINS_ONLY:-$row}," in
        *",$row,"* | *",${case%%-*},"* | *",$plugin,"*) ;;
        *) continue ;;
      esac
      log=$evidence/$case.$plugin.log status=0 ran=1
      (cd "$root/packages/envoy/cmd/dispatch" &&
        exec "$work/bin/released.test" -test.v -test.run "^$test\$/^$case\$/^$plugin\$" -test.timeout "${RELEASED_PLUGINS_ROW_TIMEOUT:-4m}") \
        >"$log" 2>&1 || status=$?
      if [ -z "$released_control" ] && [ "$status" -eq 0 ] && grep -qF -- "--- PASS: $test/$case/$plugin (" "$log"; then
        echo "ok   $case $plugin"
      elif [ -n "$released_control" ] && [ "$status" -ne 0 ] && grep -qE -- "$released_assertion" "$log"; then
        echo "ok   $case $plugin fails under $released_control"
      else
        echo "FAIL $case $plugin (exit $status, $log)"
        released_failure "$log"
        failed=1
      fi
    done
  done
  [ "$ran" -eq 1 ] || fail "RELEASED_PLUGINS_ONLY=$RELEASED_PLUGINS_ONLY names no row"
  if [ "$failed" -ne 0 ]; then
    [ -z "$released_control" ] || fail "a row did not fail as $released_control must make it (above)"
    fail 'a row failed (above)'
  fi
}
