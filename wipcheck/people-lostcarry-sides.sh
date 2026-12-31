#!/usr/bin/env bash
# people-lostcarry-sides.sh: the one red test of the full run, on this change, on its base and on main, five times each
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
one() { for race in "" -race; do go -C packages/envoy test -tags testhooks $race -count=5 -v -run "^TestAnAgentBearerInThePage\$/^Project_lost\$" ./internal/dispatch/routes 2>&1 | grep -aE '^ +--- |agent_bearer_page_test.go|^(ok|FAIL|#)|\.go:[0-9]+:[0-9]+: ' | grep -av 'cloned from' | cut -c1-300 | sort | uniq -c; echo "SIDE $1 race=${race:-no} EXIT ${PIPESTATUS[0]}"; done; }
one change
for side in base:1f01c97115fc69a29451173409152db6b101b2da main:1c0903531d13853ddb0367a689266ffc68542d3a; do
  c=${side#*:}; git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$c"; git rm -rq --cached packages/envoy; rm -rf packages/envoy; git checkout -q "$c" -- packages/envoy packages/contracts || echo "no $c"; one "${side%%:*}"
done
