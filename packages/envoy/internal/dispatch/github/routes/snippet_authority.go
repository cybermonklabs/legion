package routes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readerReadKey(key github.ReaderKey) string {
	encoded, _ := json.Marshal(key)
	return github.CacheKey(string(encoded))
}

func (h *Handlers) snippetReader(ctx context.Context, callers routing.Callers, caller model.Actor, human bool) (github.Reader, githubapp.Credential, error) {
	var reader github.Reader
	if !human || h.deps.Connections == nil {
		return reader, githubapp.Credential{}, nil
	}
	principal, found, _, err := callers.Principal(caller.ID)
	if err != nil || !found {
		return reader, githubapp.Credential{}, err
	}
	c, err := h.deps.Connections.Account(ctx, principal.(auth.Principal))
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	if c.State == github.Connected && accessExpired(c) && h.deps.OAuth != nil {
		if c, err = h.deps.Connections.Refresh(ctx, c, h.deps.OAuth); err != nil {
			slog.Warn("dispatch: a linked GitHub account's token was not refreshed", "github_user_id", c.GitHubUserID, "state", c.State, "error", err)
		}
	}
	reader.Key, reader.TokenExpiresAt = c.ReaderKey, c.AccessExpiresAt
	if c.State != github.Connected || accessExpired(c) {
		return reader, githubapp.Credential{}, nil
	}
	token, err := h.deps.Connections.AccessToken(ctx, c)
	if err != nil {
		return reader, githubapp.Credential{}, err
	}
	reader.Linked = true
	return reader, githubapp.UserCredential(token, c.GitHubUserID), nil
}

func accessExpired(c github.Connection) bool {
	return !c.AccessExpiresAt.IsZero() && !c.Now.Before(c.AccessExpiresAt)
}

func (h *Handlers) currentSnippetReader(ctx context.Context, reader github.Reader) (github.Reader, error) {
	if !reader.Linked {
		return reader, nil
	}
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

func (c *snippetFiles) waitForClaim(ctx context.Context, key string) error {
	if c.hooks.Lost != nil {
		c.hooks.Lost(key)
	}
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
					_ = github.Release(ctx, pool, claim)
					return snippetFile{}, err
				}
				if verdict, _ := github.Judge(a.State); verdict != want {
					_ = github.Release(ctx, pool, claim)
					return snippetFile{}, nil
				}
				credential := as
				if want == github.AskVisibility {
					token, tokenErr := h.deps.App.RepositoryToken(ctx, owner, name)
					if tokenErr == nil {
						credential = githubapp.InstallationCredential(token)
					} else if !reader.Linked {
						_ = github.Release(ctx, pool, claim)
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
					_ = github.Release(ctx, pool, claim)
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
