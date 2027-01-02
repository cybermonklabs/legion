#!/bin/bash
cd /legion/workspaces/cybermonklabs/legion/infra-10508/packages/dispatch
for p in web/tsconfig.app.json web/tsconfig.test.json e2e/tsconfig.json; do echo "== $p"; GOMEMLIMIT=1800MiB GOGC=40 bun x --no-install tsgo -b $p --singleThreaded --builders 1; echo "exit $?"; done
