package dispatchdaemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dpopproof"
)

const (
	daemonURLVar   = "LEGION_DAEMON_URL"
	processKeyVar  = "LEGION_PROCESS_KEY_FILE"
	keyDirVar      = "AGENT_SECRETS_KEY_DIR"
	answerDuration = 45 * time.Second
	nonceCode      = "USE_DPOP_NONCE"
)

var daemonHTTP = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true, ForceAttemptHTTP2: true},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type daemonTarget struct {
	url *url.URL
	key *ecdsa.PrivateKey
}

func (c Client) daemonTarget() (daemonTarget, error) {
	base := strings.TrimSpace(c.getenv(daemonURLVar))
	if base == "" {
		return daemonTarget{}, failure("NO_DAEMON_URL", "%s is not set. Only an agent that Legion started can run this command.", daemonURLVar)
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return daemonTarget{}, failure("INVALID_DAEMON_URL", "%s must be an HTTP or HTTPS address without credentials", daemonURLVar)
	}
	key, err := c.processKey()
	if err != nil {
		return daemonTarget{}, err
	}
	return daemonTarget{url: parsed, key: key}, nil
}

func (c Client) processKey() (*ecdsa.PrivateKey, error) {
	setting := processKeyVar
	path := strings.TrimSpace(c.getenv(setting))
	if path == "" {
		setting = keyDirVar
		dir := strings.TrimSpace(c.getenv(setting))
		if dir == "" {
			return nil, failure("NO_PROCESS_KEY", "neither %s nor %s is set", processKeyVar, keyDirVar)
		}
		path = filepath.Join(dir, "key.pem")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return nil, failure("NO_PROCESS_KEY", "read the process key that %s names: %v", setting, underlyingFileError(err))
	}
	block, _ := pem.Decode(encoded)
	if block == nil {
		return nil, failure("NO_PROCESS_KEY", "the process key that %s names must be a private key in PEM format", setting)
	}
	var value any
	switch block.Type {
	case "PRIVATE KEY":
		value, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		value, err = x509.ParseECPrivateKey(block.Bytes)
	}
	key, ok := value.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil, failure("NO_PROCESS_KEY", "the process key that %s names must be a P-256 private key", setting)
	}
	return key, nil
}

type refusal struct {
	Code   string `json:"code"`
	Error  string `json:"error"`
	Detail string `json:"detail"`
}

func (c Client) post(ctx context.Context, target daemonTarget, path, readRef string, body any) (json.RawMessage, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, failure("INVALID_BODY", "encode the Legion daemon request: %v", err)
	}
	endpoint := target.url.ResolveReference(&url.URL{Path: path}).String()
	nonce := ""
	for {
		result, status, given, err := c.exchange(ctx, target.key, endpoint, readRef, nonce, data)
		if err != nil {
			return nil, err
		}
		if status == http.StatusOK {
			if !isObject(result) {
				return nil, invalidAnswer(readRef)
			}
			return result, nil
		}
		var problem refusal
		_ = json.Unmarshal(result, &problem)
		if status == http.StatusUnauthorized && problem.Code == nonceCode && nonce == "" && given != "" {
			nonce = given
			continue
		}
		return nil, responseFailure("Legion daemon", "DAEMON_REFUSED", status, problem)
	}
}

func isObject(data []byte) bool {
	data = bytes.TrimSpace(data)
	return len(data) != 0 && data[0] == '{' && json.Valid(data)
}

func invalidAnswer(readRef string) *Error {
	return failure("DAEMON_INVALID_ANSWER", "the Legion daemon took the request, but its response could not be read. Run `dispatch read %s` before running the command again.", readRef)
}

func responseFailure(server, fallbackCode string, status int, problem refusal) *Error {
	code := problem.Code
	if code == "" {
		code = fallbackCode
	}
	switch {
	case problem.Error != "":
		return failure(code, "%s", problem.Error)
	case problem.Detail != "":
		return failure(code, "%s", problem.Detail)
	default:
		return failure(code, "%s answered HTTP %d without a reason", server, status)
	}
}

func (c Client) exchange(ctx context.Context, key *ecdsa.PrivateKey, endpoint, readRef, nonce string, body []byte) ([]byte, int, string, error) {
	clock := c.clock()
	proof, err := dpopproof.SignAt(key, http.MethodPost, endpoint, nonce, "", clock.Now())
	if err != nil {
		return nil, 0, "", failure("DAEMON_PROOF_FAILED", "sign the Legion daemon request: %v", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	deadline := clock.After(answerDuration)
	go func() {
		select {
		case <-deadline:
			cancel()
		case <-ctx.Done():
		}
	}()
	var connected atomic.Bool
	requestContext := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(requestContext, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, "", failure("INVALID_DAEMON_URL", "cannot create a request to the address in %s", daemonURLVar)
	}
	req.GetBody = nil
	req.Header.Set("DPoP", proof)
	req.Header.Set("Content-Type", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	response, err := daemonHTTP.Do(req)
	if err != nil && !connected.Load() {
		return nil, 0, "", failure("DAEMON_UNREACHABLE", "could not connect to the Legion daemon: %v", err)
	}
	if err != nil {
		return nil, 0, "", unknownWrite(readRef, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, 0, "", unknownWrite(readRef, err)
	}
	return data, response.StatusCode, response.Header.Get("DPoP-Nonce"), nil
}

func unknownWrite(readRef string, err error) *Error {
	detail := failure("WRITE_OUTCOME_UNKNOWN", "the Legion daemon gave no complete answer: %v. It may have done the action. Run `dispatch read %s` before running the command again.", err, readRef)
	detail.ExitCode = 75
	return detail
}
