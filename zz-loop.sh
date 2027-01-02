/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1 | cut -c1-80
(cd packages/pi-legion; bun test --timeout=120000 scripts/skill-scenarios > /tmp/t 2>&1; echo "skill-scenarios exit $?"; grep -aE '^\(fail\)|^ *[0-9]+ (pass|fail)|^error' /tmp/t | cut -c1-400 | sort | uniq -c | head -40)
echo ENDCGS
