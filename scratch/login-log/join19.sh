#!/usr/bin/env bash
# join19.sh: refs/keep/log5 (main and part 3) with part 4 (login-log-18) as login-log-19, and the files of part 8 step 3 from it into login-log/m9
cd /legion/scratch/tmp/impl || exit 2
until git -C w-lossj rev-parse -q --verify refs/keep/login-log-18 >/dev/null; do sleep 3; done
a=$(git -C w-lossj rev-parse refs/keep/log5) b=$(git -C w-lossj rev-parse refs/keep/login-log-18)
t=$(git -C w-lossj merge-tree --write-tree --name-only --no-messages $a $b | sed -n 1p)
x=$(mktemp -u "$TMPDIR/ix.XXXX"); GIT_INDEX_FILE=$x git -C w-lossj read-tree $t
GIT_INDEX_FILE=$x git -C w-lossj update-index --cacheinfo 100644,$(git -C w-lossj hash-object -w --path=packages/envoy/ARCHITECTURE.md $PWD/login-log/arch.joined),packages/envoy/ARCHITECTURE.md
t=$(GIT_INDEX_FILE=$x git -C w-lossj write-tree --missing-ok); rm -f "$x"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$(printf 'wip: part 4 joined with main (INFRA-9351)\n\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n' | git -C w-lossj commit-tree "$t" -p $a -p $b)
git -C w-lossj update-ref refs/keep/login-log-19 $c; echo "joined 19 $c"
git -C w-lossj archive -o $PWD/login-log/m9.tar $c docs/site/src/content/docs/broker/operate.md packages/envoy/ARCHITECTURE.md packages/envoy/README.md packages/envoy/infra/docs/nats-hub.md packages/envoy/cmd/envoy-admin packages/envoy/deploy/session-move.md packages/envoy/deploy/session-mail.md &&
rm -rf login-log/m9 && mkdir login-log/m9 && tar -xf login-log/m9.tar -C login-log/m9 && rm login-log/m9.tar && find login-log/m9 -type f | wc -l
