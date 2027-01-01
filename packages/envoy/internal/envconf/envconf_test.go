package envconf_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/envconf"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

func environment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func logged() (*slog.Logger, *logtest.Buffer) {
	var buffer logtest.Buffer
	return slog.New(slog.NewJSONHandler(&buffer, nil)), &buffer
}

func TestPositiveDurationRefusesADurationThatIsNotPositive(t *testing.T) {
	const name = "ENVOY_SESSION_REAP_INTERVAL"
	for _, value := range []string{"0", "0s", "-1m"} {
		t.Run(value, func(t *testing.T) {
			logger, _ := logged()
			got, err := envconf.PositiveDuration(logger, environment(map[string]string{name: value}), name, time.Minute)
			if want := fmt.Sprintf("invalid %s %q", name, value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("PositiveDuration(%q) = %s, %v; want a refusal naming %s and %q", value, got, err, name, value)
			}
		})
	}
	t.Run("a malformed duration still starts on the default", func(t *testing.T) {
		logger, logs := logged()
		got, err := envconf.PositiveDuration(logger, environment(map[string]string{name: "1 hour"}), name, time.Minute)
		if got != time.Minute || err != nil {
			t.Fatalf("PositiveDuration(\"1 hour\") = %s, %v; want the default and no refusal", got, err)
		}
		if !strings.Contains(logs.String(), "invalid "+name) {
			t.Fatalf("the log does not warn about the malformed value:\n%s", logs.String())
		}
	})
	t.Run("a positive duration is taken", func(t *testing.T) {
		logger, _ := logged()
		got, err := envconf.PositiveDuration(logger, environment(map[string]string{name: "30s"}), name, time.Minute)
		if got != 30*time.Second || err != nil {
			t.Fatalf("PositiveDuration(\"30s\") = %s, %v; want 30s", got, err)
		}
	})
	t.Run("an unset variable is the default", func(t *testing.T) {
		logger, logs := logged()
		got, err := envconf.PositiveDuration(logger, environment(nil), name, time.Minute)
		if got != time.Minute || err != nil || logs.Len() != 0 {
			t.Fatalf("PositiveDuration with %s unset = %s, %v, logging %q; want the default, no refusal and no warning", name, got, err, logs.String())
		}
	})
	t.Run("a setting zero speaks for keeps taking it", func(t *testing.T) {
		const window = "ENVOY_UNPLACEABLE_RETRY_WINDOW"
		logger, _ := logged()
		if got := envconf.Duration(logger, environment(map[string]string{window: "0s"}), window, time.Minute); got != 0 {
			t.Fatalf("Duration(\"0s\") = %s, want the zero window that asks for no wait", got)
		}
	})
}

func TestSessionWindowsReadsTheTwoWindowsBothProgramsCarry(t *testing.T) {
	t.Run("unset, each window is the package's own declaration", func(t *testing.T) {
		logger, logs := logged()
		live, horizon, err := envconf.SessionWindows(logger, environment(nil))
		if live != session.LiveWindow || horizon != session.GoneHorizon || err != nil {
			t.Fatalf("SessionWindows with neither variable set = %s, %s, %v; want %s, %s and no refusal", live, horizon, err, session.LiveWindow, session.GoneHorizon)
		}
		if logs.Len() != 0 {
			t.Fatalf("the log warns about a variable nobody set:\n%s", logs.String())
		}
	})
	t.Run("a deployment's own windows are taken", func(t *testing.T) {
		logger, _ := logged()
		live, horizon, err := envconf.SessionWindows(logger, environment(map[string]string{
			"ENVOY_SESSION_LIVE_WINDOW":  "30m",
			"ENVOY_SESSION_GONE_HORIZON": "3h",
		}))
		if live != 30*time.Minute || horizon != 3*time.Hour || err != nil {
			t.Fatalf("SessionWindows(30m, 3h) = %s, %s, %v; want 30m, 3h and no refusal", live, horizon, err)
		}
	})
	for _, name := range []string{"ENVOY_SESSION_LIVE_WINDOW", "ENVOY_SESSION_GONE_HORIZON"} {
		t.Run(name+" at zero refuses the start", func(t *testing.T) {
			logger, _ := logged()
			live, horizon, err := envconf.SessionWindows(logger, environment(map[string]string{name: "0s"}))
			if want := fmt.Sprintf("invalid %s %q", name, "0s"); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("SessionWindows with %s=0s = %s, %s, %v; want a refusal naming %s", name, live, horizon, err, name)
			}
		})
	}
}

func TestRenamedReadsTheFormerNameWhileTheCurrentOneIsBlank(t *testing.T) {
	const current, former = "ENVOY_VERDICT_APP_ID", "ENVOY_REVIEWER_APP_ID"
	for _, c := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "the former name alone", env: map[string]string{former: " 5341243 "}, want: former},
		{name: "both names", env: map[string]string{current: "5341240", former: "5341243"}, want: current},
		{name: "the current name alone", env: map[string]string{current: "5341240"}, want: current},
		{name: "a blank current name beside the former", env: map[string]string{current: "  ", former: "5341243"}, want: former},
		{name: "a blank former name alone", env: map[string]string{former: "  "}, want: current},
		{name: "neither name", env: map[string]string{}, want: current},
	} {
		if got := envconf.Renamed(environment(c.env), current, former); got != c.want {
			t.Errorf("%s: Renamed = %s, want %s", c.name, got, c.want)
		}
	}
}

func TestRoleDeliveryIsTheListenerUntilItSaysService(t *testing.T) {
	for _, row := range []struct {
		name, want, refusal string
		environment         map[string]string
	}{
		{name: "unset", want: "listener"},
		{name: "empty", environment: map[string]string{"DISPATCH_ROLE_DELIVERY": ""}, want: "listener"},
		{name: "listener", environment: map[string]string{"DISPATCH_ROLE_DELIVERY": "listener"}, want: "listener"},
		{name: "service", environment: map[string]string{"DISPATCH_ROLE_DELIVERY": "service"}, want: "service"},
		{name: "another case", environment: map[string]string{"DISPATCH_ROLE_DELIVERY": "Service"}, want: "Service",
			refusal: `DISPATCH_ROLE_DELIVERY="Service" (expected listener, service or unset)`},
		{name: "a space", environment: map[string]string{"DISPATCH_ROLE_DELIVERY": " "}, want: " ",
			refusal: `DISPATCH_ROLE_DELIVERY=" " (expected listener, service or unset)`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := envconf.RoleDelivery(environment(row.environment))
			refusal := ""
			if err != nil {
				refusal = err.Error()
			}
			if got != row.want || refusal != row.refusal {
				t.Errorf("RoleDelivery = %q, refused with %q; want %q and %q", got, refusal, row.want, row.refusal)
			}
		})
	}
}
