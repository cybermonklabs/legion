//go:build privacyharness

package testprivacy

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type RefChange struct {
	Ref    string `json:"ref"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type Event struct {
	Kind                string      `json:"kind"`
	Method              string      `json:"method,omitempty"`
	Origin              string      `json:"origin,omitempty"`
	Path                string      `json:"path,omitempty"`
	Status              int         `json:"status"`
	CredentialClass     string      `json:"credential_class,omitempty"`
	Repository          string      `json:"repository,omitempty"`
	Refs                []RefChange `json:"refs,omitempty"`
	Command             []string    `json:"command,omitempty"`
	Failure             string      `json:"failure,omitempty"`
	Mint                *Mint       `json:"mint,omitempty"`
	Arm                 string      `json:"arm,omitempty"`
	Nonce               string      `json:"nonce,omitempty"`
	At                  time.Time   `json:"at,omitzero"`
	BarrierReleasedAt   time.Time   `json:"barrier_released_at,omitzero"`
	CredentialHash      string      `json:"credential_hash,omitempty"`
	CredentialExpiresAt time.Time   `json:"credential_expires_at,omitzero"`
}

type Ready struct {
	APIAddress    string            `json:"api_address"`
	GitAddress    string            `json:"git_address"`
	ProxyURL      string            `json:"proxy_url"`
	ControlURL    string            `json:"control_url"`
	CAFile        string            `json:"ca_file"`
	CAKeyFile     string            `json:"ca_key_file"`
	InventoryFile string            `json:"inventory_file"`
	EvidenceFile  string            `json:"evidence_file"`
	AppKeys       map[string]string `json:"app_keys"`
	Environment   []string          `json:"environment"`
}

type Peer struct {
	config       Config
	inventory    privateInventory
	keys         map[string]*rsa.PrivateKey
	repositories map[string]*gitRepository
	certificates map[string]*tls.Certificate
	ready        Ready
	servers      []*http.Server
	listeners    []net.Listener
	mu           sync.Mutex
	evidence     *os.File
	failures     []string
	connections  map[net.Conn]bool
	closed       bool
	mintOptions  MintOptions
	mints        []Mint
	held         map[string]*heldReceivePack
	closeOnce    sync.Once
}

// Start takes ownership of the supplied listeners, including on a failed start.
func Start(c Config, sockets Listeners) (_ *Peer, err error) {
	// Register caller-owned sockets before any fallible setup.
	p := &Peer{config: c, keys: map[string]*rsa.PrivateKey{}, repositories: map[string]*gitRepository{}, certificates: map[string]*tls.Certificate{}, connections: map[net.Conn]bool{}, mintOptions: c.Mint, held: map[string]*heldReceivePack{}}
	for _, l := range []net.Listener{sockets.API, sockets.Git, sockets.Proxy, sockets.Control} {
		if l != nil {
			p.listeners = append(p.listeners, l)
		}
	}
	defer func() {
		if err != nil {
			p.Close()
		}
	}()
	if err = validate(c); err != nil {
		return nil, err
	}
	if err = os.MkdirAll(c.Root, 0700); err != nil {
		return nil, err
	}
	if err = os.Chmod(c.Root, 0700); err != nil {
		return nil, err
	}
	p.inventory, err = makeInventory(c)
	if err != nil {
		return nil, err
	}
	for name, path := range p.inventory.Keys {
		body, e := os.ReadFile(path)
		if e != nil {
			return nil, e
		}
		block, _ := pem.Decode(body)
		if block == nil {
			return nil, errors.New("invalid fixture App key")
		}
		key, e := x509.ParsePKCS1PrivateKey(block.Bytes)
		if e != nil {
			return nil, e
		}
		p.keys[name] = key
	}
	p.ready = Ready{CAFile: filepath.Join(c.Root, "ca.pem"), CAKeyFile: p.inventory.CAKeyFile, InventoryFile: filepath.Join(c.Root, "credentials.json"), EvidenceFile: filepath.Join(c.Root, "requests.jsonl"), AppKeys: p.inventory.Keys}
	p.evidence, err = os.OpenFile(p.ready.EvidenceFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err = p.makeCertificates(); err != nil {
		return nil, err
	}
	for _, r := range c.Repositories {
		if err = p.addRepository(r); err != nil {
			return nil, err
		}
	}
	api, err := p.listen(sockets.API)
	if err != nil {
		return nil, err
	}
	git, err := p.listen(sockets.Git)
	if err != nil {
		return nil, err
	}
	proxy, err := p.listen(sockets.Proxy)
	if err != nil {
		return nil, err
	}
	control, err := p.listen(sockets.Control)
	if err != nil {
		return nil, err
	}
	p.ready.APIAddress, p.ready.GitAddress = api.Addr().String(), git.Addr().String()
	p.ready.ProxyURL, p.ready.ControlURL = "http://"+proxy.Addr().String(), "http://"+control.Addr().String()
	p.ready.Environment = []string{"HTTPS_PROXY=" + p.ready.ProxyURL, "https_proxy=" + p.ready.ProxyURL, "HTTP_PROXY=" + p.ready.ProxyURL, "http_proxy=" + p.ready.ProxyURL, "ALL_PROXY=", "all_proxy=", "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE=" + p.ready.CAFile, "GIT_SSL_CAINFO=" + p.ready.CAFile, "CURL_CA_BUNDLE=" + p.ready.CAFile}
	p.serve(api, p.https("api.github.com", http.HandlerFunc(p.api)), true)
	p.serve(git, p.https("github.com", http.HandlerFunc(p.gitHTTP)), true)
	p.serve(proxy, http.HandlerFunc(p.proxy), false)
	p.serve(control, http.HandlerFunc(p.control), false)
	return p, nil
}

func (p *Peer) listen(held net.Listener) (net.Listener, error) {
	if held != nil {
		return held, nil
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		p.listeners = append(p.listeners, l)
	}
	return l, err
}

func (p *Peer) serve(l net.Listener, h http.Handler, secure bool) {
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	p.servers = append(p.servers, s)
	if secure {
		l = tls.NewListener(l, &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert := p.certificates[hello.ServerName]
			if cert == nil {
				return nil, errors.New("fixture refuses TLS name")
			}
			return cert, nil
		}})
	}
	go func() {
		if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			p.fail("server-ended")
		}
	}()
}

func (p *Peer) https(host string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Host != host && r.Host != host+":443") || r.TLS == nil || r.TLS.ServerName != host {
			p.fail("outside-fixture-origin")
			http.Error(w, "fixture origin refused", 421)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (p *Peer) Ready() Ready {
	r := p.ready
	r.Environment = append([]string(nil), r.Environment...)
	r.AppKeys = map[string]string{}
	for k, v := range p.ready.AppKeys {
		r.AppKeys[k] = v
	}
	return r
}

func (p *Peer) record(e Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.evidence == nil {
		return
	}
	// Request text and command arguments are untrusted. Even an unexpected call
	// containing a run token must leave no credential in the evidence.
	body, err := json.Marshal(e)
	if err != nil {
		p.failures = append(p.failures, "evidence-encoding")
		return
	}
	text := string(body)
	for _, c := range p.inventory.Credentials {
		text = strings.ReplaceAll(text, c.Token, "[credential]")
	}
	for _, c := range p.inventory.Minted {
		text = strings.ReplaceAll(text, c.Token, "[credential]")
	}
	if _, err = p.evidence.WriteString(text + "\n"); err != nil {
		p.failures = append(p.failures, "evidence-write")
	}
}

func (p *Peer) fail(reason string) {
	p.mu.Lock()
	p.failures = append(p.failures, reason)
	p.mu.Unlock()
	p.record(Event{Kind: "failure", Failure: reason})
}

func (p *Peer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.failures) > 0 {
		return fmt.Errorf("GitHub fixture failed: %s", strings.Join(p.failures, ", "))
	}
	return nil
}

func (p *Peer) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		for c := range p.connections {
			_ = c.Close()
		}
		p.mu.Unlock()
		for _, s := range p.servers {
			_ = s.Close()
		}
		for _, l := range p.listeners {
			_ = l.Close()
		}
		p.mu.Lock()
		if p.evidence != nil {
			_ = p.evidence.Close()
			p.evidence = nil
		}
		p.mu.Unlock()
	})
}

// Client keeps the shipped HTTPS origins and trusts only the run's CA. The
// CONNECT peer has a closed two-origin allowlist and never resolves a hostname.
func (p *Peer) Client() *http.Client {
	roots := x509.NewCertPool()
	body, err := os.ReadFile(p.ready.CAFile)
	if err != nil || !roots.AppendCertsFromPEM(body) {
		panic("fixture CA disappeared")
	}
	proxy, _ := url.Parse(p.ready.ProxyURL)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}, Timeout: 5 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if !fixtureURL(r.URL) {
			p.fail("outside-fixture-redirect")
			return errors.New("fixture refuses redirect origin")
		}
		if len(via) >= 10 {
			return errors.New("too many fixture redirects")
		}
		return nil
	}}
}

func fixtureURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && (u.Host == "api.github.com" || u.Host == "api.github.com:443" || u.Host == "github.com" || u.Host == "github.com:443")
}

func (p *Peer) proxy(w http.ResponseWriter, r *http.Request) {
	target := ""
	if r.Method == http.MethodConnect {
		switch r.Host {
		case "api.github.com:443":
			target = p.ready.APIAddress
		case "github.com:443":
			target = p.ready.GitAddress
		}
	}
	if target == "" {
		p.record(Event{Kind: "request", Method: r.Method, Origin: "outside-fixture", Status: 403, CredentialClass: "none"})
		p.fail("outside-fixture-destination")
		http.Error(w, "only fixture GitHub HTTPS origins are allowed", 403)
		return
	}
	upstream, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		p.fail("fixture-tunnel-dial")
		http.Error(w, "fixture unavailable", 502)
		return
	}
	conn, reader, err := w.(http.Hijacker).Hijack()
	if err != nil {
		_ = upstream.Close()
		p.fail("fixture-tunnel-hijack")
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		_ = upstream.Close()
		return
	}
	p.connections[conn], p.connections[upstream] = true, true
	p.mu.Unlock()
	defer func() {
		_ = conn.Close()
		_ = upstream.Close()
		p.mu.Lock()
		delete(p.connections, conn)
		delete(p.connections, upstream)
		p.mu.Unlock()
	}()
	if _, err = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(upstream, reader); _ = upstream.Close(); close(done) }()
	_, _ = io.Copy(conn, upstream)
	_ = conn.Close()
	<-done
}

func (p *Peer) makeCertificates() error {
	caKey, ca, err := p.certificateAuthority()
	if err != nil {
		return err
	}
	now := time.Now()
	for i, host := range []string{"api.github.com", "github.com"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)), DNSNames: []string{host}, Subject: pkix.Name{CommonName: host}, NotBefore: now.Add(-time.Minute), NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
		if err != nil {
			return err
		}
		p.certificates[host] = &tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}
	}
	return nil
}

// InstallCA is called only by the disposable Job, never by a unit test or a
// production binary. The caller chooses its container's system-root file.
func (p *Peer) InstallCA(destination string) error {
	if !filepath.IsAbs(destination) || filepath.Ext(destination) != ".crt" {
		return errors.New("system CA destination must be an absolute .crt file")
	}
	body, err := os.ReadFile(p.ready.CAFile)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if errors.Is(err, os.ErrExist) {
		existing, readErr := os.ReadFile(destination)
		if readErr == nil && bytes.Equal(existing, body) {
			return nil
		}
		return errors.New("system CA destination belongs to another run")
	}
	if err != nil {
		return err
	}
	_, err = file.Write(body)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func jsonAnswer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}
func decode(r *http.Request, into any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := d.Decode(into); err != nil {
		return err
	}
	var more any
	if d.Decode(&more) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
