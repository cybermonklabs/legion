//go:build privacyharness

package testprivacy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MintOptions controls only the external stand's answer. The broker's cache,
// clocks, policy, watchers and authorization are never changed by this peer.
type MintOptions struct {
	Arm             string `json:"arm"`
	Carried         string `json:"carried,omitempty"`
	LifetimeSeconds int    `json:"lifetime_seconds,omitempty"`
	DistinctTokens  bool   `json:"distinct_tokens,omitempty"`
}

const (
	normalTokenLifetime  = time.Hour
	carriedTokenLifetime = 6 * time.Minute
	maxArmLength         = 160
)

func (o MintOptions) lifetime() time.Duration {
	if o.LifetimeSeconds == 0 {
		return normalTokenLifetime
	}
	return time.Duration(o.LifetimeSeconds) * time.Second
}

func (o MintOptions) validate() error {
	if len(o.Arm) > maxArmLength || strings.ContainsAny(o.Arm, "\r\n") {
		return errors.New("invalid arm label")
	}
	if o.lifetime() == normalTokenLifetime && o.Carried == "" {
		return nil
	}
	if o.lifetime() == carriedTokenLifetime && (o.Carried == "withdrawn" || o.Carried == "unreadable") && o.DistinctTokens && o.Arm != "" {
		return nil
	}
	return errors.New("token lifetime is one hour, or six minutes with distinct tokens in a named carried arm")
}

type Mint struct {
	App            string    `json:"app"`
	AppID          int64     `json:"app_id"`
	Owner          string    `json:"owner"`
	InstallationID int64     `json:"installation_id"`
	Repositories   []string  `json:"repositories"`
	RepositoryIDs  []int64   `json:"repository_ids"`
	Arm            string    `json:"arm"`
	At             time.Time `json:"at"`
	ExpiresAt      time.Time `json:"expires_at"`
	CredentialHash string    `json:"credential_hash"`
}

type heldReceivePack struct {
	Repository     string    `json:"repository"`
	Nonce          string    `json:"nonce"`
	Arm            string    `json:"arm"`
	ReceivedAt     time.Time `json:"received_at,omitzero"`
	ReleasedAt     time.Time `json:"released_at,omitzero"`
	DisconnectedAt time.Time `json:"disconnected_at,omitzero"`
	CompletedAt    time.Time `json:"completed_at,omitzero"`
	CredentialHash string    `json:"credential_hash,omitempty"`
	ExpiresAt      time.Time `json:"expires_at,omitzero"`
	Requests       int       `json:"requests"`
	release        chan struct{}
}

func credentialHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (p *Peer) credentials() []credential {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := append([]credential(nil), p.inventory.Credentials...)
	return append(out, p.inventory.Minted...)
}

func (p *Peer) appNamed(name string) (App, bool) {
	for _, app := range p.config.Apps {
		if app.Name == name {
			return app, true
		}
	}
	return App{}, false
}

func (p *Peer) installationFor(token string) (authenticated, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, credentials := range [][]credential{p.inventory.Credentials, p.inventory.Minted} {
		for _, c := range credentials {
			if c.Token == token && c.ExpiresAt.After(time.Now()) {
				app, ok := p.appNamed(c.App)
				return authenticated{app: app, owner: c.Owner, readOnly: c.ReadOnly, installation: c.Installation}, ok
			}
		}
	}
	return authenticated{}, false
}

func (p *Peer) mint(a authenticated, id int64, repositories []string, repositoryIDs []int64, readOnly bool) (Installation, bool) {
	p.mu.Lock()
	options := p.mintOptions
	var match *credential
	for i := range p.inventory.Credentials {
		c := &p.inventory.Credentials[i]
		if c.App == a.app.Name && c.ID == id && c.ReadOnly == readOnly {
			match = c
			break
		}
	}
	if match == nil {
		p.mu.Unlock()
		return Installation{}, false
	}
	released := match.Installation
	now := time.Now().UTC()
	released.ExpiresAt = now.Add(options.lifetime())
	if options.DistinctTokens {
		var random [24]byte
		if _, err := rand.Read(random[:]); err != nil {
			p.mu.Unlock()
			p.fail("mint-randomness")
			return Installation{}, false
		}
		released.Token = "ghs_" + hex.EncodeToString(random[:])
		p.inventory.Minted = append(p.inventory.Minted, credential{App: a.app.Name, Owner: match.Owner, ReadOnly: readOnly, Installation: released})
	} else {
		match.ExpiresAt = released.ExpiresAt
	}
	err := atomicJSON(p.ready.InventoryFile, p.inventory)
	row := Mint{App: a.app.Name, AppID: a.app.ID, Owner: match.Owner, InstallationID: id, Repositories: append([]string{}, repositories...), RepositoryIDs: append([]int64{}, repositoryIDs...), Arm: options.Arm, At: now, ExpiresAt: released.ExpiresAt, CredentialHash: credentialHash(released.Token)}
	p.mints = append(p.mints, row)
	p.mu.Unlock()
	if err != nil {
		p.fail("persist-minted-credential")
		return Installation{}, false
	}
	p.record(Event{Kind: "mint", Mint: &row})
	return released, true
}

// faultControl has no policy decision. A driver names its observation arm and
// controls when the fixture finishes a response that has already started.
func (p *Peer) faultControl(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == "POST" && r.URL.Path == "/faults/mint" {
		var options MintOptions
		if decode(r, &options) != nil || options.validate() != nil {
			jsonAnswer(w, 400, map[string]string{"message": "invalid mint observation options"})
			return true
		}
		p.mu.Lock()
		p.mintOptions = options
		p.mu.Unlock()
		jsonAnswer(w, 200, options)
		return true
	}
	if r.Method == "GET" && r.URL.Path == "/mints" {
		p.mu.Lock()
		rows := append([]Mint{}, p.mints...)
		p.mu.Unlock()
		jsonAnswer(w, 200, rows)
		return true
	}
	if r.URL.Path != "/faults/receive-pack" && r.URL.Path != "/faults/receive-pack/release" {
		return false
	}
	if r.Method == "GET" && r.URL.Path == "/faults/receive-pack" {
		p.mu.Lock()
		defer p.mu.Unlock()
		held := p.held[r.URL.Query().Get("nonce")]
		if held == nil {
			http.NotFound(w, r)
			return true
		}
		jsonAnswer(w, 200, held)
		return true
	}
	if r.Method != "POST" {
		http.NotFound(w, r)
		return true
	}
	var input struct {
		Repository string `json:"repository"`
		Nonce      string `json:"nonce"`
		Arm        string `json:"arm"`
	}
	if decode(r, &input) != nil || !loginPattern.MatchString(input.Nonce) {
		jsonAnswer(w, 400, map[string]string{"message": "nonce must be a short alphanumeric label"})
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.URL.Path == "/faults/receive-pack/release" {
		held := p.held[input.Nonce]
		if held == nil || !held.ReleasedAt.IsZero() {
			jsonAnswer(w, 409, map[string]string{"message": "unknown or released barrier"})
			return true
		}
		held.ReleasedAt = time.Now().UTC()
		close(held.release)
		jsonAnswer(w, 200, held)
		return true
	}
	if p.repositories[input.Repository] == nil || p.held[input.Nonce] != nil || input.Arm == "" || len(input.Arm) > maxArmLength {
		jsonAnswer(w, 400, map[string]string{"message": "invalid held receive-pack observation"})
		return true
	}
	p.held[input.Nonce] = &heldReceivePack{Repository: input.Repository, Nonce: input.Nonce, Arm: input.Arm, release: make(chan struct{})}
	jsonAnswer(w, 201, p.held[input.Nonce])
	return true
}

func (p *Peer) heldPack(w http.ResponseWriter, r *http.Request, a authenticated, repo string) bool {
	nonce := r.Header.Get("X-Privacy-Nonce")
	p.mu.Lock()
	held := p.held[nonce]
	if held == nil {
		p.mu.Unlock()
		return false
	}
	if held.Repository != repo {
		p.mu.Unlock()
		p.unknown(w)
		return true
	}
	held.Requests++
	if held.Requests != 1 {
		p.mu.Unlock()
		p.fail("carried-replacement-request")
		http.Error(w, "duplicate carried request", 409)
		return true
	}
	held.ReceivedAt = time.Now().UTC()
	held.CredentialHash = credentialHash(a.installation.Token)
	held.ExpiresAt = a.installation.ExpiresAt
	at, hash, expiry, arm := held.ReceivedAt, held.CredentialHash, held.ExpiresAt, held.Arm
	p.mu.Unlock()
	// Read the POST body before holding the response, so net/http can observe
	// a disconnect while no further body bytes or response writes are due.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		http.Error(w, "cannot read observation body", 400)
		return true
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("X-Privacy-Nonce", nonce)
	w.WriteHeader(200)
	_, err := fmt.Fprintf(w, "privacy-first:%s\n", nonce)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	p.record(Event{Kind: "carried-receipt", Repository: repo, Arm: arm, Nonce: nonce, At: at, CredentialHash: hash, CredentialExpiresAt: expiry, CredentialClass: a.class()})
	if err == nil {
		select {
		case <-r.Context().Done():
			err = r.Context().Err()
		case <-held.release:
		}
	}
	if err == nil && r.Context().Err() != nil {
		err = r.Context().Err()
	}
	if err == nil {
		_, err = fmt.Fprintf(w, "privacy-final:%s\n", nonce)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	now := time.Now().UTC()
	kind := "carried-complete"
	p.mu.Lock()
	if err != nil {
		held.DisconnectedAt = now
		kind = "carried-disconnect"
	} else {
		held.CompletedAt = now
	}
	released := held.ReleasedAt
	p.mu.Unlock()
	p.record(Event{Kind: kind, Repository: repo, Arm: arm, Nonce: nonce, At: now, BarrierReleasedAt: released, CredentialHash: hash, CredentialExpiresAt: expiry, CredentialClass: a.class()})
	return true
}
