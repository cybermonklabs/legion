package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func init() {
	registerRowSecurityKeyCases("issues", issueRowSecurityKeyCases)
}

func issueRowSecurityKeyCases(t *testing.T, database *Store) []rowSecurityKeyCase {
	t.Helper()
	cases := []rowSecurityKeyCase{
		issueIdentityKeyCase(),
	}
	for index := range cases {
		if cases[index].WriteOld == nil {
			continue
		}
		write, verify := cases[index].WriteOld, cases[index].Verify
		cases[index].WriteOld = func(t *testing.T, database *Store) {
			write(t, database)
			verify(t, database, "old-write")
		}
	}
	return cases
}

func issueIdentityKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:              "issue-project-is-not-ancestor-or-author-project",
		Tables:            []string{"issues"},
		MoveNotApplicable: "issues.project_key is the issue's original project identity (0001_init); RowSecurityClasses gives issues no parent. A cross-project parent or created_by.project does not replace that identity.",
		Seed: func(t *testing.T, database *Store) {
			seedIssuePolicy(t, database)
			issueKeyExec(t, database, `update issues set created_by = jsonb_build_object(
				'kind', 'user', 'id', 'alice', 'project', case key when 'PUB-1' then 'PRIV' else 'PUB' end)
				where key in ('PUB-1', 'PRIV-1')`, 2)
		},
		WriteOld: func(t *testing.T, database *Store) {
			issueKeyExec(t, database, `update issues set title = title || ' updated'
				where key in ('PUB-1', 'PRIV-1')`, 2)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := `[["PRIV-1","PRIV",1,"Hidden","PUB-1","00000002","triage",[],{"kind":"user","id":"alice","project":"PUB"}],
				["PUB-1","PUB",1,"Visible",null,"00000001","triage",[],{"kind":"user","id":"alice","project":"PRIV"}]]`
			if phase == "old-write" {
				want = `[["PRIV-1","PRIV",1,"Hidden updated","PUB-1","00000002","triage",[],{"kind":"user","id":"alice","project":"PUB"}],
					["PUB-1","PUB",1,"Visible updated",null,"00000001","triage",[],{"kind":"user","id":"alice","project":"PRIV"}]]`
			}
			issueKeyWant(t, database.Pool, `select jsonb_agg(jsonb_build_array(
				key, project_key, number, title, parent_key, rank, status, labels, created_by) order by key) from issues`, want)
		},
	}
}

func issueKeyExec(t *testing.T, database *Store, statement string, want int64, arguments ...any) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), statement, arguments...)
	if err != nil || tag.RowsAffected() != want {
		t.Fatalf("issue fixture write affected %d rows (%v), want %d: %s", tag.RowsAffected(), err, want, statement)
	}
}

func issueKeyWant(t *testing.T, q Queryer, statement, want string) {
	t.Helper()
	var encoded []byte
	if err := q.QueryRow(context.Background(), statement).Scan(&encoded); err != nil {
		t.Fatalf("read issue fixture rows: %v: %s", err, statement)
	}
	var got, expected any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("decode issue fixture rows %s: %v", encoded, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("decode literal issue fixture expectation %s: %v", want, err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("issue fixture rows = %s, want %s: %s", encoded, want, statement)
	}
}
