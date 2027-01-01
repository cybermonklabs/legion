// Package settingurl holds Dispatch's rules for a setting whose value is a URL, which Dispatch's
// startup and the deployment component both apply.
package settingurl

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natsurl"
)

// CredentialRefusal is the rule that raw, the URL of what in the setting named setting, breaks,
// or nil: it holds no user name, password, query or fragment. An unparsable URL is left to the
// caller.
func CredentialRefusal(setting, what, raw string) error {
	parsed, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil
	case parsed.User != nil:
		return fmt.Errorf("%s cannot be read: it holds a user name or a password, which %s has none of", setting, what)
	case natsurl.UserinfoPastHost(parsed):
		return errors.New(setting + " cannot be read: " + natsurl.UserinfoPastHostReason)
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#"):
		return fmt.Errorf("%s cannot be read: it holds a query or a fragment, which %s has none of", setting, what)
	}
	return nil
}

// HTTP reads raw, the URL of what in the setting named setting: an absolute http(s) URL that
// CredentialRefusal accepts. It returns the URL without a trailing slash.
func HTTP(setting, what, raw string) (string, error) {
	if err := CredentialRefusal(setting, what, raw); err != nil {
		return "", err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%s=%q (expected an absolute http(s) URL)", setting, redact.URL(raw))
	}
	return strings.TrimSuffix(raw, "/"), nil
}
