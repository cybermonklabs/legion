package indexupkeep

import "time"

// progressInterval is how often a cycle cleanup's goroutine samples pg_stat_progress_vacuum.
const progressInterval = 5 * time.Second

// afterIndexPhase reports whether a sample in phase follows the vacuum's last index round. A stub:
// the tests beside it fail against it.
func afterIndexPhase(phase string) bool { return false }
