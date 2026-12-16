package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// tokenRefreshMargin is how long before a token's expires_at the source runs the token command
// again. A token with less left could expire in the middle of a relay cycle's reads, or in the
// hands of the Dispatch client the front gave it to, which keeps a token until five minutes before
// the expiry it was told (tokenExpirySlack, packages/envoy/internal/dispatch/githubapp/client.go:154).
const tokenRefreshMargin = 10 * time.Minute

// tokenCommandTimeout bounds one run of the token command, so a command that hangs fails the read
// that needed its token rather than holding the relay or the front for ever.
const tokenCommandTimeout = time.Minute

// installation is the repository owner's entry of the token command's release: the id of the
// App's installation on the owner, and a token GitHub minted for it, good until Expires.
type installation struct {
	ID      int64     `json:"installation_id"`
	Token   string    `json:"token"`
	Expires time.Time `json:"expires_at"`
}

// tokenSource runs the token command and keeps the owner's installation from its answer while
// the token has more than tokenRefreshMargin left, or until GitHub refuses the token (expire). It
// is safe for concurrent use: the front's handlers share one, and a run of the command holds the
// others until it ends, so the command runs once for all of them.
//
// The token is the one secret either subcommand holds. It goes into an Authorization header (the
// relay's reads) or the body of an access_tokens answer (the front), and nowhere else: no error
// this file words holds it, nor the command's output, and the command's text is run by sh, never
// put into an argument list by the token.
type tokenSource struct {
	command string
	owner   string
	stderr  io.Writer
	now     func() time.Time
	// ran, when set, is told of each run of the command: the installation id and expiry the
	// release gave, or why the run failed. It is never told the token.
	ran func(id int64, expires time.Time, err error)

	mu      sync.Mutex
	current installation
}

// newTokenSource is the source of owner's installation token that command, a shell text, prints.
// The command's standard error goes to stderr.
func newTokenSource(command, owner string, stderr io.Writer) *tokenSource {
	if stderr == nil {
		stderr = io.Discard
	}
	return &tokenSource{command: command, owner: owner, stderr: stderr, now: time.Now}
}

// get is the owner's installation and a token for it, from the cache while the token has more
// than tokenRefreshMargin left, else from a fresh run of the command.
func (s *tokenSource) get(ctx context.Context) (installation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Token != "" && s.now().Before(s.current.Expires.Add(-tokenRefreshMargin)) {
		return s.current, nil
	}
	fresh, err := s.run(ctx)
	if s.ran != nil {
		s.ran(fresh.ID, fresh.Expires, err)
	}
	if err != nil {
		return installation{}, err
	}
	s.current = fresh
	return fresh, nil
}

// expire drops token from the cache when it is the cached one, after GitHub answered 401 to it, so
// the next get runs the command again. A token the source no longer holds, or one it never handed
// out (an App JWT the front forwarded), changes nothing.
func (s *tokenSource) expire(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != "" && token == s.current.Token {
		s.current = installation{}
	}
}

// run runs the command once, as `sh -c <command>` with its standard input from /dev/null (exec
// gives a command with no Stdin the null device) and its standard error to the source's stderr,
// and reads the owner's installation from its standard output.
func (s *tokenSource) run(ctx context.Context) (installation, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", s.command)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = s.stderr
	if err := cmd.Run(); err != nil {
		return installation{}, fmt.Errorf("the token command failed: %w", err)
	}
	return parseRelease(stdout.Bytes(), s.owner)
}

// parseRelease reads owner's installation from a token command's output, one JSON release:
// {"installations": {"<owner login>": {"installation_id": <n>, "token": "<t>", "expires_at":
// "<RFC3339>"}}}, every other key ignored. The owner's login is matched exactly, else without
// case, as GitHub matches logins. Only the owner's entry is decoded, so another installation's
// entry of another shape fails nothing. No error quotes the output, which holds tokens.
func parseRelease(output []byte, owner string) (installation, error) {
	var release struct {
		Installations map[string]json.RawMessage `json:"installations"`
	}
	if err := json.Unmarshal(output, &release); err != nil {
		return installation{}, errors.New(`the token command printed no JSON release: want {"installations": {"<owner login>": {"installation_id", "token", "expires_at"}}}`)
	}
	raw, ok := release.Installations[owner]
	if !ok {
		for login, entry := range release.Installations {
			if strings.EqualFold(login, owner) {
				raw, ok = entry, true
				break
			}
		}
	}
	if !ok {
		return installation{}, fmt.Errorf("the token command's release names no installation of %s", owner)
	}
	var entry installation
	if err := json.Unmarshal(raw, &entry); err != nil {
		return installation{}, fmt.Errorf("the token command's installation of %s is not {installation_id, token, expires_at}", owner)
	}
	if entry.ID <= 0 || entry.Token == "" || entry.Expires.IsZero() {
		return installation{}, fmt.Errorf("the token command's installation of %s lacks its installation_id, token or expires_at", owner)
	}
	return entry, nil
}
