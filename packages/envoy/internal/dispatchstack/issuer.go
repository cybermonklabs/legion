package dispatchstack

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// The dev OIDC issuer (cmd/dev-oidc-issuer, which serves internal/oidc/oidctest's issuer) a stack
// runs twice over, each a process of its own on a loopback port it binds itself:
//
//   - the sign-in issuer, under DISPATCH_E2E_SIGNIN=oidc, which both Dispatch servers of the
//     two-process run take as DISPATCH_SIGNIN_ISSUER (e2e/run-signin-issuer.sh's), started before
//     them, since each takes its URL; a run of the issuer alone (--components signin) serves the
//     caller's client, which a run of Dispatch alone then takes (Settings.signInClient);
//   - the real broker's, its ServiceAccount token issuer and the provider a person signs in to it
//     at (e2e/run-broker.sh issuer's), started after Dispatch with the broker (realbroker.go).
//
// Each serves the code flow for one confidential client, whose secret it reads from a pipe the
// launcher writes it to, so the secret reaches no argument and no file on disk, and signs one
// person in at every authorization nothing else is queued for. It prints its URL once it serves
// (parseIssuerListening) and is ready once its discovery document answers 200.

// The sign-in issuer's client, the group the servers admit and the person it signs in, as
// e2e/harness-signin.ts's oidcSignIn names them for the rows, where the caller names none of its
// own.
const (
	signInClientID = "dispatch-e2e"
	signInGroup    = "dispatch-e2e-people"
	signInPerson   = "alice@example.com"
	// signInCallback is the servers' /auth/callback on loopback, which the issuer takes at any
	// port (RFC 8252 section 7.3), since the servers bind theirs after it serves.
	signInCallback = "http://127.0.0.1/auth/callback"
)

// issuerSecretFile is where the issuer reads its client's secret: descriptor 3, the read end of a
// pipe the launcher wrote the secret into before the issuer started.
const issuerSecretFile = "/dev/fd/3"

// issuerListening is the line cmd/dev-oidc-issuer prints once it serves:
// `dev-oidc-issuer: issuer listening url=http://127.0.0.1:<port>`.
var issuerListening = regexp.MustCompile(`issuer listening url=http://127\.0\.0\.1:(\d+)$`)

// parseIssuerListening is the port line reports the issuer serving on, and whether it is the
// issuer's listening line at all.
func parseIssuerListening(line string) (int, bool) {
	return portOf(issuerListening.FindStringSubmatch(line))
}

// portOf is the port the one group of match names, when match matched and the group is a port.
func portOf(match []string) (int, bool) {
	if len(match) != 2 {
		return 0, false
	}
	port, err := strconv.Atoi(match[1])
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}

// issuerClient is one issuer's client and who it signs in.
type issuerClient struct {
	// service is which of the stack's services it is (stackServices).
	service string
	// id, secret and callback are the client the issuer serves the code flow for.
	id, secret, callback string
	// signInAs is the person every authorization signs in with none queued, and group the sign-in
	// pool group they are a member of, empty for none.
	signInAs, group string
}

// signInClient is the sign-in issuer's client and who it signs in, its secret aside: each the
// caller gave (DISPATCH_E2E_SIGNIN_CLIENT_ID and the rest), else the harness's own.
func (s Settings) signInClient() issuerClient {
	return issuerClient{
		service:  serviceSignInIssuer,
		id:       cmp.Or(s.SignInClientID, signInClientID),
		callback: cmp.Or(s.SignInCallback, signInCallback),
		signInAs: cmp.Or(s.SignInAs, signInPerson),
		group:    cmp.Or(s.SignInGroup, signInGroup),
	}
}

// startIssuer starts the issuer of client for st and returns the port it serves on once its
// discovery document answers 200.
func (l *launcher) startIssuer(ctx context.Context, st *stack, client issuerClient) (int, error) {
	what := st.what(client.service)
	secret, writer, err := os.Pipe()
	if err != nil {
		return 0, fmt.Errorf("%s: make the pipe its client secret goes through: %w", what, err)
	}
	// The secret is a few dozen bytes, far inside a pipe's buffer, so the write returns before the
	// issuer reads it, and the closed writer ends its read there.
	_, err = writer.WriteString(client.secret)
	if closed := writer.Close(); err == nil {
		err = closed
	}
	if err != nil {
		_ = secret.Close()
		return 0, fmt.Errorf("%s: write its client secret to the pipe: %w", what, err)
	}
	args := []string{"--code-flow", client.id + "=" + issuerSecretFile + "=" + client.callback, "--sign-in-as", client.signInAs}
	if client.group != "" {
		args = append(args, "--sign-in-group", client.group)
	}
	issuer, err := l.startChild(st, childSpec{
		service: client.service,
		path:    filepath.Join(l.binDir, binaryDevOIDCIssuer),
		args:    args,
		// The launcher's environment, without the sign-in's secrets a caller gave in it: the
		// issuer reads its client's secret from the pipe alone.
		env:        withoutPrefixes(l.host.environ, signInClientSecretVariable, signingKeyVariable),
		dir:        l.dispatchDir,
		extraFiles: []*os.File{secret},
		listening:  parseIssuerListening,
	})
	if err != nil {
		return 0, err
	}
	if err := awaitReady(ctx, issuer.readiness("/.well-known/openid-configuration", issuerBound)); err != nil {
		return 0, err
	}
	return issuer.port(), nil
}
