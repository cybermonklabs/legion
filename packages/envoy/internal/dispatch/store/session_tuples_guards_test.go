//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"
)

func TestSessionTuplesAbsentTargetsAgreeInCachedAndPlainGuards(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	for index, source := range []string{"graph_tuples", "refs", "ask_block_refs", "block_refs", "comment_block_refs", "message_block_refs", "workflow_tuples", "write_suggestions", "events"} {
		t.Run(source, func(t *testing.T) {
			name := fmt.Sprintf("session_guard_probe_%d", index)
			probe := cloneRowSecurityClasses(classes)
			targets := slices.DeleteFunc(slices.Clone(classes[source].Targets), func(edge RowSecurityParent) bool {
				return edge.Table != "agent_sessions" || edge.Second || edge.Copy
			})
			if len(targets) == 0 {
				t.Fatalf("%s has no live non-second session target", source)
			}
			probe[name] = RowSecurityTable{Class: RowSecurityLink, EachTarget: true, Owner: deploymentOwned, Targets: targets}
			changeRow(t, database, "create table "+name+`(id integer primary key,to_kind text,to_id text,suggested_kind text,suggested_id text,type text,payload jsonb)`)
			statements, err := rowSecuritySQL(probe, []string{name})
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, statements.Columns[name])
			changeRow(t, database, statements.Stamps)
			changeRow(t, database, "insert into "+name+`(id,to_kind,to_id,suggested_kind,suggested_id,type,payload)
				values(1,'session','no-row','session','no-row','user_agent_state.updated','{"session_id":"no-row"}')`)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from "+name+" t"),
				`{"target_owner_required":true,"target_parties":[]}`)
			required, parties, err := probe.ownerGuard(name, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			var needsOwner bool
			var people []string
			if err := database.Pool.QueryRow(t.Context(), "select "+required+", "+parties+" from "+name+" t").Scan(&needsOwner, &people); err != nil || !needsOwner || len(people) != 0 {
				t.Fatalf("plain guard required=%t parties=%v error=%v", needsOwner, people, err)
			}
		})
	}
}
