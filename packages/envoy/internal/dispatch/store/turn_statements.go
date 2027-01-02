package store

import (
	"fmt"
	"slices"
	"strings"
)

// Each statement of a line answers the names of its locks in the order in which it takes them, and
// then the name of each lock once it has it. PostgreSQL sends the rows that it has before the error
// that ends the wait, so they tell which locks it got and which one was busy.
const lineOfAdvisories = "with wanted as materialized (select listed.arg, listed.alone, %[2]s as key from rows from (" +
	"pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::bool[])) as listed(arg, alone)" +
	" order by key, listed.alone desc)" +
	" select wanted.arg from wanted union all select wanted.arg from wanted where case when wanted.alone" +
	" then pg_advisory_xact_lock(%[1]s)::text else pg_advisory_xact_lock_shared(%[1]s)::text end is not null"

func lineStatement(wants []turnWant) (string, []any) {
	locks, alone := make([]turnLock, len(wants)), make([]bool, len(wants))
	for index, want := range wants {
		locks[index], alone[index] = want.lock, want.mode != turnShared
	}
	return fmt.Sprintf(lineOfAdvisories, locks[0].advisory.inSpace("wanted.key"), locks[0].advisory.keyOfListed()), append(advisoryArgs(locks), alone)
}

func turnStatement(locks []turnLock, mode turnMode) (string, []any) {
	advisory := locks[0].advisory
	if len(locks) == 1 {
		return "select " + advisoryFunction(mode) + "(" + advisory.inSpace(advisory.Key) + ")", advisory.args()
	}
	return "select " + advisoryFunction(mode) + "(" + advisory.inSpace("keys.key") + ") from (select distinct " + advisory.keyOfListed() + " as key" +
		" from " + listedAdvisories + " order by key offset 0) keys", advisoryArgs(locks)
}

func advisoryFunction(mode turnMode) string {
	if mode == turnShared {
		return "pg_advisory_xact_lock_shared"
	}
	return "pg_advisory_xact_lock"
}

const listedAdvisories = "pg_catalog.unnest($1::text[]) as listed(arg)"

func (l AdvisoryLock) ofListed() string {
	return strings.ReplaceAll(l.Key, "$1", "listed.arg")
}

func (l AdvisoryLock) keyOfListed() string {
	if l.Space != 0 {
		return "(" + l.ofListed() + ")::int4"
	}
	return "(" + l.ofListed() + ")::bigint"
}

func (l AdvisoryLock) inSpace(key string) string {
	if l.Space == 0 {
		return key
	}
	return fmt.Sprintf("%d, %s", l.Space, key)
}

func advisoryArgs(locks []turnLock) []any {
	args := make([]string, len(locks))
	for index, lock := range locks {
		args[index] = lock.advisory.Arg
	}
	return []any{args}
}

func (l turnLock) tryAnswer() string { return l.advisory.Arg }

func turnTryStatement(locks []turnLock, mode turnMode) (string, []any) {
	advisory := locks[0].advisory
	names := "select listed.arg from " + listedAdvisories + " where "
	if mode != turnShared {
		return names + "pg_try_advisory_xact_lock(" + advisory.inSpace(advisory.ofListed()) + ")", advisoryArgs(locks)
	}
	busy := names + "not pg_try_advisory_xact_lock_shared(" + advisory.inSpace(advisory.ofListed()) + ")"
	if len(locks) > 1 {
		busy += " order by " + advisory.keyOfListed()
	}
	return busy, advisoryArgs(locks)
}

func foundBusy(locks []turnLock, mode turnMode, answered []string) []turnLock {
	if mode != turnShared {
		return slices.DeleteFunc(slices.Clone(locks), func(lock turnLock) bool { return slices.Contains(answered, lock.tryAnswer()) })
	}
	busy := make([]turnLock, len(answered))
	for index, name := range answered {
		busy[index] = locks[slices.IndexFunc(locks, func(lock turnLock) bool { return lock.tryAnswer() == name })]
	}
	return busy
}
