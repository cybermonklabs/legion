#!/usr/bin/env bash
set -euo pipefail
head=44ea7cb001b3b049ccb75626481ae47afd528025
tree=dc8c1da457a15a83a31907565038056ee45e4683
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" "refs/jj/keep/$head"
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == "$head" && $(git rev-parse HEAD^{tree}) == "$tree" ]]
printf 'SOURCE head=%s tree=%s\n' "$head" "$tree"
git diff --exit-code
out=/work/mute-bulk-restore
mkdir -p "$out"
file="$PWD/packages/envoy/internal/dispatch/api/inbox_mute_test.go"
cp "$file" "$out/fixture.go"
cat >> "$out/fixture.go" <<'EOF'

func TestBulkMarksRestoreMutedReplyAndAgent(t *testing.T) {
	for _, tc := range []struct {
		name string
		control bool
	}{
		{name: "control", control: true},
		{name: "clean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed := seedInboxMute(t)
			handler, database := seed.handler, seed.database
			rows := []string{"reply:" + seed.first, "agent:" + seed.agent}
			requireMuteCount(t, handler, "alice", dismissBody(t, database, "alice", rows), 2)
			marks := []struct{ kind, id string }{{"thread", seed.first}, {"message", seed.agent}}
			read := func(kind, id string) markV2 {
				response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/"+kind+"/"+id, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("read %s mark: %d %s", kind, response.Code, response.Body)
				}
				return decodeBody[markV2](t, response)
			}
			for _, target := range marks {
				if mark := read(target.kind, target.id); !mark.Muted || mark.DismissedAt == nil {
					t.Fatalf("fixture did not create a muted %s mark: %+v", target.kind, mark)
				}
			}
			if tc.control {
				if _, err := database.Pool.Exec(t.Context(), "drop trigger user_threads_keep_mute on user_threads"); err != nil {
					t.Fatalf("fixture could not remove the restore trigger: %v", err)
				}
			}
			answer := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
				{"kind": "thread", "id": seed.first, "dismissed": false},
				{"kind": "message", "id": seed.agent, "dismissed": false},
			}}, "alice")
			if answer.Code != http.StatusOK || decodeBody[markUpdatesV2](t, answer).Updated != len(marks) {
				t.Fatalf("bulk restore: %d %s, want two updates", answer.Code, answer.Body)
			}
			createThreadComment(t, handler, seed.firstIssue, map[string]any{"body": "Another person's Reply.", "reply_to": seed.first}, "bob")
			if response := replyTo(t, handler, seed.agent, "Another person's Agent reply."); response.Code != http.StatusCreated {
				t.Fatalf("agent reply: %d %s", response.Code, response.Body)
			}
			unread := unreadThreads(t, handler, "alice")
			if !slices.Contains(unread, seed.first) {
				t.Fatal("next Reply stayed out of unread after bulk restore")
			}
			if !slices.Contains(unread, seed.agent) {
				t.Fatal("next Agent reply stayed out of unread after bulk restore")
			}
			for _, target := range marks {
				if mark := read(target.kind, target.id); mark.Muted || mark.DismissedAt != nil {
					t.Fatalf("the %s mark stayed muted or dismissed after bulk restore: %+v", target.kind, mark)
				}
			}
		})
	}
}
EOF
printf '{"Replace":{"%s":"%s"}}\n' "$file" "$out/fixture.go" > "$out/overlay.json"
run() {
  DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -overlay="$out/overlay.json" -count=1 -timeout=10m -v -run "^TestBulkMarksRestoreMutedReplyAndAgent$/^$1$" ./internal/dispatch/api
}
rc=0
run control 2>&1 | tee "$out/control.log" || rc=$?
[[ $rc == 1 ]]
grep -Fq -- '--- FAIL: TestBulkMarksRestoreMutedReplyAndAgent/control' "$out/control.log"
grep -Fq 'next Reply stayed out of unread after bulk restore' "$out/control.log"
printf 'BULK_RESTORE_CONTROL failed on the next Reply unread assertion\n'
run clean 2>&1 | tee "$out/clean.log"
grep -Fq -- '--- PASS: TestBulkMarksRestoreMutedReplyAndAgent/clean' "$out/clean.log"
git diff --exit-code
printf 'BULK_RESTORE head=%s route="PATCH /api/v2/me/marks" reply_and_agent=2 status=0\n' "$head"
