package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v93/github"
)

var ErrNoActionsWrite = errors.New("the installation lacks actions: write")

type ActionsGrantError struct {
	InstallationID int64
}

func (e *ActionsGrantError) Error() string {
	return fmt.Sprintf("installation %d lacks actions: write", e.InstallationID)
}

func (e *ActionsGrantError) Unwrap() error { return ErrNoActionsWrite }

type cancelTokenSet int

const (
	cancelReads cancelTokenSet = iota
	cancelWrites
)

func (s cancelTokenSet) permissions() map[string]string {
	if s == cancelWrites {
		return map[string]string{"actions": "write"}
	}
	return map[string]string{"actions": "read", "contents": "read"}
}

type cancelTokenKey struct {
	repository string
	set        cancelTokenSet
}

func cancelKey(owner, repo string, set cancelTokenSet) cancelTokenKey {
	return cancelTokenKey{repository: strings.ToLower(owner + "/" + repo), set: set}
}

type cancelToken struct {
	scopedToken
	installation int64
}

type CancelClient struct {
	client *Client

	mu     sync.Mutex
	tokens map[cancelTokenKey]cancelToken
}

func (c *CancelClient) ReadToken(ctx context.Context, owner, repo string) (time.Time, error) {
	token, err := c.token(ctx, owner, repo, cancelReads)
	return token.expires, err
}

func (c *CancelClient) WriteToken(ctx context.Context, owner, repo string) (time.Time, error) {
	token, err := c.token(ctx, owner, repo, cancelWrites)
	return token.expires, err
}

func (c *CancelClient) ForceCancel(ctx context.Context, owner, repo string, runID int64) (int, error) {
	token, err := c.token(ctx, owner, repo, cancelWrites)
	if err != nil {
		return 0, err
	}
	target := c.client.base + RepoPath(owner, repo) + "/actions/runs/" + strconv.FormatInt(runID, 10) + "/force-cancel"
	body, status, header, err := c.client.readREST(ctx, http.MethodPost, target, token.token,
		restOptions{scope: InstallationScope(token.installation), limit: responseLimit, raw: true})
	if err != nil {
		return status, err
	}
	limited := rateLimitAt(status, header, body, c.client.limitNow())
	c.refused(owner, repo, cancelWrites, token, status, limited != nil)
	if limited != nil {
		return status, limited
	}
	return status, nil
}

func (c *CancelClient) Read(ctx context.Context, owner, repo, path, etag string) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	if err := cancelReadPath(owner, repo, path); err != nil {
		return nil, 0, nil, err
	}
	body, status, header, _, err := c.read(ctx, owner, repo, c.client.base+path, etag)
	return body, status, header, err
}

func (c *CancelClient) read(ctx context.Context, owner, repo, target, etag string) ([]byte, int, http.Header, *github.Response, error) {
	token, err := c.token(ctx, owner, repo, cancelReads)
	if err != nil {
		return nil, 0, nil, nil, err
	}
	body, status, header, response, err := c.client.readRESTResponse(ctx, http.MethodGet, target, token.token,
		restOptions{scope: InstallationScope(token.installation), etag: etag, limit: responseLimit, raw: true}, nil)
	if err == nil {
		c.refused(owner, repo, cancelReads, token, status, rateLimitAt(status, header, body, c.client.limitNow()) != nil)
	}
	return body, status, header, response, err
}

func (c *CancelClient) ReadListPages(ctx context.Context, owner, repo, path string, perPage int, retry PageRetry, visit func([]byte, int) (bool, error)) error {
	if c == nil {
		return ErrNoAppKey
	}
	if err := cancelReadPath(owner, repo, path); err != nil {
		return err
	}
	return c.client.walkPages(path, pageWalk{perPage: perPage, consecutive: true}, func(target string, page int) (*github.Response, bool, error) {
		var response *github.Response
		ask := func(ctx context.Context) ([]byte, int, http.Header, error) {
			body, status, header, last, err := c.read(ctx, owner, repo, target, "")
			response = last
			return body, status, header, err
		}
		var body []byte
		var status int
		var err error
		if retry == nil {
			body, status, _, err = ask(ctx)
		} else {
			body, status, _, err = retry(ctx, ask)
		}
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("read page %d: %w", page, err)
		}
		stop, err := visit(body, page)
		if stop || err != nil {
			return nil, stop, err
		}
		return response, false, nil
	})
}

func cancelReadPath(owner, repo, path string) error {
	route, _, _ := strings.Cut(path, "?")
	rest, ok := strings.CutPrefix(route, RepoPath(owner, repo)+"/")
	for _, segment := range strings.Split(rest, "/") {
		decoded, err := url.PathUnescape(segment)
		ok = ok && err == nil && decoded != "" && decoded != "." && decoded != ".."
	}
	if !ok {
		return fmt.Errorf("a merge-group cancel read of %s/%s names %s, which is no path of that repository", owner, repo, ShownBody(path))
	}
	return nil
}

func (c *CancelClient) token(ctx context.Context, owner, repo string, set cancelTokenSet) (cancelToken, error) {
	if c == nil {
		return cancelToken{}, ErrNoAppKey
	}
	key := cancelKey(owner, repo, set)
	c.mu.Lock()
	cached, ok := c.tokens[key]
	c.mu.Unlock()
	if ok && c.client.now().Before(cached.expires.Add(-tokenExpirySlack)) {
		return cached, nil
	}
	minted, err := c.mint(ctx, owner, repo, set)
	if err != nil {
		return cancelToken{}, err
	}
	c.mu.Lock()
	c.tokens[key] = minted
	c.mu.Unlock()
	return minted, nil
}

func (c *CancelClient) mint(ctx context.Context, owner, repo string, set cancelTokenSet) (cancelToken, error) {
	client := c.client
	id, err := client.installationID(ctx, owner, repo)
	if err != nil {
		return cancelToken{}, err
	}
	jwt, err := client.appJWT()
	if err != nil {
		return cancelToken{}, err
	}
	granted, err := client.installationGrant(ctx, id, jwt)
	if err != nil {
		return cancelToken{}, err
	}
	readable := func(permission string) bool { return granted[permission] == "read" || granted[permission] == "write" }
	switch {
	case set == cancelWrites && granted["actions"] != "write":
		return cancelToken{}, &ActionsGrantError{InstallationID: id}
	case set == cancelReads && !readable("actions"):
		return cancelToken{}, fmt.Errorf("installation %d: %w", id, ErrNoActionsRead)
	case set == cancelReads && !readable("contents"):
		return cancelToken{}, fmt.Errorf("installation %d: %w", id, ErrNoContentsRead)
	}
	name := owner + "/" + repo
	minted, err := client.mintScoped(ctx, id, jwt, name, map[string]any{"repositories": [1]string{repo}}, set.permissions(), scopedRepository{FullName: name})
	if err != nil {
		return cancelToken{}, err
	}
	return cancelToken{scopedToken: minted, installation: id}, nil
}

func (c *CancelClient) refused(owner, repo string, set cancelTokenSet, used cancelToken, status int, limited bool) {
	if status != http.StatusUnauthorized && (status != http.StatusForbidden || limited) {
		return
	}
	key := cancelKey(owner, repo, set)
	c.mu.Lock()
	if c.tokens[key].token == used.token {
		delete(c.tokens, key)
	}
	c.mu.Unlock()
	c.client.grants.forget(used.installation)
	c.client.repositories.forget(owner + "/" + repo)
}
