# shellcheck shell=bash
# The hold of a --real-hosts run's omp to the build .omp-pin names, where that omp is a mise install
# of the pinned tool: omp --version prints the release alone, so the build is read from the
# install's directory. Sourced by nats-callout-sessions.sh and envoy-edge-agent-token.sh;
# lib/nats-callout-omp-pin.test.ts holds it.

# omp_install_refusal PIN OMP: why OMP, an omp binary's resolved path, is not the build PIN names,
# where OMP is a mise install of PIN's tool; nothing otherwise, a binary from anywhere else
# included. mise installs `<backend>:<owner>/<repo>@<build>` in a directory named for the tool with
# its `:` and `/` turned into `-` (github:cybermonklabs/oh-my-pi in github-cybermonklabs-oh-my-pi),
# one directory per build, so the directory is read from the tool .omp-pin names, never written
# here: a fork that moves owner moves it with the pin.
omp_install_refusal() {
  local tool=${1%@*} build=${1##*@} directory installed
  directory=${tool//[:\/]/-}
  case $2 in
    */"$directory"/*/bin/omp)
      installed=${2%/bin/omp}
      installed=${installed##*/}
      [ "$installed" = "$build" ] ||
        printf '%s is the mise install of %s at %s; .omp-pin names %s\n' "$2" "$tool" "$installed" "$build"
      ;;
  esac
}
