//go:build privacyharness

package testprivacy

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type authenticated struct {
	app           App
	owner         string
	readOnly, jwt bool
	installation  Installation
}

func (a authenticated) class() string {
	if a.app.Name == "" {
		return "none"
	}
	if a.jwt {
		return a.app.Name + ":app-jwt"
	}
	if a.readOnly {
		return a.app.Name + ":installation-read"
	}
	return a.app.Name + ":installation-write"
}

func (p *Peer) authenticate(r *http.Request) (authenticated, bool) {
	_, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok {
		return authenticated{}, false
	}
	if installation, ok := p.installationFor(token); ok {
		return installation, true
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return authenticated{}, false
	}
	var header struct {
		Alg string `json:"alg"`
	}
	var claims struct {
		Issuer json.RawMessage `json:"iss"`
		Expiry int64           `json:"exp"`
		Issued int64           `json:"iat"`
	}
	h, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(h, &header) != nil || header.Alg != "RS256" {
		return authenticated{}, false
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(body, &claims) != nil {
		return authenticated{}, false
	}
	id := strings.Trim(string(claims.Issuer), `"`)
	now := time.Now().Unix()
	if claims.Expiry <= now || claims.Issued > now+60 {
		return authenticated{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return authenticated{}, false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	for _, a := range p.config.Apps {
		if strconv.FormatInt(a.ID, 10) == id && rsa.VerifyPKCS1v15(&p.keys[a.Name].PublicKey, crypto.SHA256, sum[:], sig) == nil {
			return authenticated{app: a, jwt: true}, true
		}
	}
	return authenticated{}, false
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *statusWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(body)
}
func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (p *Peer) api(out http.ResponseWriter, r *http.Request) {
	w := &statusWriter{ResponseWriter: out}
	a, ok := p.authenticate(r)
	defer func() {
		p.record(Event{Kind: "request", Method: r.Method, Origin: "https://api.github.com", Path: r.URL.EscapedPath(), Status: w.status, CredentialClass: a.class()})
	}()
	if !ok {
		jsonAnswer(w, 401, map[string]string{"message": "Bad credentials"})
		return
	}
	path := r.URL.Path
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if r.Method == "POST" && path == "/graphql" && !a.jwt {
		var input struct {
			Query string `json:"query"`
		}
		if decode(r, &input) != nil || strings.Join(strings.Fields(input.Query), "") != "{viewer{login}}" {
			p.unknown(w)
			return
		}
		p.capture(w, "viewer", func(body map[string]any) {
			body["data"] = map[string]any{"viewer": map[string]string{"login": a.app.Slug + "[bot]"}}
		})
		return
	}
	if r.Method == "GET" && len(parts) == 2 && parts[0] == "apps" && parts[1] == a.app.Slug {
		p.capture(w, "app", func(body map[string]any) { body["id"], body["slug"] = a.app.ID, a.app.Slug })
		return
	}
	if r.Method == "GET" && len(parts) == 2 && parts[0] == "users" && parts[1] == a.app.Slug+"[bot]" {
		p.capture(w, "bot", func(body map[string]any) { body["id"], body["login"] = a.app.BotID, a.app.Slug+"[bot]" })
		return
	}
	if r.Method == "GET" && path == "/app" && a.jwt {
		jsonAnswer(w, 200, map[string]any{"id": a.app.ID, "slug": a.app.Slug})
		return
	}
	if r.Method == "GET" && path == "/app/installations" && a.jwt {
		rows := []map[string]any{}
		owners := make([]string, 0, len(a.app.Installations))
		for owner := range a.app.Installations {
			owners = append(owners, owner)
		}
		sort.Strings(owners)
		for _, owner := range owners {
			rows = append(rows, map[string]any{"id": a.app.Installations[owner], "account": map[string]string{"login": owner}, "permissions": permissions()})
		}
		jsonAnswer(w, 200, rows)
		return
	}
	if r.Method == "GET" && path == "/installation/repositories" && !a.jwt {
		page, limit := 1, 100
		var err error
		for key := range r.URL.Query() {
			if key != "page" && key != "per_page" {
				p.unknown(w)
				return
			}
		}
		if value := r.URL.Query().Get("page"); value != "" {
			page, err = strconv.Atoi(value)
			if err != nil || page < 1 {
				p.unknown(w)
				return
			}
		}
		if value := r.URL.Query().Get("per_page"); value != "" {
			limit, err = strconv.Atoi(value)
			if err != nil || limit < 1 || limit > 100 {
				p.unknown(w)
				return
			}
		}
		names := []string{}
		for name := range p.repositories {
			if strings.SplitN(name, "/", 2)[0] == a.owner {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		rows := []map[string]any{}
		start := (page - 1) * limit
		if start/limit != page-1 {
			p.unknown(w)
			return
		}
		for i := start; i < len(names) && i-start < limit; i++ {
			repo := p.repositories[names[i]].repository
			rows = append(rows, map[string]any{"id": repo.ID, "full_name": repo.Name, "default_branch": repo.DefaultBranch})
		}
		p.capture(w, "installation-repositories", func(body map[string]any) { body["total_count"], body["repositories"] = len(names), rows })
		return
	}
	if r.Method == "POST" && len(parts) == 4 && parts[0] == "app" && parts[1] == "installations" && parts[3] == "access_tokens" && a.jwt {
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			p.unknown(w)
			return
		}
		var input struct {
			Permissions   map[string]string `json:"permissions"`
			RepositoryIDs []int64           `json:"repository_ids"`
			Repositories  []string          `json:"repositories"`
		}
		if decode(r, &input) != nil {
			jsonAnswer(w, 400, map[string]string{"message": "Invalid request"})
			return
		}
		readOnly := true
		granted := permissions()
		for k, v := range input.Permissions {
			if _, ok := granted[k]; !ok || (v != "read" && v != "write") {
				p.unknown(w)
				return
			}
			if v == "write" {
				readOnly = false
			}
		}
		if released, ok := p.mint(a, id, input.Repositories, input.RepositoryIDs, readOnly); ok {
			jsonAnswer(w, 201, map[string]any{"token": released.Token, "expires_at": released.ExpiresAt, "permissions": input.Permissions, "repository_selection": "all"})
			return
		}
		jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	if r.Method == "GET" && len(parts) == 3 && (parts[0] == "users" || parts[0] == "orgs") && parts[2] == "installation" && a.jwt {
		id, found := a.app.Installations[strings.ToLower(parts[1])]
		if !found {
			jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		jsonAnswer(w, 200, map[string]any{"id": id, "permissions": permissions()})
		return
	}
	var repo *gitRepository
	tail := ""
	if len(parts) >= 3 && parts[0] == "repos" {
		repo = p.repositories[strings.ToLower(parts[1]+"/"+parts[2])]
		if len(parts) > 3 {
			tail = strings.Join(parts[3:], "/")
		}
	}
	if len(parts) == 2 && parts[0] == "repositories" {
		if r.Method == "GET" && p.capturedNumericAnswer(w, a, parts[1]) {
			return
		}
		for _, candidate := range p.repositories {
			if strconv.FormatInt(candidate.repository.ID, 10) == parts[1] {
				repo = candidate
				break
			}
		}
	}
	if repo == nil {
		p.unknown(w)
		return
	}
	if !a.jwt && strings.SplitN(repo.repository.Name, "/", 2)[0] != a.owner {
		jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	if r.Method == "GET" && tail == "installation" && a.jwt {
		id, found := a.app.Installations[strings.SplitN(repo.repository.Name, "/", 2)[0]]
		if !found {
			jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		jsonAnswer(w, 200, map[string]any{"id": id, "permissions": permissions()})
		return
	}
	if r.Method == "GET" && tail == "" {
		p.repositoryAnswer(w, repo.repository)
		return
	}
	if a.jwt {
		p.unknown(w)
		return
	}
	if r.Method != "GET" && a.readOnly {
		jsonAnswer(w, 403, map[string]string{"message": "Resource not accessible by integration"})
		return
	}
	if r.Method != http.MethodGet {
		repo.mu.Lock()
		defer repo.mu.Unlock()
	}
	if r.Method == http.MethodPost && tail == "git/refs" {
		before, err := p.refs(repo)
		if err != nil {
			p.internal(w, "read-refs")
			return
		}
		defer func() {
			after, err := p.refs(repo)
			if err != nil {
				p.fail("read-refs")
				return
			}
			p.changed(repo.repository.Name, before, after)
		}()
	}
	if p.repositoryAPI(w, r, repo, tail) {
		return
	}
	p.unknown(w)
}

func permissions() map[string]string {
	return map[string]string{"contents": "write", "metadata": "read", "issues": "write", "pull_requests": "write", "actions": "read", "checks": "write", "deployments": "write", "statuses": "write"}
}

func (p *Peer) unknown(w http.ResponseWriter) {
	p.fail("unknown-github-call")
	jsonAnswer(w, 501, map[string]string{"message": "Unregistered fixture request"})
}
func (p *Peer) internal(w http.ResponseWriter, reason string) {
	p.fail(reason)
	jsonAnswer(w, 500, map[string]string{"message": "Fixture failure"})
}

type captured struct {
	Status  int               `json:"status"`
	Body    map[string]any    `json:"body"`
	Headers map[string]string `json:"headers"`
}

func (p *Peer) loadCapture(dir, name string) (captured, error) {
	var c captured
	if strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return c, errors.New("invalid capture name")
	}
	body, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(body, &c)
	if err == nil && c.Body == nil {
		err = errors.New("capture has no body")
	}
	return c, err
}
func (p *Peer) capture(w http.ResponseWriter, name string, patch func(map[string]any)) {
	c, err := p.loadCapture(p.config.Captures, name)
	if err != nil {
		p.internal(w, "capture-unreadable")
		return
	}
	if patch != nil {
		patch(c.Body)
	}
	jsonAnswer(w, c.Status, c.Body)
}

type RepositoryOverride struct {
	ID          *int64  `json:"repository_id,omitempty"`
	FullName    *string `json:"full_name,omitempty"`
	Unavailable bool    `json:"unavailable,omitempty"`
	Capture     string  `json:"capture,omitempty"`
}

func (p *Peer) overrides() (map[string]RepositoryOverride, error) {
	var values map[string]RepositoryOverride
	err := readPrivate(filepath.Join(p.config.Root, "repository-overrides.json"), &values)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]RepositoryOverride{}, nil
	}
	return values, err
}
func (p *Peer) repositoryAnswer(w http.ResponseWriter, repo Repository) {
	p.mu.Lock()
	values, err := p.overrides()
	p.mu.Unlock()
	if err != nil {
		p.internal(w, "repository-overrides-unreadable")
		return
	}
	override := values[repo.Name]
	if override.Unavailable {
		jsonAnswer(w, 503, map[string]string{"message": "disposable GitHub unavailable"})
		return
	}
	name := "own-200"
	if override.Capture != "" {
		name = override.Capture
	}
	c, err := p.loadCapture(p.config.RepositoryCaptures, name)
	if err != nil {
		p.internal(w, "repository-capture-unreadable")
		return
	}
	if name == "own-200" {
		id, fullName := repo.ID, repo.Name
		if override.ID != nil {
			id = *override.ID
		}
		if override.FullName != nil {
			fullName = *override.FullName
		}
		_, short, _ := strings.Cut(fullName, "/")
		c.Body["id"], c.Body["full_name"], c.Body["name"] = id, fullName, short
		c.Body["url"], c.Body["html_url"] = "https://api.github.com/repos/"+fullName, "https://github.com/"+fullName
		c.Body["default_branch"] = repo.DefaultBranch
	}
	for key, value := range c.Headers {
		if strings.EqualFold(key, "Location") {
			w.Header().Set(key, value)
		}
	}
	jsonAnswer(w, c.Status, c.Body)
}

func (p *Peer) control(w http.ResponseWriter, r *http.Request) {
	if p.faultControl(w, r) {
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/healthz":
		status := 200
		state := "ready"
		if p.Err() != nil {
			status = 500
			state = "failed"
		}
		jsonAnswer(w, status, map[string]string{"state": state})
	case r.Method == "POST" && r.URL.Path == "/repositories":
		var input struct {
			Repository  string  `json:"repository"`
			ID          *int64  `json:"repository_id"`
			FullName    *string `json:"full_name"`
			Unavailable *bool   `json:"unavailable"`
			Capture     *string `json:"capture"`
		}
		if decode(r, &input) != nil || p.repositories[strings.ToLower(input.Repository)] == nil || (input.ID != nil && *input.ID <= 0) || (input.FullName != nil && !repositoryPattern.MatchString(*input.FullName)) {
			jsonAnswer(w, 400, map[string]string{"message": "invalid repository override"})
			return
		}
		if input.Capture != nil {
			switch *input.Capture {
			case "", "own-200", "old-name-301", "redirect-target-200", "missing-404":
			default:
				jsonAnswer(w, 400, map[string]string{"message": "unknown repository capture"})
				return
			}
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		values, err := p.overrides()
		if err != nil {
			jsonAnswer(w, 500, map[string]string{"message": "cannot read repository overrides"})
			return
		}
		name := strings.ToLower(input.Repository)
		value := values[name]
		if input.ID != nil {
			value.ID = input.ID
		}
		if input.FullName != nil {
			value.FullName = input.FullName
		}
		if input.Unavailable != nil {
			value.Unavailable = *input.Unavailable
		}
		if input.Capture != nil {
			value.Capture = *input.Capture
		}
		values[name] = value
		if err = atomicJSON(filepath.Join(p.config.Root, "repository-overrides.json"), values); err != nil {
			jsonAnswer(w, 500, map[string]string{"message": "cannot persist repository overrides"})
			return
		}
		jsonAnswer(w, 200, map[string]any{"repository": name, "repository_id": value.ID, "full_name": value.FullName, "unavailable": value.Unavailable, "capture": value.Capture})
	case r.Method == "GET" && r.URL.Path == "/refs":
		repo := p.repositories[r.URL.Query().Get("repository")]
		if repo == nil {
			http.NotFound(w, r)
			return
		}
		repo.mu.Lock()
		defer repo.mu.Unlock()
		refs, err := p.refs(repo)
		if err != nil {
			p.internal(w, "read-refs")
			return
		}
		jsonAnswer(w, 200, refs)
	default:
		http.NotFound(w, r)
	}
}

func (p *Peer) commitAnswer(w http.ResponseWriter, repo *gitRepository, revision string) {
	sha, err := p.git(repo, "", "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	detail, err := p.git(repo, "", "show", "-s", "--format=%P%x00%B", sha, "--")
	if err != nil {
		p.internal(w, "read-commit")
		return
	}
	parents, message, ok := strings.Cut(detail, "\x00")
	if !ok {
		p.internal(w, "read-commit")
		return
	}
	message = strings.TrimSpace(message)
	p.capture(w, "commit", func(body map[string]any) {
		rows := []map[string]string{}
		for _, parent := range strings.Fields(parents) {
			rows = append(rows, map[string]string{"sha": parent})
		}
		body["sha"], body["commit"], body["parents"] = sha, map[string]string{"message": message}, rows
	})
}

func (p *Peer) repositoryAPI(w http.ResponseWriter, r *http.Request, repo *gitRepository, tail string) bool {
	if r.Method == "GET" && strings.HasPrefix(tail, "git/ref/heads/") {
		branch := strings.TrimPrefix(tail, "git/ref/heads/")
		if !p.validBranch(repo, branch) {
			jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
			return true
		}
		sha, err := p.git(repo, "", "rev-parse", "--verify", "--end-of-options", "refs/heads/"+branch)
		if err != nil {
			jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
			return true
		}
		p.refAnswer(w, repo, 200, "refs/heads/"+branch, sha)
		return true
	}
	if r.Method == "POST" && tail == "git/refs" {
		var input struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		}
		if decode(r, &input) != nil || !strings.HasPrefix(input.Ref, "refs/heads/") || !p.validBranch(repo, strings.TrimPrefix(input.Ref, "refs/heads/")) || !objectPattern.MatchString(input.SHA) {
			jsonAnswer(w, 422, map[string]string{"message": "Invalid request"})
			return true
		}
		if _, err := p.git(repo, "", "update-ref", input.Ref, input.SHA, strings.Repeat("0", 40)); err != nil {
			jsonAnswer(w, 422, map[string]string{"message": "Reference already exists or object is absent"})
			return true
		}
		p.refAnswer(w, repo, 201, input.Ref, input.SHA)
		return true
	}
	if r.Method == "GET" && strings.HasPrefix(tail, "commits/") {
		revision := strings.TrimPrefix(tail, "commits/")
		if !objectPattern.MatchString(revision) && !p.validBranch(repo, revision) {
			jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
			return true
		}
		p.commitAnswer(w, repo, revision)
		return true
	}
	if tail == "pulls" && r.Method == "POST" {
		var input struct {
			Title string `json:"title"`
			Head  string `json:"head"`
			Base  string `json:"base"`
			Body  string `json:"body"`
			Draft bool   `json:"draft"`
		}
		if decode(r, &input) != nil || input.Title == "" || !p.validBranch(repo, input.Head) || !p.validBranch(repo, input.Base) {
			jsonAnswer(w, 422, map[string]string{"message": "Invalid request"})
			return true
		}
		pulls, err := p.readPulls(repo)
		if err != nil {
			p.internal(w, "read-pulls")
			return true
		}
		head, e1 := p.git(repo, "", "rev-parse", "--verify", "--end-of-options", "refs/heads/"+input.Head)
		base, e2 := p.git(repo, "", "rev-parse", "--verify", "--end-of-options", "refs/heads/"+input.Base)
		if e1 != nil || e2 != nil {
			jsonAnswer(w, 422, map[string]string{"message": "Head or base is absent"})
			return true
		}
		c, err := p.loadCapture(p.config.Captures, "pull")
		if err != nil {
			p.internal(w, "capture-unreadable")
			return true
		}
		number := len(pulls) + 1
		c.Body["id"], c.Body["number"], c.Body["title"], c.Body["state"], c.Body["merged"] = number, number, input.Title, "open", false
		c.Body["html_url"] = "https://github.com/" + repo.repository.Name + "/pull/" + strconv.Itoa(number)
		c.Body["head"], c.Body["base"] = map[string]string{"ref": input.Head, "sha": head}, map[string]string{"ref": input.Base, "sha": base}
		pulls = append(pulls, c.Body)
		if err = atomicJSON(repo.pullsFile, pulls); err != nil {
			p.internal(w, "persist-pull")
			return true
		}
		jsonAnswer(w, 201, c.Body)
		return true
	}
	if r.Method == "GET" && (tail == "pulls" || strings.HasPrefix(tail, "pulls/")) {
		pulls, err := p.readPulls(repo)
		if err != nil {
			p.internal(w, "read-pulls")
			return true
		}
		if tail == "pulls" {
			rows := []map[string]any{}
			for _, pull := range pulls {
				state := r.URL.Query().Get("state")
				if state != "all" && state != "" && pull["state"] != state {
					continue
				}
				if head := r.URL.Query().Get("head"); head != "" {
					_, branch, ok := strings.Cut(head, ":")
					if !ok {
						branch = head
					}
					if pull["head"].(map[string]any)["ref"] != branch {
						continue
					}
				}
				rows = append(rows, pull)
			}
			jsonAnswer(w, 200, rows)
			return true
		}
		number, err := strconv.Atoi(strings.TrimPrefix(tail, "pulls/"))
		if err != nil || number < 1 || number > len(pulls) {
			jsonAnswer(w, 404, map[string]string{"message": "Not Found"})
			return true
		}
		jsonAnswer(w, 200, pulls[number-1])
		return true
	}
	return false
}

func (p *Peer) refAnswer(w http.ResponseWriter, repo *gitRepository, status int, ref, sha string) {
	c, err := p.loadCapture(p.config.RefCaptures, "ref-create-201")
	if err != nil {
		p.internal(w, "ref-capture-unreadable")
		return
	}
	c.Body["ref"] = ref
	c.Body["url"] = "https://api.github.com/repos/" + repo.repository.Name + "/git/" + ref
	c.Body["object"] = map[string]string{"sha": sha, "type": "commit"}
	jsonAnswer(w, status, c.Body)
}

func (p *Peer) capturedNumericAnswer(w http.ResponseWriter, a authenticated, id string) bool {
	c, err := p.loadCapture(p.config.RepositoryCaptures, "redirect-target-200")
	if err != nil {
		p.internal(w, "repository-capture-unreadable")
		return true
	}
	number, ok := c.Body["id"].(float64)
	if !ok || strconv.FormatInt(int64(number), 10) != id {
		return false
	}
	p.mu.Lock()
	values, err := p.overrides()
	p.mu.Unlock()
	if err != nil {
		p.internal(w, "repository-overrides-unreadable")
		return true
	}
	for name, value := range values {
		if (value.Capture == "old-name-301" || value.Capture == "redirect-target-200") && (a.jwt || strings.SplitN(name, "/", 2)[0] == a.owner) {
			jsonAnswer(w, c.Status, c.Body)
			return true
		}
	}
	return false
}
func (p *Peer) readPulls(repo *gitRepository) ([]map[string]any, error) {
	var pulls []map[string]any
	err := readPrivate(repo.pullsFile, &pulls)
	if errors.Is(err, os.ErrNotExist) {
		return []map[string]any{}, nil
	}
	return pulls, err
}
func (p *Peer) validBranch(repo *gitRepository, branch string) bool {
	if branch == "" || strings.HasPrefix(branch, "-") {
		return false
	}
	_, err := p.git(repo, "", "check-ref-format", "refs/heads/"+branch)
	return err == nil
}

func (p *Peer) TokenCommand(app, binary string) (string, error) {
	if _, found := p.appNamed(app); !found || !filepath.IsAbs(binary) {
		return "", errors.New("token command needs a configured App and absolute executable")
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	path := filepath.Join(p.config.Root, "token-command-"+app+".sh")
	body := "#!/bin/sh\nexec " + quote(binary) + " token-command --file " + quote(p.ready.InventoryFile) + " --app " + quote(app) + "\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		return "", err
	}
	return path, nil
}
