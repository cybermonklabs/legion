#!/usr/bin/env bash
# ref8.sh N BASE: the pages of the broker's reference at BASE, printed by a scratch test, into login-log/pages-N
cd /legion/scratch/tmp/impl || exit 2
bash login-log/go8.sh $1 $2 ref17 msg-wip.txt files-ref.txt //docs/site:broker_refusals_test
mkdir -p login-log/pages-$1 && sed -n '/^PAGES-BEGIN/,/^PAGES-END/p' login-log/run-$1.log | grep -v "^PAGES" | base64 -d | tar -xzf - -C login-log/pages-$1 && ls -R login-log/pages-$1 | head
