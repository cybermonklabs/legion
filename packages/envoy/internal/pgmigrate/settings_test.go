package pgmigrate

import "testing"

func TestReadStatementsKeepsRoleSettingEffects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql  string
		role bool
	}{
		{sql: "set role pg_database_owner", role: true},
		{sql: "set local role pg_database_owner", role: true},
		{sql: "set session role pg_database_owner", role: true},
		{sql: "set role none", role: true},
		{sql: "reset role", role: true},
		{sql: "set session authorization default", role: true},
		{sql: "set local session authorization default", role: true},
		{sql: "set session authorization 'postgres'", role: true},
		{sql: "reset session authorization", role: true},
		{sql: "reset all", role: true},
		{sql: "set local statement_timeout = '1s'"},
		{sql: "set session characteristics as transaction read only"},
		{sql: "reset statement_timeout"},
	} {
		t.Run(row.sql, func(t *testing.T) {
			statements := readsAsLibpgQueryDoes(t, row.sql)
			if len(statements) != 1 {
				t.Fatalf("read %d statements, want one", len(statements))
			}
			setting, ok := statements[0].(NoTable)
			if !ok || setting.ChangesRole != row.role {
				t.Errorf("read %#v, want NoTable.ChangesRole=%t", statements[0], row.role)
			}
		})
	}
}

func TestReadStatementsKeepsRoleSettingCalls(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{"role", "session_authorization"} {
		sql := "select set_config('" + setting + "', 'postgres', true)"
		t.Run(setting, func(t *testing.T) {
			statements := readsAsLibpgQueryDoes(t, sql)
			if len(statements) != 2 {
				t.Fatalf("read %#v, want DML and the role-setting effect", statements)
			}
			effect, ok := statements[1].(NoTable)
			if !ok || !effect.ChangesRole {
				t.Errorf("read %#v, want NoTable.ChangesRole", statements[1])
			}
		})
	}
}
