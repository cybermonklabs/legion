//go:build onemachine

package singlenodetest

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type visibilityObservation struct {
	Status int               `json:"status"`
	Body   map[string]string `json:"body"`
	Cache  string            `json:"cache_control"`
}

type roleReadObservation struct {
	RawAnswer   string `json:"rawAnswer"`
	ServiceCode string `json:"serviceCode"`
	Error       string `json:"error"`
}

func (s *scenario) roleRead(t *testing.T, client *process, session, project, role string) roleReadObservation {
	t.Helper()
	var answer roleReadObservation
	client.do(t, map[string]any{
		"op": "role-send", "verb": "read", "session": session, "role": role, "project": project,
		"servers": []string{"nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")},
	}, &answer)
	return answer
}

func (s *scenario) classifierClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{Proxy: nil}
	if s.host {
		path := s.settings["DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR"] + "/dispatch.sock"
		require.NotEqual(t, "/dispatch.sock", path)
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", path)
		}
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (s *scenario) classifierRequest(t *testing.T, client *http.Client, method, route, token string) (int, http.Header, []byte) {
	t.Helper()
	origin := s.dispatchURL
	if s.host {
		args := []string{"exec", "-i", s.ids["role-service"], "curl", "--noproxy", "*", "--silent", "--show-error", "--max-time", "30",
			"--unix-socket", "/run/envoy/project-authority/dispatch.sock", "--request", method, "--request-target", route, "--dump-header", "-", "--config", "-", "http://dispatch"}
		config := ""
		if token != "" {
			config = "header = \"Authorization: Bearer " + token + "\"\n"
		}
		stdout, stderr, err := command(strings.NewReader(config), 40*time.Second, "docker", args...)
		require.NoError(t, err, "classifier socket %s %s: %s", method, route, stderr)
		header, body, found := strings.Cut(stdout, "\r\n\r\n")
		require.True(t, found, "classifier socket returned no HTTP headers")
		lines := strings.Split(header, "\r\n")
		fields := strings.Fields(lines[0])
		require.GreaterOrEqual(t, len(fields), 2)
		status, err := strconv.Atoi(fields[1])
		require.NoError(t, err)
		headers := http.Header{}
		for _, line := range lines[1:] {
			if key, value, ok := strings.Cut(line, ":"); ok {
				headers.Add(key, strings.TrimSpace(value))
			}
		}
		return status, headers, []byte(body)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, origin+route, nil)
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	require.NoError(t, err, "classifier %s %s", method, route)
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	require.NoError(t, err)
	return response.StatusCode, response.Header, body
}

func (s *scenario) roleDispatchToken(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "role-service-token")+"/dispatch"))
}

func (s *scenario) visibility(t *testing.T, project, wanted string) visibilityObservation {
	t.Helper()
	status, headers, body := s.classifierRequest(t, s.classifierClient(t), http.MethodGet,
		"/api/v2/projects/"+project+"/public-visibility", s.roleDispatchToken(t))
	var answer map[string]string
	require.NoError(t, json.Unmarshal(body, &answer), "classification: %d %s", status, body)
	require.Equal(t, http.StatusOK, status, "classification: %s", body)
	require.Equal(t, map[string]string{"project": project, "visibility": wanted}, answer)
	require.Equal(t, "no-store", headers.Get("Cache-Control"))
	require.Empty(t, headers.Get("ETag"))
	return visibilityObservation{Status: status, Body: answer, Cache: headers.Get("Cache-Control")}
}

func (s *scenario) delivery(t *testing.T, client *process, session, project, role, prefix string) map[string]any {
	t.Helper()
	read := s.roleRead(t, client, session, project, role)
	require.Empty(t, read.Error)
	lease, err := native.DecodeRoleLeaseRead([]byte(read.RawAnswer))
	require.NoError(t, err)
	require.Equal(t, native.LeaseResultNoLease, lease.Result)
	holder := prefix + "-holder-" + word(t)
	var registered struct {
		Session string `json:"session"`
	}
	client.do(t, map[string]any{"op": "register", "session": holder, "url": s.listenerURL(t, "")}, &registered)
	require.Equal(t, holder, registered.Session)
	var claim callReply
	client.do(t, map[string]any{
		"op": "call", "session": holder, "url": s.listenerURL(t, "/v1/roles/set"), "method": "POST",
		"body": map[string]string{"session_id": holder, "role": project + "." + role},
	}, &claim)
	require.Equal(t, 2, claim.Status/100, "held claim: %d %s", claim.Status, claim.Body)
	publication := prefix + "-" + word(t)
	var answer roleReply
	require.True(t, testwait.Holds(opBound, time.Second, func() bool {
		answer = s.sendRoleProject(t, client, session, project, role, publication, 0)
		return answer.Error == "" && answer.Answer.Outcome == "delivered"
	}), "real held delivery: %+v", answer)
	record, found := s.admission(t, session, publication)
	require.True(t, found)
	require.NotNil(t, record.Record.Caller)
	require.Equal(t, rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: session, Session: session}, *record.Record.Caller)
	require.Equal(t, rolelease.RouteDirect, record.Record.Route)
	require.Equal(t, rolelease.CallerSession, record.Record.SenderKind)
	require.Equal(t, session, record.Record.StatedSender)
	require.Equal(t, answer.Subject, record.Record.OriginSubject)
	require.False(t, record.Record.AnsweredAt.IsZero())
	require.NotNil(t, record.Record.Copy)
	require.NotNil(t, record.Record.Action)
	require.Equal(t, rolelease.ActionForward, record.Record.Action.Kind)
	require.NotNil(t, record.Record.Action.Holder)
	require.Equal(t, holder, record.Record.Action.Holder.Session)
	require.Equal(t, []uint64{record.Record.Copy.Sequence}, s.actionCopies(t, record.Record))
	var receipt struct {
		Event    string `json:"event"`
		Sequence uint64 `json:"sequence"`
		Stream   string `json:"stream"`
		Subject  string `json:"subject"`
	}
	client.do(t, map[string]any{"op": "receive-role", "session": holder, "publication": publication, "url": s.listenerURL(t, "")}, &receipt)
	require.Equal(t, publication, receipt.Event)
	require.Equal(t, record.Record.Copy.Sequence, receipt.Sequence)
	require.Equal(t, record.Record.Copy.StreamID, receipt.Stream)
	require.Equal(t, record.Record.Action.Target, receipt.Subject)
	caller := native.RoleServiceCaller{Kind: "session", Identity: session, ContextID: answer.Context}
	require.True(t, native.ValidRoleServiceReply(answer.Reply, caller))
	verb, parsed, ok := native.ParseRoleServiceSubject(answer.Subject)
	require.True(t, ok)
	require.Equal(t, native.RoleSendVerb, verb)
	require.Equal(t, caller, parsed)
	image := ""
	if !s.named {
		image = s.dispatchContainer(t).Image
	}
	return map[string]any{"send": answer.Answer, "admission": record, "holder_receipt": receipt,
		"context": answer.Context, "subject": answer.Subject, "reply": answer.Reply,
		"dispatch_image": image, "scope": s.scope, "named_projects": s.projects}
}

func (s *scenario) publicationCopies(t *testing.T, publication string) []string {
	t.Helper()
	_, js := s.roleStorage(t)
	var found []string
	for _, stream := range []string{"ENVOY_NOTIFICATIONS", native.MailboxStream} {
		info, err := js.StreamInfo(stream)
		require.NoError(t, err)
		for sequence := info.State.FirstSeq; sequence != 0 && sequence <= info.State.LastSeq; sequence++ {
			message, err := js.GetMsg(stream, sequence)
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			require.NoError(t, err)
			if bytes.Contains(message.Data, []byte(publication)) {
				found = append(found, fmt.Sprintf("%s:%d:%s", stream, sequence, message.Subject))
			}
		}
	}
	return found
}

func (s *scenario) refusedPublicRole(t *testing.T, client *process, session, project, state string, gate *completionGate) map[string]any {
	t.Helper()
	publication := "nonpublic-" + state + "-" + word(t)
	role := "authority-" + word(t)
	answer := s.sendRoleProject(t, client, session, project, role, publication, 0)
	require.Empty(t, answer.Error)
	require.Equal(t, "refused", answer.Answer.Outcome)
	require.Equal(t, "forbidden_caller", answer.Answer.Reason)
	record, found := s.admission(t, session, publication)
	require.True(t, found, "%s did not durably record its refusal", state)
	require.Equal(t, rolelease.SendRefused, record.Record.State)
	require.Equal(t, publication, record.Record.PublicationID)
	require.Equal(t, project, record.Record.Project)
	require.Equal(t, answer.Subject, record.Record.OriginSubject)
	require.NotNil(t, record.Record.Caller)
	require.Equal(t, rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: session, Session: session}, *record.Record.Caller)
	require.Empty(t, record.Record.Message)
	require.Nil(t, record.Record.Copy)
	require.Nil(t, record.Record.Action)
	require.Empty(t, s.publicationCopies(t, publication))
	require.Zero(t, gate.executionsFor(publication), "confirmed non-public request reached the executor")
	read := s.roleRead(t, client, session, project, role)
	require.Equal(t, "403", read.ServiceCode)
	require.NotEmpty(t, read.Error)
	require.Empty(t, read.RawAnswer)
	return map[string]any{"classification": s.visibility(t, project, "private"), "send": answer.Answer,
		"admission": record, "read": read, "executor_requests": 0, "payload_copies": []string{}, "holder_receipts": 0}
}

func (s *scenario) unavailablePublicRole(t *testing.T, client *process, session, project, reason string, gate *completionGate) map[string]any {
	t.Helper()
	publication := "unavailable-" + reason + "-" + word(t)
	answer := s.sendRoleProject(t, client, session, project, "unknown-"+word(t), publication, 0)
	require.Empty(t, answer.Error)
	require.Equal(t, "unavailable", answer.Answer.Outcome)
	_, found := s.admission(t, session, publication)
	require.False(t, found, "unreadable authority recorded a scope refusal")
	require.Empty(t, s.publicationCopies(t, publication))
	require.Zero(t, gate.executionsFor(publication))
	read := s.roleRead(t, client, session, project, "unknown-"+word(t))
	require.Equal(t, "503", read.ServiceCode)
	require.Empty(t, read.RawAnswer)
	return map[string]any{"send": answer.Answer, "read": read, "admission": false,
		"executor_requests": 0, "payload_copies": []string{}, "holder_receipts": 0}
}

func (s *scenario) publicAuthority(t *testing.T) {
	client := s.startSession(t)
	session := "authority-" + word(t)
	project := "PHASE"
	s.dispatchQuery(t, "INSERT INTO projects(key,name,default_assignee) VALUES ('PHASE','Authority proof','setup-owner@example.com')")
	t.Cleanup(func() {
		s.dispatchQuery(t, "DELETE FROM project_privacy_preparations WHERE project_key='PHASE'; DELETE FROM projects WHERE key='PHASE'")
	})
	gate := s.roleExecutionProxy(t)
	positive := s.delivery(t, client, session, project, "public-"+word(t), "authority-public")
	require.Positive(t, gate.executionsFor(positive["admission"].(durableSend).Record.PublicationID))
	observations := map[string]any{"public": positive}
	s.dispatchQuery(t, "INSERT INTO project_privacy_preparations(project_key,revision,state,asked_by,asked_at) VALUES ('PHASE',1,'preparing','setup-owner@example.com',now())")
	observations["preparing"] = s.refusedPublicRole(t, client, session, project, "preparing", gate)
	s.dispatchQuery(t, "UPDATE project_privacy_preparations SET state='cancelled' WHERE project_key='PHASE'")
	s.visibility(t, project, "public")
	observations["cancelled"] = s.delivery(t, client, session, project, "cancelled-"+word(t), "authority-cancelled")
	s.dispatchQuery(t, "UPDATE projects SET visibility='private' WHERE key='PHASE'; UPDATE project_privacy_preparations SET state='committed' WHERE project_key='PHASE'")
	observations["private"] = s.refusedPublicRole(t, client, session, project, "private", gate)
	s.dispatchQuery(t, "DELETE FROM project_privacy_preparations WHERE project_key='PHASE'; DELETE FROM projects WHERE key='PHASE'")
	observations["absent"] = s.refusedPublicRole(t, client, session, project, "absent", gate)
	s.dispatchQuery(t, "INSERT INTO projects(key,name,default_assignee) VALUES ('PHASE','Authority proof','setup-owner@example.com')")
	s.visibility(t, project, "public")
	observations["before_database_outage"] = s.delivery(t, client, session, project, "database-before-"+word(t), "authority-database-before")
	mustDocker(t, "stop", "--time", "30", s.dispatchPG)
	func() {
		defer mustDocker(t, "start", s.dispatchPG)
		status, _, _ := s.classifierRequest(t, s.classifierClient(t), http.MethodGet,
			"/api/v2/projects/PHASE/public-visibility", s.roleDispatchToken(t))
		require.GreaterOrEqual(t, status, 500, "database outage became a classification")
		observations["database_unreadable"] = s.unavailablePublicRole(t, client, session, project, "database", gate)
	}()
	s.waitDispatch(t)
	observations["before_dispatch_outage"] = s.delivery(t, client, session, project, "stopped-before-"+word(t), "authority-stop-before")
	mustDocker(t, "stop", "--time", "30", s.dispatchID)
	func() {
		defer mustDocker(t, "start", s.dispatchID)
		s.roleReady(t, readyBound)
		s.waitListenerReady(t, readyBound, "while Dispatch alone is stopped")
		observations["dispatch_stopped"] = s.unavailablePublicRole(t, client, session, project, "dispatch", gate)
	}()
	s.waitDispatch(t)
	observations["resumed"] = s.delivery(t, client, session, project, "resumed-"+word(t), "authority-resumed")
	s.evidence(t, "public-authority.json", observations)
}

func (s *scenario) authorityRoutes(t *testing.T) {
	client := s.classifierClient(t)
	good := s.roleDispatchToken(t)
	route := "/api/v2/projects/SETUP/public-visibility"
	s.visibility(t, proofProject, "public")
	observed := map[string]int{}
	tokens := []struct{ name, value string }{
		{"absent", ""},
		{"wrong-audience", strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "role-service-token")+"/nats"))},
		{"wrong-subject", s.signedServiceToken(t, "http://issuer:8080", "unlisted", "envoy-dispatch", time.Now().Add(time.Minute), false)},
		{"wrong-issuer", s.signedServiceToken(t, "https://unlisted.example", roleServiceAccount, "envoy-dispatch", time.Now().Add(time.Minute), false)},
		{"expired", s.signedServiceToken(t, "http://issuer:8080", roleServiceAccount, "envoy-dispatch", time.Now().Add(-time.Hour), false)},
		{"wrong-signature", s.signedServiceToken(t, "http://issuer:8080", roleServiceAccount, "envoy-dispatch", time.Now().Add(time.Minute), true)},
	}
	for _, token := range tokens {
		status, _, _ := s.classifierRequest(t, client, http.MethodGet, route, token.value)
		require.Contains(t, []int{401, 403}, status, "credential %s was not refused", token.name)
		observed[token.name] = status
	}
	for _, query := range []string{"?", "?person=", "?person=someone@example.com", "?other=", "?&"} {
		status, _, _ := s.classifierRequest(t, client, http.MethodGet, route+query, good)
		require.Equal(t, http.StatusBadRequest, status, "query %q", query)
		observed[query] = status
	}
	for _, forbidden := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/projects/SETUP/membership"},
		{http.MethodGet, "/api/v2/projects/SETUP/membership"},
		{http.MethodGet, "/api/v2/access/person?person=someone@example.com"},
		{http.MethodPut, "/api/v2/projects/SETUP/privacy-state/acks/archive"},
		{http.MethodGet, "/api/v2/projects"},
		{http.MethodPost, route},
	} {
		status, _, _ := s.classifierRequest(t, client, forbidden.method, forbidden.path, good)
		require.GreaterOrEqual(t, status, 400, "%s %s", forbidden.method, forbidden.path)
		observed[forbidden.method+" "+forbidden.path] = status
	}
	if s.host {
		status, headers, body := s.classifierTCPRequest(t, http.MethodGet, route, good)
		require.Equal(t, http.StatusOK, status, "browser TCP visibility positive control: %s", body)
		var answer map[string]string
		require.NoError(t, json.Unmarshal(body, &answer))
		require.Equal(t, map[string]string{"project": proofProject, "visibility": "public"}, answer)
		require.Equal(t, "no-store", headers.Get("Cache-Control"))
		observed["tcp-valid"] = status
		for _, token := range tokens {
			tcpStatus, _, _ := s.classifierTCPRequest(t, http.MethodGet, route, token.value)
			require.Contains(t, []int{401, 403}, tcpStatus, "browser TCP credential %s was not refused", token.name)
			observed["tcp-"+token.name] = tcpStatus
		}
		tcpQueryStatus, _, _ := s.classifierTCPRequest(t, http.MethodGet, route+"?person=someone@example.com", good)
		require.Equal(t, http.StatusBadRequest, tcpQueryStatus, "browser TCP query was not refused")
		observed["tcp-query"] = tcpQueryStatus
		for _, forbidden := range []struct{ method, path string }{
			{http.MethodGet, "/api/v2/projects/SETUP/membership"},
			{http.MethodGet, "/api/v2/access/person?person=someone@example.com"},
			{http.MethodPost, route},
		} {
			tcpStatus, _, _ := s.classifierTCPRequest(t, forbidden.method, forbidden.path, good)
			require.GreaterOrEqual(t, tcpStatus, 400, "browser TCP %s %s", forbidden.method, forbidden.path)
			observed["tcp-"+forbidden.method+" "+forbidden.path] = tcpStatus
		}
		broad := s.signedServiceToken(t, "http://issuer:8080", "system:serviceaccount:envoy:dispatch", "envoy-dispatch", time.Now().Add(time.Minute), false)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.dispatchURL+"/api/v2/access/person?person=someone@example.com", nil)
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+broad)
		response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, http.StatusOK, response.StatusCode, "ordinary broader principal must be admitted on browser TCP listener")
		status, _, _ = s.classifierRequest(t, client, http.MethodGet, "/api/v2/access/person?person=someone@example.com", broad)
		require.GreaterOrEqual(t, status, 400, "classification socket exposed the full Dispatch router")
		observed["broad-on-socket"] = status
	}
	s.evidence(t, "authority-routes.json", observed)
}

func (s *scenario) signedServiceToken(t *testing.T, issuer, subject, audience string, end time.Time, otherKey bool) string {
	return s.signedServiceTokenID(t, issuer, subject, audience, end, otherKey, "")
}

func (s *scenario) signedServiceTokenID(t *testing.T, issuer, subject, audience string, end time.Time, otherKey bool, kid string) string {
	t.Helper()
	der, _ := pem.Decode([]byte(mustSudo(t, "cat", s.volumePath(t, "issuer-key")+"/key.pem")))
	require.NotNil(t, der)
	parsed, err := x509.ParsePKCS8PrivateKey(der.Bytes)
	require.NoError(t, err)
	key, ok := parsed.(*ecdsa.PrivateKey)
	require.True(t, ok)
	coordinate := func(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }
	canonical := fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, coordinate(key.X.FillBytes(make([]byte, 32))), coordinate(key.Y.FillBytes(make([]byte, 32))))
	thumbprint := sha256.Sum256([]byte(canonical))
	if otherKey {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
	}
	if kid == "" {
		kid = hex.EncodeToString(thumbprint[:])
	}
	header, err := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT", "kid": kid})
	require.NoError(t, err)
	claims, err := json.Marshal(map[string]any{"iss": issuer, "sub": subject, "aud": []string{audience},
		"iat": time.Now().Add(-2 * time.Hour).Unix(), "nbf": time.Now().Add(-2 * time.Hour).Unix(), "exp": end.Unix()})
	require.NoError(t, err)
	message := coordinate(header) + "." + coordinate(claims)
	digest := crypto.SHA256.New()
	_, err = digest.Write([]byte(message))
	require.NoError(t, err)
	r, signatureS, err := ecdsa.Sign(rand.Reader, key, digest.Sum(nil))
	require.NoError(t, err)
	signature := append(r.FillBytes(make([]byte, 32)), signatureS.FillBytes(make([]byte, 32))...)
	return message + "." + coordinate(signature)
}

func (s *scenario) waitDispatch(t *testing.T) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		response, err := client.Get(s.dispatchURL + "/healthz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}), "Dispatch did not become healthy")
}

func (s *scenario) namedPrivate(t *testing.T) {
	require.True(t, s.named)
	require.Empty(t, s.dispatchID)
	s.namedPrivateDatabase(t)
	for _, service := range s.config.Services {
		for _, argument := range service.Command {
			require.NotContains(t, argument, "--token=envoy-dispatch=")
		}
	}
	require.NotContains(t, s.config.Services, "dispatch")
	for _, name := range []string{"ENVOY_ROLE_PROJECT_ACCESS_URL", "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", "ENVOY_ROLE_PROJECT_ACCESS_SOCKET"} {
		for _, setting := range s.containers(t)["role-service"].Config.Env {
			require.False(t, strings.HasPrefix(setting, name+"=") && setting != name+"=", "named-only retained %s", name)
		}
	}
	client := s.startSession(t)
	result := s.delivery(t, client, "named-"+word(t), proofProject, "private-"+word(t), "named-private")
	s.evidence(t, "named-private.json", result)
}

func (s *scenario) issuerPublicSocketRequest(t *testing.T, method, route, payload string) (int, []byte) {
	t.Helper()
	args := []string{"exec", "-i", s.dispatchID, "curl", "--noproxy", "*", "--silent", "--show-error", "--max-time", "30",
		"--unix-socket", "/run/envoy/issuer-public/issuer.sock", "--request", method, "--dump-header", "-"}
	if payload != "" {
		args = append(args, "--header", "Content-Type: application/json", "--data-binary", "@-")
	}
	args = append(args, "http://issuer"+route)
	stdout, stderr, err := command(strings.NewReader(payload), 40*time.Second, "docker", args...)
	require.NoError(t, err, "issuer public socket %s %s: %s", method, route, stderr)
	header, body, found := strings.Cut(stdout, "\r\n\r\n")
	require.True(t, found, "issuer public socket returned no HTTP headers")
	fields := strings.Fields(strings.Split(header, "\r\n")[0])
	require.GreaterOrEqual(t, len(fields), 2)
	status, err := strconv.Atoi(fields[1])
	require.NoError(t, err)
	return status, []byte(body)
}

func (s *scenario) socketProtection(t *testing.T) {
	require.True(t, s.host)
	probe := s.startAs(t, probeUser)
	session := s.startSession(t)
	observations := map[string]any{}
	authorityDir := s.settings["DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR"]
	issuerDir := s.settings["ENVOY_ISSUER_PUBLIC_SOCKET_DIR"]
	require.NotEmpty(t, authorityDir)
	require.NotEmpty(t, issuerDir)
	require.NotEqual(t, authorityDir, issuerDir)
	require.NotEqual(t, issuerDir, s.socketDir)
	assertOwnership := func(stage string) {
		require.Equal(t, s.settings["ENVOY_DISPATCH_UID"]+" "+s.settings["ENVOY_PROJECT_AUTHORITY_GID"]+" 2750",
			strings.TrimSpace(mustSudo(t, "stat", "-c", "%u %g %a", authorityDir)), "%s: project-authority dir", stage)
		require.Equal(t, s.settings["ENVOY_UID"]+" "+s.settings["ENVOY_ISSUER_PUBLIC_GID"]+" 2750",
			strings.TrimSpace(mustSudo(t, "stat", "-c", "%u %g %a", issuerDir)), "%s: issuer-public dir", stage)
		require.Equal(t, "socket "+s.settings["ENVOY_DISPATCH_UID"]+" "+s.settings["ENVOY_PROJECT_AUTHORITY_GID"]+" 660",
			strings.TrimSpace(mustSudo(t, "stat", "-c", "%F %u %g %a", filepath.Join(authorityDir, "dispatch.sock"))), "%s: dispatch.sock", stage)
		require.Equal(t, "socket "+s.settings["ENVOY_UID"]+" "+s.settings["ENVOY_ISSUER_PUBLIC_GID"]+" 660",
			strings.TrimSpace(mustSudo(t, "stat", "-c", "%F %u %g %a", filepath.Join(issuerDir, "issuer.sock"))), "%s: issuer.sock", stage)
	}
	assertOwnership("before-restart")
	containers := s.containers(t)
	issuerKeyVolume := s.config.Volumes["issuer-key"].Name
	roleAuthMounted := false
	for _, mount := range containers["role-service"].Mounts {
		require.False(t, mount.RW, "role-service has writable mount %s", mount.Destination)
		require.NotEqual(t, issuerDir, mount.Source, "role-service mounts issuer-public")
		require.NotEqual(t, issuerKeyVolume, mount.Name, "role-service mounts issuer-key")
		if mount.Destination == "/run/envoy/project-authority" {
			require.Equal(t, authorityDir, mount.Source)
			roleAuthMounted = true
		}
	}
	require.True(t, roleAuthMounted, "role-service missing read-only project-authority mount")
	dispatchContainer := s.dispatchContainer(t)
	var dispatchAuthRW, dispatchIssuerRO, dispatchGuardRO bool
	for _, mount := range dispatchContainer.Mounts {
		require.NotEqual(t, issuerKeyVolume, mount.Name, "Dispatch mounts issuer-key")
		switch mount.Destination {
		case "/run/envoy/project-authority":
			require.Equal(t, authorityDir, mount.Source)
			require.True(t, mount.RW, "Dispatch project-authority mount must be writable")
			dispatchAuthRW = true
		case "/run/envoy/issuer-public":
			require.Equal(t, issuerDir, mount.Source)
			require.False(t, mount.RW, "Dispatch issuer-public mount must be read-only")
			dispatchIssuerRO = true
		case "/run/envoy/installation":
			require.Equal(t, s.stateDir+"/installation/guard", mount.Source)
			require.False(t, mount.RW, "Dispatch guard mount must be read-only")
			dispatchGuardRO = true
		}
	}
	require.True(t, dispatchAuthRW && dispatchIssuerRO && dispatchGuardRO, "Dispatch missing expected socket or guard mounts")
	var issuerPublicRW, issuerSessionRW bool
	for _, mount := range containers["issuer"].Mounts {
		switch mount.Destination {
		case "/run/envoy/issuer-public":
			require.Equal(t, issuerDir, mount.Source)
			require.True(t, mount.RW)
			issuerPublicRW = true
		case "/run/envoy/sessions":
			require.Equal(t, s.socketDir, mount.Source)
			require.True(t, mount.RW)
			issuerSessionRW = true
		}
	}
	require.True(t, issuerPublicRW && issuerSessionRW, "issuer missing separate public and session socket mounts")
	issuerKeyFile := s.volumePath(t, "issuer-key") + "/key.pem"
	for _, caller := range []struct {
		name string
		proc *process
	}{{"probe", probe}, {"session", session}} {
		var read readReply
		caller.proc.do(t, map[string]any{"op": "read", "paths": []string{issuerKeyFile}}, &read)
		require.Len(t, read.Results, 1)
		require.Equal(t, "EACCES", read.Results[0].Code, "%s read issuer signing key", caller.name)
		observations["issuer_key_"+caller.name] = read.Results[0]
	}
	status, body := s.issuerPublicSocketRequest(t, http.MethodGet, "/.well-known/openid-configuration", "")
	require.Equal(t, http.StatusOK, status, "issuer public socket discovery: %s", body)
	var discovery map[string]any
	require.NoError(t, json.Unmarshal(body, &discovery))
	require.Equal(t, "http://issuer:8080", discovery["issuer"])
	require.Equal(t, "http://issuer:8080/openid/v1/jwks", discovery["jwks_uri"])
	status, body = s.issuerPublicSocketRequest(t, http.MethodGet, "/openid/v1/jwks", "")
	require.Equal(t, http.StatusOK, status, "issuer public socket jwks: %s", body)
	var jwks struct {
		Keys []map[string]any `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(body, &jwks))
	require.NotEmpty(t, jwks.Keys)
	issuerRoutes := map[string]int{"discovery": http.StatusOK, "jwks": http.StatusOK}
	for _, forbidden := range []struct{ name, method, route, payload string }{
		{"post-session-token", http.MethodPost, "/v1/session-token", `{"session":"probe","thumbprint":"probe"}`},
		{"get-session-token", http.MethodGet, "/v1/session-token", ""},
		{"post-discovery", http.MethodPost, "/.well-known/openid-configuration", ""},
	} {
		refusedStatus, _ := s.issuerPublicSocketRequest(t, forbidden.method, forbidden.route, forbidden.payload)
		require.Contains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, refusedStatus, "issuer public socket exposed %s", forbidden.name)
		issuerRoutes[forbidden.name] = refusedStatus
	}
	observations["issuer_public_routes"] = issuerRoutes
	for _, server := range []struct{ service, dir, socket string }{
		{"dispatch", authorityDir, "dispatch.sock"},
		{"issuer", issuerDir, "issuer.sock"},
	} {
		id := s.ids[server.service]
		if server.service == "dispatch" {
			id = s.dispatchID
		}
		path := filepath.Join(server.dir, server.socket)
		before := strings.TrimSpace(mustSudo(t, "stat", "-c", "%i", path))
		mustDocker(t, "stop", "--time", "30", id)
		func() {
			defer mustDocker(t, "start", id)
			var bound codeReply
			probe.do(t, map[string]any{"op": "bind-socket", "path": path}, &bound)
			require.Equal(t, "EACCES", bound.Code, "stopped %s socket takeover", server.service)
			observations[server.service+"_takeover"] = bound
		}()
		require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
			stdout, _, err := command(nil, 10*time.Second, "sudo", "-n", "stat", "-c", "%i", path)
			return err == nil && strings.TrimSpace(stdout) != before
		}), "%s restart did not replace its socket inode", server.service)
		observations[server.service+"_inode_before"] = before
		observations[server.service+"_inode_after"] = strings.TrimSpace(mustSudo(t, "stat", "-c", "%i", path))
	}
	s.waitDispatch(t)
	assertOwnership("after-restart")
	s.visibility(t, proofProject, "public")
	observations["after_restart"] = s.delivery(t, s.startSession(t), "sockets-"+word(t), proofProject, "sockets-"+word(t), "socket-replaced")
	s.evidence(t, "socket-protection.json", observations)
}

func (s *scenario) issuerRequiredReads(t *testing.T) {
	require.True(t, s.host)
	path := filepath.Join(s.settings["ENVOY_ISSUER_PUBLIC_SOCKET_DIR"], "issuer.sock")
	require.NotEqual(t, "issuer.sock", path)
	oldToken := s.signedServiceToken(t, "http://issuer:8080", roleServiceAccount, "envoy-dispatch", time.Now().Add(opBound+readyBound), false)
	mustDocker(t, "stop", "--time", "30", s.dispatchID, s.ids["issuer"])
	mustDocker(t, "start", s.dispatchID)
	func() {
		defer mustDocker(t, "start", s.ids["issuer"])
		s.waitDispatch(t)
		status, _, body := s.classifierRequest(t, s.classifierClient(t), http.MethodGet, "/api/v2/projects/SETUP/public-visibility", oldToken)
		require.Equal(t, http.StatusServiceUnavailable, status, "required discovery outage: %s", body)
		var refused struct {
			Code string `json:"code"`
		}
		require.NoError(t, json.Unmarshal(body, &refused))
		require.Equal(t, "OIDC_ISSUER_UNAVAILABLE", refused.Code)
	}()
	s.visibility(t, proofProject, "public")
	lastSuccessfulKeyRead := time.Now()
	waitPast(t, lastSuccessfulKeyRead.Add(oidc.DefaultKeysMinRefresh+time.Second), "the canonical minimum JWKS refresh spacing")
	mustDocker(t, "stop", "--time", "30", s.ids["issuer"])
	func() {
		defer mustDocker(t, "start", s.ids["issuer"])
		unknown := s.signedServiceTokenID(t, "http://issuer:8080", roleServiceAccount, "envoy-dispatch", time.Now().Add(time.Minute), false, "required-refresh-"+word(t))
		status, _, body := s.classifierRequest(t, s.classifierClient(t), http.MethodGet, "/api/v2/projects/SETUP/public-visibility", unknown)
		require.Equal(t, http.StatusServiceUnavailable, status, "required JWKS refresh outage: %s", body)
		var refused struct {
			Code string `json:"code"`
		}
		require.NoError(t, json.Unmarshal(body, &refused))
		require.Equal(t, "OIDC_ISSUER_UNAVAILABLE", refused.Code)
	}()
	s.visibility(t, proofProject, "public")
	s.evidence(t, "issuer-required-reads.json", map[string]any{"discovery_outage_refused": true, "unknown_kid_refresh_outage_refused": true, "issuer_socket": path})
}

func (s *scenario) protectedFile(t *testing.T, name string, value []byte, mode string) string {
	t.Helper()
	stage := filepath.Join(t.TempDir(), filepath.Base(name))
	require.NoError(t, os.WriteFile(stage, value, 0o600))
	path := s.composeDir + "/" + name
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", mode, stage, path)
	return path
}

func (s *scenario) imageTag(t *testing.T) string {
	t.Helper()
	tag := strings.TrimSpace(must(t, "git", "-C", s.checkout, "rev-parse", "HEAD"))
	require.Len(t, tag, 40)
	return tag
}

func (s *scenario) freshTokenIsolation(t *testing.T) {
	token := s.roleDispatchToken(t)
	require.NotEmpty(t, token)
	file := s.volumePath(t, "role-service-token") + "/dispatch"
	require.Equal(t, "600 "+s.settings["ENVOY_UID"], strings.TrimSpace(mustSudo(t, "stat", "-c", "%a %u", file)))
	require.NotEqual(t, strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "role-service-token")+"/nats")), token)
	require.NotEqual(t, strings.TrimSpace(mustSudo(t, "cat", s.dispatchDir+"/token")), token)
	require.NotEqual(t, strings.TrimSpace(mustSudo(t, "cat", s.settings["ENVOY_ACCOUNT_TOKEN_DIR"]+"/token")), token)
	var denied readReply
	s.startSession(t).do(t, map[string]any{"op": "read", "paths": []string{file}}, &denied)
	require.Len(t, denied.Results, 1)
	require.Equal(t, "EACCES", denied.Results[0].Code)
	s.evidence(t, "role-dispatch-token.json", map[string]any{"audience": "envoy-dispatch", "first_expires": tokenEnd(t, token), "mode": "600", "session_read": denied})
}

func (s *scenario) brokerFirst(t *testing.T) {
	target := s.taggedImage(t, "broker-first")
	events := s.observedUpgrade(t, target)
	require.Equal(t, s.config.Services["broker"].Image, s.config.Services["provision"].Image)
	s.evidence(t, "broker-first.json", map[string]any{"target": target, "events": events})
}

func (s *scenario) sameRelease(t *testing.T) {
	before := s.containers(t)["provision"].State.StartedAt
	other := strings.Repeat("a", 40)
	if other == s.imageTag(t) {
		other = strings.Repeat("b", 40)
	}
	mustDocker(t, "tag", s.envoyImage, envoyRepository+":"+other)
	defer mustDocker(t, "image", "rm", envoyRepository+":"+other)
	override := s.protectedFile(t, "different-release.json", []byte(`{"services":{"provision":{"image":"`+envoyRepository+":"+other+`"}}}`), "0644")
	stdout, stderr, err := s.lifecycle(commandBound, "start", "--override-file", override)
	require.Error(t, err, "two resolved releases were accepted: %s%s", stdout, stderr)
	require.Contains(t, stdout+stderr, "broker and provisioning resolve to different release images")
	require.Equal(t, before, s.containers(t)["provision"].State.StartedAt)
	s.evidence(t, "same-release.json", map[string]any{"exit": exitCode(err), "refusal": stdout + stderr, "provision_unchanged": true})
}

func (s *scenario) namedScopeRefusals(t *testing.T) {
	client := s.startSession(t)
	session := "named-outside-" + word(t)
	publication := "named-unlisted-" + word(t)
	answer := s.sendRoleProject(t, client, session, "UNLISTED", "not-granted", publication, 0)
	require.Empty(t, answer.Error)
	require.Equal(t, "unavailable", answer.Answer.Outcome)
	_, found := s.admission(t, session, publication)
	require.False(t, found)
	require.Empty(t, s.publicationCopies(t, publication))
	read := s.roleRead(t, client, session, "UNLISTED", "not-granted")
	require.Equal(t, "503", read.ServiceCode)
	s.evidence(t, "named-unlisted.json", map[string]any{"send": answer.Answer, "read": read, "admission": false})
}

func (s *scenario) standaloneReconnect(t *testing.T) {
	standalone := s.standalone
	require.NotNil(t, standalone, "standalone-dispatch-credential must run first")
	require.True(t, standalone.dispatchContainer(t).State.Running)
	mustDocker(t, "stop", "--time", "30", s.ids["nats"])
	defer func() {
		mustDocker(t, "start", s.ids["nats"])
		s.waitReady(t, readyBound, "after standalone reconnect refusal")
	}()
	var answer struct {
		Code         string `json:"code"`
		PasswordSeen bool   `json:"passwordSeen"`
	}
	s.startAs(t, probeUser).do(t, map[string]any{"op": "squat-nats", "host": "127.0.0.1", "port": s.published(t, "nats", "4222/tcp")}, &answer)
	require.Equal(t, "EACCES", answer.Code)
	require.False(t, answer.PasswordSeen, "unprivileged probe received Dispatch's reconnect password")
	s.evidence(t, "standalone-reconnect.json", answer)
}

func integer(t *testing.T, value string) int {
	t.Helper()
	number, err := strconv.Atoi(value)
	require.NoError(t, err)
	return number
}
