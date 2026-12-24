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
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
)

func (c *Client) ArtifactZip(ctx context.Context, token, owner, repo string, id, limit int64) ([]byte, int, http.Header, error) {
	what := fmt.Sprintf("artifact %d of %s/%s", id, owner, repo)
	location, body, status, header, err := c.storageRedirect(ctx, token, RepoPath(owner, repo)+"/actions/artifacts/"+strconv.FormatInt(id, 10)+"/zip", "artifact", what)
	if location == "" {
		return body, status, header, err
	}
	return c.fromStorage(ctx, what, location, limit)
}

// storageRedirect asks GitHub for path under the token, whose answer is a redirect to the storage
// that holds a noun's bytes, and answers the location the redirect names. An answer of 2xx, or a
// redirect that names no location, is an error; any other answer GitHub gives is returned with an
// empty location, as GitHub gave it, for the caller to judge.
func (c *Client) storageRedirect(ctx context.Context, token, path, noun, what string) (string, []byte, int, http.Header, error) {
	if c == nil {
		return "", nil, 0, nil, ErrNoAppKey
	}
	target := c.base + path
	call, err := c.newRESTRequest(ctx, http.MethodGet, target, token, restOptions{
		scope: c.TokenScope(token), limit: responseLimit, raw: true, oneTrip: true,
	}, nil)
	if err != nil {
		return "", nil, 0, nil, err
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
		return "", body, status, header, err
	}
	switch status / 100 {
	case 2:
		return "", nil, 0, nil, fmt.Errorf("GET %s: GitHub answered %s, not a redirect to the %s's storage", ShownBody(target), StatusText(status, body), noun)
	case 3:
	default:
		return "", body, status, header, nil
	}
	named := header.Get("Location")
	if named == "" {
		return "", nil, 0, nil, fmt.Errorf("GET %s: GitHub answered %s naming no location of the %s's storage", ShownBody(target), StatusText(status, ""), noun)
	}
	location, err := call.request.URL.Parse(named)
	if err != nil {
		return "", nil, 0, nil, fmt.Errorf("GitHub named a storage location for %s that does not parse: %w", what, withoutLocation(err))
	}
	return location.String(), nil, 0, nil, nil
}

func (c *Client) fromStorage(ctx context.Context, what, location string, limit int64) ([]byte, int, http.Header, error) {
	var body bytes.Buffer
	header, err := c.visitStorage(ctx, what, location, artifactStorageEndpoint, limit, c.callTimeout(), func(response *http.Response, read io.Reader) error {
		if response.ContentLength > 0 {
			body.Grow(int(response.ContentLength) + bytes.MinRead)
		}
		_, err := body.ReadFrom(read)
		return err
	})
	if err != nil {
		return nil, 0, nil, err
	}
	return body.Bytes(), http.StatusOK, header, nil
}

// visitStorage asks storage for location with no credential, within timeout, and hands visit its
// answer of 200, read to at most one byte past limit. An answer GitHub's storage gives at more than
// limit bytes is a ResponseTooLargeError naming endpoint, before visit where the answer states its
// length, and after it where the bytes visit read pass limit.
func (c *Client) visitStorage(ctx context.Context, what, location, endpoint string, limit int64, timeout time.Duration,
	visit func(*http.Response, io.Reader) error,
) (http.Header, error) {
	bounded, cancel := c.requestDeadline.WithTimeout(clock.Real(), githubrate.WithoutCounting(ctx), timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodGet, location, nil)
	if err != nil {
		return nil, fmt.Errorf("ask storage for %s: %w", what, withoutLocation(err))
	}
	response, err := c.http.Transport.RoundTrip(request)
	if err != nil {
		return nil, fmt.Errorf("ask storage for %s: %w", what, withoutLocation(err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ask storage for %s: storage answered %s", what, StatusText(response.StatusCode, ""))
	}
	if response.ContentLength > limit {
		return nil, fmt.Errorf("ask storage for %s: %w", what, &ResponseTooLargeError{Limit: limit, Endpoint: endpoint})
	}
	counted := &countingReader{reader: io.LimitReader(response.Body, limit+1)}
	if err := visit(response, counted); err != nil {
		return nil, fmt.Errorf("read storage's answer for %s: %w", what, withoutLocation(err))
	}
	if counted.read > limit {
		return nil, fmt.Errorf("ask storage for %s: %w", what, &ResponseTooLargeError{Limit: limit, Endpoint: endpoint})
	}
	return response.Header, nil
}

type countingReader struct {
	reader io.Reader
	read   int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += int64(n)
	return n, err
}

func withoutLocation(err error) error {
	var located *url.Error
	if errors.As(err, &located) {
		return ShownErr(located.Err)
	}
	return ShownErr(err)
}

const artifactStorageEndpoint = "GET <artifact storage>"
