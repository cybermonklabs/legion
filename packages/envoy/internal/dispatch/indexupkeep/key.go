package indexupkeep

import "time"

const (
	// KeyNamespace is UPKP in PostgreSQL's two-int advisory space. Key 0 is held, session-level,
	// by the backend that runs each maintenance statement, on that statement's own connection,
	// before it is sent; it stays held while that backend runs, also after its server stops, so no
	// two maintenance statements run at once across processes and builds, and a successor sees an
	// orphan in pg_locks. The freeze keeps its own key (hnswfreeze's FRZE).
	KeyNamespace int32 = 0x55504B50
	// Lease names the loop's duty lease and its recorded periods.
	Lease = "index-upkeep"
	// Interval is the loop's cadence.
	Interval = time.Minute
)
