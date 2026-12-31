#!/usr/bin/env bash
# people-lost-freeze.sh BASE: the walks on BASE's own code, which knows the answer's new member only as a field that nothing reads; prints what a token without a project is allowed there
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
base=$1; T=packages/envoy/internal/dispatch/api/tests/access; keep=$(mktemp -d); cp $T/lost_project_test.go $T/lost_project_handlers_test.go "$keep"/
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q origin "$base" || exit 2
git -c advice.detachedHead=false checkout -q -f "$base" -- packages || exit 2
git diff --name-only --diff-filter=A "$base" HEAD -- packages | xargs -r rm -f
cp "$keep"/*.go $T/
perl -0pi -e 's/(\tProjects \[\]string `json:"projects,omitempty"`\n)/$1\tOmittedProjects []string `json:"omitted_projects,omitempty"`\n/' packages/envoy/internal/cipher/oauthwire/oauthwire.go
echo "=== against $base:"; git diff --stat "$base" -- packages | tail -4
cat > $T/zz_freeze_test.go <<'GO'
//go:build testhooks

package access_test

import (
	"encoding/json"
	"os"
	"testing"
)

func TestZZFreeze(t *testing.T) {
	walk := newGateWalk(t)
	for caller, answer := range withoutAProject(walk.rig.Caller.Jkt) {
		walk.rig.Broker.Says(caller, answer)
	}
	encoded, err := json.MarshalIndent(walk.allowed(t), "", "\t")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("FREEZE_OUT"), append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
GO
export FREEZE_OUT=$keep/allowed.json; cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
go test -tags testhooks -count=1 -timeout 25m -v -run 'TestZZFreeze' ./internal/dispatch/api/tests/access 2>&1 | tail -20 | cut -c1-600; echo "=== freeze rc=${PIPESTATUS[0]}"
sha256sum "$FREEZE_OUT"; gzip -9c "$FREEZE_OUT" | base64 -w 200 | sed 's/^/FROZEN /'
go test -tags testhooks -count=1 -timeout 30m -v -run 'ALostProject|AfterALoss|LostItsProjectAsBefore' ./internal/dispatch/api/tests/access 2>&1 | grep -E '^\s*(---|ok|FAIL|panic|#)|_test\.go:[0-9]+:' | cut -c1-420 | head -600; echo "=== red rc=${PIPESTATUS[0]}"
