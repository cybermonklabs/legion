package statetoken

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const URLsVariable = "DISPATCH_LEGION_STATE_TOKEN_URLS"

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

type Binding struct {
	Project, URL string
}

func Format(bindings []Binding) string {
	entries := make([]string, len(bindings))
	for i, binding := range bindings {
		entries[i] = binding.Project + "=" + binding.URL
	}
	return strings.Join(entries, ",")
}

func Parse(value string) (map[string]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	projectKey := regexp.MustCompile(contracts.ProjectKeyPattern)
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
