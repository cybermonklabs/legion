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

func TestRoleSettingCallsRemainDataEffectsInsideBodies(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"begin perform set_config('role', 'postgres', true); end",
		"begin perform set_config('session_authorization', 'postgres', true); end",
		"declare selected text; begin selected := set_config('role', 'postgres', true); end",
		"begin if set_config('role', 'postgres', true) = 'postgres' then null; end if; end",
	} {
		for _, sql := range []string{
			"do $$ " + body + " $$",
			"create function ib_role_body() returns void language plpgsql as $$ " + body + " $$",
		} {
			t.Run(sql, func(t *testing.T) {
				readsAsLibpgQueryDoes(t, sql)
				reading, err := ReadPieces(sql)
				if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
					t.Fatalf("ReadPieces = %+v, %v", reading, err)
				}
				found := false
				for _, placed := range reading.Pieces[0].Placed {
					setting, ok := placed.Statement.(NoTable)
					if !ok || setting.Head != "set_config" {
						continue
					}
					found = true
					if !placed.InBody || !setting.ChangesRole {
						t.Errorf("role setting lost its body effect: %+v", placed)
					}
					if why, _ := AnySizeRefusal(placed); why != "" {
						t.Errorf("unguarded role-setting data call refused: %s", why)
					}
				}
				if !found {
					t.Fatal("role-setting metadata was not retained")
				}
			})
		}
	}
	for _, argument := range []string{"'search_path'", "'enable_partition_pruning'", "current_setting('my.setting')", "E'role'"} {
		t.Run(argument, func(t *testing.T) {
			reading, err := ReadPieces("do $$ begin perform set_config(" + argument + ", 'public', true); end $$")
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces = %+v, %v", reading, err)
			}
			refused := false
			for _, placed := range reading.Pieces[0].Placed {
				if setting, ok := placed.Statement.(NoTable); ok && setting.Head == "set_config" {
					why, _ := AnySizeRefusal(placed)
					refused = refused || why != ""
				}
			}
			if !refused {
				t.Fatal("guarded or nonplain setting call was admitted")
			}
		})
	}
}
