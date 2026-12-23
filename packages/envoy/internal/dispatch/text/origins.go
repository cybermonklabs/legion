package text

import (
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/weborigin"
)

type Origins struct {
	urls []*url.URL
	key  string
}

func NewOrigins(canonical string, others ...string) Origins {
	return parseOrigins(append([]string{canonical}, others...))
}

func ServerOrigins(canonical string, served, former []string) Origins {
	raw := make([]string, 0, 1+len(served)+len(former))
	raw = append(raw, strings.TrimSuffix(canonical, "/"))
	raw = append(raw, served...)
	return parseOrigins(append(raw, former...))
}

func parseOrigins(raw []string) Origins {
	var origins Origins
	var key strings.Builder
	for _, value := range raw {
		parsed, err := url.Parse(value)
		if value == "" || err != nil || parsed.Scheme == "" || parsed.Host == "" {
			continue
		}
		origins.urls = append(origins.urls, parsed)
		key.WriteString(parsed.String())
		key.WriteByte('\n')
	}
	origins.key = key.String()
	return origins
}

func (o Origins) Key() string { return o.key }

func (o Origins) base(page *url.URL) *url.URL {
	host := weborigin.WithoutDefaultPort(page.Scheme, page.Host)
	for _, origin := range o.urls {
		if strings.EqualFold(page.Scheme, origin.Scheme) && strings.EqualFold(host, weborigin.WithoutDefaultPort(origin.Scheme, origin.Host)) {
			return origin
		}
	}
	return nil
}

func (o Origins) Canonical() string {
	if len(o.urls) == 0 {
		return ""
	}
	return o.urls[0].String()
}

func (o Origins) Hosts() []string {
	hosts := make([]string, 0, len(o.urls))
	for _, origin := range o.urls {
		hosts = append(hosts, strings.ToLower(origin.Hostname()))
	}
	return hosts
}
