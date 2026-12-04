package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
)

// tokensFileName is the people's own agent tokens under $LOADTEST_ROOT, which loadgen seed-tokens
// writes (loadgen seed-lists runs it too) and a route of the token identity reads.
const tokensFileName = "tokens.json"

// personTokens are the plaintext personal agent tokens of person-0 to person-6, by login. Each was
// minted through Dispatch's own route as that person (mintTokens), so it is a row of the seed's
// template and of every clone a step resets to.
type personTokens map[string]string

// mintTokens mints one personal agent token for each of the routePeople people through
// POST /api/v1/me/agent-tokens, sent as that person in the identity header, and answers their
// plaintexts, which that answer shows once. The token takes the scopes the route gives a body
// that names none: the person's own set but p0.
func mintTokens(ctx context.Context, a *api) (personTokens, error) {
	tokens := personTokens{}
	for n := range routePeople {
		login := routePerson(n)
		res := a.callRetry(ctx, "POST", "/api/v1/me/agent-tokens", who{person: login},
			map[string]any{"name": "loadtest " + login})
		if res.err != nil {
			return nil, fmt.Errorf("mint %s's agent token: POST /api/v1/me/agent-tokens: %w", login, res.err)
		}
		if res.status != http.StatusCreated {
			return nil, fmt.Errorf("mint %s's agent token: POST /api/v1/me/agent-tokens answered %d %s", login, res.status, trunc(res.body))
		}
		var answer struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.body, &answer); err != nil || answer.Token == "" {
			return nil, fmt.Errorf("mint %s's agent token: the answer holds no token: %s", login, trunc(res.body))
		}
		tokens[login] = answer.Token
	}
	return tokens, nil
}

// writeTokens writes tokens to path, readable by its owner alone: the file holds credentials. It
// writes a new file beside path and renames it over path, so a reader never meets half a file
// and a file another process opened before keeps its own contents.
func writeTokens(path string, tokens personTokens) error {
	b, err := json.MarshalIndent(tokens, "", " ")
	if err != nil {
		return err
	}
	// CreateTemp makes the file 0600.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// readTokens reads the tokens file at path and refuses one that lacks a token of any of the
// routePeople people, naming the person and loadgen seed-tokens, which writes the file (loadgen
// seed-lists runs it too).
func readTokens(path string) (personTokens, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the people's agent tokens (loadgen seed-tokens writes them, and loadgen seed-lists runs it): %w", err)
	}
	var tokens personTokens
	if err := json.Unmarshal(b, &tokens); err != nil {
		return nil, fmt.Errorf("tokens file %s: %w", path, err)
	}
	for n := range routePeople {
		if tokens[routePerson(n)] == "" {
			return nil, fmt.Errorf("tokens file %s holds no token of %s: run loadgen seed-tokens, which mints one for each of person-0 to person-%d (loadgen seed-lists runs it too)", path, routePerson(n), routePeople-1)
		}
	}
	return tokens, nil
}

// requestIdentity is who one request of route rt is sent as: one of the people, drawn from r, in
// the identity header, or a line's one person there (person:<login>), or a drawn person's own
// agent token, or the stack's shared bearer. The person is drawn only for the two identities that
// name a drawn one, as a person's route always drew it, so a mix with no token route and no fixed
// person draws the very schedule it drew before those identities existed.
func (cfg *runConfig) requestIdentity(rt *route, r *rand.Rand) who {
	switch {
	case rt.Identity == identityPerson && rt.person != "":
		return who{person: rt.person}
	case rt.Identity == identityPerson:
		return who{person: routePerson(r.IntN(routePeople))}
	case rt.Identity == identityToken:
		return who{token: cfg.tokens[routePerson(r.IntN(routePeople))]}
	}
	return who{}
}
