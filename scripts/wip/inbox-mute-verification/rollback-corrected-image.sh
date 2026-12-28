#!/usr/bin/env bash
set -euo pipefail
head=d7b7afed0da74a83c3773b06f20e895e04eef3cb
release=9e1d917052ae092ffe0f02497e186b88c1ea3d9e
image=ghcr.io/cybermonklabs/legion/envoy@sha256:88e48a78b79d8758544d63daa531848adc339b0dbd6d4e6b8ac4383728906cc1
platform_digest=sha256:019ee02c02a7252941e06a555085689b5442b9be0c89732a692411b3a77d7388
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" "refs/jj/keep/$head"
git checkout --detach "$head"
[[ $(git rev-parse HEAD^{tree}) == c468906df74f7da9e25a0fc7f23549177232b20a ]]
out=/work/mute-rollback-image
root=$(mktemp -d "${TMPDIR:?}/mute-rollback.XXXXXXXX")
mkdir -p "$out" "$root/rootfs" "$root/registry"
install -m 0755 "$RT_INPUTS/crane" "$root/crane"
crane=(env DOCKER_CONFIG="$root/registry" "$root/crane")
[[ $("${crane[@]}" digest --platform linux/amd64 "$image") == "$platform_digest" ]]
"${crane[@]}" config --platform linux/amd64 "$image" | jq -c '{architecture,os,revision:.config.Labels["org.opencontainers.image.revision"]}' | tee "$out/image.json"
jq -e --arg release "$release" '.architecture == "amd64" and .os == "linux" and .revision == $release' "$out/image.json"
"${crane[@]}" export --platform linux/amd64 "$image" - | tar -x -C "$root/rootfs" --wildcards --no-anchored 'envoy-dispatch' 'dispatch-web/*'
binary="$root/rootfs/usr/local/bin/envoy-dispatch"
web="$root/rootfs/srv/dispatch-web"
[[ -x "$binary" && -s "$web/index.html" ]]
sha256sum "$binary" "$web/index.html" | tee "$out/consumed.sha256"
printf 'ROLLBACK_SOURCE candidate=%s image=%s platform=%s\n' "$head" "$image" "$platform_digest"
file="$PWD/packages/envoy/cmd/dispatch/shutdown_test.go"
cp "$file" "$out/fixture.go"
cat >> "$out/fixture.go" <<'EOF'

func TestReleasedImageColdStartsAfterInboxMuteMigration(t *testing.T) {
	database := storetest.Open(t)
	dsn := database.Pool.Config().ConnString()
	env := map[string]string{"DISPATCH_INBOX_MUTE_ENABLED": "off", "DISPATCH_MIGRATE_STEP": "off"}
	current := startDispatchProcessWith(t, dsn, dispatchOptions{Env: env})
	current.waitHealthy(t)
	key, _ := current.createIssue(t)
	commentPath := "/api/v1/issues/" + key + "/comments"
	post := func(process *dispatchProcess, person, text, after string) string {
		t.Helper()
		body := map[string]string{"body": text}
		if after != "" {
			body["reply_to"] = after
		}
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		answer := process.send(t, http.MethodPost, commentPath, string(wire), asUser(person))
		var comment struct{ ID string `json:"id"` }
		if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &comment) != nil || comment.ID == "" {
			t.Fatalf("fixture comment: %s", answer)
		}
		return comment.ID
	}
	id := post(current, dispatchTestLogin, "A thread whose mute was already persisted.", "")
	post(current, "bob", "A reply before the rollback.", id)
	changed, err := database.Pool.Exec(t.Context(), `
		update user_threads set dismissed_at = now(), read_through = now(), muted = true
		where login = $1 and thread_id = $2`, dispatchTestLogin, id)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("seed precisely one existing mute: %v, %v", changed, err)
	}
	assertColumns := func() {
		t.Helper()
		var flags int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from information_schema.columns where table_schema = 'public'
			and table_name in ('user_threads', 'user_agent_thread_dismissed') and column_name = 'muted'`).Scan(&flags); err != nil || flags != 2 {
			t.Fatalf("expected the upgraded Mute schema; columns=%d error=%v", flags, err)
		}
	}
	assertColumns()
	donePath := "/api/v2/me/inbox/dismissed?kind=reply"
	oldDone := "/api/v1/me/replies?kind=reply&state=dismissed"
	read := func(process *dispatchProcess, path string) *bool {
		t.Helper()
		var page struct {
			Rows []struct {
				ID string `json:"thread_id"`
				Muted *bool `json:"muted"`
			} `json:"rows"`
		}
		wire := process.call(t, http.MethodGet, path, "", http.StatusOK)
		if err := json.Unmarshal(wire, &page); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, row := range page.Rows {
			if row.ID == id {
				return row.Muted
			}
		}
		t.Fatalf("%s did not show the seeded thread", path)
		return nil
	}
	if visible := read(current, donePath); visible == nil || !*visible {
		t.Fatal("positive control: the merged server's Done did not label the existing mute")
	}
	current.Terminate(t)
	current.WaitExit(t, "before switching to the cold rollback image")
	old := startDispatchProcessWith(t, dsn, dispatchOptions{
		Binary: os.Getenv("MUTE_RELEASE_BIN"), WebDist: os.Getenv("MUTE_RELEASE_WEB"), Env: env,
		Without: []string{"DISPATCH_TEST_HOOKS", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET"},
	})
	old.waitHealthy(t)
	var health struct{ Commit string `json:"commit"`; Schema int64 `json:"schema_version"` }
	if err := json.Unmarshal(old.call(t, http.MethodGet, "/healthz", "", http.StatusOK), &health); err != nil || health.Commit != "9e1d917052ae092ffe0f02497e186b88c1ea3d9e" {
		t.Fatalf("health from the promoted image: %+v %v", health, err)
	}
	assertColumns()
	t.Logf("ROLLBACK_COLD_HEALTH commit=%s schema=%d", health.Commit, health.Schema)
	status := old.send(t, http.MethodGet, donePath, "", asUser(dispatchTestLogin)).status
	if status != http.StatusNotFound || read(old, oldDone) != nil {
		t.Fatalf("release capability changed: Done status=%d, expect 404 and a legacy row without mute status", status)
	}
	old.call(t, http.MethodPost, "/api/v1/me/inbox/dismiss", fmt.Sprintf(`{"threads":["reply:%s"],"restore":true}`, id), http.StatusOK)
	var muted, dismissed bool
	if err := database.Pool.QueryRow(t.Context(), `select muted, dismissed_at is not null from user_threads where login = $1 and thread_id = $2`, dispatchTestLogin, id).Scan(&muted, &dismissed); err != nil || muted || dismissed {
		t.Fatalf("legacy Restore did not clear both marks: muted=%t dismissed=%t err=%v", muted, dismissed, err)
	}
	post(old, "bob", "A reply after the legacy restore.", id)
	read(old, "/api/v1/me/replies?kind=reply&state=unread")
	assertColumns()
	t.Log("ROLLBACK_MUTE_COMPATIBILITY=FAIL done route missing and existing mute unlabeled; cold startup and legacy Restore PASS")
}
EOF
printf '{"Replace":{"%s":"%s"}}\n' "$file" "$out/fixture.go" > "$out/overlay.json"
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" MUTE_RELEASE_BIN="$binary" MUTE_RELEASE_WEB="$web" go -C packages/envoy test -overlay="$out/overlay.json" -count=1 -timeout=12m -v -run '^TestReleasedImageColdStartsAfterInboxMuteMigration$' ./cmd/dispatch | tee "$out/runtime.log"
grep -Fq -- '--- PASS: TestReleasedImageColdStartsAfterInboxMuteMigration' "$out/runtime.log"
grep -Fq 'ROLLBACK_MUTE_COMPATIBILITY=FAIL' "$out/runtime.log"
git diff --exit-code
