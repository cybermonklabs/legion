package pushstore

import (
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/weborigin"
)

var endpointRefused = errors.New("endpoint does not name an allowed push service")

// AllowedEndpoint is shared by registration and delivery so removing an extra origin also stops
// sends to subscriptions that were saved while it was allowed. Its error never names the endpoint.
// It takes http to localhost in lower case alone, since net/http sends any other spelling to HTTP_PROXY.
func AllowedEndpoint(endpoint string, extraOrigins []string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || strings.Contains(endpoint, "#") || strings.HasSuffix(u.Host, ":") {
		return endpointRefused
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return endpointRefused
	}
	port := u.Port()
	if port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return endpointRefused
		}
	}
	switch u.Scheme {
	case "https":
		if port == "" || port == "443" {
			switch host {
			case "fcm.googleapis.com", "web.push.apple.com", "updates.push.services.mozilla.com":
				return nil
			}
			if strings.HasSuffix(host, ".push.apple.com") || strings.HasSuffix(host, ".notify.windows.com") {
				return nil
			}
		}
	case "http":
		addr, _ := netip.ParseAddr(host)
		if u.Hostname() != "localhost" && !addr.Unmap().IsLoopback() {
			return endpointRefused
		}
	default:
		return endpointRefused
	}
	authority := weborigin.WithoutDefaultPort(u.Scheme, strings.ToLower(u.Host))
	if !slices.Contains(extraOrigins, u.Scheme+"://"+authority) {
		return endpointRefused
	}
	return nil
}
