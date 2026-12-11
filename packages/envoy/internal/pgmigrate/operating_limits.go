package pgmigrate

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Duration("LockTimeout", LockTimeout, "Default maximum wait for each Postgres lock a transactional migration or the migration runner's own statements need. The runner uses separate limits for the first lock that can wait on autovacuum and for concurrent index changes."),
	oplimit.Duration("IndexBuildStatementTimeout", IndexBuildStatementTimeout, "Default maximum statement time for a concurrent index build, drop, or leftover drop. A migration's statement-timeout declaration replaces this bound; the session's previous bound is restored afterward."),
)
