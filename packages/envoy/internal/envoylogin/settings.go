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
	withoutCipherSetting   = "ENVOY_LOGIN_WITHOUT_CIPHER"
	metricsListenSetting   = "ENVOY_LOGIN_METRICS_LISTEN_ADDR"

	judgeMode            = "judge"
	answerMode           = "answer"
	defaultMetricsListen = "127.0.0.1:13392"
)

// Settings are what the program is started with.
type Settings struct {
	Login             config.NATSLogin
	CipherURL         string
	CipherTokenFile   string
	DatabaseID        string
	HubKeys           HubKeys
	MetricsListenAddr string
	WithoutCipher     bool
}

// HubKeys are the public keys of the login in the hub's file.
type HubKeys struct{ User, Issuer, XKey string }

// Load reads the program's settings. Each error names the setting that it is about.
func Load(getenv func(string) string) (Settings, error) {
	switch mode := trimmed(getenv, modeSetting); mode {
	case judgeMode:
	case "":
		return Settings{}, fmt.Errorf("%s is not set: this release has %s alone, and a later one has %s", modeSetting, judgeMode, answerMode)
	case answerMode:
		return Settings{}, fmt.Errorf("%s is %s, which a later release has: this one has %s alone", modeSetting, answerMode, judgeMode)
	default:
		return Settings{}, fmt.Errorf("%s must be %s, got %q", modeSetting, judgeMode, mode)
	}
	settings := Settings{MetricsListenAddr: trimmed(getenv, metricsListenSetting)}
	switch without := trimmed(getenv, withoutCipherSetting); without {
	case "", "false":
	case "true":
		settings.WithoutCipher = true
	default:
		return Settings{}, fmt.Errorf("%s must be true or false, got %q", withoutCipherSetting, without)
	}
	for _, needed := range []struct {
		setting string
		value   *string
		mayMiss bool
	}{
		{cipherURLSetting, &settings.CipherURL, false},
		{cipherTokenFileSetting, &settings.CipherTokenFile, false},
		{databaseIDSetting, &settings.DatabaseID, settings.WithoutCipher},
	} {
		if *needed.value = trimmed(getenv, needed.setting); *needed.value == "" && !needed.mayMiss {
			return Settings{}, notSet(needed.setting)
		}
	}
	if address, err := url.Parse(settings.CipherURL); err != nil || address.Host == "" || address.Scheme != "http" && address.Scheme != "https" {
		return Settings{}, fmt.Errorf("%s must be an http or https URL with a host", cipherURLSetting)
	}
	if id, err := uuid.Parse(settings.DatabaseID); settings.DatabaseID != "" && (err != nil || id.String() != settings.DatabaseID) {
		return Settings{}, fmt.Errorf("%s must be the id of the NATS login's database, which the broker logs at its start and %s migrate prints, got %q", databaseIDSetting, programName, settings.DatabaseID)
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
	return settings, nil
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
