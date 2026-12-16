package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/budget"
	"github.com/sjawhar/legion/github/gateway/immutable"
	"github.com/sjawhar/legion/github/gateway/rules"
	"github.com/sjawhar/legion/github/gateway/tokens"
	"github.com/sjawhar/legion/github/gateway/validators"
)

const (
	userAgent = "legion-github-gateway"
	// callerKind is the one kind of caller this gateway serves.
	callerKind = "delegated"
	// shaMediaType answers a commit's SHA alone, and GitHub answers its validator with 304 for any
	// token of the installation, so its validator is kept under generation 0 and outlives each
	// rotation.
	shaMediaType = "application/vnd.github.sha"
	// fetchBound ends a request to GitHub that the answer of every read merged into it waits on.
	fetchBound = 5 * time.Minute
	// bufferLimit is the largest body held whole, to share it among merged reads and keep it; a
	// larger one streams to its own caller alone.
	bufferLimit = immutable.MaxBody
)

// fetched is an answer as the gateway serves it.
type fetched struct {
	status     int
	header     http.Header
	body       []byte
	accepted   string // the X-Accepted-GitHub-Permissions it was made under
	source     gatewaywire.Source
	repository string // the lowercase "owner/name" it is of; "" for none
	length     string // GitHub's Content-Length, which an answer to HEAD and a streamed one carry
	// oversized marks an answer whose body is too large to hold: the read whose fetch got it streams
	// it, and every read merged into that fetch asks GitHub on its own.
	oversized bool
	receipt   *budget.Receipt // the request to GitHub that made it, nil for none
}

// fetchMerged asks GitHub for q's answer on the token q's decision names, once for every identical
// read under way, revalidating the token's kept validator where there is one. stream is the body
// of an oversized answer; done ends the request to GitHub once the answer is written.
func (s *Server) fetchMerged(ctx context.Context, q *query) (got fetched, stream io.Reader, done func(), err error) {
	tok, generation, identity, err := s.token(ctx, q)
	if err != nil {
		return fetched{}, nil, func() {}, err
	}
	vkey := validators.KeyOf(apiHost, q.method, q.read.Path, q.read.Query, q.read.Accept, q.read.APIVersion)
	// A key under one token is not under another, so reads merge only where GitHub would have
	// answered them alike.
	key := identity + "\x00" + string(vkey[:])
	upstream, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchBound)
	var body io.ReadCloser
	got, leader, followers, err := s.merge.do(ctx, key, func() { s.cfg.Budget.Merged(q.read.Route.Template) }, func() (fetched, error) {
		f, rest, err := s.fetch(upstream, q, tok, generation, vkey)
		body = rest
		return f, err
	})
	if leader {
		s.upstream(got, followers)
	} else if err == nil && (got.oversized || got.repository != q.repository) {
		got, body, err = s.fetch(upstream, q, tok, generation, vkey)
		s.upstream(got, 0)
	}
	if body == nil {
		cancel()
		return got, nil, func() {}, err
	}
	return got, body, func() {
		_ = body.Close()
		cancel()
	}, err
}

// token is the token q's decision names, the generation its validators are kept under, and the
// identity reads merge under.
func (s *Server) token(ctx context.Context, q *query) (tok tokens.Token, generation int64, identity string, err error) {
	switch q.decision.Token {
	case rules.TokenInstallation:
		tok, err = s.cfg.Tokens.Current(ctx, q.read.Installation)
		if err != nil {
			return tokens.Token{}, 0, "", err
		}
		generation = tok.Generation
		if q.read.Accept == shaMediaType {
			generation = 0
		}
		return tok, generation, "installation " + strconv.FormatInt(q.read.Installation, 10) + " generation " + strconv.FormatInt(tok.Generation, 10), nil
	case rules.TokenScoped:
		d := q.delegated.delegation
		tok, err = s.cfg.Tokens.Scoped(ctx, tokens.Scope{Account: q.read.Account, Repositories: d.Repositories, Permissions: d.Permissions})
		if err != nil {
			return tokens.Token{}, 0, "", err
		}
		sum := sha256.Sum256([]byte(tok.Value))
		return tok, 0, "scoped " + hex.EncodeToString(sum[:]), nil
	}
	return tokens.Token{}, 0, "", fmt.Errorf("gateway: the decision names token %d, which no read is sent on", q.decision.Token)
}

// fetch makes one request to GitHub for q. An answer within bufferLimit is read whole and kept
// where it may be; a larger one comes back with its unread body as rest.
func (s *Server) fetch(ctx context.Context, q *query, tok tokens.Token, generation int64, vkey validators.Key) (got fetched, rest io.ReadCloser, err error) {
	var entry validators.Entry
	var have bool
	if q.decision.Token == rules.TokenInstallation {
		kept, ok, err := s.cfg.Validators.Get(ctx, q.read.Installation, generation, vkey)
		if err != nil {
			s.log.Warn("github gateway: a validator could not be read", "path", q.read.Path, "err", err)
		}
		entry, have = kept, ok && err == nil
	}
	target := s.api + q.read.Path
	if q.read.Query != "" {
		target += "?" + q.read.Query
	}
	request, err := http.NewRequestWithContext(ctx, q.method, target, nil)
	if err != nil {
		return fetched{}, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+tok.Value)
	request.Header.Set("Accept", q.read.Accept)
	request.Header.Set("X-GitHub-Api-Version", q.read.APIVersion)
	request.Header.Set("User-Agent", userAgent)
	if have && entry.ETag != "" {
		request.Header.Set("If-None-Match", entry.ETag)
	}
	if have && entry.LastModified != "" {
		request.Header.Set("If-Modified-Since", entry.LastModified)
	}
	start := time.Now()
	response, err := s.transport.RoundTrip(request)
	if err != nil {
		return fetched{}, nil, err
	}
	receipt := s.receiptOf(q, response, start)
	if response.StatusCode == http.StatusNotModified && have {
		_ = response.Body.Close()
		receipt.Source = gatewaywire.SourceRevalidated
		return fetched{status: entry.Status, header: entry.Header, body: entry.Body, accepted: entry.Accepted,
			source: gatewaywire.SourceRevalidated, repository: q.repository, receipt: receipt}, nil, nil
	}
	body, rest, err := readBounded(response.Body, bufferLimit)
	if err != nil {
		_ = response.Body.Close()
		return fetched{}, nil, err
	}
	got = fetched{status: response.StatusCode, header: liveHeader(response.Header), body: body,
		accepted: response.Header.Get("X-Accepted-GitHub-Permissions"), source: gatewaywire.SourceGitHub,
		repository: q.repository, length: response.Header.Get("Content-Length"), receipt: receipt}
	if rest != nil {
		got.oversized = true
		return got, rest, nil
	}
	_ = response.Body.Close()
	s.keep(ctx, q, got, generation, vkey)
	return got, nil, nil
}

// keep keeps a 200 GitHub answered: its validator, under the token's generation, where the answer
// was made on the installation token, and the answer itself, forever, where its URL decides that
// it cannot change.
func (s *Server) keep(ctx context.Context, q *query, got fetched, generation int64, vkey validators.Key) {
	if got.status != http.StatusOK {
		return
	}
	header := storedHeader(got.header)
	etag, modified := got.header.Get("ETag"), got.header.Get("Last-Modified")
	if q.decision.Token == rules.TokenInstallation && (etag != "" || modified != "") && len(got.body) <= validators.MaxBody {
		entry := validators.Entry{Installation: q.read.Installation, Generation: generation, Key: vkey, ETag: etag, LastModified: modified,
			Status: got.status, Header: header, Accepted: got.accepted, Repository: q.repository, Body: got.body}
		if _, err := s.cfg.Validators.Put(ctx, entry); err != nil {
			s.log.Warn("github gateway: a validator could not be kept", "path", q.read.Path, "err", err)
		}
	}
	if q.method == http.MethodGet && q.read.Route.Immutable == rules.ImmutableAlways && q.repository != "" && len(got.body) <= immutable.MaxBody {
		meta := immutable.Meta{Key: immutable.KeyOf(apiHost, q.read.Path, q.read.Query, q.read.Accept, q.read.APIVersion),
			Repository: q.repository, Status: got.status, Header: header, Accepted: got.accepted,
			Size: int64(len(got.body)), BodySHA256: sha256.Sum256(got.body)}
		if err := s.cfg.Immutable.Put(ctx, meta, got.body); err != nil {
			s.log.Warn("github gateway: an immutable answer could not be kept", "path", q.read.Path, "err", err)
		}
	}
}

func (s *Server) receiptOf(q *query, response *http.Response, start time.Time) *budget.Receipt {
	resource, reset, used, remaining, limit, _ := budget.ReceiptOf(response.Header)
	d := q.delegated.delegation
	return &budget.Receipt{
		Installation: q.read.Installation, Resource: resource, Reset: reset, Used: used, Remaining: remaining, Limit: limit,
		Status: response.StatusCode, Source: gatewaywire.SourceGitHub,
		CallerKind: callerKind, Caller: q.delegated.caller.Name(), Profile: d.Profile, Grant: d.Grant, Claim: d.Claim,
		Route: q.read.Route.Template, Method: q.method, Duration: time.Since(start),
	}
}

// upstream counts the request to GitHub that made got, with the reads merged into it.
func (s *Server) upstream(got fetched, followers int) {
	if got.receipt == nil {
		return
	}
	receipt := *got.receipt
	receipt.Followers = followers
	s.cfg.Budget.Upstream(receipt)
}

// readBounded reads body whole when it is within limit; otherwise it answers no bytes and rest, a
// reader of the whole body that closes it.
func readBounded(body io.ReadCloser, limit int64) (whole []byte, rest io.ReadCloser, err error) {
	head, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(head)) <= limit {
		return head, nil, nil
	}
	return nil, struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), body), body}, nil
}
