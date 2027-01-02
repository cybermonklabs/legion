//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// dieBeforeSettling makes each statement that stores an answer after the commit of its write store nothing, as where the
// server ended right after that commit.
func (call keyedCall) dieBeforeSettling(t *testing.T) {
	t.Helper()
	if _, err := call.tour.Database.Pool.Exec(t.Context(), `
		create or replace function tester_server_died() returns trigger language plpgsql as $$
		begin
			if old.committed_at is not null and old.status is null and new.status is not null
			   and current_query() not like '%with wrote as%' then
				return null;
			end if;
			return new;
		end $$`); err != nil {
		t.Fatalf("make the function of the death: %v", err)
	}
	if _, err := call.tour.Database.Pool.Exec(t.Context(), `
		create or replace trigger aa_tester_server_died before update on request_keys
		for each row execute function tester_server_died()`); err != nil {
		t.Fatalf("make the trigger of the death: %v", err)
	}
}

func deathHeaders(header http.Header) map[string]string {
	kept := map[string]string{}
	for name, values := range header {
		switch name {
		case "Date", "Content-Length", "Idempotency-Replayed", "X-Request-Id", "Traceparent", "Server-Timing":
			continue
		}
		kept[name] = strings.Join(values, "|")
	}
	return kept
}

func deathDiff(path string, one, other any, into *[]string) {
	if reflect.DeepEqual(one, other) {
		return
	}
	a, isA := one.(map[string]any)
	b, isB := other.(map[string]any)
	if isA && isB {
		names := map[string]bool{}
		for name := range a {
			names[name] = true
		}
		for name := range b {
			names[name] = true
		}
		sorted := make([]string, 0, len(names))
		for name := range names {
			sorted = append(sorted, name)
		}
		sort.Strings(sorted)
		for _, name := range sorted {
			left, inA := a[name]
			right, inB := b[name]
			if inA && inB {
				deathDiff(path+"."+name, left, right, into)
			} else {
				*into = append(*into, fmt.Sprintf("%s.%s first=%s repeat=%s", path, name, deathShort(left, inA), deathShort(right, inB)))
			}
		}
		return
	}
	c, isC := one.([]any)
	d, isD := other.([]any)
	if isC && isD && len(c) == len(d) {
		for at := range c {
			deathDiff(fmt.Sprintf("%s[%d]", path, at), c[at], d[at], into)
		}
		return
	}
	*into = append(*into, fmt.Sprintf("%s first=%s repeat=%s", path, deathShort(one, true), deathShort(other, true)))
}

func deathShort(value any, held bool) string {
	if !held {
		return "(absent)"
	}
	encoded, _ := json.Marshal(value)
	if len(encoded) > 300 {
		return string(encoded[:300]) + "..."
	}
	return string(encoded)
}

func deathBody(answer *httptest.ResponseRecorder) any {
	var body any
	if json.Unmarshal(answer.Body.Bytes(), &body) != nil {
		return answer.Body.String()
	}
	return body
}

func (call keyedCall) repeatAfterDeath(t *testing.T, name string, sent *http.Request, first *httptest.ResponseRecorder) {
	t.Helper()
	key := sent.Header.Get("Idempotency-Key")
	say := func(form string, args ...any) {
		fmt.Fprintf(os.Stderr, "DEATH|%s|%s|%s\n", t.Name(), name, fmt.Sprintf(form, args...))
	}
	if key == "" {
		say("NO KEY: first %d", first.Code)
		return
	}
	pool := call.tour.Database.Pool
	var row string
	if err := pool.QueryRow(t.Context(), `
		select coalesce(string_agg(format('status=%s committed=%s unsettled=%s own_point=%s attempt=%s kept=%s', coalesce(status::text, 'none'),
			committed_at is not null, coalesce(recovery ? 'unsettled_answer', false),
			coalesce((select string_agg(k, ',') from jsonb_object_keys(recovery - 'unsettled_answer') k), 'none'), attempt, response is not null), ' ;; '), 'NO ROW')
		from request_keys where idempotency_key = $1 or idempotency_key like '%/' || $1`, key).Scan(&row); err != nil {
		t.Fatalf("read the key of %s: %v", name, err)
	}
	if _, err := pool.Exec(t.Context(), `update request_keys set leased_at = now() - interval '1 day' where leased_at is not null`); err != nil {
		t.Fatalf("age the lease of %s: %v", name, err)
	}
	before := call.stateBefore(t)
	again := call.request(t)
	repeat := call.tour.Serve(again)
	after := call.State(t)
	var diffs []string
	deathDiff("headers", toAny(deathHeaders(first.Header())), toAny(deathHeaders(repeat.Header())), &diffs)
	deathDiff("body", deathBody(first), deathBody(repeat), &diffs)
	if first.Code != repeat.Code {
		diffs = append([]string{fmt.Sprintf("STATUS first=%d repeat=%d %s", first.Code, repeat.Code, apitest.CutBody(repeat.Body.String()))}, diffs...)
	}
	problems := call.refusedProblems(t, again, before, after)
	slices.Sort(problems)
	for what, count := range before.counts {
		if after.counts[what] != count {
			problems = append(problems, fmt.Sprintf("the repeat made %d %s", after.counts[what]-count, what))
		}
	}
	verdict := "SAME"
	if len(diffs) > 0 || !apitest.Replayed(repeat) {
		verdict = "DIFFERS"
	}
	say("%s replayed=%t first=%d repeat=%d row[%s] diffs=%d %s", verdict, apitest.Replayed(repeat), first.Code, repeat.Code, row, len(diffs), strings.Join(diffs, " ## "))
	for _, problem := range problems {
		say("WROTE %s", problem)
	}
}

func toAny(values map[string]string) map[string]any {
	any := map[string]any{}
	for name, value := range values {
		any[name] = value
	}
	return any
}
