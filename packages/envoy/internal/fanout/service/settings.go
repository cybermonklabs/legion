package service

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	logURLsSetting          = "NATS_URLS"
	nativeURLsSetting       = "NATIVE_NATS_URLS"
	tokenFileSetting        = "ENVOY_FANOUT_NATS_TOKEN_FILE"
	healthPortSetting       = "ENVOY_FANOUT_HEALTH_PORT"
	instructionsFromSetting = "ENVOY_FANOUT_INSTRUCTIONS_FROM"
	quietCopiesSetting      = "ENVOY_FANOUT_QUIET_COPIES"
	sourceCheckSetting      = "ENVOY_FANOUT_SOURCE_CHECK"

	defaultHealthPort  = 8080
	defaultQuietCopies = 1
)

// Settings is every setting that the program reads.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: logURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs without a credential", Required: "always", Description: "the NATS servers of the log, on which Dispatch asks too"},
		{Name: nativeURLsSetting, Type: "URL list", Default: "those of " + logURLsSetting, RuleText: "comma-separated NATS server URLs without a credential", Description: "the NATS servers of the mailboxes, where they are others than the log's"},
		{Name: tokenFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a nonblank token", Required: "always", Description: "the service token that both logins present, read again at each sign-in"},
		{Name: healthPortSetting, Type: "port", Default: strconv.Itoa(defaultHealthPort), RuleText: "decimal port from 1 to 65535", Description: "the port of /healthz, /readyz and /metrics"},
		{Name: instructionsFromSetting, Type: "time", Default: "none", RuleText: "one RFC 3339 time", Description: "from when on the log's instructions and controls for agents are copied; without it none is"},
		{Name: quietCopiesSetting, Type: "count", Default: strconv.Itoa(defaultQuietCopies), RuleText: "whole number from 1 on", Description: "how many copies may be open at once for sessions that had none for a while"},
		{Name: sourceCheckSetting, Type: "boolean", Default: "false", RuleText: "true or false", Description: "gives nobody a message whose stated source may not stand on its subject"},
	}
}

// Values are the program's settings as ReadSettings took them. NativeURLs is empty where one set of
// servers holds everything, and InstructionsFrom is zero where no time is set.
type Values struct {
	LogURLs, NativeURLs []string
	TokenFile           string
	HealthPort          uint16
	InstructionsFrom    time.Time
	QuietCopies         int
	SourceCheck         bool
}

// ReadSettings takes the settings from environ, the process environment as os.Environ writes it. An
// error names the setting, and never prints a credential.
func ReadSettings(environ []string) (Values, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		set[name] = value
	}
	values := Values{TokenFile: set[tokenFileSetting], HealthPort: defaultHealthPort, QuietCopies: defaultQuietCopies}
	var err error
	if values.LogURLs, err = readURLs(logURLsSetting, set[logURLsSetting]); err != nil {
		return Values{}, err
	}
	if len(values.LogURLs) == 0 {
		return Values{}, fmt.Errorf("%s is required: name at least one NATS server", logURLsSetting)
	}
	if values.NativeURLs, err = readURLs(nativeURLsSetting, set[nativeURLsSetting]); err != nil {
		return Values{}, err
	}
	if values.TokenFile == "" {
		return Values{}, fmt.Errorf("%s is required: name the file that holds the service token", tokenFileSetting)
	}
	if _, err := natscred.ServiceFile(values.TokenFile, tokenFileSetting).Read(); err != nil {
		return Values{}, err
	}
	if port, ok := set[healthPortSetting]; ok {
		if values.HealthPort, err = serviceboot.ParsePort(healthPortSetting, port); err != nil {
			return Values{}, err
		}
	}
	if from := set[instructionsFromSetting]; from != "" {
		if values.InstructionsFrom, err = time.Parse(time.RFC3339, from); err != nil {
			return Values{}, fmt.Errorf("invalid %s %q: want one RFC 3339 time, such as 2030-01-31T09:00:00Z", instructionsFromSetting, from)
		}
	}
	if quiet, ok := set[quietCopiesSetting]; ok {
		count, err := strconv.ParseUint(quiet, 10, 31)
		if err != nil || count == 0 {
			return Values{}, fmt.Errorf("invalid %s %q: want a whole number from 1 on", quietCopiesSetting, quiet)
		}
		values.QuietCopies = int(count)
	}
	switch check := set[sourceCheckSetting]; check {
	case "", "false":
	case "true":
		values.SourceCheck = true
	default:
		return Values{}, fmt.Errorf("invalid %s %q: want true, false, or unset", sourceCheckSetting, check)
	}
	return values, nil
}

func readURLs(setting, value string) ([]string, error) {
	entries := strings.Split(value, ",")
	urls, position, reason := natsurl.Check(entries)
	if reason != "" {
		return nil, fmt.Errorf("%s entry %d: %s", setting, position, reason)
	}
	for i, entry := range entries {
		if strings.Contains(entry, "@") {
			return nil, fmt.Errorf("%s entry %d: it holds a credential, with which the NATS client would sign both logins in; %s alone gives theirs", setting, i+1, tokenFileSetting)
		}
	}
	return urls, nil
}
