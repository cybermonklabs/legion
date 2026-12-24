#!/usr/bin/env bash
set -euo pipefail

probe=${TEST_SRCDIR:?}/${STOCK_TAR_OPENAT2_PROBE:?}
check=$TEST_SRCDIR/_main/packages/daemon/docker/tar/tar-check.sh

control() (
  local distro=$1 image=$2 id
  id=$(docker create --pull=never --network none --cpus 1 --memory 128m \
    --user 1000:1000 -e OPENAT2_ENOSYS=/tmp/openat2-enosys "$image" sh -eu -c '
    distro=$1
    check() {
      path=$1 expected_status=$2 expected_cases=$3
      shift 3
      status=0
      result=$("$@" sh /tmp/tar-check.sh /usr/bin/tar "$path" stock 2>&1) || status=$?
      printf "%s\n" "$result"
      cases=$(printf "%s\n" "$result" | sed -n "s/^tar-check: stock //p")
      if [ "$status" -ne "$expected_status" ] || [ "$cases" != "$expected_cases" ]; then
        printf "%s stock tar changed on the %s path (exit %s); check whether it can replace the worker build\n" "$distro" "$path" "$status" >&2
        exit 1
      fi
    }
    ok="create pass
extract pass
create-gzip pass
extract-gzip pass
create-nested pass
list-nested pass
tree-plain pass
tree-gzip pass"
    if [ "$1" = debian ]; then
      escapes="$ok
jail-rel escaped
jail-abs escaped
FAIL"
      check kernel 1 "$escapes" env
      check enosys 1 "$escapes" "$OPENAT2_ENOSYS" run
    else
      check kernel 0 "$ok
jail-rel pass
jail-abs pass
PASS" env
      check enosys 1 "create pass
extract fail
create-gzip pass
extract-gzip fail
create-nested fail
list-nested fail
tree-plain fail
tree-gzip fail
jail-rel fail
jail-abs fail
FAIL" "$OPENAT2_ENOSYS" run
    fi
  ' sh "$distro")
  trap 'docker rm -fv "$id" >/dev/null' EXIT
  docker cp -L "$probe" "$id:/tmp/openat2-enosys"
  docker cp -L "$check" "$id:/tmp/tar-check.sh"
  docker start -a "$id"
)

control debian "${STOCK_TAR_DEBIAN_IMAGE:?}"
control ubuntu "${STOCK_TAR_UBUNTU_IMAGE:?}"
