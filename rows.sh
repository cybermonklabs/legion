set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
F=packages/claude-envoy/tests/claude-native-mail.test.ts R=packages/envoy-client/src/host/native-registry.ts
bunx biome check --diagnostic-level=warn --max-diagnostics=none $F > /work/tmp/o 2>&1; echo "CTL biome exit $?"; bunx biome check --write $F >/dev/null 2>&1; git diff -- $F | sed 's/^/CTL   /' | head -40; git checkout -q -- packages
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -5)
row() { (cd packages/claude-envoy; timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "asked for again, and that Envoy then takes off" > /work/tmp/o 2>&1; echo "CTL $1 exit $? $(grep -c '^(pass)' /work/tmp/o) pass $(grep -c '^(fail)' /work/tmp/o) fail"; grep '^(fail)' /work/tmp/o | sort -u | sed 's/^/CTL   /'); }
row head
sed -i 's/      for (const topic of notAtEnvoy(view)) atEnvoy.delete(topic);//' $R; git diff --quiet -- $R && echo "CTL control not made"; row never-asked; git checkout -q -- packages
sed -i 's/      const wanted = topics.filter((topic) => !atEnvoy.has(topic) \&\& isFollow(topic));/      const wanted = [...new Set([...topics, "notifications.team.platform.all"])].filter((topic) => !atEnvoy.has(topic) \&\& isFollow(topic));/' $R; git diff --quiet -- $R && echo "CTL control not made"; row always-asked; git checkout -q -- packages
cd packages/claude-envoy; mkdir -p /work/tmp/load
seq 1 400 | xargs -P 32 -I{} sh -c 'timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "asked for again, and that Envoy then takes off" > /work/tmp/load/{} 2>&1; echo "$?" > /work/tmp/load/{}.s'
echo "CTL load $(cat /work/tmp/load/*.s | grep -cx 0) of 400 green"; cat /work/tmp/load/*[0-9] | grep -aE '^\(fail\)|^error' | sed 's/ \[.*//' | sort | uniq -c | sort -rn | head -12 | sed 's/^/CTL load /'
