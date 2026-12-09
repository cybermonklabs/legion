#!/usr/bin/env bash
# tests/models/models.sh <models command arguments>
#
# The models command (//tools/models/cmd/models) as a Bazel test of //tests/models, run from the
# checkout's root as a step of ci.yaml's formal-models job ran it (each target is a step_test,
# bazel/sh/checkout.sh): `validate`, the fixture's simulation as in a pod, and each model's leg at
# the depth ci, `run <model> --depth ci --enforce-limit`, whose report and summary its target writes
# among the test's undeclared outputs (checkout.sh expands ${TEST_UNDECLARED_OUTPUTS_DIR}).
#
# Each tool and input the command reads comes from the target's runfiles, named in its env by
# runfiles path, so the command downloads nothing but the Go modules a cold module cache lacks:
#   MODELS_COMMAND               the models command.
#   MODELS_QUINT_ROOT and MODELS_QUINT_EVALUATOR_ROOT, and with them MODELS_JRE_ROOT and
#   MODELS_APALACHE_ROOT for a run with MODELS_JAVA=1
#                                the dist/.root of each ci_tool repository
#                                (bazel/tools/repositories.bzl), `<row> <version> <digest>`. The
#                                command's MODELS_TOOLS_DIR is a directory under TEST_TMPDIR in the
#                                layout .github/actions/install-model-tools/install.sh installs:
#                                each row's directory holds links to its repository's files and the
#                                marker .ci-tools-<row> with the row's digest, so the installer,
#                                which the command runs for every Quint model, finds each row
#                                installed and fetches none.
#   MODELS_CONFTEST_ARCHIVE and MODELS_CONFTEST_ROOT
#                                the original Conftest release archive and its ci_tool dist/.root.
#                                The wrapper copies the archive bytes to the private
#                                MODELS_TOOLS_DIR/.prerequisites/<row>-<digest>.tar.gz cache before
#                                starting the CLI. Metadata names the cache entry; the unchanged
#                                preparer verifies its checksum and extracts Conftest on every run.
#   MODELS_FUZZ_CORPUS           the .root of a go_fuzz_corpus repository (bazel/go/fuzz_corpus.bzl),
#                                `<import path> <target> <count of inputs>`. The command's GOCACHE
#                                is a cache of the test's own under TEST_TMPDIR whose
#                                fuzz/<import path>/<target> holds a copy of the repository's
#                                inputs, none where no corpus was restored: Go reads a target's
#                                corpus there alone, and writes each new input into it, so the copy
#                                is writable and the declared files stay as they are. The command's
#                                line `Go fuzz corpus: <path> (N entries, B bytes)` says what the
#                                run read, 0 entries on a restore miss.
# The Go SDK, util-linux's flock (which the installer requires for every Quint run, a run that
# finds each row installed among them) and Lean's lake are the target's tools
# (bazel/tools/defs.bzl), first on PATH.
set -euo pipefail

[ "$#" -gt 0 ] || { echo "usage: tests/models/models.sh <models command arguments>" >&2; exit 2; }
runfiles=${TEST_SRCDIR:?tests/models/models.sh runs as a Bazel test, which sets TEST_SRCDIR}

# resolve <runfiles path>: the file's path in the test's runfiles.
resolve() {
  [ -e "$runfiles/$1" ] || { echo "models.sh: the target's runfiles hold no $1" >&2; exit 2; }
  printf '%s/%s' "$runfiles" "$1"
}

# place <root> <directory> <link>...: one row of the tools directory. <root> is the runfiles path
# of the repository's dist/.root; <directory>, under the tools directory, gets the row's marker,
# and each <link>, `<name>=<path in dist>`, or `*` for each top-level entry of dist, a link to that
# file or directory of the repository. `{version}` in a directory or a path stands for the row's
# version, as install.sh names each row's directory.
place() {
  local root dist row version digest directory link path
  root=$(resolve "$1")
  dist=$(dirname "$root")
  read -r row version digest < "$root"
  directory=$tools/${2//\{version\}/$version}
  shift 2
  mkdir -p "$directory"
  for link in "$@"; do
    if [ "$link" = '*' ]; then
      for path in "$dist"/*; do ln -s "$path" "$directory/${path##*/}"; done
      continue
    fi
    path=${link#*=}
    ln -s "$dist/${path//\{version\}/$version}" "$directory/${link%%=*}"
  done
  printf '%s\n' "$digest" > "$directory/.ci-tools-$row"
}

if [ -n "${MODELS_QUINT_ROOT:-}" ]; then
  tools=$TEST_TMPDIR/model-tools
  # modeltools.ToolsDir takes a directory its user owns that neither group nor others can write.
  mkdir -m 0700 "$tools"
  archive=$(resolve "${MODELS_CONFTEST_ARCHIVE:?a Quint run names its Conftest archive}")
  root=$(resolve "${MODELS_CONFTEST_ROOT:?a Quint run names its Conftest row metadata}")
  read -r row version digest extra < "$root"
  if [[ ( $row != conftest && $row != conftest-aarch64 ) ||
        -z $version || ! $digest =~ ^[0-9a-f]{64}$ || -n $extra ]]; then
    echo "models.sh: the Conftest archive has invalid row metadata" >&2
    exit 2
  fi
  # Runfiles may be links; the preparer's cache must hold a regular, nonsymlink archive.
  # The fresh private directory makes a missing input or failed copy fatal before the CLI.
  mkdir -m 0700 "$tools/.prerequisites"
  cached_archive=$tools/.prerequisites/$row-$digest.tar.gz
  cp -L -- "$archive" "$cached_archive"
  if [[ ! -f $cached_archive || -L $cached_archive ]]; then
    echo "models.sh: the staged Conftest archive must be a regular file, not a symlink" >&2
    exit 2
  fi
  place "$MODELS_QUINT_ROOT" 'quint-{version}' quint=quint
  place "${MODELS_QUINT_EVALUATOR_ROOT:?a Quint run names its evaluator too}" \
    'quint-home/rust-evaluator-v{version}' 'quint_evaluator=rust-evaluator-v{version}/quint_evaluator'
  if [ "${MODELS_JAVA:-}" = 1 ]; then
    place "${MODELS_JRE_ROOT:?a run with MODELS_JAVA=1 names the Java runtime}" 'jre-{version}' '*'
    place "${MODELS_APALACHE_ROOT:?a run with MODELS_JAVA=1 names Apalache}" \
      'quint-home/apalache-dist-{version}' 'apalache=apalache-dist-{version}/apalache'
  fi
  export MODELS_TOOLS_DIR=$tools
fi

if [ -n "${MODELS_FUZZ_CORPUS:-}" ]; then
  corpus=$(resolve "$MODELS_FUZZ_CORPUS")
  read -r importpath target count < "$corpus"
  export GOCACHE=$TEST_TMPDIR/gocache
  mkdir -p "$GOCACHE/fuzz/$importpath/$target"
  if [ "$count" -gt 0 ]; then
    cp -L "$(dirname "$corpus")"/corpus/* "$GOCACHE/fuzz/$importpath/$target/"
  fi
  chmod -R u+w "$GOCACHE"
fi

command=$(resolve "${MODELS_COMMAND:?the target names the models command in MODELS_COMMAND}")
exec "$command" "$@"
