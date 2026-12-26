package store

import (
	"fmt"
	"strings"
)

// isolateTable is allowed: a lock with nowait waits for nothing.
func isolateTable(sql *strings.Builder, table string) {
	fmt.Fprintf(sql, "lock table only %s in access exclusive mode nowait;\n", table)
	fmt.Fprintf(sql, "set local lock_timeout = '500ms';\nlock table only public.%s in access exclusive mode nowait;\nalter table public.%s\n", table, table)
	sql.WriteString("lock table only public.issues in access exclusive mode nowait;\n")
}

func waitForAFilledName(sql *strings.Builder, table string) {
	fmt.Fprintf(sql, "lock table only %s in access exclusive mode;\n", table) // want `^lockwaits: internal/dispatch/store/table_locks\.go waitForAFilledName takes a lock that waits, outside the lock-wait helpers and on neither list: lock table only %s in access exclusive mode;`
}

func waitForASpelledName(sql *strings.Builder) {
	sql.WriteString("lock table only public.issues in access exclusive mode;\n") // want `^lockwaits: internal/dispatch/store/table_locks\.go waitForASpelledName takes a lock that waits, outside the lock-wait helpers and on neither list: lock table only public\.issues in access exclusive mode;`
}

func waitBesideNowait(sql *strings.Builder, table string) {
	fmt.Fprintf(sql, "set local lock_timeout = '500ms';\nlock table only %s in access exclusive mode nowait;\nlock table only public.issues in share mode;\n", table) // want `^lockwaits: internal/dispatch/store/table_locks\.go waitBesideNowait takes a lock that waits, outside the lock-wait helpers and on neither list: .*lock table only %s in access exclusive mode nowait; lock table only public\.issues in share mode;`
}

func waitThroughSprintf(table string) string {
	return fmt.Sprintf("lock table %s in exclusive mode;", table) // want `^lockwaits: internal/dispatch/store/table_locks\.go waitThroughSprintf takes a lock that waits, outside the lock-wait helpers and on neither list: lock table in exclusive mode;`
}
