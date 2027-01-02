package envoylogin

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
)

const (
	modeSetting            = "ENVOY_LOGIN_MODE"
	cipherURLSetting       = "ENVOY_LOGIN_CIPHER_URL"
	cipherTokenFileSetting = "ENVOY_LOGIN_CIPHER_TOKEN_FILE"
	databaseIDSetting      = "ENVOY_LOGIN_DATABASE_ID"
	hubKeysSetting         = "ENVOY_LOGIN_HUB_KEYS"
	metricsListenSetting   = "ENVOY_LOGIN_METRICS_LISTEN_ADDR"

	exchangeTokenFileSetting = "ENVOY_LOGIN_EXCHANGE_TOKEN_FILE"
	cipherPublicURLSetting   = "ENVOY_LOGIN_CIPHER_PUBLIC_URL"
	withoutCutSetting        = "ENVOY_LOGIN_WITHOUT_CUT"

	judgeMode            = "judge"
	answerMode           = "answer"
	defaultMetricsListen = "127.0.0.1:13392"
)

// Settings are what the program is started with. Answers is the mode answer, and else the program judges. A judge uses
// neither ExchangeTokenFile nor CipherPublicURL.
type Settings struct {
	Answers           bool
	Login             config.NATSLogin
	CipherURL         string
	CipherPublicURL   string
	CipherTokenFile   string
	ExchangeTokenFile string
	DatabaseID        string
	HubKeys           HubKeys
	MetricsListenAddr string
}

// HubKeys are the public keys of the login in the hub's file.
type HubKeys struct{ User, Issuer, XKey string }

// Load reads the program's settings. Each error names the setting that it is about.
func Load(getenv func(string) string) (Settings, error) {
	mode := trimmed(getenv, modeSetting)
	if mode != judgeMode && mode != answerMode {
		return Settings{}, fmt.Errorf("%s must be %s or %s, got %q", modeSetting, judgeMode, answerMode, mode)
	}
	settings := Settings{Answers: mode == answerMode, MetricsListenAddr: trimmed(getenv, metricsListenSetting)}
	for _, given := range []struct {
		setting string
		value   *string
		needed  bool
	}{
		{cipherURLSetting, &settings.CipherURL, true},
		{cipherTokenFileSetting, &settings.CipherTokenFile, true},
		{databaseIDSetting, &settings.DatabaseID, true},
		{cipherPublicURLSetting, &settings.CipherPublicURL, settings.Answers},
		{exchangeTokenFileSetting, &settings.ExchangeTokenFile, settings.Answers},
	} {
		if *given.value = trimmed(getenv, given.setting); *given.value == "" && given.needed {
			return Settings{}, notSet(given.setting)
		}
	}
	if !webAddress(settings.CipherURL) {
		return Settings{}, notWebAddress(cipherURLSetting)
	}
	if settings.CipherPublicURL != "" && !webAddress(settings.CipherPublicURL) {
		return Settings{}, notWebAddress(cipherPublicURLSetting)
	}
	if id, err := uuid.Parse(settings.DatabaseID); err != nil || id.String() != settings.DatabaseID {
		return Settings{}, fmt.Errorf("%s must be the id that the broker logs of the NATS login's database at its start, got %q", databaseIDSetting, settings.DatabaseID)
	}
	var err error
	if settings.HubKeys, err = parseHubKeys(trimmed(getenv, hubKeysSetting)); err != nil {
		return Settings{}, err
	}
	if settings.MetricsListenAddr == "" {
		settings.MetricsListenAddr = defaultMetricsListen
	}
	if _, _, err := net.SplitHostPort(settings.MetricsListenAddr); err != nil {
		return Settings{}, fmt.Errorf("%s must be <address>:<port>: %w", metricsListenSetting, err)
	}
	if settings.Login, err = config.LoadNATSLogin(getenv); err != nil {
		return Settings{}, err
	}
	if err := natslogin.RefuseSettings(settings.Login.NATS.SessionPaths); err != nil {
		return Settings{}, err
	}
	withoutCut, err := wordOnTheCut(getenv)
	if err != nil {
		return Settings{}, err
	}
	if cuts := settings.Login.NATS.ServerNames != nil; settings.Answers && cuts == withoutCut {
		return Settings{}, fmt.Errorf("with %s the program needs either BROKER_NATS_SERVER_NAMES, by which it learns which pods and accounts have ended, or %s=true, which says that this stack ends none: it has %s", answerMode, withoutCutSetting, map[bool]string{true: "both", false: "neither"}[cuts])
	}
	return settings, nil
}

func wordOnTheCut(getenv func(string) string) (without bool, err error) {
	switch word := trimmed(getenv, withoutCutSetting); word {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q", withoutCutSetting, word)
	}
}

func webAddress(value string) bool {
	address, err := url.Parse(value)
	return err == nil && address.Host != "" && (address.Scheme == "http" || address.Scheme == "https")
}

func notWebAddress(setting string) error {
	return fmt.Errorf("%s must be an http or https URL with a host", setting)
}

func trimmed(getenv func(string) string, setting string) string {
	return strings.TrimSpace(getenv(setting))
}

func notSet(setting string) error { return fmt.Errorf("%s is not set", setting) }

func parseHubKeys(value string) (HubKeys, error) {
	if value == "" {
		return HubKeys{}, notSet(hubKeysSetting)
	}
	var keys HubKeys
	parts := []struct {
		name  string
		key   *string
		valid func(string) bool
	}{
		{"user", &keys.User, nkeys.IsValidPublicUserKey},
		{"issuer", &keys.Issuer, nkeys.IsValidPublicAccountKey},
		{"xkey", &keys.XKey, nkeys.IsValidPublicCurveKey},
	}
	fields := strings.Split(value, ",")
	for _, part := range parts {
		for _, field := range fields {
			if name, key, _ := strings.Cut(strings.TrimSpace(field), "="); name == part.name {
				*part.key = key
			}
		}
		if !part.valid(*part.key) || len(fields) != len(parts) {
			return HubKeys{}, fmt.Errorf("%s must be user=U...,issuer=A...,xkey=X..., the public keys of the login in the hub's file, each once: its %s is no such key, or it has another number of them", hubKeysSetting, part.name)
		}
	}
	return keys, nil
}
