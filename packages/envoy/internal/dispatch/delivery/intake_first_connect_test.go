package delivery

import (
	"time"
)

// firstConnectNumber is the pull request the row below publishes once the first-connect callback
// has landed. The number is this file's own, so the row's fetch count is its own message's.
const firstConnectNumber = 7

// givingUpLines are the lines heldDurable writes when it stops delivering from a durable it
// bound: a lost hold (run) and a durable that no longer delivers to it (check).
var givingUpLines = []string{intakeHoldLost, durableDeliversElsewhere}

// loggedAt is the time of the first captured record whose msg is message, and whether there is one.
func loggedAt(records []map[string]any, message string) (time.Time, bool) {
	for _, record := range records {
		if logged, _ := record["msg"].(string); logged != message {
			continue
		}
		stamp, _ := record["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		return at, err == nil
	}
	return time.Time{}, false
}
