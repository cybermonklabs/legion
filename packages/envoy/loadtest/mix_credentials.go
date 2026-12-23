package main

// The credentials a saved mix's replay presents. Each agent request goes with the copy's
// credential of the kind its caller presented on the named day: the request line's caller_kind
// (accesslog's caller kinds), or for a session, the credential the line says it named the session
// under. A run whose mix holds a kind it holds no credential of is refused before it starts.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

// mixCredentialFiles are the flags of the files holding the copy's credential of each agent caller
// kind beside the shared agent token, which the endpoint's -token-file holds; a broker's access
// token also needs the key it is bound to (mixBrokerKeyFlag).
var mixCredentialFiles = []struct{ kind, flag, holds string }{
	{accesslog.KindToken, "personal-token-file", "a personal agent token of the copy"},
	{accesslog.KindService, "service-token-file", "a service-account token the copy's Dispatch verifies"},
	{accesslog.KindBrokerToken, "broker-token-file", "an access token the copy's secrets broker answers active, presented under DPoP"},
}

// mixBrokerKeyFlag is the flag of the file holding the PEM of the P-256 key the broker token of
// -broker-token-file is bound to, which signs each request's DPoP proof.
const mixBrokerKeyFlag = "broker-key-file"

const mixDaemonTokensFlag = "daemon-broker-tokens-file"

func daemonCredentialKey(project string) string {
	return accesslog.KindBrokerToken + ":daemon:" + project
}

// callerCredential is an agent credential a request presents in the shared bearer's place: a
// bearer token, or with key a broker's access token under the DPoP scheme.
type callerCredential struct {
	token string
	key   *ecdsa.PrivateKey
}

// present sets the request's credential on h: a bearer, or the DPoP token beside a proof of its
// key naming method and target without its query (RFC 9449), signed for this one request.
func (c *callerCredential) present(h http.Header, method, target string) error {
	if c.key == nil {
		h.Set("Authorization", "Bearer "+c.token)
		return nil
	}
	htu, _, _ := strings.Cut(target, "?")
	proof, err := dpopproof.Sign(c.key, method, htu, "", dpopproof.TokenHash(c.token))
	if err != nil {
		return fmt.Errorf("sign the broker token's proof: %w", err)
	}
	h.Set("Authorization", "DPoP "+c.token)
	h.Set("DPoP", proof)
	return nil
}

// mixCredentials are the credentials a replay holds, by the caller kind that presents each: the
// shared agent token, always held, as nil (api.send's own bearer), and each kind whose file the
// run named.
type mixCredentials map[string]*callerCredential

// readMixCredentials reads the credential files o names, refusing a broker token without its key
// or a key without its token, and a key that is no P-256 private key.
func readMixCredentials(o mixReplayOptions) (mixCredentials, error) {
	creds := mixCredentials{accesslog.KindSharedToken: nil}
	for _, f := range mixCredentialFiles {
		path := o.credentialFiles[f.kind]
		if path == "" {
			continue
		}
		var token string
		if err := readCredentials(credentialFile{"-" + strings.TrimSuffix(f.flag, "-file"), "-" + f.flag, path, &token}); err != nil {
			return nil, err
		}
		creds[f.kind] = &callerCredential{token: token}
	}
	if o.daemonBrokerTokensFile != "" {
		var raw string
		if err := readCredentials(credentialFile{"-daemon-broker-tokens", "-" + mixDaemonTokensFlag, o.daemonBrokerTokensFile, &raw}); err != nil {
			return nil, err
		}
		var tokens map[string]string
		if err := json.Unmarshal([]byte(raw), &tokens); err != nil || len(tokens) == 0 {
			return nil, fmt.Errorf("-%s %s must hold a nonempty JSON object of project names to tokens", mixDaemonTokensFlag, o.daemonBrokerTokensFile)
		}
		for project, token := range tokens {
			if project == "" || strings.TrimSpace(token) == "" {
				return nil, fmt.Errorf("-%s %s holds an empty project name or token", mixDaemonTokensFlag, o.daemonBrokerTokensFile)
			}
			creds[daemonCredentialKey(project)] = &callerCredential{token: token}
		}
	}
	hasBroker := creds[accesslog.KindBrokerToken] != nil || o.daemonBrokerTokensFile != ""
	switch {
	case !hasBroker && o.brokerKeyFile == "":
		return creds, nil
	case !hasBroker:
		return nil, fmt.Errorf("-%s names a key, but neither -broker-token-file nor -%s names tokens", mixBrokerKeyFlag, mixDaemonTokensFlag)
	case o.brokerKeyFile == "":
		return nil, fmt.Errorf("broker tokens require -%s to sign their proofs", mixBrokerKeyFlag)
	}
	var raw string
	if err := readCredentials(credentialFile{"-broker-key", "-" + mixBrokerKeyFlag, o.brokerKeyFile, &raw}); err != nil {
		return nil, err
	}
	key, err := parseBrokerKey([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("-%s %s: %w", mixBrokerKeyFlag, o.brokerKeyFile, err)
	}
	for kind, credential := range creds {
		if kind == accesslog.KindBrokerToken || strings.HasPrefix(kind, accesslog.KindBrokerToken+":daemon:") {
			credential.key = key
		}
	}
	return creds, nil
}

// parseBrokerKey reads a P-256 private key from PEM, in SEC 1 (EC PRIVATE KEY) or PKCS #8 (PRIVATE
// KEY) form.
func parseBrokerKey(raw []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("holds no PEM block")
	}
	var key *ecdsa.PrivateKey
	switch block.Type {
	case "EC PRIVATE KEY":
		k, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("its EC PRIVATE KEY does not parse: %w", err)
		}
		key = k
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("its PRIVATE KEY does not parse: %w", err)
		}
		ec, ok := k.(*ecdsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("its PRIVATE KEY is a %T, not an EC key", k)
		}
		key = ec
	default:
		return nil, fmt.Errorf("holds a PEM block of type %q, not EC PRIVATE KEY or PRIVATE KEY", block.Type)
	}
	if key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("holds a key on %s, and a DPoP proof is signed ES256, on P-256", key.Curve.Params().Name)
	}
	return key, nil
}

// credentialFlags are the flags that give the credential of kind, for a refusal to name.
func credentialFlags(kind string) string {
	for _, f := range mixCredentialFiles {
		if f.kind == kind {
			if kind == accesslog.KindBrokerToken {
				return "-" + f.flag + " and -" + mixBrokerKeyFlag
			}
			return "-" + f.flag
		}
	}
	if strings.HasPrefix(kind, accesslog.KindBrokerToken+":daemon:") {
		return "-" + mixDaemonTokensFlag + " and -" + mixBrokerKeyFlag
	}
	return "no flag: loadgen holds no credential of this kind"
}

// mixUnnamedCredential is the credential a session's request presents on a route whose mix names
// none of its session requests' credentials: a mix read before the request line named them.
const mixUnnamedCredential = "a session's credential the mix does not name"

// credentialGaps refuses the plan where an entry the replay draws presents a credential creds
// holds none of, naming each such credential, the entries that present it, their requests a second
// and the flags that give it.
func (s *mixSetup) credentialGaps(creds mixCredentials) error {
	type gap struct {
		perSecond float64
		entries   []string
	}
	gaps := map[string]*gap{}
	add := func(credential, entry string, perSecond float64) {
		if _, held := creds[credential]; held || perSecond <= 0 {
			return
		}
		g := gaps[credential]
		if g == nil {
			g = &gap{}
			gaps[credential] = g
		}
		g.perSecond += perSecond
		if !slices.Contains(g.entries, entry) {
			g.entries = append(g.entries, entry)
		}
	}
	for _, e := range s.entries {
		if !s.drawn(e) {
			continue
		}
		for kind, rate := range e.rates {
			switch kind {
			case mixPersonKind, mixAnonymousKind:
			case accesslog.KindSession:
				named := e.sessionCredentials()
				if len(named) == 0 {
					add(mixUnnamedCredential, e.Name, rate)
				}
				for credential, share := range named {
					if credential == accesslog.KindBrokerToken && mixDaemonWrites[e.Method+" "+e.Route] {
						for _, project := range s.projects {
							add(daemonCredentialKey(project), e.Name, rate*share)
						}
					} else {
						add(credential, e.Name, rate*share)
					}
				}
			default:
				add(kind, e.Name, rate)
			}
		}
	}
	if len(gaps) == 0 {
		return nil
	}
	var lines []string
	for _, credential := range sortedKeys(gaps) {
		g := gaps[credential]
		slices.Sort(g.entries)
		shown := g.entries
		if len(shown) > 5 {
			shown = append(slices.Clone(shown[:5]), fmt.Sprintf("and %d more", len(g.entries)-5))
		}
		give := credentialFlags(credential)
		if credential == mixUnnamedCredential {
			give = "a mix whose request lines name the credential each session request presented (loadgen mix-fetch of such a day)"
		}
		lines = append(lines, fmt.Sprintf("%s: %.3g requests a second of %s; give %s", credential, g.perSecond, strings.Join(shown, ", "), give))
	}
	return fmt.Errorf("the mix's callers present credentials this run holds none of:\n  %s", strings.Join(lines, "\n  "))
}

// sessionCredentials are the shares of the credentials the named day's session requests of e's
// route named their session under, by kind (mixPeers.Credentials); none where the mix names none.
func (e *mixEntry) sessionCredentials() map[string]float64 {
	out := map[string]float64{}
	if e.source == nil {
		return out
	}
	var sum float64
	for _, c := range e.source.Peers.Credentials {
		sum += c.Requests
	}
	if sum <= 0 {
		return out
	}
	for kind, c := range e.source.Peers.Credentials {
		if c.Requests > 0 {
			out[kind] = c.Requests / sum
		}
	}
	return out
}
