package tokens

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"
)

// Installation answers the installation of account, in any case. An account the listing lacks
// re-reads it once, for an App installed since; ErrUnknownInstallation when it still lacks it.
func (t *Tokens) Installation(ctx context.Context, account string) (Installation, error) {
	login := strings.ToLower(account)
	if in, ok := t.lookup(login); ok {
		return in, nil
	}
	if _, err := t.do(ctx, "listing", func(ctx context.Context) (any, error) { return nil, t.readListing(ctx) }); err != nil {
		return Installation{}, err
	}
	if in, ok := t.lookup(login); ok {
		return in, nil
	}
	return Installation{}, fmt.Errorf("%w %q", ErrUnknownInstallation, login)
}

func (t *Tokens) lookup(login string) (Installation, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	in, ok := t.installations[login]
	return in, ok
}

// Installations answers the installations as the last listing read them.
func (t *Tokens) Installations() Installations { return listing{t} }

type listing struct{ t *Tokens }

func (l listing) Has(account string) bool {
	_, ok := l.t.lookup(strings.ToLower(account))
	return ok
}

func (l listing) Permissions(account string) map[string]string {
	in, _ := l.t.lookup(strings.ToLower(account))
	return maps.Clone(in.Permissions)
}

type listed struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	Permissions map[string]string `json:"permissions"`
	SuspendedAt *time.Time        `json:"suspended_at"`
}

// readListing reads every page of the App's installations and replaces the ones held. A suspended
// installation, whose token GitHub refuses, and an enterprise's, which has no login, are left out.
func (t *Tokens) readListing(ctx context.Context) error {
	installations := map[string]Installation{}
	for target := "/app/installations?per_page=100"; target != ""; {
		var page []listed
		header, err := t.call(ctx, http.MethodGet, target, "/app/installations", 0, "", nil, http.StatusOK, &page)
		if err != nil {
			return err
		}
		for _, in := range page {
			login := strings.ToLower(in.Account.Login)
			if in.SuspendedAt != nil || login == "" || in.ID <= 0 {
				continue
			}
			installations[login] = Installation{ID: in.ID, Account: login, Permissions: in.Permissions}
		}
		target = nextPage(header.Get("Link"))
	}
	t.mu.Lock()
	t.installations = installations
	t.mu.Unlock()
	return nil
}

// nextPage reads the rel="next" URL of a Link header, "" where it names none.
func nextPage(link string) string {
	for part := range strings.SplitSeq(link, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if !ok || !strings.Contains(params, `rel="next"`) {
			continue
		}
		return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(target), "<"), ">")
	}
	return ""
}
