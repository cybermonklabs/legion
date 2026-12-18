package pgmigrate

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Duration("LockTimeout", LockTimeout, "Default maximum wait for each Postgres lock a transactional migration or the migration runner's own statements need, for a runner that sets no bound of its own, such as the secrets broker's. Dispatch's runner sets MigrationLockTimeout instead. The runner uses separate limits for the first lock that can wait on autovacuum and for concurrent index changes."),
)
