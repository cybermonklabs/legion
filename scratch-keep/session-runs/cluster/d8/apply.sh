#!/bin/sh
# apply.sh TREE: puts these files into a checkout of the core's commit. The tests of the two packages go, since they would be
# compiled with the play.
here=$(cd "$(dirname "$0")" && pwd) && cd "$1/packages/envoy" || exit 1
rm -rf nativeclient/*_test.go internal/sessionmailruns internal/runclock && cp -R "$here/files/." "$1/" && echo "laid $(find "$here/files" -type f | wc -l) files"
