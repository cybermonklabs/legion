package config

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
)

// NativeNATSURLsVariable names the setting of Dispatch's second set of NATS servers, the one that native
// agents connect to.
const NativeNATSURLsVariable = "DISPATCH_NATIVE_NATS_URLS"

// NativeNATSURLs is the checked list that NativeNATSURLsVariable holds, and nil where it is unset. Every part
// of Dispatch that reaches native agents dials these servers, with the login of Dispatch's other connections.
func NativeNATSURLs(lookup func(string) (string, bool)) ([]string, error) {
	raw, set := lookup(NativeNATSURLsVariable)
	if !set {
		return nil, nil
	}
	urls, err := natsURLs(raw)
	if err != nil {
		return nil, fmt.Errorf("%s %w (expected a comma-separated list of NATS URLs)", NativeNATSURLsVariable, err)
	}
	if _, position, why := natsurl.Check(urls); why != "" {
		return nil, fmt.Errorf("%s: NATS server URL %d of %d cannot be read: %s", NativeNATSURLsVariable, position, len(urls), why)
	}
	return urls, nil
}
