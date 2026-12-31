#!/bin/bash
# pack.sh <n>: makes da-live-<n>.tgz from HubLead's driver and this directory, uploads it and writes pin-<n>.
set -euo pipefail
cd "$(dirname "$0")"
hub=/work/infra-8609/hub-build/live
mkdir -p pack && cp $hub/pack/{bwrap,codex-package.json,codex-package-lock.json} pack/ && cp job.sh measure.mjs live_login.go serve_live_test.go dispatch_live_test.go pack/
{ sed -n '1,/^const over = /p' $hub/live.mjs | sed 's/await connect(SOCKET)/await connect(this.path ?? SOCKET)/'; cat steps.mjs; } > pack/mail.mjs
[ "$(grep -c 'this.path ?? SOCKET' pack/mail.mjs)" = 1 ]
node --check pack/mail.mjs && node --check pack/measure.mjs
tar -czf da-live-$1.tgz -C pack .
gsutil -q cp da-live-$1.tgz gs://theorem-build-io/in/infra-8609-da-live2-$1.tgz
g=$(gsutil stat gs://theorem-build-io/in/infra-8609-da-live2-$1.tgz | awk '/Generation/ {print $2}')
echo "$g@$(sha256sum da-live-$1.tgz | awk '{print $1}')" > pin-$1
