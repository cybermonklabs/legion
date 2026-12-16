package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/githubappjwt"
)

const (
	// frontBodyLimit caps a request body the front reads: an access_tokens request or a GraphQL
	// query.
	frontBodyLimit = 1 << 20
	// frontRefusal is the message of every request the front refuses: the run's Dispatch writes
	// nothing to GitHub.
	frontRefusal = "the run's GitHub front forwards reads only"
	// frontNoToken is the message of an App route the front cannot answer because its token
	// command failed.
	frontNoToken = "the run's GitHub front has no installation token: its token command failed"
	// frontNotAppJWT is the message of an App route asked without the run's App JWT.
	frontNotAppJWT = "the run's GitHub front takes only the run's App JWT"
	// appJWTSkew is how far the front lets an App JWT's exp lie behind its clock, and its iat ahead
	// of it, as two clocks of one machine can differ.
	appJWTSkew = 60 * time.Second
)

// frontConfig is what the front's flags name (parseFrontFlags).
type frontConfig struct {
	listen, portFile string
	owner, name      string
	tokens           *tokenSource
	appID            int64
	appSlug          string
	appKey           *rsa.PublicKey
	upstream         string
	logPath          string
}

// front is the loopback GitHub stand-in a scratch Dispatch's App client is pointed at
// (DISPATCH_GITHUB_API_BASE, packages/envoy/cmd/dispatch/boot_config_features.go:379-386). No App
// private key of the real App is at hand, so the client signs its App JWTs with a throwaway key
// (--app-key), and the front answers every App-JWT route itself, for a JWT that key's public key
// verifies (verifyAppJWT) and for no other caller: the access_tokens route hands out the real
// installation token, from the token command, so any process that reaches the loopback port could
// otherwise take it. Every read the client makes with that token, which the front forwards to
// GitHub, is GitHub's own answer.
type front struct {
	cfg         frontConfig
	client      *http.Client
	log         *jsonLog
	permissions map[string]string
}

// frontEntry is one line of the front's log: one request, and whether the front answered it,
// forwarded it or refused it. It holds no header value but X-RateLimit-Remaining, GitHub's count of
// the installation's budget, which tells how fast the run spends it.
type frontEntry struct {
	Time          string `json:"time"`
	Method        string `json:"method"`
	Path          string `json:"path"`
	Status        int    `json:"status"`
	Handled       string `json:"handled"`
	RateRemaining string `json:"rate_remaining,omitempty"`
	Error         string `json:"error,omitempty"`
}

// runFront reads the App's permissions, listens, writes the bound port to cfg.portFile, and serves
// until ctx ends, which ends it with no error.
func runFront(ctx context.Context, cfg frontConfig, stderr io.Writer) error {
	log, closeLog, err := openLog(cfg.logPath, stderr)
	if err != nil {
		return err
	}
	defer closeLog()
	f := &front{
		cfg: cfg,
		// A redirect is passed back to the client rather than followed, with its location rewritten
		// to the front where it names GitHub's API (forward), as GitHub's own answer would be read.
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		log:    log,
	}
	if f.permissions, err = readAppPermissions(ctx, f.client, cfg.upstream, cfg.appSlug); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.listen, err)
	}
	server := &http.Server{Handler: f, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	if err := writePortFile(cfg.portFile, listener.Addr().(*net.TCPAddr).Port); err != nil {
		_ = server.Close()
		return err
	}
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	return nil
}

// readAppPermissions reads the App's permissions from GET {upstream}/apps/{slug}, which GitHub
// answers with no authentication: the permissions the front's installation holds.
func readAppPermissions(ctx context.Context, client *http.Client, upstream, slug string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream+"/apps/"+url.PathEscape(slug), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "githubrelay")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("read the App %s: %w", slug, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, frontBodyLimit))
	if err != nil {
		return nil, fmt.Errorf("read the App %s: %w", slug, err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read the App %s: status %d: %s", slug, response.StatusCode, githubMessage(body))
	}
	var app struct {
		Permissions map[string]any `json:"permissions"`
	}
	if err := json.Unmarshal(body, &app); err != nil {
		return nil, fmt.Errorf("read the App %s: %w", slug, err)
	}
	permissions := make(map[string]string, len(app.Permissions))
	for permission, access := range app.Permissions {
		if access, ok := access.(string); ok {
			permissions[permission] = access
		}
	}
	if len(permissions) == 0 {
		return nil, fmt.Errorf("read the App %s: GitHub names no permission of it", slug)
	}
	return permissions, nil
}

// writePortFile writes port to path through a temporary file renamed over it, so a reader never
// reads half a port.
func writePortFile(path string, port int) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write --port-file: %w", err)
	}
	_, err = fmt.Fprintf(temp, "%d\n", port)
	if closed := temp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return fmt.Errorf("write --port-file: %w", err)
	}
	return nil
}

// statusWriter remembers the status a handler answered, for the log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// ServeHTTP serves one request and logs it.
func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	recorder := &statusWriter{ResponseWriter: w}
	entry := f.route(recorder, r)
	entry.Time = logTime(time.Now())
	entry.Method, entry.Path, entry.Status = r.Method, r.URL.Path, recorder.status
	f.log.line(entry)
}

// route answers the App routes the githubapp client calls with its App JWT (appRoute) for the run's
// App JWT alone, and forwards or refuses every other request (forwardOrRefuse). A request to an App
// route without that JWT is answered 401 and logged as refused, and never reaches the token
// command.
func (f *front) route(w http.ResponseWriter, r *http.Request) frontEntry {
	answer := f.appRoute(r)
	if answer == nil {
		return f.forwardOrRefuse(w, r)
	}
	if err := verifyAppJWT(f.cfg.appKey, r.Header.Get("Authorization"), time.Now()); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": frontNotAppJWT})
		return frontEntry{Handled: "refused", Error: err.Error()}
	}
	return answer(w, r)
}

// appRoute is the handler of r when r is one of the App routes the front answers itself, and nil
// for every other request.
func (f *front) appRoute(r *http.Request) func(http.ResponseWriter, *http.Request) frontEntry {
	segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	installations := len(segments) >= 2 && segments[0] == "app" && segments[1] == "installations"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		return func(w http.ResponseWriter, _ *http.Request) frontEntry { return f.answerApp(w) }
	case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
		return func(w http.ResponseWriter, _ *http.Request) frontEntry { return f.answerHookDeliveries(w) }
	case r.Method == http.MethodGet && installations && len(segments) == 2:
		return f.answerInstallations
	case r.Method == http.MethodGet && installations && len(segments) == 3:
		return func(w http.ResponseWriter, r *http.Request) frontEntry {
			return f.answerInstallation(w, r, segments[2])
		}
	case r.Method == http.MethodPost && installations && len(segments) == 4 && segments[3] == "access_tokens":
		return func(w http.ResponseWriter, r *http.Request) frontEntry { return f.answerAccessToken(w, r, segments[2]) }
	case r.Method == http.MethodGet && len(segments) == 4 && segments[0] == "repos" && segments[3] == "installation":
		return func(w http.ResponseWriter, r *http.Request) frontEntry {
			return f.answerRepositoryInstallation(w, r, segments[1])
		}
	}
	return nil
}

// readAppKey reads the PEM private key at path that the run's Dispatch signs its App JWT with,
// PKCS#8 or PKCS#1 (githubappjwt.ParseKey, the parse Dispatch makes of DISPATCH_APP_PEM_B64), and
// returns its public key alone: the front verifies JWTs and signs none. No error quotes the key.
func readAppKey(path string) (*rsa.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read --app-key: %w", err)
	}
	key, err := githubappjwt.ParseKey(string(raw))
	if err != nil {
		return nil, fmt.Errorf("--app-key: %w", err)
	}
	return &key.PublicKey, nil
}

// verifyAppJWT checks that authorization is `Bearer <JWT>` and that the JWT is the run's App's, as
// githubappjwt.Sign makes it (packages/envoy/internal/githubappjwt/githubappjwt.go:61-78): RS256,
// its signature verified by key, an iss present (the App's client ID or numeric id, which the front
// does not compare), its exp not passed and its iat not ahead of now, each by more than appJWTSkew.
// The error names what failed and never quotes the credential.
func verifyAppJWT(key *rsa.PublicKey, authorization string, now time.Time) error {
	scheme, credential, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return errors.New("the request carries no Bearer credential")
	}
	parts := strings.Split(strings.TrimSpace(credential), ".")
	if len(parts) != 3 {
		return errors.New("the Bearer credential is no JWT")
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if err := decodeJWTPart(parts[0], &header); err != nil || header.Alg != "RS256" {
		return errors.New("the JWT is not RS256")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return errors.New("the JWT's signature is not base64url")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return errors.New("the JWT's signature does not verify against --app-key")
	}
	var claims struct {
		Iss any      `json:"iss"`
		Exp *float64 `json:"exp"`
		Iat *float64 `json:"iat"`
	}
	if err := decodeJWTPart(parts[1], &claims); err != nil {
		return errors.New("the JWT's claims do not decode")
	}
	switch iss := claims.Iss.(type) {
	case string:
		if iss == "" {
			return errors.New("the JWT names no iss")
		}
	case float64:
	default:
		return errors.New("the JWT names no iss")
	}
	if claims.Exp == nil || claims.Iat == nil {
		return errors.New("the JWT lacks its exp or its iat")
	}
	if now.After(time.Unix(int64(*claims.Exp), 0).Add(appJWTSkew)) {
		return errors.New("the JWT has expired")
	}
	if time.Unix(int64(*claims.Iat), 0).After(now.Add(appJWTSkew)) {
		return errors.New("the JWT is issued in the future")
	}
	return nil
}

// decodeJWTPart decodes one base64url part of a JWT as JSON into into.
func decodeJWTPart(part string, into any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// answerApp answers GET /app, whose id and slug the client reads (AppIdentity,
// packages/envoy/internal/dispatch/githubapp/client.go:938-965).
func (f *front) answerApp(w http.ResponseWriter) frontEntry {
	writeJSON(w, http.StatusOK, map[string]any{
		"id":          f.cfg.appID,
		"slug":        f.cfg.appSlug,
		"name":        f.cfg.appSlug,
		"permissions": f.permissions,
		"events":      []string{},
	})
	return frontEntry{Handled: "answered"}
}

// answerHookDeliveries answers GET /app/hook/deliveries, the read Dispatch's webhook redelivery
// sweep makes of the App webhook's failed deliveries, with none: the run's App has no webhook,
// since every delivery the run's listener takes comes from the relay. Forwarded, the read would
// reach GitHub under the throwaway key's App JWT, which GitHub refuses 401 every sweep.
func (f *front) answerHookDeliveries(w http.ResponseWriter) frontEntry {
	writeJSON(w, http.StatusOK, []any{})
	return frontEntry{Handled: "answered"}
}

// answerInstallations answers GET /app/installations: the one installation, on the first page,
// and no installation past it, which ends the client's page loop (listInstallations,
// client.go:893-932, stops at an empty or short page).
func (f *front) answerInstallations(w http.ResponseWriter, r *http.Request) frontEntry {
	owned, entry, ok := f.installation(w, r)
	if !ok {
		return entry
	}
	installations := []any{}
	if page := r.URL.Query().Get("page"); page == "" || page == "1" {
		installations = append(installations, f.installationObject(r, owned.ID))
	}
	writeJSON(w, http.StatusOK, installations)
	return entry
}

// answerInstallation answers GET /app/installations/{id}, the grant read before a token mint
// (installationGrant, client.go:1238-1254), for the release's installation, and 404 for any other.
func (f *front) answerInstallation(w http.ResponseWriter, r *http.Request, id string) frontEntry {
	owned, entry, ok := f.installation(w, r)
	if !ok {
		return entry
	}
	if id != strconv.FormatInt(owned.ID, 10) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return entry
	}
	writeJSON(w, http.StatusOK, f.installationObject(r, owned.ID))
	return entry
}

// answerRepositoryInstallation answers GET /repos/{owner}/{name}/installation (installation,
// client.go:761-793) for a repository of the run's owner, and 404, which the client reads as no
// installation, for any other owner's.
func (f *front) answerRepositoryInstallation(w http.ResponseWriter, r *http.Request, owner string) frontEntry {
	if !strings.EqualFold(owner, f.cfg.owner) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return frontEntry{Handled: "answered"}
	}
	owned, entry, ok := f.installation(w, r)
	if !ok {
		return entry
	}
	writeJSON(w, http.StatusOK, f.installationObject(r, owned.ID))
	return entry
}

// answerAccessToken answers POST /app/installations/{id}/access_tokens with 201 and the token
// command's token. Its permissions are exactly what the request asked for, or the installation's
// when it asked for none, as GitHub answers: the client refuses an answer that holds any permission
// past those it asked for (pastReads, client.go:1333 and :1365-1388).
func (f *front) answerAccessToken(w http.ResponseWriter, r *http.Request, id string) frontEntry {
	owned, entry, ok := f.installation(w, r)
	if !ok {
		return entry
	}
	if id != strconv.FormatInt(owned.ID, 10) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return entry
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, frontBodyLimit))
	var asked struct {
		Permissions map[string]string `json:"permissions"`
	}
	if err == nil && len(bytes.TrimSpace(raw)) > 0 {
		err = json.Unmarshal(raw, &asked)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Problems parsing JSON"})
		entry.Error = "the access_tokens request is not JSON"
		return entry
	}
	permissions := asked.Permissions
	if len(permissions) == 0 {
		permissions = f.permissions
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":                owned.Token,
		"expires_at":           owned.Expires.UTC().Format(time.RFC3339),
		"permissions":          permissions,
		"repository_selection": "selected",
	})
	return entry
}

// installation is the release's installation from the token source. When the token command
// fails, it answers 502 and reports false.
func (f *front) installation(w http.ResponseWriter, r *http.Request) (installation, frontEntry, bool) {
	owned, err := f.cfg.tokens.get(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"message": frontNoToken})
		return installation{}, frontEntry{Handled: "answered", Error: err.Error()}, false
	}
	return owned, frontEntry{Handled: "answered"}, true
}

// installationObject is the installation in GitHub's shape, which every installation route answers
// (installationPayload, client.go:808-816: id, app_id, app_slug, account.login, permissions).
func (f *front) installationObject(r *http.Request, id int64) map[string]any {
	origin := "http://" + r.Host
	return map[string]any{
		"id":                   id,
		"app_id":               f.cfg.appID,
		"app_slug":             f.cfg.appSlug,
		"account":              map[string]any{"login": f.cfg.owner},
		"repository_selection": "selected",
		"permissions":          f.permissions,
		"events":               []string{},
		"access_tokens_url":    origin + "/app/installations/" + strconv.FormatInt(id, 10) + "/access_tokens",
		"repositories_url":     origin + "/installation/repositories",
	}
}

// forwardOrRefuse forwards a read to GitHub: GET, HEAD, and POST /graphql whose document holds no
// mutation. It refuses everything else with 403, so the run's Dispatch writes nothing to GitHub.
func (f *front) forwardOrRefuse(w http.ResponseWriter, r *http.Request) frontEntry {
	var body []byte
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		raw, err := io.ReadAll(io.LimitReader(r.Body, frontBodyLimit+1))
		if err != nil || len(raw) > frontBodyLimit || !graphQLReadOnly(raw) {
			return f.refuse(w)
		}
		body = raw
	default:
		return f.refuse(w)
	}
	return f.forward(w, r, body)
}

// refuse answers 403 with frontRefusal.
func (f *front) refuse(w http.ResponseWriter) frontEntry {
	writeJSON(w, http.StatusForbidden, map[string]string{"message": frontRefusal})
	return frontEntry{Handled: "refused"}
}

// forward sends r to GitHub with its method, path, query, body and headers, Authorization among
// them (the installation token the client minted through answerAccessToken), and passes GitHub's
// answer back with its status and headers. A Link (the next page) or Location (a redirect) that
// names GitHub's API is rewritten to name the front, so the client's next request comes here too.
// A 401 drops the token from the source, so the next mint runs the token command again.
func (f *front) forward(w http.ResponseWriter, r *http.Request, body []byte) frontEntry {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(r.Context(), r.Method, f.cfg.upstream+r.URL.RequestURI(), reader)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"message": "the run's GitHub front could not make the request"})
		return frontEntry{Handled: "forwarded", Error: err.Error()}
	}
	copyHeaders(request.Header, r.Header)
	response, err := f.client.Do(request)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"message": "the run's GitHub front could not reach GitHub"})
		return frontEntry{Handled: "forwarded", Error: err.Error()}
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		f.cfg.tokens.expire(bearerToken(r.Header.Get("Authorization")))
	}
	copyHeaders(w.Header(), response.Header)
	origin := "http://" + r.Host
	for _, name := range []string{"Link", "Location"} {
		values := response.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		rewritten := make([]string, len(values))
		for i, value := range values {
			rewritten[i] = strings.ReplaceAll(value, f.cfg.upstream, origin)
		}
		w.Header()[name] = rewritten
	}
	w.WriteHeader(response.StatusCode)
	entry := frontEntry{Handled: "forwarded", RateRemaining: response.Header.Get("X-RateLimit-Remaining")}
	if _, err := io.Copy(w, response.Body); err != nil {
		entry.Error = "copy GitHub's answer: " + err.Error()
	}
	return entry
}

// hopByHop are the headers of one connection, which a proxy does not pass on (RFC 9110, 7.6.1).
var hopByHop = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

// copyHeaders copies every header of src to dst but the hop-by-hop ones.
func copyHeaders(dst, src http.Header) {
	for name, values := range src {
		if hopByHop[http.CanonicalHeaderKey(name)] {
			continue
		}
		dst[name] = append([]string(nil), values...)
	}
}

// bearerToken is the credential of an Authorization header, which GitHub takes as "Bearer <t>" or
// "token <t>".
func bearerToken(authorization string) string {
	scheme, credential, ok := strings.Cut(authorization, " ")
	if !ok || (!strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token")) {
		return ""
	}
	return strings.TrimSpace(credential)
}

// writeJSON answers status with v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode the answer", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// graphQLReadOnly reports whether body is a GraphQL request whose document holds no operation but
// queries. A body that is no JSON object with a query is not one.
func graphQLReadOnly(body []byte) bool {
	var request struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(body, &request); err != nil || strings.TrimSpace(request.Query) == "" {
		return false
	}
	return !graphQLWrites(request.Query)
}

// graphQLWrites reports whether a GraphQL document holds a mutation or a subscription: the word at
// the top level of the document, outside every selection set, argument list, list, string and
// comment, where GraphQL names an operation's type. It errs toward a write: a fragment named
// mutation, or a document whose brackets do not balance, counts as one.
func graphQLWrites(document string) bool {
	depth := 0
	for i := 0; i < len(document); {
		c := document[i]
		switch {
		case c == '#':
			for i < len(document) && document[i] != '\n' && document[i] != '\r' {
				i++
			}
		case c == '"':
			i = skipGraphQLString(document, i)
		case c == '{' || c == '(' || c == '[':
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			depth--
			i++
			if depth < 0 {
				return true
			}
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
			start := i
			for i < len(document) && (document[i] == '_' || document[i] >= 'A' && document[i] <= 'Z' ||
				document[i] >= 'a' && document[i] <= 'z' || document[i] >= '0' && document[i] <= '9') {
				i++
			}
			if word := document[start:i]; depth == 0 && (word == "mutation" || word == "subscription") {
				return true
			}
		default:
			i++
		}
	}
	return depth != 0
}

// skipGraphQLString is the index just past the string that starts at i: a block string ("""…""",
// in which \""" is a quote) or a one-line string with backslash escapes.
func skipGraphQLString(document string, i int) int {
	if strings.HasPrefix(document[i:], `"""`) {
		for j := i + 3; j < len(document); {
			switch {
			case strings.HasPrefix(document[j:], `\"""`):
				j += 4
			case strings.HasPrefix(document[j:], `"""`):
				return j + 3
			default:
				j++
			}
		}
		return len(document)
	}
	for j := i + 1; j < len(document); {
		switch document[j] {
		case '\\':
			j += 2
		case '"', '\n':
			return j + 1
		default:
			j++
		}
	}
	return len(document)
}
