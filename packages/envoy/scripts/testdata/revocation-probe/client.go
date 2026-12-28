package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dpopproof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

// The OAuth words the broker's token endpoint takes, as cmd/cipherd's own tests spell them: the
// library keeps them in a package its users cannot import.
const (
	exchangeGrantType       = "urn:ietf:params:oauth:grant-type:token-exchange"
	deviceCodeGrantType     = "urn:ietf:params:oauth:grant-type:device_code"
	refreshGrantType        = "refresh_token"
	formContentType         = "application/x-www-form-urlencoded"
	batchPath               = "/v1/oauth/introspect/batch"
	revokePath              = "/v1/oauth/revoke"
	deviceAuthorizationPath = "/v1/oauth/device_authorization"
)

// issuer is the cluster's and the sign-in's OIDC issuer, oidctest's, served in this process: the
// tokens it mints are each one account's, for one audience, bound to one pod where a uid is named.
type issuer struct {
	stand *oidctest.Issuer
	key   *oidctest.Key
}

func newIssuer() *issuer {
	stand := oidctest.New(standTB{})
	return &issuer{stand: stand, key: stand.PublishKey(standTB{}, "revocation-check")}
}

// mint is account's projected token for audience, bound to podUID where one is named. It was
// issued five seconds ago and lives 55 minutes, inside the hour the broker's API routes take.
func (i *issuer) mint(account, audience, podUID string) string {
	claims := i.stand.Claims(account, audience)
	now := time.Now()
	claims["iat"] = now.Add(-5 * time.Second).Unix()
	claims["exp"] = now.Add(55 * time.Minute).Unix()
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	return i.stand.Mint(standTB{}, i.key, claims)
}

// signInAs makes the issuer's code flow serve the broker's sign-in client and sign every
// authorization in as person, as dev-oidc-issuer's --code-flow and --sign-in-as do.
func (i *issuer) signInAs(clientID, secret, person string) {
	i.stand.EnableCodeFlow(i.key, clientID, secret, "http://127.0.0.1/signin/callback")
	_, domain, _ := strings.Cut(person, "@")
	i.stand.SignInByDefault(map[string]any{"sub": person, "email": person, "email_verified": true, "hd": domain})
}

// broker is one broker the script started.
type broker struct {
	base    string
	metrics string
	proxy   string
	client  *http.Client
	// edge is the broker's edge listener, edgeURL the address its callers name in their request
	// objects (BROKER_EDGE_URL) and edgeLoginURL the page its device authorizations send a person
	// to (BROKER_EDGE_MACHINE_LOGIN_URL); each "" for a broker the script started with no edge.
	edge, edgeURL, edgeLoginURL string
}

func newBroker(role brokerRole) *broker {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = 1024
	return &broker{base: strings.TrimRight(role.URL, "/"), metrics: role.Metrics, proxy: role.Proxy,
		client: &http.Client{Timeout: 60 * time.Second, Transport: transport},
		edge:   strings.TrimRight(role.Edge, "/"), edgeURL: role.EdgeURL, edgeLoginURL: role.EdgeMachineLoginURL}
}

// answer is one HTTP answer: its status, headers and body, and the body as a JSON object, which
// fields decodes on its first use: a batch's body is decoded into its own type by batch(), so the
// 50,000-position call's timing holds no decode of it into a map.
type answer struct {
	status int
	header http.Header
	body   []byte
	parsed *parsedBody
}

// parsedBody is an answer's body as a JSON object, decoded once, at the first read of a field.
type parsedBody struct {
	once   sync.Once
	fields map[string]any
}

// fields is the body as a JSON object, nil where it is none.
func (a answer) fields() map[string]any {
	if a.parsed == nil {
		return nil
	}
	a.parsed.once.Do(func() { _ = json.Unmarshal(a.body, &a.parsed.fields) })
	return a.parsed.fields
}

// code is the error code an answer carries, "" for none.
func (a answer) code() string {
	fields := a.fields()
	for _, name := range []string{"code", "error"} {
		if text, ok := fields[name].(string); ok && text != "" {
			return text
		}
	}
	return ""
}

// text is a field of the answer as a string, "" for none.
func (a answer) text(name string) string {
	text, _ := a.fields()[name].(string)
	return text
}

// send sends one request to the broker. A bearer goes on Authorization; header's fields go on
// as they are.
func (b *broker) send(ctx context.Context, method, path, contentType string, body []byte, bearer string, header http.Header) (answer, error) {
	request, err := http.NewRequestWithContext(ctx, method, b.base+path, bytes.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := b.client.Do(request)
	if err != nil {
		return answer{}, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return answer{}, fmt.Errorf("read the answer to %s %s: %w", method, path, err)
	}
	return answer{status: response.StatusCode, header: response.Header, body: raw, parsed: &parsedBody{}}, nil
}

func (b *broker) postForm(ctx context.Context, path string, form url.Values, bearer string, header http.Header) (answer, error) {
	return b.send(ctx, http.MethodPost, path, formContentType, []byte(form.Encode()), bearer, header)
}

func (b *broker) postJSON(ctx context.Context, path string, payload any, bearer string, header http.Header) (answer, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return answer{}, err
	}
	return b.send(ctx, http.MethodPost, path, "application/json", body, bearer, header)
}

// dpop is the DPoP proof key signs for a request of method to path at this broker.
func (b *broker) dpop(key *ecdsa.PrivateKey, method, path, accessToken string) (http.Header, error) {
	ath := ""
	if accessToken != "" {
		ath = dpopproof.TokenHash(accessToken)
	}
	signed, err := dpopproof.Sign(key, method, b.base+path, "", ath)
	if err != nil {
		return nil, err
	}
	return http.Header{"Dpop": {signed}}, nil
}

// register records that the pod of podToken may exchange under session, as a deployment's
// daemon does, with the registrar's login token as its bearer.
func (b *broker) register(ctx context.Context, podToken, session, registrarToken string) error {
	got, err := b.postJSON(ctx, "/v1/oauth/exchange/pod-sessions", map[string]any{"pod_token": podToken, "session": session}, registrarToken, nil)
	if err != nil {
		return err
	}
	if got.status != http.StatusOK || got.text("session") != session {
		return fmt.Errorf("registering a pod for %s answered %d %s", session, got.status, got.code())
	}
	return nil
}

// exchangeForm is an RFC 8693 exchange of a pod's projected token for an access token under
// session.
func exchangeForm(subjectToken, session string) url.Values {
	return url.Values{
		"grant_type":         {exchangeGrantType},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {subjectToken},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
		"session":            {session},
	}
}

// exchange trades form at the token endpoint with a compact DPoP proof of key, from the source
// address from where one is given (X-Forwarded-For, which BROKER_TRUSTED_PROXY_HEADER trusts), and
// answers the access token.
func (b *broker) exchange(ctx context.Context, key *ecdsa.PrivateKey, form url.Values, from string) (string, error) {
	header, err := b.dpop(key, http.MethodPost, "/v1/oauth/token", "")
	if err != nil {
		return "", err
	}
	if from != "" {
		header.Set("X-Forwarded-For", from)
	}
	got, err := b.postForm(ctx, "/v1/oauth/token", form, "", header)
	if err != nil {
		return "", err
	}
	token := got.text("access_token")
	if got.status != http.StatusOK || token == "" {
		return "", fmt.Errorf("the exchange answered %d %s", got.status, got.code())
	}
	return token, nil
}

// revoke ends token through RFC 7009's route as Dispatch's server does: its own account token as
// the bearer, and the client the token was issued to.
func (b *broker) revoke(ctx context.Context, token, clientID, bearer string) error {
	got, err := b.postForm(ctx, revokePath, url.Values{"token": {token}, "client_id": {clientID}}, bearer, nil)
	if err != nil {
		return err
	}
	if got.status != http.StatusOK || len(bytes.TrimSpace(got.body)) != 0 {
		return fmt.Errorf("the revocation answered %d %s", got.status, got.code())
	}
	return nil
}

// introspect reads token back as the listed caller whose token bearer is.
func (b *broker) introspect(ctx context.Context, token, bearer string) (int, oauthwire.Introspection, answer, error) {
	got, err := b.postForm(ctx, ciphertoken.IntrospectPath, url.Values{"token": {token}}, bearer, nil)
	if err != nil {
		return 0, oauthwire.Introspection{}, got, err
	}
	var read oauthwire.Introspection
	if got.status == http.StatusOK {
		if err := json.Unmarshal(got.body, &read); err != nil {
			return got.status, read, got, fmt.Errorf("the introspection answer does not decode: %w", err)
		}
	}
	return got.status, read, got, nil
}

// batch introspects tokens in one call of the batch route.
func (b *broker) batch(ctx context.Context, tokens []string, bearer string) (answer, oauthwire.IntrospectionBatch, error) {
	got, err := b.postJSON(ctx, batchPath, oauthwire.IntrospectionBatchRequest{Tokens: tokens}, bearer, nil)
	if err != nil {
		return got, oauthwire.IntrospectionBatch{}, err
	}
	var read oauthwire.IntrospectionBatch
	if got.status == http.StatusOK {
		if err := json.Unmarshal(got.body, &read); err != nil {
			return got, read, fmt.Errorf("the batch answer does not decode: %w", err)
		}
	}
	return got, read, nil
}

// --- Machine logins: the device grant --------------------------------------------------------------

// deviceLogin is one machine login's device authorization: its key, and the codes the broker
// answered.
type deviceLogin struct {
	key        *ecdsa.PrivateKey
	deviceCode string
	userCode   string
}

// deviceForm is the device authorization form of a machine login of host for who, as
// agent-secrets-helper sends it: a compact request object key signs for audience, with a jti
// record.Sign draws for it alone, and key's thumbprint as dpop_jkt.
func deviceForm(key *ecdsa.PrivateKey, audience, who, host string) (url.Values, error) {
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	request, err := record.Sign(key, audience, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: host}}, "", who, nil, time.Now())
	if err != nil {
		return nil, err
	}
	return url.Values{"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope}, "dpop_jkt": {thumbprint}, "request": {request}}, nil
}

// authorize starts a machine login of host for who, as agent-secrets-helper does.
func (b *broker) authorize(ctx context.Context, who, host string) (deviceLogin, error) {
	key, err := proof.NewKey()
	if err != nil {
		return deviceLogin{}, err
	}
	form, err := deviceForm(key, b.base, who, host)
	if err != nil {
		return deviceLogin{}, err
	}
	got, err := b.postForm(ctx, deviceAuthorizationPath, form, "", nil)
	if err != nil {
		return deviceLogin{}, err
	}
	login := deviceLogin{key: key, deviceCode: got.text("device_code"), userCode: got.text("user_code")}
	if got.status != http.StatusOK || login.deviceCode == "" || login.userCode == "" {
		return deviceLogin{}, fmt.Errorf("the device authorization answered %d %s", got.status, got.code())
	}
	return login, nil
}

// edgeBalancer is the address the edge's load balancer appends to X-Forwarded-For after its
// caller's: the same for every caller, so the edge keys no bucket on it.
const edgeBalancer = "10.0.0.1"

// edgeForwardedFor is the X-Forwarded-For line the edge's load balancer writes for a caller at
// client: the client's address second-to-last, the entry every bucket of the edge keys on and
// without which edgeFormGate refuses the request REQUEST_INVALID, then the balancer's own.
func edgeForwardedFor(client string) string {
	return client + ", " + edgeBalancer
}

// edgeDeviceAuthorization posts form to POST /v1/oauth/device_authorization at the broker's edge
// listener, as the edge's load balancer forwards the request of a caller at client.
func (b *broker) edgeDeviceAuthorization(ctx context.Context, client string, form url.Values) (answer, error) {
	if b.edge == "" {
		return answer{}, errors.New("brokers.json names no edge listener for this broker")
	}
	edge := &broker{base: b.edge, client: b.client}
	return edge.postForm(ctx, deviceAuthorizationPath, form, "", http.Header{"X-Forwarded-For": {edgeForwardedFor(client)}})
}

// approveLogin looks the login up by its user code and approves it as who, as Dispatch's
// machine-login page relays it with the dispatch caller's token.
func (b *broker) approveLogin(ctx context.Context, login deviceLogin, who, bearer string) error {
	found, err := b.postJSON(ctx, "/v1/machine-logins/lookup", map[string]any{"code": login.userCode}, bearer, nil)
	if err != nil {
		return err
	}
	recordID := found.text("record_id")
	if found.status != http.StatusOK || recordID == "" || found.text("state") != "pending" {
		return fmt.Errorf("looking the login up answered %d %s, state %q", found.status, found.code(), found.text("state"))
	}
	decided, err := b.postJSON(ctx, "/v1/credential-requests/"+url.PathEscape(recordID)+"/approve",
		map[string]any{"approver": who, "code": login.userCode}, bearer, nil)
	if err != nil {
		return err
	}
	if decided.status != http.StatusOK {
		return fmt.Errorf("approving the login answered %d %s", decided.status, decided.code())
	}
	return nil
}

// redeem polls the login's device code once, with a DPoP proof of its key, and answers the access
// token and the refresh token.
func (b *broker) redeem(ctx context.Context, login deviceLogin) (access, refresh string, err error) {
	header, err := b.dpop(login.key, http.MethodPost, "/v1/oauth/token", "")
	if err != nil {
		return "", "", err
	}
	got, err := b.postForm(ctx, "/v1/oauth/token", url.Values{
		"grant_type": {deviceCodeGrantType}, "device_code": {login.deviceCode}, "client_id": {oauthwire.ClientID},
	}, "", header)
	if err != nil {
		return "", "", err
	}
	access, refresh = got.text("access_token"), got.text("refresh_token")
	if got.status != http.StatusOK || access == "" || refresh == "" {
		return "", "", &tokenRefusal{what: "redeeming the device code", status: got.status, code: got.code()}
	}
	return access, refresh, nil
}

// refresh renews a machine login with its refresh token and the key it is bound to.
func (b *broker) refresh(ctx context.Context, key *ecdsa.PrivateKey, refreshToken string) (string, error) {
	header, err := b.dpop(key, http.MethodPost, "/v1/oauth/token", "")
	if err != nil {
		return "", err
	}
	got, err := b.postForm(ctx, "/v1/oauth/token", url.Values{
		"grant_type": {refreshGrantType}, "refresh_token": {refreshToken}, "client_id": {oauthwire.ClientID},
	}, "", header)
	if err != nil {
		return "", err
	}
	access := got.text("access_token")
	if got.status != http.StatusOK || access == "" {
		return "", &tokenRefusal{what: "the refresh", status: got.status, code: got.code()}
	}
	return access, nil
}

// tokenRefusal is a token endpoint answer that carried no token: what was asked, the HTTP status
// and the OAuth error code.
type tokenRefusal struct {
	what   string
	status int
	code   string
}

func (e *tokenRefusal) Error() string {
	return fmt.Sprintf("%s answered %d %s", e.what, e.status, e.code)
}

// --- Sessions: a service's or a person's pod, and its secret requests -----------------------------

// pod is one enrolled pod session: the key that proves it and the enrollment it proves.
type pod struct {
	name         string
	key          *ecdsa.PrivateKey
	enrollmentID string
	locations    []string
}

// logInAndEnroll logs service in with loginToken and has its launcher credential enrol the pod
// podUID of podToken, as a deployment's daemon and `agent-secrets enroll --pod` do.
func (b *broker) logInAndEnroll(ctx context.Context, name, service, loginToken, podUID, podToken string) (pod, error) {
	launcherKey, err := proof.NewKey()
	if err != nil {
		return pod{}, err
	}
	loginRequest, err := record.Sign(launcherKey, b.base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "revocation-host-" + name, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		return pod{}, err
	}
	login, err := b.postJSON(ctx, "/v1/launcher-credentials/token", map[string]any{"token": loginToken, "request": loginRequest}, "", nil)
	if err != nil {
		return pod{}, err
	}
	credential := login.text("credential_id")
	if login.status != http.StatusOK || credential == "" {
		return pod{}, fmt.Errorf("%s's login answered %d %s", service, login.status, login.code())
	}
	key, err := proof.NewKey()
	if err != nil {
		return pod{}, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return pod{}, err
	}
	signed, err := proof.SignLauncher(launcherKey, credential, http.MethodPost, b.base+"/v1/enrollments", time.Now())
	if err != nil {
		return pod{}, err
	}
	enrolled, err := b.postJSON(ctx, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprint, "pod_token": podToken,
	}, "", http.Header{"Proof": {signed}})
	if err != nil {
		return pod{}, err
	}
	id := enrolled.text("enrollment_id")
	if enrolled.status != http.StatusCreated || id == "" {
		return pod{}, fmt.Errorf("enrolling %s answered %d %s", name, enrolled.status, enrolled.code())
	}
	return pod{name: name, key: key, enrollmentID: id}, nil
}

// signed sends payload to path with p's proof of its enrollment.
func (b *broker) signed(ctx context.Context, p pod, method, path string, payload any) (answer, error) {
	signedProof, err := proof.Sign(p.key, p.enrollmentID, method, b.base+path, time.Now())
	if err != nil {
		return answer{}, err
	}
	var body []byte
	if payload != nil {
		if body, err = json.Marshal(payload); err != nil {
			return answer{}, err
		}
	}
	return b.send(ctx, method, path, "application/json", body, "", http.Header{"Proof": {signedProof}})
}

// requestReply is the broker's answer to POST /v1/requests.
type requestReply struct {
	RequestID  string  `json:"request_id"`
	State      string  `json:"state"`
	GrantID    *string `json:"grant_id"`
	RecordID   *string `json:"record_id"`
	ApproveURL string  `json:"approve_url"`
	Detail     string  `json:"detail"`
}

// pageRecord is the record a pending request's approval page names: the last segment of its
// approve_url, else its record id, "" for neither.
func (r requestReply) pageRecord() string {
	if r.ApproveURL != "" {
		if parsed, err := url.Parse(r.ApproveURL); err == nil {
			if _, last, ok := strings.Cut(parsed.Path, "/approve/"); ok && last != "" {
				return last
			}
		}
	}
	if r.RecordID != nil {
		return *r.RecordID
	}
	return ""
}

// ask has p request the agent secret name, its grant lasting as the broker's default.
func (b *broker) ask(ctx context.Context, p pod, name string) (requestReply, error) {
	return b.askFor(ctx, p, name, nil)
}

// askFor has p request the agent secret name, its grant lasting lifetime seconds where lifetime
// names it: the broker reuses a live grant only for a request of the same lifetime, so two asks of
// one name for two lifetimes are two grants.
func (b *broker) askFor(ctx context.Context, p pod, name string, lifetime *int) (requestReply, error) {
	request, err := record.Sign(p.key, b.base, record.SecretDetails([]string{name}, p.locations),
		"revocation-check: "+p.name+" needs "+name, "", lifetime, time.Now())
	if err != nil {
		return requestReply{}, err
	}
	got, err := b.signed(ctx, p, http.MethodPost, "/v1/requests", map[string]any{"request": request, "session_id": nil})
	if err != nil {
		return requestReply{}, err
	}
	var reply requestReply
	if got.status != http.StatusOK || json.Unmarshal(got.body, &reply) != nil {
		return requestReply{}, fmt.Errorf("%s's request for %s answered %d %s", p.name, name, got.status, got.code())
	}
	return reply, nil
}

// granted asks for name and fails unless the broker granted it at once, answering the grant.
func (b *broker) granted(ctx context.Context, p pod, name string) (string, error) {
	return b.grantedFor(ctx, p, name, nil)
}

// grantedFor is granted for a grant that lasts lifetime seconds (askFor).
func (b *broker) grantedFor(ctx context.Context, p pod, name string, lifetime *int) (string, error) {
	reply, err := b.askFor(ctx, p, name, lifetime)
	if err != nil {
		return "", err
	}
	if reply.State != "granted" || reply.GrantID == nil {
		return "", fmt.Errorf("%s's request for %s is %s, not granted at once", p.name, name, reply.State)
	}
	return *reply.GrantID, nil
}

// requestState reads request id's state as p.
func (b *broker) requestState(ctx context.Context, p pod, id string) (requestReply, error) {
	got, err := b.signed(ctx, p, http.MethodGet, "/v1/requests/"+url.PathEscape(id), nil)
	if err != nil {
		return requestReply{}, err
	}
	var reply requestReply
	if got.status != http.StatusOK || json.Unmarshal(got.body, &reply) != nil {
		return requestReply{}, fmt.Errorf("reading request %s answered %d %s", id, got.status, got.code())
	}
	return reply, nil
}

// airlockRelease is the airlock half of a grant's release: the proxy's URL and the roots its
// certificates chain to, the proxy password and each name's placeholder slots.
type airlockRelease struct {
	Airlock *struct {
		ProxyURL      string `json:"proxy_url"`
		CACertificate string `json:"ca_certificate"`
		ProxyPassword string `json:"proxy_password"`
		Names         map[string]struct {
			Slots map[string]string `json:"slots"`
		} `json:"names"`
	} `json:"airlock"`
}

// released is what a command holds of one name's grant behind the airlock: the proxy password,
// the name's value placeholder, and the proxy's URL and roots (PEM) as the release names them.
type released struct {
	password, placeholder, proxyURL, roots string
}

// release reads grant's values as p and answers its proxy password and the value placeholder of
// name.
func (b *broker) release(ctx context.Context, p pod, grant, name string) (password, placeholder string, err error) {
	held, err := b.releaseAirlock(ctx, p, grant, name)
	return held.password, held.placeholder, err
}

// releaseAirlock reads grant's values as p and answers the airlock half of the release for name.
func (b *broker) releaseAirlock(ctx context.Context, p pod, grant, name string) (released, error) {
	got, err := b.signed(ctx, p, http.MethodPost, "/v1/grants/"+url.PathEscape(grant)+"/values", nil)
	if err != nil {
		return released{}, err
	}
	var read airlockRelease
	if got.status != http.StatusOK || json.Unmarshal(got.body, &read) != nil || read.Airlock == nil {
		return released{}, fmt.Errorf("%s's release of %s answered %d %s with no airlock", p.name, name, got.status, got.code())
	}
	held := released{password: read.Airlock.ProxyPassword, placeholder: read.Airlock.Names[name].Slots["value"],
		proxyURL: read.Airlock.ProxyURL, roots: read.Airlock.CACertificate}
	if held.password == "" || held.placeholder == "" {
		return released{}, fmt.Errorf("%s's release of %s names no proxy password or no value placeholder", p.name, name)
	}
	return held, nil
}

// revokeGrant ends grant as p, the session that holds it.
func (b *broker) revokeGrant(ctx context.Context, p pod, grant string) error {
	got, err := b.signed(ctx, p, http.MethodPost, "/v1/grants/"+url.PathEscape(grant)+"/revoke", nil)
	if err != nil {
		return err
	}
	if got.status != http.StatusOK {
		return fmt.Errorf("revoking grant %s answered %d %s", grant, got.status, got.code())
	}
	return nil
}

// reread has the broker read name's stored value again, through the route a session's `secret
// put` reaches, signed by p.
func (b *broker) reread(ctx context.Context, p pod, name string) error {
	got, err := b.signed(ctx, p, http.MethodPost, "/v1/secrets/"+url.PathEscape(name)+"/reread", nil)
	if err != nil {
		return err
	}
	if got.status != http.StatusOK {
		return fmt.Errorf("the reread of %s answered %d %s", name, got.status, got.code())
	}
	return nil
}

// operator is the person p's enrollment acts for (GET /v1/enrollments/self), "" for none.
func (b *broker) operator(ctx context.Context, p pod) (string, error) {
	got, err := b.signed(ctx, p, http.MethodGet, "/v1/enrollments/self", nil)
	if err != nil {
		return "", err
	}
	if got.status != http.StatusOK {
		return "", fmt.Errorf("reading %s's enrollment answered %d %s", p.name, got.status, got.code())
	}
	return got.text("operator"), nil
}

// --- A person's approval on the broker's own page ----------------------------------------------

// hiddenField is one hidden input of the approval page's form.
var hiddenField = regexp.MustCompile(`name="([a-z_]+)" value="([^"]*)"`)

// approveOnPage approves record on the broker's page as the person the issuer signs in: the
// page sends the browser to sign in, the issuer's code flow signs the person in, and the page's
// form is posted back whole. Both cookies are Secure and this broker is on http, so each is read
// off its Set-Cookie and sent back by hand, as scripts/airlock-check.sh's approve_record does.
// A request of the sign-in that fails is reported by its class alone (redact.Class): net/http's
// *url.Error names the request's whole URL, and the authorization's and the callback's URLs carry
// the sign-in's state and its code in their query.
func (b *broker) approveOnPage(ctx context.Context, recordID string) error {
	noRedirect := &http.Client{Timeout: 30 * time.Second, Transport: b.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(target, cookie string) (*http.Response, []byte, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, nil, redact.Class(err)
		}
		if cookie != "" {
			request.Header.Set("Cookie", cookie)
		}
		response, err := noRedirect.Do(request)
		if err != nil {
			return nil, nil, redact.Class(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		return response, body, err
	}
	cookieOf := func(response *http.Response, name string) string {
		for _, line := range response.Header.Values("Set-Cookie") {
			if pair, _, _ := strings.Cut(line, ";"); strings.HasPrefix(pair, name+"=") {
				return pair
			}
		}
		return ""
	}
	page := b.base + "/approve/" + url.PathEscape(recordID)
	start, _, err := get(page, "")
	if err != nil {
		return fmt.Errorf("the approval page: %w", err)
	}
	signin := cookieOf(start, "__Host-broker-signin")
	authorize, _, err := get(start.Header.Get("Location"), "")
	if err != nil {
		return fmt.Errorf("the sign-in's authorization: %w", err)
	}
	callback, _, err := get(authorize.Header.Get("Location"), signin)
	if err != nil {
		return fmt.Errorf("the sign-in's callback: %w", err)
	}
	session := cookieOf(callback, "__Host-broker-session")
	if session == "" {
		return fmt.Errorf("the sign-in set no session (the page answered %d, the callback %d)", start.StatusCode, callback.StatusCode)
	}
	shown, pageHTML, err := get(page, session)
	if err != nil {
		return fmt.Errorf("the signed-in page: %w", err)
	}
	if shown.StatusCode != http.StatusOK {
		return fmt.Errorf("the signed-in page answered %d", shown.StatusCode)
	}
	form := url.Values{"decision": {"approve"}}
	firstOnly := map[string]bool{"record": true, "token": true, "expires": true}
	for _, match := range hiddenField.FindAllStringSubmatch(string(pageHTML), -1) {
		name, value := match[1], html.UnescapeString(match[2])
		switch {
		case firstOnly[name] && form.Has(name):
		case firstOnly[name], name == "printed", name == "scope_digest":
			form.Add(name, value)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+"/approve", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", formContentType)
	request.Header.Set("Cookie", session)
	request.Header.Set("Origin", b.base)
	decided, err := noRedirect.Do(request)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, decided.Body)
	decided.Body.Close()
	if decided.StatusCode >= 400 {
		return fmt.Errorf("the approval's POST answered %d", decided.StatusCode)
	}
	return nil
}

// --- Metrics and processes --------------------------------------------------------------------

// metric is every sample of name on the broker's metrics port, by its labels as the exposition
// writes them ("" for a sample with none).
func (b *broker) metric(ctx context.Context, name string) (map[string]float64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.metrics, nil)
	if err != nil {
		return nil, err
	}
	response, err := b.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	samples := map[string]float64{}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, name) {
			continue
		}
		series, value, ok := strings.Cut(line, " ")
		labels, named := strings.CutPrefix(series, name)
		if !ok || !named || (labels != "" && !strings.HasPrefix(labels, "{")) {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			continue
		}
		samples[labels] = n
	}
	return samples, scanner.Err()
}

// digest is the first 16 hex digits of a value's SHA-256, the way a row names a value without
// printing it.
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// runCommand runs a binary with env added to PATH alone and answers its exit code and output.
func runCommand(ctx context.Context, env []string, binary string, args ...string) (int, string, error) {
	command := exec.CommandContext(ctx, binary, args...)
	command.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, output.String(), nil
	case errors.As(err, &exit):
		return exit.ExitCode(), output.String(), nil
	}
	return -1, output.String(), err
}
