package store

import (
	"slices"
	"strings"
	"testing"
)

// RowSecurityClasses names no dropped table, but the migrations that gave these tables row security
// still have to render as they are stored.
var (
	droppedContentClasses  = serverClasses("route_roster_session_projects", "session_projects", "session_reached_projects")
	droppedDeliveryClasses = serverClasses(append(slices.Clone(mergedDeliveryTables), "pull_request_texts")...)
)

func serverClasses(names ...string) RowSecurityList {
	classes := RowSecurityList{}
	for _, name := range names {
		classes[name] = RowSecurityTable{Class: RowSecurityServer}
	}
	return classes
}

func renderContentStages() (string, error) { return RowSecurityContentSQL(droppedContentClasses) }

func renderDeliveryStage() (string, error) {
	return RowSecuritySettledDeliverySQL(deliveryMigrationRegistry, droppedDeliveryClasses)
}

func TestNoFunctionNamesADroppedTableOrFunction(t *testing.T) {
	t.Parallel()
	const relationsAndFunctions = `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v')
		union select proname::text from pg_proc where pronamespace = 'public'::regnamespace`
	database := openTestStore(t)
	standing := readNames(t, database.Pool, relationsAndFunctions)
	dropped := slices.DeleteFunc(readNames(t, openMigratedTestStore(t, migrationBefore(t, dropMergedDeliveryTables)).Pool, relationsAndFunctions),
		func(name string) bool { return slices.Contains(standing, name) })
	for _, name := range []string{"pull_request_texts", "pull_request_texts_keys", "session_projects"} {
		if !slices.Contains(dropped, name) {
			t.Errorf("the dropped names %q lack %s", dropped, name)
		}
	}
	naming := readNames(t, database.Pool, `select proname::text from pg_proc
		where pronamespace = 'public'::regnamespace and prosrc ~ '\m(`+strings.Join(dropped, "|")+`)\M'`)
	if len(naming) != 0 {
		t.Errorf("the functions %q name something that is dropped", naming)
	}
}
