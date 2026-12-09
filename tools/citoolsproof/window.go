package citoolsproof

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RefusalLimit distinguishes a prompt refusal from the runner's install timeout.
// Reaching the limit, not just exceeding it, is a refusal-window failure.
const RefusalLimit = 600 * time.Second

// ClockReading keeps a clock process's status separate from its captured stdout.
type ClockReading struct {
	UnixSeconds string `json:"unix_seconds"`
	ExitStatus  int    `json:"exit_status"`
}

// CheckRefusalWindow requires a failed install and two successful decimal clock
// readings. It never treats a missing or failed clock as a zero-duration refusal.
func CheckRefusalWindow(start, end ClockReading, processExit int) (time.Duration, error) {
	if processExit <= 0 || processExit > 255 {
		return 0, errors.New("install did not refuse")
	}
	parse := func(reading ClockReading) (int64, error) {
		value := strings.TrimSuffix(reading.UnixSeconds, "\n")
		if reading.ExitStatus != 0 || value == "" || strings.Trim(value, "0123456789") != "" {
			return 0, errors.New("missing, failed or malformed clock")
		}
		return strconv.ParseInt(value, 10, 64)
	}
	started, err := parse(start)
	if err != nil {
		return 0, err
	}
	ended, err := parse(end)
	if err != nil {
		return 0, err
	}
	if ended < started {
		return 0, errors.New("reversed refusal clocks")
	}
	// Compare integer seconds before conversion so a malicious clock cannot
	// overflow time.Duration and become an apparently short install.
	seconds := ended - started
	if seconds >= int64(RefusalLimit/time.Second) {
		return 0, fmt.Errorf("refusal reached %d-second limit", int64(RefusalLimit/time.Second))
	}
	return time.Duration(seconds) * time.Second, nil
}
