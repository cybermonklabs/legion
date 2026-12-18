package api

import "fmt"

func exec(statement string) {}

const key = "$1"

// handle takes an advisory lock in an SQL string of its own, outside the registry: the plant.
func handle() {
	exec(`
select pg_advisory_xact_lock(42)`) // want `^advisorylocks: handle spells an advisory lock outside the registry \(internal/dispatch/store/advisorystore\): "\\nselect pg_advisory_xact_lock\(42\)"\. Take the lock through its row's take in the registry`
}

// sprintfLock names the lock function in an argument of fmt.Sprintf.
func sprintfLock() {
	exec(fmt.Sprintf("select %s(42)", "pg_try_advisory_xact_lock")) // want `^advisorylocks: sprintfLock spells an advisory lock outside the registry \(internal/dispatch/store/advisorystore\): "pg_try_advisory_xact_lock"`
}

// lock joins the lock's literal to a constant.
const lock = "select pg_advisory_xact_lock(" + key + ")" // want `^advisorylocks: lock spells an advisory lock outside the registry \(internal/dispatch/store/advisorystore\): "select pg_advisory_xact_lock\("`

// ownerLock calls the owner lock's SQL function.
func ownerLock() {
	exec("select public.owner_lock('shared', $1, $2, $3, $4)") // want `^advisorylocks: ownerLock spells an advisory lock outside the registry`
}

// triggerHelper calls the change log's SQL function its triggers take the lock through.
func triggerHelper() {
	exec("select delivery_change_log($1)") // want `^advisorylocks: triggerHelper spells an advisory lock outside the registry`
}

// drainHelper calls the change log's drain.
func drainHelper() {
	exec("select delivery_changes_drain($1)") // want `^advisorylocks: drainHelper spells an advisory lock outside the registry`
}

// upper spells the lock function in another case.
const upper = "select PG_Try_Advisory_Lock(42)" // want `^advisorylocks: upper spells an advisory lock outside the registry`

// commented names a lock only in a comment: exec("select pg_advisory_xact_lock(42)").
func commented() {
	exec("select 1") // allowed: a comment is no literal
}
