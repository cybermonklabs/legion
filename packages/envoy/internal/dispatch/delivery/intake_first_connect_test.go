//go:build testhooks

package delivery

import (
	"time"
)

const firstConnectNumber = 7

var givingUpLines = []string{intakeHoldLost, durableDeliversElsewhere}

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
