package routes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (h *Handlers) snippetReader(ctx context.Context, w http.ResponseWriter, callers routing.Callers, caller model.Actor, human bool) (github.Reader, githubapp.Credential, error) {
	var reader github.Reader
	if !human || h.deps.Connections == nil {
		return reader, githubapp.Credential{}, nil
	}
	c, found, err := h.linkedConnection(ctx, callers, caller)
	if err != nil || !found {
		return reader, githubapp.Credential{}, err
	}
	if c.State == github.Connected && accessExpired(c) && h.deps.OAuth != nil {
		httpanswer.DeclareReadBound(w, snippetRefreshReadBound)
		endWait := h.timeSnippetWait(snippetWaitRefresh)
		c, err = h.deps.Connections.Refresh(ctx, c, declaringProvider{h.deps.OAuth, w})
		endWait()
		if err != nil {
			slog.Warn("dispatch: a linked GitHub account's token was not refreshed",
				append([]any{"github_user_id", c.GitHubUserID, "state", c.State}, apirefusal.LogFields(err)...)...)
		}
	}
	reader.Key, reader.TokenExpiresAt = c.ReaderKey, c.AccessExpiresAt
	if c.State != github.Connected || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	stop := h.deps.AuthSpan(ctx)
	token, err := h.deps.Connections.AccessToken(ctx, c)
	stop()
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

type declaringProvider struct {
	github.Provider
	w http.ResponseWriter
}

func (p declaringProvider) Refresh(ctx context.Context, refreshToken string) (githuboauth.Tokens, error) {
	httpanswer.DeclareReadBound(p.w, snippetRefreshReadBound)
	return p.Provider.Refresh(ctx, refreshToken)
}

func (h *Handlers) snippetAuthority(ctx context.Context, pool *store.Pool, repository string, reader github.Reader) (github.RepositoryAuthority, error) {
	defer h.deps.AuthSpan(ctx)()
	return github.Authority(ctx, pool, repository, reader)
}

func accessExpired(c github.Connection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

func (h *Handlers) linkedConnection(ctx context.Context, callers routing.Callers, caller model.Actor) (github.Connection, bool, error) {
	defer h.deps.AuthSpan(ctx)()
	principal, found, _, err := callers.Principal(caller.ID)
	if err != nil || !found {
		return github.Connection{}, false, err
	}
	c, err := h.deps.Connections.Account(ctx, principal.(auth.Principal))
	return c, err == nil, err
}

func (h *Handlers) currentSnippetReader(ctx context.Context, reader github.Reader) (github.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
	defer h.deps.AuthSpan(ctx)()
	c, err := h.deps.Connections.Account(ctx, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		return reader, err
	}
	if c.State != github.Connected || c.ReaderKey != reader.Key {
		reader.Linked = false
	}
	reader.TokenExpiresAt = c.AccessExpiresAt
	return reader, nil
}

func (h *Handlers) recheckSnippetAuthority(ctx context.Context, pool *store.Pool, repository, owner, name string, reader github.Reader, as githubapp.Credential, want github.Verdict) error {
	key := "visibility " + repository
	if want == github.AskProof {
		key = "proof " + repository + " " + readerReadKey(reader.Key)
	}
	_, err := h.snippets.shared(ctx, key+" "+readerReadKey(reader.Key),
		func() (snippetFile, bool, error) { return snippetFile{}, false, nil },
		func(snippetFile, error) {}, func(ctx context.Context) (snippetFile, error) {
			for {
				a, err := github.Authority(ctx, pool, repository, reader)
				if err != nil {
					return snippetFile{}, err
				}
				if verdict, _ := github.Judge(a.State); verdict != want {
					return snippetFile{}, nil
				}
				claim, won, err := github.Claim(ctx, pool, repository, github.CacheKey(key))
				if err != nil {
					releaseSnippetClaim(ctx, pool, claim)
					return snippetFile{}, err
				}
				if !won {
					if err := h.snippets.waitForClaim(ctx, key); err != nil {
						return snippetFile{}, err
					}
					continue
				}
				a, err = github.Authority(ctx, pool, repository, reader)
				if err != nil {
					releaseSnippetClaim(ctx, pool, claim)
					return snippetFile{}, err
				}
				if verdict, _ := github.Judge(a.State); verdict != want {
					releaseSnippetClaim(ctx, pool, claim)
					return snippetFile{}, nil
				}
				credential := as
				if want == github.AskVisibility {
					token, tokenErr := h.deps.App.RepositoryToken(ctx, owner, name)
					if tokenErr == nil {
						credential = githubapp.InstallationCredential(token)
					} else if !reader.Linked {
						releaseSnippetClaim(ctx, pool, claim)
						return snippetFile{}, tokenErr
					}
				}
				repo, fetchErr := h.deps.App.RepositoryAuthority(ctx, credential, owner, name)
				var limited *githubapp.RateLimitError
				if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
					repo, fetchErr = h.deps.App.RepositoryAuthorityREST(ctx, credential, owner, name)
				}
				publication := snippetPublication(claim, a.Generation, reader, credential, repo, fetchErr)
				if credential.GitHubUserID() == 0 && errors.Is(fetchErr, githubapp.ErrRepositoryUnreadable) {
					publication.Decision = &github.Decision{DecidedAt: claim.StartedAt, Generation: a.Generation}
				}
				published, err := github.Publish(ctx, pool, claim, publication)
				if err != nil {
					releaseSnippetClaim(ctx, pool, claim)
					return snippetFile{}, err
				}
				if !published {
					continue
				}
				return snippetFile{}, fetchErr
			}
		})
	return err
}

func readerReadKey(key github.ReaderKey) string {
	encoded, _ := json.Marshal(key)
	return github.CacheKey(string(encoded))
}

func (c *snippetFiles) waitForClaim(ctx context.Context, key string) error {
	c.hooks.beforeClaimWait(key)
	return clock.Real().Sleep(ctx, 25*time.Millisecond)
}

func snippetPublication(claim github.ReadClaim, generation int64, reader github.Reader, as githubapp.Credential, repo githubapp.Repository, err error) github.Publication {
	result := github.Publication{Generation: generation, RepositoryID: repo.ID}
	if repo.ID > 0 {
		visibility, _ := github.ParseVisibility(repo.Visibility)
		result.Decision = &github.Decision{Visibility: visibility, DecidedAt: claim.StartedAt, Generation: generation}
		if as.GitHubUserID() != 0 && reader.Linked && (visibility == github.Private || visibility == github.Internal) {
			result.Reader = &reader.Key
			result.Proof = &github.Proof{Granted: true, MadeAt: claim.StartedAt}
		}
	} else if as.GitHubUserID() != 0 && reader.Linked && errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		result.Reader = &reader.Key
		result.Proof = &github.Proof{MadeAt: claim.StartedAt}
	}
	return result
}
