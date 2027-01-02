#!/bin/bash
exec flock $TMPDIR/i9024/build.lock env GOCACHE=$TMPDIR/i9024/gocache GOWORK=off GOMAXPROCS=3 GOMEMLIMIT=2500MiB go test -tags natslive -count=1 "$@"
