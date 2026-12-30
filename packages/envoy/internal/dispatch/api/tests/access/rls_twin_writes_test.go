//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var twinNoise = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:\d\d)?)?`)

var twinMeasured = map[string][]string{
	"near_copy_checks": {"read_ms"},
	"related_checks":   {"keyword_ms", "meaning_ms", "total_ms"},
}

var twinPersons = strings.NewReplacer(`"alice"`, `"WHO"`, `"bob"`, `"WHO"`)

var twinSeeded = map[string]string{"search_upkeep_window_slots": "x.touched = 0"}

func twinScrub(text string) string {
	return twinPersons.Replace(twinNoise.ReplaceAllString(text, "X"))
}
func twinStored(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	var tables []string
	var written []bool
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(c.relname::text order by c.relname), array_agg(pg_relation_size(c.oid) > 0 order by c.relname) from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and not exists (select from pg_inherits h where h.inhrelid = c.oid)`).Scan(&tables, &written); err != nil {
		t.Fatal(err)
	}
	all := map[string][]string{}
	for index, table := range tables {
		if !written[index] {
			all[table] = nil
			continue
		}
		value := "to_jsonb(x)"
		for _, measured := range twinMeasured[table] {
			value = "case when x." + measured + " is null then " + value + " else jsonb_set(" + value + ", '{" + measured + "}', '0'::jsonb, false) end"
		}
		seeded := "false"
		if condition, holds := twinSeeded[table]; holds {
			seeded = condition
		}
		var rows []string
		var untouched int
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg((`+value+`)::text) filter (where not (`+seeded+`)), '{}'),
			count(*) filter (where `+seeded+`) from `+table+` x`).Scan(&rows, &untouched); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if untouched > 0 {
			rows = append(rows, fmt.Sprintf("%d rows as they were seeded", untouched))
		}
		for index := range rows {
			rows[index] = twinScrub(rows[index])
		}
		slices.Sort(rows)
		all[table] = rows
	}
	return all
}
func twinOnly(a, b []string) []string {
	held := map[string]int{}
	for _, row := range b {
		held[row]++
	}
	var only []string
	for _, row := range a {
		if held[row] > 0 {
			held[row]--
			continue
		}
		only = append(only, row)
	}
	return only
}

type twinCall struct {
	method, path string
	body         map[string]any
}

type twinCase struct {
	row, name    string
	seed         func(*testing.T, *store.Store)
	calls        []twinCall
	want         []int
	table, reach string
}

const twinID = "11111111-1111-4111-8111-111111111111"

func twinCases() []twinCase {
	legion := func(t *testing.T, d *store.Store, keys ...string) {
		apitest.SeedExec(t, d, "the legion label", `update issues set labels = '{legion}' where key = any($1)`, keys)
	}
	blocks := func(t *testing.T, d *store.Store, pairs ...[2]string) {
		for _, pair := range pairs {
			apitest.SeedExec(t, d, "a blocker", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, pair[0], pair[1])
		}
	}
	waits := func(status string) func(*testing.T, *store.Store) {
		return func(t *testing.T, d *store.Store) {
			apitest.SeedIssueWriteRow(t, d, "PUB-1", "", "todo", "C", nil)
			apitest.SeedIssueWriteRow(t, d, "PUB-2", "", "todo", "D", nil)
			apitest.SeedIssueWriteRow(t, d, "PRIV-1", "", status, "B", nil)
			blocks(t, d, [2]string{"PUB-1", "PRIV-1"}, [2]string{"PUB-1", "PUB-2"})
		}
	}
	held := func(t *testing.T, d *store.Store) {
		apitest.SeedIssueWriteRow(t, d, "PUB-1", "", "in_progress", "C", nil)
		apitest.SeedIssueWriteRow(t, d, "PRIV-1", "", "todo", "B", nil)
		apitest.SeedIssueWriteRow(t, d, "PUB-2", "", "todo", "D", nil)
		blocks(t, d, [2]string{"PRIV-1", "PUB-1"}, [2]string{"PUB-2", "PUB-1"})
	}
	team := func(t *testing.T, d *store.Store) {
		apitest.SeedIssueWriteRow(t, d, "PUB-1", "", "in_progress", "C", nil)
		apitest.SeedIssueWriteRow(t, d, "PRIV-1", "PUB-1", "in_progress", "B", nil)
		apitest.SeedIssueWriteRow(t, d, "PUB-2", "PRIV-1", "in_progress", "D", nil)
		apitest.SeedIssueWriteRow(t, d, "PUB-3", "PUB-1", "in_progress", "E", nil)
		legion(t, d, "PUB-1")
	}
	ordered := func(t *testing.T, d *store.Store) {
		apitest.SeedIssueWriteRow(t, d, "PRIV-1", "", "todo", "Y", new(3))
		apitest.SeedIssueWriteRow(t, d, "PRIV-2", "", "todo", "P", new(3))
		apitest.SeedIssueWriteRow(t, d, "PUB-1", "", "todo", "X", new(3))
		apitest.SeedIssueWriteRow(t, d, "PUB-2", "", "todo", "C", new(3))
		legion(t, d, "PRIV-1", "PRIV-2", "PUB-1", "PUB-2")
		blocks(t, d, [2]string{"PUB-1", "PRIV-1"})
	}
	var cases []twinCase
	for _, version := range []string{"v1", "v2"} {
		issue, list := "/api/"+version+"/issues/PUB-1", "/api/"+version+"/issues"
		patch := func(body map[string]any) []twinCall { return []twinCall{{http.MethodPatch, issue, body}} }
		for _, status := range []string{"in_progress", "done"} {
			reach := `"unmet_blockers": \[[^\]]*"PRIV-1"`
			if status == "done" {
				reach = `"unmet_blockers": \["PUB-2"\]`
			}
			cases = append(cases, twinCase{"B1 PATCH " + version, version + " PATCH of an issue with a hidden blocker " + status, waits(status), patch(map[string]any{"title": "Retitled"}), []int{200}, "events", reach})
		}
		cases = append(cases,
			twinCase{"B1 " + version, version + " POST records the new issue's open blocker", waits("in_progress"), []twinCall{{http.MethodPost, list, map[string]any{"project": "PUB", "title": "Waiting work", "force": true, "blocked_by": []string{"PUB-1"}}}}, []int{201}, "events", `"issue.created".*"unmet_blockers": \["PUB-1"\]`},
			twinCase{"B1 PATCH " + version, version + " PATCH that drops the visible blocker beside a hidden one", waits("in_progress"), patch(map[string]any{"needs_remove": []string{"PUB-2"}}), []int{200}, "events", `"unmet_blockers": \["PRIV-1"\]`},
			twinCase{"B1 " + version, version + " POST returns the visible holder's hidden blocker decision", func(t *testing.T, d *store.Store) {
				waits("in_progress")(t, d)
				apitest.SeedExec(t, d, "only the hidden blocker holds the visible issue", `delete from issue_links where issue_key = 'PUB-1' and kind = 'blocked_by' and target_key = 'PUB-2'`)
				apitest.SeedExec(t, d, "the visible issue's link", `insert into issue_external_links (issue_key, url, kind) values ('PUB-1', 'https://github.com/acme/widgets/issues/8', 'url')`)
			}, []twinCall{{http.MethodPost, list, map[string]any{"project": "PUB", "external": "acme/widgets#8"}}}, []int{200}, "", ""},
			twinCase{"B2", version + " PATCH of a rank beside a hidden blocker", ordered, patch(map[string]any{"rank": map[string]string{"before": "PUB-2"}}), []int{200}, "events", `"PRIV".*project.updated|project.updated.*"PRIV"`},
			twinCase{"B2", version + " POST that waits for an issue behind a hidden one", ordered, []twinCall{{http.MethodPost, list, map[string]any{"project": "PUB", "title": "New work", "force": true, "priority": 2, "parent": "PUB-2", "labels": []string{"legion"}, "blocked_by": []string{"PUB-1"}}}}, []int{201}, "events", `"PRIV".*project.updated|project.updated.*"PRIV"`},
			twinCase{"B3 " + version, version + " PATCH that parks a team over a hidden child", team, patch(map[string]any{"status": "backlog"}), []int{200}, "events", `PRIV-1.*issue.stopped|issue.stopped.*PRIV-1`},
			twinCase{"B3 " + version, version + " PATCH that takes the legion label off over a hidden child", team, patch(map[string]any{"labels": []string{}}), []int{200}, "events", `PRIV-1.*issue.stopped|issue.stopped.*PRIV-1`},
			twinCase{"B4 " + version, version + " PATCH that closes what a hidden issue waits for", held, patch(map[string]any{"status": "done"}), []int{200}, "events", `PRIV-1.*issue.eligibility_changed|issue.eligibility_changed.*PRIV-1`},
			twinCase{"B4 " + version, version + " PATCH that closes and opens it again", held, append(patch(map[string]any{"status": "done"}), patch(map[string]any{"status": "in_progress"})...), []int{200, 200}, "events", `PRIV-1.*issue.eligibility_changed|issue.eligibility_changed.*PRIV-1`},
		)
		for _, ref := range []string{"acme/widgets#7", "ACME/Widgets#7", "https://github.com/acme/widgets/pull/7"} {
			cases = append(cases, twinCase{"B10 " + version, version + " POST that imports what a hidden issue holds, as " + ref, func(t *testing.T, d *store.Store) {
				apitest.SeedIssueWriteRow(t, d, "PRIV-1", "", "todo", "B", nil)
				apitest.SeedExec(t, d, "the hidden issue's link", `insert into issue_external_links (issue_key, url, kind) values ('PRIV-1', 'https://github.com/acme/widgets/pull/7', 'url')`)
			}, []twinCall{{http.MethodPost, list, map[string]any{"project": "PUB", "external": ref}}}, []int{400}, "", ""})
		}
	}
	write := func(route, status string) twinCall {
		if route == "state" {
			return twinCall{http.MethodPut, "/api/v2/issues/PUB-1/state", map[string]any{"state": status, "reason": "a reason"}}
		}
		if route == "status-writes" {
			return twinCall{http.MethodPost, "/api/v2/issues/PUB-1/status-writes", map[string]any{"status": status, "reason": "a reason", "expected_sequence": 0, "write_id": twinID}}
		}
		return twinCall{http.MethodPost, "/api/v1/issues/PUB-1/status-change", map[string]any{"status": status, "reason": "a reason"}}
	}
	for route, version := range map[string]string{"status-change": "v1", "status-writes": "v2", "state": "v2"} {
		cases = append(cases,
			twinCase{"B1 " + version, route + " of an issue with a hidden open blocker", waits("in_progress"), []twinCall{write(route, "in_progress")}, []int{200}, "events", `"unmet_blockers": \[[^\]]*"PRIV-1"`},
			twinCase{"B3 " + version, route + " that parks a team over a hidden child", team, []twinCall{write(route, "backlog")}, []int{200}, "events", `PRIV-1.*issue.stopped|issue.stopped.*PRIV-1`},
			twinCase{"B4 " + version, route + " that closes what a hidden issue waits for", held, []twinCall{write(route, "done")}, []int{200}, "events", `PRIV-1.*issue.eligibility_changed|issue.eligibility_changed.*PRIV-1`},
		)
	}
	return append(cases,
		twinCase{"B4 v2", "state that closes, with no reason, what a hidden issue waits for", held, []twinCall{{http.MethodPut, "/api/v2/issues/PUB-1/state", map[string]any{"state": "done"}}}, []int{200}, "events", `PRIV-1.*issue.eligibility_changed|issue.eligibility_changed.*PRIV-1`})
}
func TestAnOutsidersIssueWriteRecordsEveryBlocker(t *testing.T) { storesAsForAFullViewer(t, "B1 v1") }

func TestAnOutsidersV2IssueWriteRecordsEveryBlocker(t *testing.T) { storesAsForAFullViewer(t, "B1 v2") }

func TestAnOutsidersIssueEditRecordsEveryBlocker(t *testing.T) {
	storesAsForAFullViewer(t, "B1 PATCH v1")
}

func TestAnOutsidersV2IssueEditRecordsEveryBlocker(t *testing.T) {
	storesAsForAFullViewer(t, "B1 PATCH v2")
}

func TestAnOutsidersIssueWriteMovesEveryRankOrder(t *testing.T) { storesAsForAFullViewer(t, "B2") }

func TestAnOutsidersStopReachesEveryIssueBelow(t *testing.T) { storesAsForAFullViewer(t, "B3 v1") }

func TestAnOutsidersV2StopReachesEveryIssueBelow(t *testing.T) { storesAsForAFullViewer(t, "B3 v2") }

func TestAnOutsidersCloseWakesEveryWaitingIssue(t *testing.T) { storesAsForAFullViewer(t, "B4 v1") }

func TestAnOutsidersV2CloseWakesEveryWaitingIssue(t *testing.T) { storesAsForAFullViewer(t, "B4 v2") }

func TestAnOutsidersImportFindsEveryHolder(t *testing.T) { storesAsForAFullViewer(t, "B10 v1") }

func TestAnOutsidersV2ImportFindsEveryHolder(t *testing.T) { storesAsForAFullViewer(t, "B10 v2") }

func storesAsForAFullViewer(t *testing.T, row string) {
	t.Parallel()
	ran := 0
	for _, c := range twinCases() {
		if c.row != row {
			continue
		}
		ran++
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := func(person string, first bool) (stored, fresh map[string][]string, answers []string) {
				database := storetest.Open(t)
				apitest.SeedIssueWriteProjects(t, database)
				mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
				c.seed(t, database)
				apitest.SeedExec(t, database, "count the seeded issues", `update projects p set next_number = 1 + coalesce((select max(i.number) from issues i where i.project_key = p.key), 0)`)
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
				var before map[string][]string
				if first || strings.HasPrefix(c.row, "B10 ") {
					before = twinStored(t, database)
				}
				for index, call := range c.calls {
					response := testserver.IssueWriteRequest(t, mounted, person, call.method, call.path, call.body)
					if response.Code != c.want[index] {
						t.Errorf("%s %s by %s: %d %.400s, want %d", call.method, call.path, person, response.Code, response.Body, c.want[index])
					}
					if person == "bob" {
						var recipients struct {
							Audience *struct {
								EventIDs []int64 `json:"event_ids"`
							} `json:"write_recipients"`
						}
						if err := json.Unmarshal(response.Body.Bytes(), &recipients); err != nil {
							t.Fatal(err)
						}
						if response.Code < http.StatusMultipleChoices && recipients.Audience == nil {
							t.Errorf("successful write has no write_recipients: %.600s", response.Body)
						}
						if recipients.Audience != nil {
							if c.table == "events" && len(recipients.Audience.EventIDs) == 0 {
								t.Errorf("the event-writing request names no visible event: %.600s", response.Body)
							}
							for _, id := range recipients.Audience.EventIDs {
								var hidden bool
								if err := database.Pool.QueryRow(t.Context(), `select coalesce('PRIV' in (i.project_key, artifact_issue.project_key, a.project_key, e.project_key), false)
									from events e left join issues i on i.key = e.issue_key
									left join artifacts a on a.id = e.artifact_id
									left join issues artifact_issue on artifact_issue.key = a.issue_key where e.id = $1`, id).Scan(&hidden); err != nil {
									t.Fatalf("read the owner of returned event %d: %v", id, err)
								}
								if hidden {
									t.Errorf("write_recipients exposes hidden event %d", id)
								}
							}
						}
					}
					answers = append(answers, twinScrub(response.Body.String()))
				}
				mounted.AwaitWork(t)
				apitest.AwaitNoSettlementOwed(t, database)
				stored, fresh = twinStored(t, database), map[string][]string{}
				if strings.HasPrefix(c.row, "B10 ") {
					for _, table := range []string{"issues", "issue_external_links"} {
						if !slices.Equal(stored[table], before[table]) {
							t.Errorf("the refused import by %s changed %s\nbefore: %v\nafter: %v", person, table, before[table], stored[table])
						}
					}
				}
				if first {
					for table, rows := range stored {
						fresh[table] = twinOnly(rows, before[table])
					}
				}
				return stored, fresh, answers
			}
			full, fresh, seen := run("alice", true)
			again, _, _ := run("alice", false)
			outside, _, told := run("bob", false)
			if c.reach != "" && !slices.ContainsFunc(fresh[c.table], regexp.MustCompile(c.reach).MatchString) {
				t.Errorf("VACUOUS: the full viewer's write stored nothing that matches %s in %s: %.900s", c.reach, c.table, strings.Join(fresh[c.table], "\n"))
			}
			var loud []string
			for table, rows := range full {
				if !slices.Equal(rows, again[table]) {
					loud = append(loud, table)
					if table == "events" || strings.HasPrefix(table, "issue") || strings.HasPrefix(table, "delivery_rank") {
						t.Errorf("BLIND: two runs of the full viewer differ in %s: %.700s", table, strings.Join(twinOnly(rows, again[table]), "\n"))
					}
					if len(rows) != len(outside[table]) {
						t.Errorf("ROWS of %s: %d by the full viewer, %d by the outsider", table, len(rows), len(outside[table]))
					}
					continue
				}
				for _, row := range twinOnly(rows, outside[table]) {
					t.Errorf("ONLY THE FULL VIEWER'S WRITE STORES in %s: %.900s", table, row)
				}
				for _, row := range twinOnly(outside[table], rows) {
					t.Errorf("ONLY THE OUTSIDER'S WRITE STORES in %s: %.900s", table, row)
				}
			}
			for index, answer := range told {
				if strings.Contains(answer, "PRIV") {
					t.Errorf("LEAK in the outsider's answer: %.600s", answer)
				}
				if strings.HasPrefix(c.row, "B1 ") {
					for _, body := range []string{seen[index], answer} {
						var fields map[string]json.RawMessage
						if err := json.Unmarshal([]byte(body), &fields); err != nil {
							t.Fatal(err)
						}
						issueBody := json.RawMessage(body)
						if fields["issue"] != nil {
							issueBody = fields["issue"]
						}
						var issue struct {
							Key      string `json:"key"`
							Eligible *bool  `json:"eligible"`
						}
						if err := json.Unmarshal(issueBody, &issue); err != nil {
							t.Fatal(err)
						}
						if c.calls[index].body["external"] != nil && issue.Key != "PUB-1" {
							t.Errorf("existing-holder POST answers %.600s; want PUB-1", body)
						}
						if v1 := strings.HasPrefix(c.calls[index].path, "/api/v1/"); v1 && issue.Eligible != nil {
							t.Errorf("the answer of a /api/v1 route is %.600s; want no eligible", body)
						} else if !v1 && (issue.Eligible == nil || *issue.Eligible) {
							t.Errorf("the issue has an open blocker but its answer is %.600s; want eligible false", body)
						}
					}
				}
				if strings.HasPrefix(c.row, "B10 ") && (twinCode(answer) != apicode.ExternalProjectMismatch.Name() || twinCode(seen[index]) != apicode.ExternalProjectMismatch.Name()) {
					t.Errorf("the outsider reads %s, the full viewer %s; want %s from both", answer, seen[index], apicode.ExternalProjectMismatch.Name())
				}
			}
			slices.Sort(loud)
			t.Logf("%s: %d tables, differing by chance: %v", c.name, len(full), loud)
		})
	}
	if ran == 0 {
		t.Fatalf("no case of %s ran", row)
	}
}

func twinCode(answer string) string {
	var refusal struct{ Code string }
	_ = json.Unmarshal([]byte(answer), &refusal)
	return refusal.Code
}
func twinEligible(value any, path string, into map[string]string) {
	switch value := value.(type) {
	case map[string]any:
		for name, member := range value {
			if name == "eligible" || name == "blocked" || name == "is_blocked" || name == "ready" {
				into[path+"."+name] = fmt.Sprint(member)
			}
			twinEligible(member, path+"."+name, into)
		}
	case []any:
		for index, member := range value {
			twinEligible(member, fmt.Sprintf("%s[%d]", path, index), into)
		}
	}
}
func TestAnIssueMayStartByEveryBlockerForEveryReader(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "done"} {
		t.Run("hidden blocker "+status, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "todo", "C", nil)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", status, "B", nil)
			apitest.SeedExec(t, database, "a blocker", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			fields := 0
			for _, path := range []string{"/api/v1/issues?project=PUB", "/api/v2/issues?project=PUB", "/api/v2/projects/PUB/issues", "/api/v1/issues/PUB-1", "/api/v2/issues/PUB-1", "/api/v1/issues?project=PUB&order=rank&limit=20", "/api/v1/issues/PUB-1/map", "/api/v2/issues/PUB-1/tree", "/api/v1/issues/PUB-1/summary"} {
				read := map[string]map[string]string{}
				for _, person := range []string{"alice", "bob"} {
					response := testserver.IssueWriteRequest(t, mounted, person, http.MethodGet, path, nil)
					if response.Code != http.StatusOK {
						t.Fatalf("%s by %s: %d %.300s", path, person, response.Code, response.Body)
					}
					var body any
					if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					read[person] = map[string]string{}
					twinEligible(body, "", read[person])
					if person == "bob" && strings.Contains(response.Body.String(), "PRIV") {
						t.Errorf("LEAK %s: %.600s", path, response.Body)
					}
				}
				fields += len(read["alice"])
				for at, want := range read["alice"] {
					if got, held := read["bob"][at]; !held || got != want {
						t.Errorf("%s %s: %s for the full viewer, %q for the outsider (there: %t)", path, at, want, got, held)
					}
				}
				t.Logf("ELIGIBLE %s: %v", path, read["alice"])
			}
			if fields == 0 {
				t.Error("VACUOUS: no answer holds a field that says whether the issue may start")
			}
		})
	}
}
