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

const tokensFileName = "tokens.json"

type personTokens map[string]string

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

func writeTokens(path string, tokens personTokens) error {
	b, err := json.MarshalIndent(tokens, "", " ")
	if err != nil {
		return err
	}
	if err := writePrivateFile(path, append(b, '\n')); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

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
