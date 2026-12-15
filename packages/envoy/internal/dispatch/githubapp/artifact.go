package githubapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
)

// ArtifactZip reads the zip of Actions artifact id of owner/repo with GitHub's download of it
// (`GET /repos/{owner}/{repo}/actions/artifacts/{id}/zip`, under an installation token that reads
// actions), which GitHub answers with a redirect to a URL of its storage that lasts a minute, on
// another host. The token goes to GitHub alone: this read follows no redirect through the client's
// http, which would, but asks storage for the location GitHub names with a request of its own that
// carries no Authorization header. Go drops the header on a redirect only to a host that is
// neither the first one nor a subdomain of it, and compares hosts without their ports
// (net/http's shouldCopyHeaderOnRedirect), so it would hand the token to a storage that shares
// GitHub's host, as a stand-in on the loopback address does.
//
// Where GitHub redirects, the answer is storage's: its body, read within limit (a body past limit
// is a *ResponseTooLargeError), at status 200, with its header. Any other status of storage's is
// an error, as is a redirect of storage's own. Where GitHub answers anything but a redirect, its
// answer is returned as Read returns one, body, status and header with no error, for the caller to
// read: GitHub answers 404 for an artifact it does not hold or a repository the installation
// cannot see, 410 for an artifact past its retention, and 403 for a refusal or a rate limit
// (RateLimit). A 2xx of GitHub's own is an error, since GitHub's download answers with a
// redirect, and so is a redirect that names no location.
//
// Both requests make one round trip. The GitHub request goes through the REST transport,
// so it obeys the shared hold and records the attempt and any rate limit. Neither request
// uses http.Client.Do, which can quote a malformed Location before CheckRedirect runs.
// Storage receives no Authorization, does not use an API budget, and may not redirect.
// Errors name the artifact, not the signed storage URL.
func (c *Client) ArtifactZip(ctx context.Context, token, owner, repo string, id, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	target := c.base + RepoPath(owner, repo) + "/actions/artifacts/" + strconv.FormatInt(id, 10) + "/zip"
	call, err := c.newRESTRequest(ctx, http.MethodGet, target, token, restOptions{
		scope: c.TokenScope(token), limit: responseLimit, raw: true, oneTrip: true,
	}, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	defer call.close()
	response, err := c.http.Transport.RoundTrip(call.request)
	var data []byte
	if response != nil {
		defer func() { _ = response.Body.Close() }()
		if call.answer == nil {
			data, err = io.ReadAll(response.Body)
		}
	}
	body, status, header, err := call.result(response, data, err)
	if err != nil {
		return body, status, header, err
	}
	switch status / 100 {
	case 2:
		return nil, 0, nil, fmt.Errorf("GET %s: GitHub answered %s, not a redirect to the artifact's storage", ShownBody(target), StatusText(status, body))
	case 3:
	default:
		return body, status, header, nil
	}
	what := fmt.Sprintf("artifact %d of %s/%s", id, owner, repo)
	named := header.Get("Location")
	if named == "" {
		return nil, 0, nil, fmt.Errorf("GET %s: GitHub answered %s naming no location of the artifact's storage", ShownBody(target), StatusText(status, ""))
	}
	location, err := call.request.URL.Parse(named)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("GitHub named a storage location for %s that does not parse: %w", what, withoutLocation(err))
	}
	return c.fromStorage(ctx, what, location.String(), limit)
}

// fromStorage asks storage for location, where GitHub redirected the download of what, with a
// request that carries no Authorization header, with its own call timeout. Only a 200 within
// the bound is accepted. An error names the artifact and, if available, the status.
func (c *Client) fromStorage(ctx context.Context, what, location string, limit int64) ([]byte, int, http.Header, error) {
	bounded, cancel := c.requestDeadline.WithTimeout(clock.Real(), githubrate.WithoutCounting(ctx), c.callTimeout())
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodGet, location, nil)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("ask storage for %s: %w", what, withoutLocation(err))
	}
	response, err := c.http.Transport.RoundTrip(request)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("ask storage for %s: %w", what, withoutLocation(err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, 0, nil, fmt.Errorf("ask storage for %s: storage answered %s", what, StatusText(response.StatusCode, ""))
	}
	if response.ContentLength > limit {
		return nil, 0, nil, fmt.Errorf("ask storage for %s: %w", what, &ResponseTooLargeError{Limit: limit, Endpoint: artifactStorageEndpoint})
	}
	var body bytes.Buffer
	if response.ContentLength > 0 {
		body.Grow(int(response.ContentLength) + bytes.MinRead)
	}
	if _, err := body.ReadFrom(io.LimitReader(response.Body, limit+1)); err != nil {
		return nil, 0, nil, fmt.Errorf("read storage's answer for %s: %w", what, withoutLocation(err))
	}
	if int64(body.Len()) > limit {
		return nil, 0, nil, fmt.Errorf("ask storage for %s: %w", what, &ResponseTooLargeError{Limit: limit, Endpoint: artifactStorageEndpoint})
	}
	return body.Bytes(), response.StatusCode, response.Header, nil
}

// withoutLocation is err as ShownErr shows it, less the URL a *url.Error quotes: a storage
// location's query is the signature that grants its read, and an error is logged, and noted where
// GET /healthz serves it to whoever reaches it.
func withoutLocation(err error) error {
	var located *url.Error
	if errors.As(err, &located) {
		return ShownErr(located.Err)
	}
	return ShownErr(err)
}

const artifactStorageEndpoint = "GET <artifact storage>"
