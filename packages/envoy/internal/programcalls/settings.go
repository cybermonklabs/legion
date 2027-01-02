package programcalls

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	dispatchPrincipalEnvVar  = "ENVOY_DISPATCH_PRINCIPAL"
	finishedBodyLimitEnvVar  = "ENVOY_LISTENER_FINISHED_BODY_LIMIT"
	serviceAccountPrefix     = "system:serviceaccount:"
	legionKeyObserve         = "observe"
	legionKeyEnforce         = "enforce"
	dispatchPrincipalRefusal = dispatchPrincipalEnvVar + " must be one system:serviceaccount:<namespace>:<name> subject or one Google service account address, got %q"
)

type settings struct {
	dispatchPrincipal string
	messagesPerMinute int
	messageBurst      int
	finishedBodyLimit bool
	legionKeyPolicy   string
}

func readSettings(getenv func(string) string, legionKeyPolicy string) (settings, error) {
	read := settings{legionKeyPolicy: legionKeyObserve, finishedBodyLimit: getenv(finishedBodyLimitEnvVar) == "1"}
	switch legionKeyPolicy {
	case "", legionKeyObserve:
	case legionKeyEnforce:
		read.legionKeyPolicy = legionKeyEnforce
	default:
		return settings{}, fmt.Errorf("the policy for the keys of a Legion daemon is %q; set observe or enforce, or leave it empty for observe", legionKeyPolicy)
	}
	var err error
	if read.dispatchPrincipal, err = DispatchPrincipal(getenv); err != nil {
		return settings{}, err
	}
	read.messagesPerMinute, read.messageBurst, err = parseSenderLimit(getenv)
	if err != nil {
		return settings{}, err
	}
	return read, nil
}

// DispatchPrincipal is the one principal whose requests a Front takes as Dispatch's own, and empty where the
// environment names none. It cannot say whether the listener admits a token of that principal.
func DispatchPrincipal(getenv func(string) string) (string, error) {
	value := strings.TrimSpace(getenv(dispatchPrincipalEnvVar))
	if value == "" {
		return "", nil
	}
	if rest, prefixed := strings.CutPrefix(value, serviceAccountPrefix); prefixed {
		namespace, name, found := strings.Cut(rest, ":")
		if !found || namespace == "" || name == "" || strings.Contains(name, ":") || strings.ContainsFunc(value, unicode.IsSpace) {
			return "", fmt.Errorf(dispatchPrincipalRefusal, value)
		}
		return value, nil
	}
	address := fold.ASCII(value)
	if !oidc.EmailShape.MatchString(address) {
		return "", fmt.Errorf(dispatchPrincipalRefusal, value)
	}
	return address, nil
}

func parseSenderLimit(getenv func(string) string) (perMinute, burst int, err error) {
	rawRate := strings.TrimSpace(getenv(bus.SenderMessagesPerMinuteEnvVar))
	rawBurst := strings.TrimSpace(getenv(bus.SenderMessageBurstEnvVar))
	if rawRate != "" {
		perMinute, err = strconv.Atoi(rawRate)
		if err != nil || perMinute < 0 || perMinute > bus.MaxSenderMessagesPerMinute {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages a minute from 0 to %d, or unset for no limit",
				bus.SenderMessagesPerMinuteEnvVar, rawRate, bus.MaxSenderMessagesPerMinute)
		}
	}
	if perMinute == 0 {
		if rawBurst != "" {
			return 0, 0, fmt.Errorf("%s is %q, but %s sets no limit: set a rate, or unset the burst",
				bus.SenderMessageBurstEnvVar, rawBurst, bus.SenderMessagesPerMinuteEnvVar)
		}
		return 0, 0, nil
	}
	if rawBurst == "" {
		return perMinute, perMinute, nil
	}
	burst, err = strconv.Atoi(rawBurst)
	if err != nil || burst < 1 {
		return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages at once from 1 up, or unset for the rate",
			bus.SenderMessageBurstEnvVar, rawBurst)
	}
	return perMinute, burst, nil
}
