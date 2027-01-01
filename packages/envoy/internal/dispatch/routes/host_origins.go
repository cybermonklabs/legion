package routes

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/weborigin"
)

type hostOrigins struct {
	canonical      string
	served, former []tableOrigin
	origins        []string
}

type tableOrigin struct {
	origin string
	url    *url.URL
}

func (o tableOrigin) servesHost(host string) bool {
	return weborigin.SameHost(o.url, &url.URL{Scheme: o.url.Scheme, Host: host})
}

func (o tableOrigin) namesHost(host string) bool {
	return weborigin.SameHostName(o.url, &url.URL{Host: host})
}

func newHostOrigins(serverURL string, served, former []string) (hostOrigins, error) {
	var table hostOrigins
	if parsed, err := url.Parse(serverURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		table.canonical = parsed.Scheme + "://" + parsed.Host
	}
	if len(served) == 0 && len(former) == 0 {
		return table, nil
	}
	if table.canonical == "" {
		return hostOrigins{}, fmt.Errorf("ServedOrigins and FormerOrigins need a ServerURL, the canonical origin each is beside")
	}
	var err error
	if table.served, err = tableOrigins("ServedOrigins", served); err != nil {
		return hostOrigins{}, err
	}
	if table.former, err = tableOrigins("FormerOrigins", former); err != nil {
		return hostOrigins{}, err
	}
	table.origins = make([]string, 0, 1+len(served)+len(former))
	table.origins = append(table.origins, table.canonical)
	for _, address := range slices.Concat(table.served, table.former) {
		table.origins = append(table.origins, address.origin)
	}
	return table, nil
}

func PasskeyOrigins(serverURL string, served []string) ([]string, error) {
	table, err := newHostOrigins(serverURL, served, nil)
	if err != nil {
		return nil, err
	}
	if len(table.origins) != 0 {
		return table.origins, nil
	}
	if table.canonical == "" {
		return nil, nil
	}
	return []string{table.canonical}, nil
}

func tableOrigins(name string, entries []string) ([]tableOrigin, error) {
	origins := make([]tableOrigin, 0, len(entries))
	for index, entry := range entries {
		parsed, err := weborigin.Parse(entry)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d of %d: %w", name, index+1, len(entries), err)
		}
		origins = append(origins, tableOrigin{origin: parsed.String(), url: parsed})
	}
	return origins, nil
}

func (o hostOrigins) publicOrigin(req *http.Request) string {
	if o.atFormer(req) {
		return ""
	}
	for _, served := range o.served {
		if served.servesHost(req.Host) {
			return served.origin
		}
	}
	if o.canonical != "" {
		return o.canonical
	}
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + req.Host
}

func (o hostOrigins) callbackURL(req *http.Request) string {
	if o.canonical != "" { // CONTROL: build the callback from the canonical address alone
		return o.canonical + "/auth/callback"
	}
	return o.publicOrigin(req) + "/auth/callback"
}

func (o hostOrigins) serves(origin string) bool {
	if o.canonical == "" {
		return false
	}
	return origin == o.canonical || slices.ContainsFunc(o.served, func(served tableOrigin) bool { return served.origin == origin })
}

func (o hostOrigins) atFormer(req *http.Request) bool {
	return slices.ContainsFunc(o.former, func(former tableOrigin) bool { return former.namesHost(req.Host) })
}
