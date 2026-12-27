package envconf

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

func Duration(logger *slog.Logger, environment func(string) (string, bool), name string, fallback time.Duration) time.Duration {
	v, _ := environment(name)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		logger.Warn("invalid "+name+"; using default", slog.String("value", v), slog.String("error", err.Error()))
		return fallback
	}
	return d
}

func PositiveDuration(logger *slog.Logger, environment func(string) (string, bool), name string, fallback time.Duration) (time.Duration, error) {
	d := Duration(logger, environment, name, fallback)
	if d <= 0 {
		value, _ := environment(name)
		return 0, fmt.Errorf("invalid %s %q: want a positive Go duration such as 1m", name, value)
	}
	return d, nil
}

const leastPeriodCap = 2 * time.Second

// PeriodCap reads a program's period cap, the setting name: 0 where it is unset or blank, and a
// refusal naming it where it is no Go duration of at least 2 s, the wait that a listener's start
// keeps between two reads of a copied bucket it lacks and Dispatch's merge window between two woken
// passes, neither of which a cap shortens.
func PeriodCap(environment func(string) (string, bool), name string) (time.Duration, error) {
	raw, _ := environment(name)
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, nil
	}
	limit, err := time.ParseDuration(value)
	if err != nil || limit < leastPeriodCap {
		return 0, fmt.Errorf("invalid %s %q: want a Go duration of at least %s, such as 5s, or unset for production's periods", name, value, leastPeriodCap)
	}
	return limit, nil
}

func Renamed(environment func(string) (string, bool), current, former string) string {
	for _, name := range []string{current, former} {
		if value, _ := environment(name); strings.TrimSpace(value) != "" {
			return name
		}
	}
	return current
}

func SessionWindows(logger *slog.Logger, environment func(string) (string, bool)) (live, horizon time.Duration, err error) {
	live, err = PositiveDuration(logger, environment, "ENVOY_SESSION_LIVE_WINDOW", session.LiveWindow)
	if err != nil {
		return 0, 0, err
	}
	horizon, err = PositiveDuration(logger, environment, "ENVOY_SESSION_GONE_HORIZON", session.GoneHorizon)
	if err != nil {
		return 0, 0, err
	}
	return live, horizon, nil
}
