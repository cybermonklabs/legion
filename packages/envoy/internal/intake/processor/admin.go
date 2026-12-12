package processor

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/held"
)

// VisitHeldRecords streams the complete consumer-free, leader-answered listing
// without retaining the population or locking the scheduler's refresh.
func (p *Processor) VisitHeldRecords(ctx context.Context, visit func(held.Record) error) error {
	return p.heldStore.Visit(ctx, visit)
}

// HookDeliveries reads one page through the listed hook's App profile grant. It deliberately
// bypasses the paginating/rate-retrying GitHub client: even a refusal is GitHub's answer to the
// operator, and neither a redirect nor a Link permits a second upstream call.
func (p *Processor) HookDeliveries(ctx context.Context, id string, query url.Values) (*http.Response, error) {
	if _, listed := p.config.Hooks.Lookup(id); !listed {
		return nil, admin.ErrUnlistedHook
	}
	if p.adminGitHub == nil {
		return nil, cipherclient.ErrNoGrant
	}
	page := url.Values{}
	for _, name := range []string{"cursor", "per_page"} {
		if values, supplied := query[name]; supplied {
			page[name] = values
		}
	}
	target := strings.TrimRight(p.config.GitHubAPI, "/") + "/app/hook/deliveries"
	if len(page) > 0 {
		target += "?" + page.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	return p.adminGitHub.RoundTrip(request)
}

// OpenAdmin attaches the loopback operator port to the metrics server's lifecycle. The lock
// prevents an in-flight boot from opening it after Stop has already closed the ports.
func (s *Server) OpenAdmin(listen string, p *Processor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return context.Canceled
	}
	opened := admin.NewServer(listen, p)
	if err := opened.Open(); err != nil {
		return err
	}
	s.admin = opened
	go func() {
		for err := range opened.Errors() {
			s.errors <- err
		}
	}()
	return nil
}
