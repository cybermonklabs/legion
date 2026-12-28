package envoyload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// RouteProbeSpec keeps route discovery independent of the build under test.
// Order is preference order, including any successor of the question-map route.
type RouteProbeSpec struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

func probedRoutes(program string) []RouteProbeSpec {
	if program == programDispatch {
		return []RouteProbeSpec{{Method: http.MethodGet, Path: "/api/v1/references/questions"}, {Method: http.MethodGet, Path: "/api/v2/references/questions"}}
	}
	return []RouteProbeSpec{
		{Method: http.MethodGet, Path: metricsPath},
		{Method: http.MethodPost, Path: "/v1/interests/subscribe"},
		{Method: http.MethodPost, Path: "/v1/messages/send"},
		{Method: http.MethodPost, Path: "/v1/messages/publish"},
		{Method: http.MethodPost, Path: "/v1/roles/set"},
	}
}

type RouteProbeResult struct {
	RouteProbeSpec
	Status    int    `json:"status"`
	Served    bool   `json:"served"`
	NotServed bool   `json:"not_served"`
	Error     string `json:"error,omitempty"`
}

// ProbeRoutes records every answer, including 404, rather than treating an older
// build's absent route as a transport failure. Non-404 refusals remain visible.
func ProbeRoutes(ctx context.Context, client *http.Client, baseURL string, routes []RouteProbeSpec) ([]RouteProbeResult, error) {
	if client == nil {
		client = http.DefaultClient
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	results := make([]RouteProbeResult, 0, len(routes))
	var errs []error
	for _, spec := range routes {
		if spec.Method == "" {
			spec.Method = http.MethodGet
		}
		result := RouteProbeResult{RouteProbeSpec: spec}
		rel, parseErr := url.Parse(spec.Path)
		if parseErr != nil || !strings.HasPrefix(spec.Path, "/") || rel.IsAbs() || rel.Host != "" {
			err = fmt.Errorf("route probe: invalid route %q", spec.Path)
		} else {
			var req *http.Request
			req, err = http.NewRequestWithContext(ctx, spec.Method, base.ResolveReference(rel).String(), nil)
			if err == nil {
				var response *http.Response
				response, err = client.Do(req)
				if err == nil {
					result.Status = response.StatusCode
					result.NotServed = response.StatusCode == http.StatusNotFound
					result.Served = !result.NotServed
					_, copyErr := io.Copy(io.Discard, response.Body)
					err = errors.Join(copyErr, response.Body.Close())
				}
			}
		}
		if err != nil {
			result.Error = err.Error()
			errs = append(errs, fmt.Errorf("%s %s: %w", spec.Method, spec.Path, err))
		}
		results = append(results, result)
	}
	return results, errors.Join(errs...)
}

// ResolveQuestionMapRoute picks the first configured route the build serves.
func ResolveQuestionMapRoute(results []RouteProbeResult) (string, error) {
	for _, result := range results {
		if result.Served && !result.NotServed && result.Error == "" {
			return result.Path, nil
		}
	}
	return "", errors.New("question-map route: no configured route is served")
}
