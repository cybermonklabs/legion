package store

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const requestKeyWireVersion = 20261212234329

func TestRequestKeyWireMigrationPreservesLegacyAndNormalizesEnvelopes(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, requestKeyWireVersion-1)
	ctx := t.Context()
	const audience = `{"known":true,"items":[],"event_ids":[]}`
	const array = `["\u003c\u003e\u0026","séance 雪",{"n":9007199254740993,"value":[1,2]}]`
	legacyHeaders := http.Header{"Vary": {"X-Legacy"}, "Location": {"/legacy"}}
	for _, row := range []struct {
		key, marker, body string
		status            int
	}{
		{"legacy204", "", "", 204},
		{"legacyArray", "", "[ 1,  2 ]\n\n", 200},
		{"envelope204", "No Content", `{"value":null,"write_recipients":` + audience + "}\n", 200},
		{"envelopeArray", "OK", `{"value":` + array + `,"write_recipients":` + audience + "}\n", 200},
	} {
		headers := legacyHeaders.Clone()
		if row.marker != "" {
			headers.Set("Dispatch-Canonical-Write-Value", row.marker)
			headers.Set("Content-Type", "application/json")
			headers.Set("Preference-Applied", `return=representation; include="dispatch-recipients"`)
			headers["Vary"] = []string{"X-Handler, Prefer", "prefer"}
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into request_keys (login, idempotency_key, request_digest, method, path, status, headers, response, leased_at, committed_at)
			values ('alice', $1, 'digest', 'POST', '/write', $2, $3, $4, null, now())
		`, row.key, row.status, headers, []byte(row.body)); err != nil {
			t.Fatal(err)
		}
	}
	var legacyBefore string
	if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(k) order by idempotency_key)::text from request_keys k where idempotency_key like 'legacy%'`).Scan(&legacyBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateSet(ctx, migrationsThrough(t, requestKeyWireVersion)); err != nil {
		t.Fatal(err)
	}
	var legacyAfter string
	if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(k) order by idempotency_key)::text from request_keys k where idempotency_key like 'legacy%'`).Scan(&legacyAfter); err != nil {
		t.Fatal(err)
	}
	if legacyBefore != legacyAfter {
		t.Fatalf("legacy rows changed: %s -> %s", legacyBefore, legacyAfter)
	}
	check := func(key string, wantStatus int, want []byte) {
		t.Helper()
		var status, attempt int
		var headers http.Header
		var body []byte
		var unchanged bool
		if err := database.Pool.QueryRow(ctx, `
			select status, headers, response, attempt, request_digest = 'digest' and committed_at is not null and leased_at is null
			from request_keys where login = 'alice' and idempotency_key = $1
		`, key).Scan(&status, &headers, &body, &attempt, &unchanged); err != nil {
			t.Fatal(err)
		}
		if status != wantStatus || !bytes.Equal(body, want) || (body == nil) != (want == nil) || attempt != 1 || !unchanged {
			t.Fatalf("%s: status=%d body=%q attempt=%d identity/commit=%t; want %d %q", key, status, body, attempt, unchanged, wantStatus, want)
		}
		if headers.Get("Dispatch-Canonical-Write-Value") != "" || headers.Get("Preference-Applied") != "" {
			t.Fatalf("%s exposes representation metadata: %v", key, headers)
		}
		var stored map[string]any
		values := headers["successor value write recipients"]
		if want != nil && (len(values) != 1 || json.Unmarshal([]byte(values[0]), &stored) != nil || stored["known"] != true) {
			t.Fatalf("%s lost its audience: %v", key, headers)
		}
		vary := map[string]int{}
		for _, line := range headers.Values("Vary") {
			for _, member := range strings.Split(line, ",") {
				vary[strings.ToLower(strings.TrimSpace(member))]++
			}
		}
		for _, member := range []string{"accept-encoding", "dispatch-trees", "x-handler", "prefer"} {
			if vary[member] != 1 {
				t.Errorf("%s: Vary %s occurs %d times: %v", key, member, vary[member], headers)
			}
		}
		if wantStatus == http.StatusNoContent && headers.Get("Content-Type") != "" {
			t.Errorf("%s: 204 retains JSON content type", key)
		}
	}
	check("envelope204", 204, []byte{})
	check("envelopeArray", 200, []byte(array+"\n"))
	for _, row := range []struct {
		key, marker string
		status      int
		body, want  []byte
	}{
		{"late204", "No Content", 204, []byte(`{"value":null,"write_recipients":` + audience + "}\n"), []byte{}},
		{"lateArray", "OK", 200, []byte(`{"value":` + array + `,"write_recipients":` + audience + "}\n"), []byte(array + "\n")},
		{"notKept", "No Content", 204, nil, nil},
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into request_keys (login, idempotency_key, request_digest, method, path)
			values ('alice', $1, 'digest', 'POST', '/write')
		`, row.key); err != nil {
			t.Fatal(err)
		}
		headers := http.Header{
			"Dispatch-Canonical-Write-Value": {row.marker},
			"Content-Type":                   {"application/json"}, "Vary": {"X-Handler, Prefer", "prefer"},
		}
		if _, err := database.Pool.Exec(ctx, `
			update request_keys set status = 200, headers = $2, response = $3, leased_at = null, committed_at = now()
			where login = 'alice' and idempotency_key = $1
		`, row.key, headers, row.body); err != nil {
			t.Fatal(err)
		}
		check(row.key, row.status, row.want)
	}
}

func TestRequestKeyWireMigrationRefusesAnEnvelopeWithoutItsValue(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, requestKeyWireVersion-1)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path, status, headers, response, leased_at, committed_at)
		values ('alice', 'missing-value', 'digest', 'POST', '/write', 200,
		    '{"Dispatch-Canonical-Write-Value":["OK"]}', convert_to('{"write_recipients":{"known":true,"items":[],"event_ids":[]}}', 'UTF8'), null, now())
	`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(k)::text from request_keys k where idempotency_key = 'missing-value'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	err := database.MigrateSet(t.Context(), migrationsThrough(t, requestKeyWireVersion))
	if !isSQLState(err, "22023") || !strings.Contains(err.Error(), "marked answer lacks its value or recipient object") {
		t.Fatalf("migration discarded an unreadable answer instead of refusing it: %v", err)
	}
	var after string
	var recorded bool
	if err := database.Pool.QueryRow(t.Context(), `
		select to_jsonb(k)::text, exists (select 1 from schema_migrations where version = $1)
		from request_keys k where idempotency_key = 'missing-value'
	`, requestKeyWireVersion).Scan(&after, &recorded); err != nil {
		t.Fatal(err)
	}
	if after != before || recorded {
		t.Fatalf("refused migration changed the row or recorded its version: %s -> %s; recorded=%t", before, after, recorded)
	}
}

func TestTheRequestRoleNormalizesOnlyTheRequestKeyAnswerItWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	request, err := OpenRequestPoolForTest(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(request.Close)
	viewer := WithViewer(ctx, model.Viewer{Person: "alice@example.com", Restricted: true, AnyPrivate: true})
	const audience = `{"known":true,"items":[],"event_ids":[]}`
	const value = `{"n":9007199254740993,"text":"\u003cprivate\u003e"}`
	if _, err := database.Pool.Exec(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path, status, headers, response, leased_at, committed_at)
		values ('bob@example.com', 'other', 'digest', 'POST', '/write', 200, '{"X-Other":["kept"]}', convert_to('other answer', 'UTF8'), null, now())
	`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(k)::text from request_keys k where login = 'bob@example.com'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := request.Exec(viewer, `
		insert into request_keys (login, idempotency_key, request_digest, method, path, status, headers, response, leased_at, committed_at)
		values ('alice@example.com', 'own', 'digest', 'POST', '/write', 200,
			'{"Dispatch-Canonical-Write-Value":["OK"]}', $1, null, now())
	`, []byte(`{"value":`+value+`,"write_recipients":`+audience+"}\n")); err != nil {
		t.Fatalf("normalize an answer under the request role: %v", err)
	}
	var body []byte
	var headers http.Header
	if err := request.QueryRow(viewer, `
		select response, headers from request_keys where login = 'alice@example.com' and idempotency_key = 'own'
	`).Scan(&body, &headers); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, []byte(value+"\n")) || headers.Get("Dispatch-Canonical-Write-Value") != "" ||
		len(headers["successor value write recipients"]) != 1 || headers["successor value write recipients"][0] != audience {
		t.Errorf("request-role normalization stored body %q and headers %v, want the original value and its recipient metadata", body, headers)
	}
	if _, err := request.Exec(viewer, `
		insert into request_keys (login, idempotency_key, request_digest, method, path, status, headers, response, leased_at, committed_at)
		values ('alice@example.com', 'invalid', 'digest', 'POST', '/write', 200,
			'{"Dispatch-Canonical-Write-Value":["OK"]}', convert_to('{"write_recipients":{}}', 'UTF8'), null, now())
	`); !isSQLState(err, "22023") {
		t.Fatalf("request-role write of an envelope without its value returned %v, want SQLSTATE 22023", err)
	}
	var after string
	var refused int
	if err := database.Pool.QueryRow(ctx, `
		select (select to_jsonb(k)::text from request_keys k where login = 'bob@example.com'),
			(select count(*) from request_keys where login = 'alice@example.com' and idempotency_key = 'invalid')
	`).Scan(&after, &refused); err != nil {
		t.Fatal(err)
	}
	if after != before || refused != 0 {
		t.Errorf("normalizing one answer changed another row (%s -> %s) or retained %d refused rows", before, after, refused)
	}
}
