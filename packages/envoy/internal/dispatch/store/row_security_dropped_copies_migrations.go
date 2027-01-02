//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
)

const followersAndFramesLeave = "20270102072400_key_fill_leaves_followers_and_frames"

// droppedCopies are the classes of the tables that 20270102100100 and 20270102100300 drop. The files before them are rendered
// with these.
func droppedCopies() RowSecurityList {
	request := rowOf("going_requests", "p.id = t.request_id")
	frames := RowSecurityTable{
		Class: RowSecurityLink, Surface: "content", Activated: true, EachTarget: true, ClosedUnplaced: true,
		Parents:     from{requiredRowOf("going_requests", "p.id = t.request_id", "true")},
		Targets:     secondProjectsOf(from{request}),
		CopyChanges: []string{"name", "data -> 'kind'", "data -> 'id'"},
	}
	for _, parent := range searchItemParents() {
		parent.On = "t.name = 'item' and " + strings.ReplaceAll(strings.ReplaceAll(parent.On, "t.kind", "(t.data ->> 'kind')"), "t.id", "(t.data ->> 'id')")
		frames.Targets = append(frames.Targets, parent, secondProjectOf(parent), copiedRowOf(parent), copiedRowOf(secondProjectOf(parent)))
	}
	dropped := RowSecurityList{
		"ask_followers": {
			Class: RowSecurityProject, Surface: "content", Activated: true, Parents: from{askOf("ask_id")},
			KeyOrder: []string{"ask_id", "session_id"}, OrdersRestamp: true,
		},
		"going_events": frames,
	}
	for name, table := range dropped {
		table.Leaving, table.onePlan, table.primaryKeyRead = followersAndFramesLeave, true, true
		dropped[name] = table
	}
	return dropped
}

var droppedCopyStamps = []string{"ask_followers_row_security_stamp()", "going_events_row_security_stamp()"}

func beforeDroppedCopies(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	maps.Copy(classes, droppedCopies())
	requests := classes["going_requests"]
	requests.wordsStored = true
	classes["going_requests"] = requests
	return classes
}

func contentBeforeDroppedCopies() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeDroppedCopies(RowSecurityClasses))))
}

// withDroppedCopies puts the dropped tables where they stood in contentRelations, whose order the released files follow.
func withDroppedCopies(names []string) []string {
	for before, dropped := range map[string]string{"ask_rewrites": "ask_followers", "going_plan_landings": "going_events"} {
		names = slices.Insert(names, slices.Index(names, before), dropped)
	}
	return names
}

const droppedShortAnswersHead = `-- The facts in graph_tuples hold the words, the times and the card's person of a request in the command bar, and each part of
-- its answer. Dispatch's owner agreed to this deletion: dispatch://INFRA-6722/ask/a3f3a043-6ec0-49f3-979e-ef17e5e32c70
--
-- PostgreSQL drops no column that a trigger names, so the stamp of going_requests comes first, without words.
--
-- No .down.sql: nothing brings back what the columns and the table held, and a return to the release before needs none.
set local lock_timeout = '500ms';
lock table public.going_requests, public.going_events in access exclusive mode nowait;
`

const droppedShortAnswersTail = `alter table public.going_requests
  -- legion-envoy-vX stopped using going_requests.words.
  -- squawk-ignore ban-drop-column
  drop column words,
  -- legion-envoy-vX stopped using going_requests.created_at.
  -- squawk-ignore ban-drop-column
  drop column created_at,
  -- legion-envoy-vX stopped using going_requests.ends_at.
  -- squawk-ignore ban-drop-column
  drop column ends_at,
  -- legion-envoy-vX stopped using going_requests.card_person.
  -- squawk-ignore ban-drop-column
  drop column card_person;
-- legion-envoy-vX stopped using going_events.
-- squawk-ignore ban-drop-table
drop table public.going_events;
drop function public.going_events_row_security_stamp();
-- A restore opens every step of the key fill again, and no server ends the step of a table that is gone: the fill would
-- never count as done. The row of ask_followers goes here too, because the file that drops that table holds asks, and a
-- migration that stops the reads of a busy table locks no other table that stays.
delete from public.key_fills where table_name in ('going_events', 'ask_followers');
`

// RowSecurityDroppedShortAnswersSQL renders the stamp of going_requests without the column words, and the end of the copies
// that the command bar's short answers had.
func RowSecurityDroppedShortAnswersSQL() (string, error) {
	changed, err := changedStatements(contentBeforeDroppedCopies(), contentNewestRegistry())
	return droppedShortAnswersHead + changed + droppedShortAnswersTail, err
}
