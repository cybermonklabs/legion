package storewriters

import (
	"strings"
	"testing"
)

func TestProtectionMaintenanceExemptionRejectsEveryFactWrite(t *testing.T) {
	step := "update public.graph_tuples set project_key = project_key where seq = any($1::bigint[])"
	trigger := "if not exists (select from public.session_tuple_marks where session_id = new.id) then update public.graph_tuples set project_key = project_key where (to_kind = 'session' and to_id = new.id) or (from_kind = 'session' and from_id = new.id and to_kind <> 'value'); end if;"
	for _, allowed := range []struct{ site, sql string }{
		{"store/session_tuples.go#stepSessionTuplesIn", step},
		{"store/row_security_propagation.go#sessionTuplesFinishSQL", trigger},
	} {
		if !protectionMaintenanceOnly(allowed.site, allowed.sql) {
			t.Fatalf("restamp refused at %s", allowed.site)
		}
		for _, mutation := range []string{
			strings.Replace(allowed.sql, "project_key = project_key", "project_key = 'ALPHA'", 1),
			strings.Replace(allowed.sql, "project_key = project_key", "kind = 'changed'", 1),
			strings.Replace(allowed.sql, "project_key = project_key", "who = '{}'::jsonb", 1),
			strings.Replace(allowed.sql, "project_key = project_key", "project_key = project_key, asserted = false", 1),
			allowed.sql + "; delete from public.graph_tuples",
			allowed.sql + "; update public.graph_nodes set state='gone'",
			"insert into public.graph_tuples select * from public.graph_tuples",
		} {
			if protectionMaintenanceOnly(allowed.site, mutation) {
				t.Errorf("maintenance exception admits fact write at %s: %s", allowed.site, mutation)
			}
		}
		if protectionMaintenanceOnly("store/alternate.go#stepSessionTuplesIn", allowed.sql) {
			t.Error("an alternate raw writer acquired the maintenance exception")
		}
	}
}
