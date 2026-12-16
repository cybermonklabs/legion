package githubfake

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// installationToken is the live token an Authorization header carries, under either scheme word
// GitHub takes for one. The caller holds s.mu.
func (s *Server) installationToken(authorization string, now time.Time) (*Token, bool) {
	scheme, value, ok := strings.Cut(authorization, " ")
	if !ok || (!strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token")) {
		return nil, false
	}
	token, ok := s.tokens[value]
	if !ok || !now.Before(token.Expires) {
		return nil, false
	}
	return token, true
}

// app serves the routes an App calls with its JWT, which move no counter: the installations
// listing and an installation token's mint.
func (s *Server) app(r *http.Request, segs []string) reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if !s.verifyJWT(r.Header.Get("Authorization"), now) {
		return message(http.StatusUnauthorized, "A JSON web token could not be decoded")
	}
	switch {
	case len(segs) == 2 && segs[1] == "installations" && r.Method == http.MethodGet:
		return s.listInstallations()
	case len(segs) == 4 && segs[1] == "installations" && segs[3] == "access_tokens" && r.Method == http.MethodPost:
		id, err := strconv.ParseInt(segs[2], 10, 64)
		if err != nil {
			return notFound()
		}
		return s.mint(r, id, now)
	}
	return notFound()
}

// verifyJWT reports whether authorization carries the App's JWT as GitHub takes one: Bearer, RS256
// signed by AppKey, iss the App's id as a string or a number, issued no more than a minute ahead of
// now (GitHub allows for clock drift), not expired, and expiring no more than ten minutes from now.
func (s *Server) verifyJWT(authorization string, now time.Time) bool {
	scheme, token, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if !decodeSegment(parts[0], &header) || header.Alg != "RS256" {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&s.key.PublicKey, crypto.SHA256, digest[:], signature) != nil {
		return false
	}
	var claims struct {
		Iss json.RawMessage `json:"iss"`
		Iat *int64          `json:"iat"`
		Exp *int64          `json:"exp"`
	}
	if !decodeSegment(parts[1], &claims) || claims.Iat == nil || claims.Exp == nil {
		return false
	}
	var issuer string
	if json.Unmarshal(claims.Iss, &issuer) != nil {
		var number json.Number
		if json.Unmarshal(claims.Iss, &number) != nil {
			return false
		}
		issuer = number.String()
	}
	at := now.Unix()
	return issuer == s.appID && *claims.Iat <= at+60 && *claims.Exp > at && *claims.Exp <= at+600 && *claims.Exp > *claims.Iat
}

func decodeSegment(segment string, v any) bool {
	b, err := base64.RawURLEncoding.DecodeString(segment)
	return err == nil && json.Unmarshal(b, v) == nil
}

func (s *Server) listInstallations() reply {
	ids := slices.Sorted(maps.Keys(s.installations))
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		in := s.installations[id]
		selection := "all"
		if in.repositories != nil {
			selection = "selected"
		}
		entry := map[string]any{
			"id":                   in.id,
			"account":              map[string]any{"login": in.account, "type": "Organization"},
			"target_type":          "Organization",
			"repository_selection": selection,
			"permissions":          in.permissions,
			"suspended_at":         nil,
		}
		if appID, err := strconv.ParseInt(s.appID, 10, 64); err == nil {
			entry["app_id"] = appID
		}
		out = append(out, entry)
	}
	return jsonReply(http.StatusOK, out)
}

// mint answers POST /app/installations/{id}/access_tokens: a token holding the permissions the body
// names (each at no level above the installation's; every one the installation holds where it names
// none) and metadata read, reaching the repositories it names by name (every one the installation
// reaches where it names none), for an hour; 422 for a permission or a repository the installation
// does not hold. The caller holds s.mu.
func (s *Server) mint(r *http.Request, id int64, now time.Time) reply {
	in, ok := s.installations[id]
	if !ok {
		return notFound()
	}
	var ask struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return message(http.StatusBadRequest, "Problems parsing JSON")
	}
	if len(strings.TrimSpace(string(raw))) > 0 && json.Unmarshal(raw, &ask) != nil {
		return message(http.StatusBadRequest, "Problems parsing JSON")
	}

	held := maps.Clone(in.permissions)
	if len(ask.Permissions) > 0 {
		held = map[string]string{}
		for name, level := range ask.Permissions {
			if rank(level) == 0 || rank(in.permissions[name]) < rank(level) {
				return message(http.StatusUnprocessableEntity, "The permissions requested are not granted to this installation.")
			}
			held[name] = level
		}
		if _, ok := held["metadata"]; !ok {
			held["metadata"] = "read"
		}
	}

	var reach []string
	var reached []map[string]any
	for _, name := range ask.Repositories {
		key := fullName(in.account, name)
		repo, ok := s.repositories[key]
		if !ok || !strings.EqualFold(repo.owner, in.account) || (in.repositories != nil && !slices.Contains(in.repositories, key)) {
			return message(http.StatusUnprocessableEntity, "There is at least one repository that does not exist or is not accessible to the parent installation.")
		}
		if !slices.Contains(reach, key) {
			reach = append(reach, key)
			reached = append(reached, repoJSON(repo))
		}
	}
	slices.Sort(reach)

	token := &Token{
		Value:        newTokenValue(),
		Installation: id,
		Repositories: reach,
		Permissions:  held,
		Expires:      now.Add(time.Hour).UTC().Truncate(time.Second),
	}
	s.tokens[token.Value] = token
	s.minted = append(s.minted, *token)

	selection := "all"
	if reach != nil || in.repositories != nil {
		selection = "selected"
	}
	answer := map[string]any{
		"token":                token.Value,
		"expires_at":           token.Expires.Format(time.RFC3339),
		"permissions":          held,
		"repository_selection": selection,
	}
	if reached != nil {
		answer["repositories"] = reached
	}
	return jsonReply(http.StatusCreated, answer)
}

const tokenAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// newTokenValue is an installation token in GitHub's shape: ghs_ and 36 letters and digits.
func newTokenValue() string {
	b := make([]byte, 36)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = tokenAlphabet[int(b[i])%len(tokenAlphabet)]
	}
	return "ghs_" + string(b)
}
