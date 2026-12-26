frozen_browser_bazel() {
  local root=$1 setup=$2 row version
  mkdir -p "$setup" || return 1
  source "$root/.github/scripts/ci-tools.sh" || return 1
  case $(uname -m) in
    x86_64) row=bazel ;;
    *) echo 'browser-provider: the declared browser runtimes require Linux x86-64.' >&2; return 1 ;;
  esac
  version=$(CI_TOOLS_MANIFEST="$root/.github/ci-tools.yaml" ci_tools_field "$row" version) || return 1
  [[ $version == "$(< "$root/.bazelversion")" ]] || {
    echo 'browser-provider: the Bazel manifest version differs from .bazelversion.' >&2
    return 1
  }
  CI_TOOLS_MANIFEST="$root/.github/ci-tools.yaml" ci_tools_fetch "$row" "$setup/bazel-pinned" > "$setup/bazel-install.log" 2>&1 || {
    cat "$setup/bazel-install.log" >&2
    return 1
  }
  chmod +x "$setup/bazel-pinned" || return 1
  printf '#!/usr/bin/env bash\nexec %q --output_user_root=%q --host_jvm_args=-Xmx1536m "$@"\n' \
    "$setup/bazel-pinned" "$setup/output" > "$setup/bazel" || return 1
  chmod +x "$setup/bazel" || return 1
  export BAZEL=$setup/bazel FROZEN_BROWSER_ROOT=$root FROZEN_BROWSER_SETUP=$setup
}

frozen_browser_file() {
  local name=$1 label=$2 path
  (cd "$FROZEN_BROWSER_ROOT" && "$BAZEL" cquery --config=ci --output=files "$label") \
    > "$FROZEN_BROWSER_SETUP/$name.path" 2> "$FROZEN_BROWSER_SETUP/$name-query.log" || {
    cat "$FROZEN_BROWSER_SETUP/$name-query.log" >&2
    echo "browser-provider: cannot resolve $label." >&2
    return 1
  }
  path=$(< "$FROZEN_BROWSER_SETUP/$name.path")
  [[ -n $path && $path != *$'\n'* && -f $FROZEN_BROWSER_EXEC_ROOT/$path ]] || {
    echo "browser-provider: $label must resolve to one existing file." >&2
    return 1
  }
  readlink -f -- "$FROZEN_BROWSER_EXEC_ROOT/$path"
}

frozen_browser_runtime() {
  local root=$1 setup=$2 postgres client node chromium firefox webkit
  frozen_browser_bazel "$root" "$setup" || return 1
  (cd "$root" && "$BAZEL" build --config=ci --jobs=2 --local_resources=cpu=2 --local_resources=memory=5600 \
    --remote_download_outputs=all \
    //bazel/postgres:postgres //bazel/postgres:bin_postgres @postgresql//:psql \
    //bazel/tools:node //bazel/tools:node_row //bazel/tools:node_tree \
    @playwright_chromium_linux_amd64//:browsers @playwright_firefox_linux_amd64//:browsers \
    @playwright_webkit_linux_amd64//:browsers) > "$setup/build.log" 2>&1 || {
    cat "$setup/build.log" >&2
    echo 'browser-provider: the declared runtime build failed.' >&2
    return 1
  }
  (cd "$root" && "$BAZEL" info --config=ci execution_root) > "$setup/execution-root.path" 2> "$setup/execution-root.log" || return 1
  FROZEN_BROWSER_EXEC_ROOT=$(< "$setup/execution-root.path")
  [[ $FROZEN_BROWSER_EXEC_ROOT == /* && $FROZEN_BROWSER_EXEC_ROOT != *$'\n'* && -d $FROZEN_BROWSER_EXEC_ROOT ]] || return 1
  postgres=$(frozen_browser_file postgres //bazel/postgres:bin_postgres) || return 1
  client=$(frozen_browser_file psql @postgresql//:psql) || return 1
  node=$(frozen_browser_file node //bazel/tools:node) || return 1
  chromium=$(frozen_browser_file chromium @playwright_chromium_linux_amd64//:fonts.conf) || return 1
  firefox=$(frozen_browser_file firefox @playwright_firefox_linux_amd64//:fonts.conf) || return 1
  webkit=$(frozen_browser_file webkit @playwright_webkit_linux_amd64//:fonts.conf) || return 1
  local binary
  for binary in "$postgres" "${postgres%/*}/initdb" "${postgres%/*}/pg_ctl" "$client" "$node"; do
    [[ -x $binary ]] || { echo "browser-provider: $binary is not executable." >&2; return 1; }
  done
  export PGBIN=${postgres%/*} DISPATCH_E2E_PG_BIN=${postgres%/*}
  export PLAYWRIGHT_CHROMIUM_DIR=${chromium%/*} PLAYWRIGHT_FIREFOX_DIR=${firefox%/*} PLAYWRIGHT_WEBKIT_DIR=${webkit%/*}
  export PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS=1
  export PATH="${node%/*}:${client%/*}:$PGBIN:$PATH" LC_ALL=C.UTF-8 LANG=C.UTF-8
  export TEST_TMPDIR=$setup/test
  mkdir -p "$TEST_TMPDIR" || return 1
  unset PLAYWRIGHT_BROWSERS_PATH PGHOST PGHOSTADDR PGPORT PGUSER PGDATABASE PGPASSWORD PGSERVICE PGSERVICEFILE
  sha256sum "$postgres" "$client" "$node" "$chromium" "$firefox" "$webkit" > "$setup/runtime-sha256.txt" || return 1
  (cd "$root" && "$BAZEL" shutdown) > "$setup/shutdown.log" 2>&1 || return 1
}

frozen_browser_run() (
  local scratch
  scratch=$(mktemp -d "$FROZEN_BROWSER_SETUP/pw.XXXXXXXX") || exit 1
  export TMPDIR=$scratch TEST_TMPDIR=$scratch/test RUNNER_TEMP=$scratch/test
  mkdir -p "$TEST_TMPDIR" || exit 1
  bash "$FROZEN_BROWSER_ROOT/packages/dispatch/e2e/run-browser-shard.sh" "$@"
)
