// Package statetoken holds the two string rules a project's Legion state reader token is bound by,
// with no dependency on Dispatch's runtime, so the envoy-infra component that writes the binding
// and the Dispatch server that reads it share them: the form of a daemon URL (StateURL) and the
// form of DISPATCH_LEGION_STATE_TOKEN_URLS (Parse, Format).
package statetoken

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/redact"
)

// URLsVariable names the setting that binds each project's read-only bearer
// (DISPATCH_LEGION_STATE_TOKEN_DIR) to the one daemon URL a whole read presents it to: comma-separated
// KEY=URL entries (Parse, Format).
const URLsVariable = "DISPATCH_LEGION_STATE_TOKEN_URLS"

// projectKey is a whole Dispatch project key (contracts.ProjectKeyPattern).
var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// StateURL is raw as a Legion setting's state_url is stored, trimmed and its trailing slash
// dropped, or, with "", why raw cannot be one: the daemon base URL every call Dispatch makes to a
// daemon puts a fixed path after, so an absolute http(s) URL with a host and no path, carrying no
// user, password, query or fragment, the rule DISPATCH_AGENT_SECRETS_URL is held to. Its host holds
// no ',' or '=', the separators of URLsVariable, so every URL it takes is one entry there. The
// setting's route (api's legionStateURL), URLsVariable and the envoy-infra component's
// legionStateTokens all take a daemon URL by it, so a bound URL and a setting's are compared as the
// same string.
func StateURL(raw string) (stateURL, refusal string) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", "is required"
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
		return "", "must be an absolute http(s) URL with a host and no path"
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", "must carry no user, password, query or fragment"
	}
	if strings.ContainsAny(parsed.Host, ",=") {
		return "", "must have a host with no ',' or '='"
	}
	return trimmed, ""
}

// Binding is one entry of URLsVariable: the daemon URL project's read-only bearer is bound to.
type Binding struct {
	Project, URL string
}

// Format is the URLsVariable value of bindings, in their order, each URL as StateURL stores it.
// The caller has taken each project key and URL by Parse's rules, so Parse reads the value back
// as the same bindings.
func Format(bindings []Binding) string {
	entries := make([]string, len(bindings))
	for i, binding := range bindings {
		entries[i] = binding.Project + "=" + binding.URL
	}
	return strings.Join(entries, ",")
}

// Parse reads URLsVariable: comma-separated KEY=URL entries, each binding the read-only bearer of
// project KEY to the daemon URL, taken as a Legion setting's state_url is stored (StateURL), since
// a read compares it with the setting's URL as it is. A value of nothing but whitespace is unset.
// An entry that is not KEY=URL, whose KEY is no Dispatch project key or is named by another entry,
// or whose URL StateURL refuses, refuses the start, naming the entry by its position, and its URL by
// its value where redact.URL prints it.
func Parse(value string) (map[string]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	urls := make(map[string]string, len(entries))
	for i, entry := range entries {
		key, raw, found := strings.Cut(strings.TrimSpace(entry), "=")
		if !found {
			return nil, fmt.Errorf("%s entry %d of %d is not KEY=URL", URLsVariable, i+1, len(entries))
		}
		if !projectKey.MatchString(key) {
			return nil, fmt.Errorf("%s entry %d of %d names %q, which is no Dispatch project key", URLsVariable, i+1, len(entries), key)
		}
		if _, named := urls[key]; named {
			return nil, fmt.Errorf("%s names %s twice: one daemon URL is bound to each project's token", URLsVariable, key)
		}
		stateURL, refusal := StateURL(raw)
		if refusal != "" {
			return nil, fmt.Errorf("%s entry %d of %d binds %s to %q: a Legion setting's state_url %s",
				URLsVariable, i+1, len(entries), key, redact.URL(strings.TrimSpace(raw)), refusal)
		}
		urls[key] = stateURL
	}
	return urls, nil
}
