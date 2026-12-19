package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	openDocsLoggingDefaultAPI  = "https://logging.googleapis.com"
	openDocsLoggingPageSize    = 1000
	openDocsLoggingDefaultPace = 2 * time.Second
	// Cloud Logging's read quota is a count a minute that every reader of the project shares, so
	// the retries' backoff (openDocsRetryDelay: 1 s, doubling, at most 60 s) spans more than two
	// minutes.
	openDocsLoggingMaxRetries = 8
)

// openDocsLogFilter builds a Cloud Logging filter for Dispatch document-socket lines.
// Both open-docs-day and open-docs-series reuse it.
type openDocsLogFilter struct {
	Namespace string
	Container string
	RunID     string
	From      time.Time
	To        time.Time
}

// String renders the Cloud Logging filter expression.
func (f openDocsLogFilter) String() string {
	parts := []string{
		`resource.type="k8s_container"`,
		fmt.Sprintf(`resource.labels.namespace_name=%q`, f.Namespace),
		fmt.Sprintf(`resource.labels.container_name=%q`, f.Container),
	}
	if f.RunID != "" {
		parts = append(parts, fmt.Sprintf(`labels."k8s-pod/dispatch-loadtest/run"=%q`, f.RunID))
	}
	parts = append(parts,
		`(textPayload:"route=/ws/doc/{room}" OR jsonPayload.route="/ws/doc/{room}")`,
		fmt.Sprintf(`timestamp>=%q`, f.From.UTC().Format(time.RFC3339Nano)),
		fmt.Sprintf(`timestamp<%q`, f.To.UTC().Format(time.RFC3339Nano)),
	)
	return strings.Join(parts, " AND ")
}

// openDocsValidateView checks that view has the whole Cloud Logging view shape:
// projects/<project>/locations/global/buckets/<bucket>/views/<view>.
func openDocsValidateView(view string) error {
	parts := strings.Split(view, "/")
	if len(parts) != 8 ||
		parts[0] != "projects" || parts[1] == "" ||
		parts[2] != "locations" || parts[3] != "global" ||
		parts[4] != "buckets" || parts[5] == "" ||
		parts[6] != "views" || parts[7] == "" {
		return fmt.Errorf("invalid -view %q: expected projects/<project>/locations/global/buckets/<bucket>/views/<view>", view)
	}
	for _, p := range parts {
		if strings.ContainsAny(p, " \t\r\n") {
			return fmt.Errorf("invalid -view %q: whitespace in view name", view)
		}
	}
	return nil
}

// openDocsLogReadParams names the source and filter for a Cloud Logging entries:list read.
type openDocsLogReadParams struct {
	Project string
	View    string
	openDocsLogFilter
}

// openDocsLoggingClient reads Dispatch access lines from Cloud Logging's entries:list API.
type openDocsLoggingClient struct {
	API       string
	Pace      time.Duration
	KeepLines bool
}

type openDocsLogListRequest struct {
	ResourceNames []string `json:"resourceNames"`
	Filter        string   `json:"filter"`
	OrderBy       string   `json:"orderBy"`
	PageSize      int      `json:"pageSize"`
	PageToken     string   `json:"pageToken,omitempty"`
}

type openDocsLogListResponse struct {
	Entries       []openDocsLogEntry `json:"entries"`
	NextPageToken string             `json:"nextPageToken"`
}

// openDocsLogEntry is one Cloud Logging entry: a line of the JSON form is its jsonPayload, one of
// the text form its textPayload.
type openDocsLogEntry struct {
	TextPayload string          `json:"textPayload"`
	JSONPayload json.RawMessage `json:"jsonPayload"`
	Timestamp   string          `json:"timestamp"`
	Resource    struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
}

// payload is the entry's line: its jsonPayload where it has one, else its textPayload.
func (e openDocsLogEntry) payload() string {
	if len(e.JSONPayload) > 0 {
		return string(e.JSONPayload)
	}
	return e.TextPayload
}

type openDocsLogDedupKey struct {
	timestamp string
	pod       string
	text      string
}

func (c *openDocsLoggingClient) read(ctx context.Context, p openDocsLogReadParams) (openDocsLineReadResult, error) {
	var resourceNames []string
	if p.View != "" {
		if err := openDocsValidateView(p.View); err != nil {
			return openDocsLineReadResult{}, err
		}
		resourceNames = []string{p.View}
	} else {
		if p.Project == "" {
			return openDocsLineReadResult{}, fmt.Errorf("-project is required when reading Cloud Logging without -view")
		}
		resourceNames = []string{"projects/" + p.Project}
	}

	base, ts, err := openDocsGoogleBaseAndToken(ctx, c.API, openDocsLoggingDefaultAPI)
	if err != nil {
		return openDocsLineReadResult{}, err
	}

	httpClient := &http.Client{Timeout: 2 * time.Minute}
	filter := p.openDocsLogFilter.String()
	endpoint := base + "/v2/entries:list"
	seen := make(map[openDocsLogDedupKey]struct{})
	var res openDocsLineReadResult
	var pageToken string
	var lastReq time.Time

	for {
		if !lastReq.IsZero() && c.Pace > 0 {
			if wait := c.Pace - time.Since(lastReq); wait > 0 {
				if !sleepUntil(ctx, time.Now().Add(wait)) {
					return openDocsLineReadResult{}, ctx.Err()
				}
			}
		}

		reqBody, err := json.Marshal(openDocsLogListRequest{
			ResourceNames: resourceNames,
			Filter:        filter,
			OrderBy:       "timestamp asc",
			PageSize:      openDocsLoggingPageSize,
			PageToken:     pageToken,
		})
		if err != nil {
			return openDocsLineReadResult{}, fmt.Errorf("marshal entries:list request: %w", err)
		}

		var page openDocsLogListResponse
		err = openDocsGoogleCall(ctx, httpClient, ts, openDocsLoggingMaxRetries, "cloud logging entries:list", "cloud logging", func() (*http.Request, error) {
			lastReq = time.Now()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		}, &page)
		if err != nil {
			return openDocsLineReadResult{}, err
		}

		for _, entry := range page.Entries {
			pod := entry.Resource.Labels["pod_name"]
			payload := entry.payload()
			sock, ok, err := openDocsParseAccessLine(entry.Timestamp, pod, payload)
			if err != nil {
				return openDocsLineReadResult{}, err
			}
			if !ok {
				continue
			}
			var el openDocsExtractLine
			if c.KeepLines {
				el = openDocsSocketToExtract(sock, entry.Timestamp)
			}
			key := openDocsLogDedupKey{
				timestamp: entry.Timestamp,
				pod:       pod,
				text:      payload,
			}
			_, dup := seen[key]
			if !dup {
				seen[key] = struct{}{}
			}
			res.add(sock, el, c.KeepLines, dup)
		}
		if page.NextPageToken == "" {
			break
		}
		if page.NextPageToken == pageToken {
			return openDocsLineReadResult{}, fmt.Errorf("cloud logging entries:list repeated page token")
		}
		pageToken = page.NextPageToken
	}

	return res, nil
}
