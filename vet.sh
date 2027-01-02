#!/bin/bash
cd "$1" || exit 1
export GOMAXPROCS=3
echo "== e2e"; go -C packages/daemon vet -p 3 -tags e2e ./internal/daemon/ 2>&1 | head -20
echo "== plain"; go -C packages/daemon vet -p 3 ./internal/daemon/ 2>&1 | head -20
echo "== done"
