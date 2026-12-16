package tokens

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type scopeKey struct {
	installation              int64
	repositories, permissions string
}

// Scoped answers a token of s's installation narrowed to s, minted with the broker's cut: each
// permission at its own level where the installation holds it at that level or above, at the
// installation's level where it holds a lower one, left out where it holds none; the repositories
// by name, without the owner. GitHub's answer must hold no more than was asked, or the token is
// revoked and refused. A token is reused until reuseBefore its expiry.
func (t *Tokens) Scoped(ctx context.Context, s Scope) (Token, error) {
	in, err := t.Installation(ctx, s.Account)
	if err != nil {
		return Token{}, err
	}
	names, err := repositoryNames(in.Account, s.Repositories)
	if err != nil {
		return Token{}, err
	}
	asked := cut(s.Permissions, in.Permissions)
	// GitHub answers a request naming no permission with every one the installation holds, and a
	// token of metadata alone does nothing a scope that names more is for.
	if len(asked) == 0 || len(asked) == 1 && asked["metadata"] != "" && len(s.Permissions) > 1 {
		return Token{}, fmt.Errorf("tokens: installation %d holds none of the scope's permissions", in.ID)
	}
	key := scopeKey{installation: in.ID, repositories: strings.Join(names, ","), permissions: permissionWords(asked)}
	if token, ok := t.reusable(key); ok {
		return token, nil
	}
	v, err := t.do(ctx, "scoped:"+strconv.FormatInt(key.installation, 10)+":"+key.repositories+":"+key.permissions,
		func(ctx context.Context) (any, error) {
			if token, ok := t.reusable(key); ok {
				return token, nil
			}
			answer, err := t.mint(ctx, in.ID, &mintBody{Repositories: names, Permissions: asked})
			if err != nil {
				return Token{}, err
			}
			if err := heldBy(answer, names, asked); err != nil {
				if revokeErr := t.revoke(ctx, in.ID, answer.Token); revokeErr != nil {
					err = errors.Join(err, fmt.Errorf("and its revoke failed, so it lapses at its expiry: %w", revokeErr))
				}
				return Token{}, fmt.Errorf("tokens: installation %d: %w", in.ID, err)
			}
			t.minted("scoped")
			token := Token{Value: answer.Token, Expires: answer.ExpiresAt}
			t.keepScoped(key, token)
			return token, nil
		})
	if err != nil {
		return Token{}, err
	}
	return v.(Token), nil
}

func (t *Tokens) reusable(key scopeKey) (Token, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	token, ok := t.scoped[key]
	return token, ok && token.Expires.Sub(t.now()) > reuseBefore
}

// keepScoped holds token for key, and drops every token held past its reuse, so the map holds no
// more than the scopes of the last hour.
func (t *Tokens) keepScoped(key scopeKey, token Token) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	maps.DeleteFunc(t.scoped, func(_ scopeKey, held Token) bool { return held.Expires.Sub(now) <= reuseBefore })
	t.scoped[key] = token
}

// repositoryNames is the names of repositories, each "account/name", without the owner: nil for
// every repository. An empty list, which GitHub would read as every repository, and a repository
// of another account are refused.
func repositoryNames(account string, repositories []string) ([]string, error) {
	if repositories == nil {
		return nil, nil
	}
	if len(repositories) == 0 {
		return nil, errors.New("tokens: a scope that names an empty list of repositories")
	}
	names := make([]string, 0, len(repositories))
	for _, repository := range repositories {
		owner, name, ok := strings.Cut(strings.ToLower(repository), "/")
		if !ok || owner != account || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("tokens: %q is no repository of %s", repository, account)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// rank orders GitHub's permission levels; 0 is no level.
func rank(level string) int {
	switch level {
	case "read":
		return 1
	case "write":
		return 2
	case "admin":
		return 3
	}
	return 0
}

// cut is what a token request asks of an installation that holds held, for a scope's profile.
func cut(profile, held map[string]string) map[string]string {
	asked := make(map[string]string, len(profile))
	for permission, level := range profile {
		switch holds := held[permission]; {
		case rank(holds) == 0:
		case rank(holds) < rank(level):
			asked[permission] = holds
		default:
			asked[permission] = level
		}
	}
	return asked
}

func permissionWords(permissions map[string]string) string {
	words := make([]string, 0, len(permissions))
	for _, permission := range slices.Sorted(maps.Keys(permissions)) {
		words = append(words, permission+"="+permissions[permission])
	}
	return strings.Join(words, ",")
}

// heldBy checks that GitHub's token holds no more than was asked: each permission one the request
// named, at no level above it; and, for named repositories, a selection of those alone. Its errors
// name the rule broken, never a value of the answer.
func heldBy(answer mintAnswer, names []string, asked map[string]string) error {
	if len(answer.Permissions) == 0 {
		return errors.New("GitHub's token names no permissions, so it may hold more than was asked")
	}
	for permission, level := range answer.Permissions {
		want, named := asked[permission]
		if !named {
			return errors.New("GitHub's token holds a permission the request did not name")
		}
		if rank(level) == 0 || rank(level) > rank(want) {
			return errors.New("GitHub's token holds a permission at a level past the request")
		}
	}
	if names == nil {
		return nil
	}
	if answer.RepositorySelection != "selected" || len(answer.Repositories) == 0 {
		return errors.New("GitHub's token is not a selection of named repositories, so it may reach more than was asked")
	}
	for _, repository := range answer.Repositories {
		if !slices.Contains(names, strings.ToLower(repository.Name)) {
			return errors.New("GitHub's token reaches a repository the request did not name")
		}
	}
	return nil
}
