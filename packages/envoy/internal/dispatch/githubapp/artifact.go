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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
)

func (c *Client) ArtifactZip(ctx context.Context, token, owner, repo string, id, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	if _, held := ctx.Value(heldRepositoryKey{}).(heldRepository); held {
		return nil, 0, nil, fmt.Errorf("artifact %d of %s/%s: %w", id, owner, repo, ErrHeldArtifactDownload)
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

func withoutLocation(err error) error {
	var located *url.Error
	if errors.As(err, &located) {
		return ShownErr(located.Err)
	}
	return ShownErr(err)
}

const artifactStorageEndpoint = "GET <artifact storage>"
