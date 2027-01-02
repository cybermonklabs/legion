package envconf

import (
	"cmp"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

const (
	DeliveryListener    = "listener"
	RoleDeliverySetting = "DISPATCH_ROLE_DELIVERY"
	RoleDeliveryService = "service"
)

// RoleDelivery is how Dispatch sends to a role: through the Envoy listener or through Envoy's role service.
func RoleDelivery(environment func(string) (string, bool)) (string, error) {
	return Delivery(environment, RoleDeliverySetting, RoleDeliveryService)
}

// Delivery is the value of a setting that is listener, as with the setting unset, or native. Beside an error it
// is the value that the error refuses.
func Delivery(environment func(string) (string, bool), setting, native string) (string, error) {
	value, _ := environment(setting)
	delivery := cmp.Or(value, DeliveryListener)
	if delivery != DeliveryListener && delivery != native {
		return delivery, fmt.Errorf("%s=%q (expected %s, %s or unset)", setting, delivery, DeliveryListener, native)
	}
	return delivery, nil
}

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
