package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

var mixCredentialFiles = []struct{ kind, flag, holds string }{
	{accesslog.KindToken, "personal-token-file", "a personal agent token of the copy"},
	{accesslog.KindService, "service-token-file", "a service-account token the copy's Dispatch verifies"},
	{accesslog.KindBrokerToken, "broker-token-file", "an access token the copy's secrets broker answers active, presented under DPoP"},
}

const mixBrokerKeyFlag = "broker-key-file"

const mixDaemonTokensFlag = "daemon-broker-tokens-file"

func daemonCredentialKey(project string) string {
	return accesslog.KindBrokerToken + ":daemon:" + project
}

type callerCredential struct {
	token string
	key   *ecdsa.PrivateKey
}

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

// authorBrokerToken is token with a session and its person written after it. The broker's stand-in
// alone reads them and answers with that session (stubBroker.introspect), so the load writes as an
// item's own author without a minted token for each author of the copy.
func authorBrokerToken(token, session, person string) string {
	enc := base64.RawURLEncoding
	return token + "." + enc.EncodeToString([]byte(session)) + "." + enc.EncodeToString([]byte(person))
}

func splitAuthorBrokerToken(presented string) (token, session, person string, ok bool) {
	parts := strings.Split(presented, ".")
	if len(parts) != 3 {
		return "", "", "", false
	}
	enc := base64.RawURLEncoding
	id, err := enc.DecodeString(parts[1])
	who, whoErr := enc.DecodeString(parts[2])
	if err != nil || whoErr != nil || len(id) == 0 {
		return "", "", "", false
	}
	return parts[0], string(id), string(who), true
}

type mixCredentials map[string]*callerCredential

func (c mixCredentials) of(req mixRequest) *callerCredential {
	held := c[req.credentialKey()]
	if held == nil || req.author.session == "" {
		return held
	}
	return &callerCredential{token: authorBrokerToken(held.token, req.author.session, req.author.person), key: held.key}
}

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

const mixUnnamedCredential = "a session's credential the mix does not name"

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
					if credential == accesslog.KindBrokerToken && sentByDaemon(e.Method+" "+e.Route) {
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
