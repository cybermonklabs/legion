package api

// testLock is a test file's fixture lock, which the rule does not read.
const testLock = "select pg_advisory_xact_lock(42)" // allowed: a test file holds its own fixtures' locks
