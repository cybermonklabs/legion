package advisorystore

import (
	"time"

	"github.com/jackc/pgx/v5"
)

// PartStartForTest answers S, the client's clock at the start of the execution write, of the
// timed part whose results Batch.Send returned.
func PartStartForTest(results pgx.BatchResults) time.Time { return results.(*partResults).part.at }
