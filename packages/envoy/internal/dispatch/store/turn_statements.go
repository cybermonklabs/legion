package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func lineStatement(wants []turnWant) (string, []any) {
	locks, alone := make([]turnLock, len(wants)), make([]bool, len(wants))
	for index, want := range wants {
		locks[index], alone[index] = want.lock, want.mode != turnShared
	}
	return fmt.Sprintf(advisorystore.AdvisoryLine, locks[0].advisory.inSpace("wanted.key"), locks[0].advisory.keyOfListed()), append(advisoryArgs(locks), alone)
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
	try := strings.Replace(advisoryFunction(mode), "pg_", "pg_try_", 1) + "(" + advisory.inSpace(advisory.ofListed()) + ")"
	if mode != turnShared {
		return names + try, advisoryArgs(locks)
	}
	busy := names + "not " + try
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
