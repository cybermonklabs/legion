//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func attestationsByNumber(t *testing.T, records []model.AttestationRecord, repo string, number int) model.AttestationRecord {
	t.Helper()
	for _, row := range records {
		if number == 0 && row.PullRequest == nil && row.Repo == nil || number != 0 && row.PullRequest != nil && row.Repo != nil && *row.PullRequest == number && *row.Repo == repo {
			return row
		}
	}
	t.Fatalf("attestations do not list %s #%d: %s", repo, number, apitest.AsJSON(t, records))
	return model.AttestationRecord{}
}

func createAttestationIssue(t *testing.T, handler http.Handler, title string) string {
	t.Helper()
	return apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "LEG", "title": title, "force": true,
	})).Key
}

func TestAVerdictIsStoredUnderTheAttestedTasksPullRequestAtItsPassedHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, db := rig.Handler, rig.Database
	daemon := rig.DaemonOf(t, "LEG")
	apitest.CreateTestProject(t, handler, "LEG")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix[1:], func(t *testing.T) {
			head, other := apitest.HexOf("c"), apitest.HexOf("d")
			setup := func(t *testing.T) (func(string, string, int) model.AttestationRecord, func(string, int, string), func() []model.AttestationRecord) {
				t.Helper()
				issue := createAttestationIssue(t, handler, t.Name())
				apitest.SeedExec(t, db, "pull requests with stored heads", `
					insert into pull_request_heads (repo, number, head_sha, state, issue_key)
					values ('acme/widgets', 12, $2, 'open', $1), ('acme/widgets', 13, $3, 'open', $1),
						('acme/gadgets', 12, $3, 'open', $1)
					on conflict (repo, number) do update set issue_key = excluded.issue_key
				`, issue, head, other)
				rows := func() []model.AttestationRecord {
					t.Helper()
					return apitest.ListedAttestations(t, handler, issue)
				}
				write := func(pair, readHead string, attempt int) model.AttestationRecord {
					t.Helper()
					body := apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), uuid.NewString(), "pass")
					body["read_head"], body["source_head"], body["attempt"] = readHead, readHead, attempt
					address := prefix
					if pair != "" {
						address = "/api/v2"
					}
					response := rig.Serve(daemon(http.MethodPut, apitest.NamedAttestationPath(address, issue, pair), body))
					if response.Code == http.StatusNotFound {
						stored := rows()
						t.Logf("older route response: %d; stored attestation count: %d", response.Code, len(stored))
						if len(stored) != 0 {
							t.Fatalf("missing route stored %d records", len(stored))
						}
					}
					return apitest.RequireAttestationResponse(t, response)
				}
				check := func(repo string, number int, wantHead string) {
					t.Helper()
					rows := rows()
					row := attestationsByNumber(t, rows, repo, number)
					if row.ReadHead != wantHead || row.Verdict != "pass" {
						t.Fatalf("%s #%d reads %s at %s, want pass at %s", repo, number, row.Verdict, row.ReadHead, wantHead)
					}
					stored, err := workflowstore.IssueAttestations(context.Background(), db.Pool, issue)
					if err != nil || len(stored) != len(rows) {
						t.Fatalf("store read: %v (%d records), want %d records", err, len(stored), len(rows))
					}
					for i := range rows {
						if !reflect.DeepEqual(stored[i].Record(), rows[i]) {
							t.Fatalf("store record %d differs from GET", i)
						}
					}
				}
				return write, check, rows
			}
			t.Run("own-pull-request", func(t *testing.T) {
				write, check, _ := setup(t)
				row := write("acme/widgets/12", head, 1)
				if row.Repo == nil || *row.Repo != "acme/widgets" || row.PullRequest == nil || *row.PullRequest != 12 || row.ReadHead != head {
					t.Fatalf("write lost the task's pull request or passed head: %s", apitest.AsJSON(t, row))
				}
				check("acme/widgets", 12, head)
			})
			t.Run("another-pull-request", func(t *testing.T) {
				write, check, _ := setup(t)
				write("acme/widgets/12", head, 1)
				write("acme/widgets/13", other, 2)
				check("acme/widgets", 12, head)
				check("acme/widgets", 13, other)
			})
			t.Run("another-repository", func(t *testing.T) {
				write, check, _ := setup(t)
				write("acme/widgets/12", head, 1)
				write("acme/gadgets/12", other, 3)
				check("acme/widgets", 12, head)
				check("acme/gadgets", 12, other)
			})
			t.Run("case", func(t *testing.T) {
				write, check, rows := setup(t)
				write("acme/widgets/12", head, 1)
				write("AcMe/WidGets/12", other, 4)
				check("acme/widgets", 12, other)
				if got := rows(); len(got) != 1 {
					t.Fatalf("mixed-case write created another record: %s", apitest.AsJSON(t, got))
				}
			})
			t.Run("no-pull-request", func(t *testing.T) {
				write, check, read := setup(t)
				write("acme/widgets/12", head, 1)
				write("acme/widgets/13", other, 2)
				write("acme/gadgets/12", other, 3)
				write("", head, 5)
				check("", 0, head)
				rows := read()
				if len(rows) != 4 || rows[0].Repo != nil || rows[0].PullRequest != nil {
					t.Fatalf("unnamed record must precede three named records: %s", apitest.AsJSON(t, rows))
				}
			})
			t.Run("earlier-record", func(t *testing.T) {
				legacy := createAttestationIssue(t, handler, "Legacy attestation")
				body := apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), uuid.NewString(), "pass")
				apitest.RequireAttestationResponse(t, rig.Serve(daemon(http.MethodPut, apitest.NamedAttestationPath(prefix, legacy, ""), body)))
				removeAttestationRuns(t, db.Pool, legacy)
				rows := apitest.ListedAttestations(t, handler, legacy)
				if len(rows) != 1 || rows[0].Repo != nil || rows[0].PullRequest != nil || rows[0].Step != body["step"] {
					t.Fatalf("earlier record did not survive with null pull request: %s", apitest.AsJSON(t, rows))
				}
			})
			t.Run("unknown-pull-request", func(t *testing.T) {
				write, check, _ := setup(t)
				write("acme/widgets/99", head, 6)
				check("acme/widgets", 99, head)
			})
		})
	}
}

func TestAnAttestationRefusesAnInvalidPullRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, daemon := rig.Handler, rig.DaemonOf(t, "LEG")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Invalid PR path does not write")
	for _, pair := range []string{"%20/widgets/12", "%E2%84%AAcme/widgets/12", "acme/widgets/0", "acme/widgets/-1", "acme/widgets/1.5"} {
		response := rig.Serve(daemon(http.MethodPut, apitest.NamedAttestationPath("/api/v2", issue, pair), apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), uuid.NewString(), "pass")))
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400 STEP_INPUT", pair, response.Code, response.Body.String())
			continue
		}
		if code, _ := testserver.RefusalOf(t, response); code != apicode.StepInput.V1Name() {
			t.Errorf("%s: got %d %s, want 400 STEP_INPUT", pair, response.Code, response.Body.String())
		}
	}
	if rows := apitest.ListedAttestations(t, handler, issue); len(rows) != 0 {
		t.Fatalf("invalid PR paths stored %d records", len(rows))
	}
}

func TestALaterVerdictIsPublishedUnderEveryEarlierPullRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, db := rig.Handler, rig.Database
	daemon := rig.DaemonOf(t, "LEG")
	apitest.CreateTestProject(t, handler, "LEG")
	const a, b, unnamed = 12, 13, 0
	const pass, fail, read = "pass", "fail", "read"
	runCase := func(t *testing.T, name string, test func(attestationScenario)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			test(attestationScenario{t, rig, daemon, createAttestationIssue(t, handler, name)})
		})
	}
	run := func(name string, test func(attestationScenario)) {
		runCase(t, name, test)
	}

	run("revoke", func(s attestationScenario) {
		s.require(a, s.Write(a, 3, pass))
		failure := s.Write(b, 5, fail)
		s.require(a, failure)
		s.require(b, failure)
	})
	run("read", func(s attestationScenario) {
		s.require(a, s.Write(a, 3, pass))
		s.require(a, s.Write(b, 5, read))
	})
	run("unnamed", func(s attestationScenario) {
		first := s.Write(a, 3, pass)
		s.require(a, first)
		s.Write(b, 4, pass)
		s.require(a, first)
		failure := s.Write(unnamed, 5, fail)
		s.require(a, failure)
		s.require(b, failure)
		s.require(unnamed, failure)
	})
	run("unnamed/revoked", func(s attestationScenario) {
		s.require(unnamed, s.Write(unnamed, 3, pass))
		s.requireAbsent(a)
		s.require(unnamed, s.Write(b, 5, fail))
		s.requireAbsent(a)
	})
	run("older", func(s attestationScenario) {
		first := s.Write(a, 3, pass)
		s.require(a, first)
		s.writeAt(b, 3, 0, fail, apitest.HexOf("b"))
		s.require(a, first)
	})
	run("reversed", func(s attestationScenario) {
		failure := s.Write(b, 5, fail)
		s.requireAbsent(a)
		s.Write(a, 3, pass)
		s.require(a, failure)
		s.require(a, s.Write(a, 6, pass))
	})
	run("same-commit", func(s attestationScenario) {
		failure := s.Write(a, 2, fail)
		s.require(a, failure)
		s.require(b, s.writeAt(b, 5, 1, pass, apitest.HexOf("a")))
		s.require(a, failure)
	})
	run("same-commit/no-source", func(s attestationScenario) {
		s.require(b, s.writeAt(b, 5, 1, pass, apitest.HexOf("a")))
		if rows := s.Rows(); len(rows) != 1 {
			s.t.Fatalf("passing B created a record for another source: %s", apitest.AsJSON(s.t, rows))
		}
	})
	run("equal-pass-first", func(s attestationScenario) {
		s.require(a, s.Write(a, 4, pass))
		s.require(a, s.Write(b, 4, fail))
	})
	run("equal-fail-first", func(s attestationScenario) {
		failure := s.Write(b, 4, fail)
		s.requireAbsent(a)
		s.Write(a, 4, pass)
		s.require(a, failure)
	})
	run("equal-own", func(s attestationScenario) {
		s.require(a, s.Write(a, 4, fail))
		s.require(a, s.Write(a, 4, pass))
	})
	run("equal-three", func(s attestationScenario) {
		failure := s.Write(b, 4, fail)
		s.requireAbsent(a)
		s.Write(a, 4, fail)
		s.require(a, failure)
		s.Write(a, 4, pass)
		s.require(a, failure)
		var distinct int
		err := db.Pool.QueryRow(s.t.Context(), `
			select count(distinct attributes->>'pull_request') from workflow_nodes
			where kind = 'attestation_run' and attributes->>'issue' = $1
		`, s.issue).Scan(&distinct)
		if err != nil || distinct != 2 {
			s.t.Fatalf("the equal run must keep both source nodes: got %d, error %v", distinct, err)
		}
	})
	run("equal-three-reversed", func(s attestationScenario) {
		failure := s.Write(b, 4, fail)
		s.requireAbsent(a)
		s.Write(a, 4, pass)
		s.require(a, failure)
		s.Write(a, 4, fail)
		s.require(a, failure)
	})
	t.Run("correction-withdraws", func(t *testing.T) {
		runCase(t, "pass-first", func(s attestationScenario) {
			first := s.Write(a, 4, pass)
			s.require(a, first)
			s.require(a, s.Write(b, 4, fail))
			s.Write(b, 4, pass)
			s.require(a, first)
		})
		runCase(t, "reversed", func(s attestationScenario) {
			s.Write(b, 4, fail)
			s.requireAbsent(a)
			s.Write(b, 4, pass)
			s.requireAbsent(a)
			s.require(a, s.Write(a, 4, pass))
		})
		runCase(t, "older-run", func(s attestationScenario) {
			first := s.Write(a, 4, pass)
			s.require(a, first)
			failure := s.Write(b, 4, fail)
			s.require(a, failure)
			newer := s.Write(b, 7, pass)
			s.require(a, failure)
			installAttestationWakeProbe(s.t, db)
			s.Write(b, 4, pass)
			s.require(b, newer)
			var count int
			var kind, key string
			err := db.Pool.QueryRow(s.t.Context(), `
			select count(*), coalesce(min(kind), ''), coalesce(min(issue), '') from test_attestation_wakes
		`).Scan(&count, &kind, &key)
			if err != nil || count != 1 || kind != "attestation_run" || key != s.issue {
				s.t.Errorf("correcting B's prior run woke %d nodes of kind %q for issue %q: %v", count, kind, key, err)
			}
			s.require(a, first)
		})
	})
	run("new-run-keeps", func(s attestationScenario) {
		failure := s.Write(b, 5, fail)
		s.requireAbsent(a)
		s.Write(b, 7, pass)
		s.requireAbsent(a)
		s.Write(a, 3, pass)
		s.require(a, failure)
		s.Write(a, 5, pass)
		s.require(a, failure)
		s.require(a, s.Write(a, 6, pass))
	})
	run("delayed-older-fail", func(s attestationScenario) {
		s.Write(b, 5, fail)
		s.requireAbsent(a)
		s.Write(b, 5, pass)
		s.requireAbsent(a)
		failure := s.Write(b, 3, fail)
		s.requireAbsent(a)
		s.Write(a, 2, pass)
		s.require(a, failure)
		s.require(a, s.Write(a, 4, pass))
	})
	run("legacy-fail", func(s attestationScenario) {
		failure := s.Write(unnamed, 5, fail)
		removeAttestationRuns(s.t, db.Pool, s.issue)
		s.requireAbsent(a)
		s.Write(a, 3, pass)
		s.require(a, failure)
		s.require(a, s.Write(a, 6, pass))
	})
}

type attestationScenario struct {
	t      *testing.T
	rig    *testserver.BrokerTokenRig
	daemon func(string, string, any) *http.Request
	issue  string
}

func (s attestationScenario) Rows() []model.AttestationRecord {
	s.t.Helper()
	return apitest.ListedAttestations(s.t, s.rig.Handler, s.issue)
}

func (s attestationScenario) Write(number int, attempt int64, verdict string) model.AttestationRecord {
	s.t.Helper()
	digit := map[int]string{12: "a", 13: "b", 0: "c"}[number]
	return s.writeAt(number, attempt, 1, verdict, apitest.HexOf(digit))
}

func (s attestationScenario) writeAt(number int, attempt, entry int64, verdict, head string) model.AttestationRecord {
	s.t.Helper()
	pair := map[int]string{12: "acme/widgets/12", 13: "acme/widgets/13"}[number]
	step := uuid.NewString()
	body := apitest.AttestationBody(apitest.DaemonSessionOf("LEG"), step, verdict)
	body["entry"], body["attempt"], body["read_head"], body["source_head"] = entry, attempt, head, head
	apitest.RequireAttestationResponse(s.t, s.rig.Serve(s.daemon(http.MethodPut, apitest.NamedAttestationPath("/api/v2", s.issue, pair), body)))
	return model.AttestationRecord{Step: step, Attempt: attempt, Entry: entry, Verdict: verdict, ReadHead: head, SourceHead: head}
}

func (s attestationScenario) require(number int, want model.AttestationRecord) {
	s.t.Helper()
	repo := "acme/widgets"
	if number == 0 {
		repo = ""
	}
	row := attestationsByNumber(s.t, s.Rows(), repo, number)
	if row.Verdict != want.Verdict || row.ReadHead != want.ReadHead || row.SourceHead != want.SourceHead ||
		row.Step != want.Step || row.Attempt != want.Attempt || row.Entry != want.Entry ||
		row.Writer.ID != "legion-daemon:LEG" || row.WrittenAt.IsZero() {
		s.t.Fatalf("source %d reads %s; want step %s, attempt %d entry %d, %s at %s",
			number, apitest.AsJSON(s.t, row), want.Step, want.Attempt, want.Entry, want.Verdict, want.ReadHead)
	}
}

func (s attestationScenario) requireAbsent(number int) {
	s.t.Helper()
	for _, row := range s.Rows() {
		if row.PullRequest != nil && *row.PullRequest == number {
			s.t.Fatalf("source %d has an attestation without writing one: %s", number, apitest.AsJSON(s.t, row))
		}
	}
}

func installAttestationWakeProbe(t *testing.T, db *store.Store) {
	t.Helper()
	apitest.SeedExec(t, db, "observe the verification writer's workflow-node input", `
		create table test_attestation_wakes (kind text, issue text);
		create function test_capture_attestation_wake() returns trigger language plpgsql as $$
		begin
			insert into test_attestation_wakes values (new.kind, new.attributes->>'issue');
			return new;
		end $$;
		create trigger test_capture_attestation_wake after update on workflow_nodes
		for each row when (new.kind in ('attestation', 'pull_request_attestation', 'attestation_run'))
		execute function test_capture_attestation_wake();
	`)
}

func removeAttestationRuns(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		with removed as (
			delete from workflow_nodes where kind = 'attestation_run' and attributes->>'issue' = $1 returning id
		)
		delete from workflow_tuples using removed where from_kind = 'attestation_run' and from_id = removed.id
	`, issue)
	if err != nil {
		t.Fatal(err)
	}
}
