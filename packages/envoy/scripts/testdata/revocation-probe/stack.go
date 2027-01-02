package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The accounts, audiences and names every mode's brokers are configured with. The accounts are
// Kubernetes ServiceAccount subjects, which the in-process issuer mints tokens of.
const (
	brokerAudience      = "revocation-broker-pod"
	exchangeAudience    = "revocation-broker-exchange"
	apiAccount          = "system:serviceaccount:revocation:dispatch"
	registrarAccount    = "system:serviceaccount:revocation:daemon"
	registrarService    = "revocation-daemon"
	adaPodAccount       = "system:serviceaccount:revocation:ada-worker"
	leePodAccount       = "system:serviceaccount:revocation:lee-worker"
	jobAccount          = "system:serviceaccount:revocation:job"
	serviceLoginAccount = "system:serviceaccount:revocation:service-login"
	servicePodAccount   = "system:serviceaccount:revocation:service-worker"
	secondPodAccount    = "system:serviceaccount:revocation:service-worker-2"
	adaOperatorAccount  = "system:serviceaccount:people:ada"
	serviceName         = "revocation-svc"
	personService       = "person-ada"
	ada                 = "ada@example.com"
	lee                 = "lee@example.com"
	project             = "REVOCATION"
	jobSession          = "revocation-job-session"
	signInClientID      = "revocation-check"
	secretsPrefix       = "example/agent-secrets/"
)

// newPodUID is a pod's uid, random as the API server assigns one.
func newPodUID(name string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return name + "-" + hex.EncodeToString(raw[:])
}

// writeSecret writes value into dir/name readable by its owner alone, and answers the path.
func writeSecret(dir, name, value string) (string, error) {
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(value+"\n"), 0o600)
}

// randomText is n random bytes as hex, for a client secret or a stand-in's bearer.
func randomText(n int) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

// storedSecret is one entry of the broker's memory store (BROKER_MEMORY_SECRETS_FILE).
type storedSecret struct {
	Name  string            `json:"name"`
	Tags  map[string]string `json:"tags"`
	Value string            `json:"value"`
}

// writeJSONFile writes v into dir/name as JSON, readable by its owner alone.
func writeJSONFile(dir, name string, v any) (string, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, data, 0o600)
}

// commonSettings are the settings every broker of every mode takes from this process's
// stand-ins: the issuer its pods' and its callers' tokens are verified against, the one listed
// caller "dispatch", the sign-in client a person approves on the broker's page with, and the
// memory store over secretsFile.
func commonSettings(iss *issuer, signInSecretFile, secretsFile string) []string {
	return []string{
		"BROKER_K8S_OIDC_ISSUER=" + iss.stand.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + brokerAudience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount,
		"BROKER_SIGNIN_ISSUER=" + iss.stand.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + signInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInSecretFile,
		"BROKER_SIGNIN_DOMAIN=example.com",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_SECRETS_PREFIX=" + secretsPrefix,
		"BROKER_MEMORY_SECRETS_FILE=" + secretsFile,
	}
}

// standUp is the stand-ins every mode shares: the issuer, signing ada in on its code flow, and the
// sign-in client's secret file.
func standUp(dir string) (*issuer, string, error) {
	iss := newIssuer()
	secret := randomText(32)
	iss.signInAs(signInClientID, secret, ada)
	path, err := writeSecret(dir, "signin-client-secret", secret)
	return iss, path, err
}

// --- A Dispatch for the hold gate ------------------------------------------------------------------

// dispatchStand answers the broker's project-access client as Dispatch's access routes answer it
// (internal/cipher/projectaccess), as an IAP deployment's Dispatch does: every person a full
// member who sees every project and is not held until an hour after the answer's as_of
// (not_held_until). A person marked undeadlined is answered not held with no deadline, which a
// broker under BROKER_HOLD_REQUIRES_DEADLINE holds uncheckable (internal/cipher/hold, notHeld,
// errNoDeadline), as the in-process batch test sets its uncheckable person up
// (internal/cipher/api, newBatchBroker with requireDeadline). It holds every caller to its one
// bearer.
type dispatchStand struct {
	url, token string

	mu          sync.Mutex
	undeadlined map[string]bool
	asOf        time.Time
}

// notHeldFor is how long after its as_of the stand's not-held answer is served.
const notHeldFor = time.Hour

func newDispatchStand() (*dispatchStand, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("bind the Dispatch stand-in: %w", err)
	}
	s := &dispatchStand{url: "http://" + listener.Addr().String(), token: "dispatch-access-" + randomText(16), undeadlined: map[string]bool{}}
	server := &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	standTB{}.Cleanup(func() { _ = server.Close() })
	return s, nil
}

// setNoDeadline makes the person route answer person not held with no deadline.
func (s *dispatchStand) setNoDeadline(person string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.undeadlined[person] = true
}

func (s *dispatchStand) serve(w http.ResponseWriter, r *http.Request) {
	write := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	if r.Method != http.MethodGet {
		write(http.StatusMethodNotAllowed, map[string]any{"code": "METHOD_NOT_ALLOWED", "error": r.Method})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		write(http.StatusForbidden, map[string]any{"code": "ACCESS_ACCOUNT_REQUIRED", "error": "the stand-in takes its own bearer alone"})
		return
	}
	person := r.URL.Query().Get("person")
	route := r.URL.Path
	// The probe also runs a released broker, which reads on /api/v2 or /api/v1.
	for _, prefix := range []string{"/api/internal/", "/api/v2/", "/api/v1/"} {
		route = strings.TrimPrefix(route, prefix)
	}
	key, isProject := strings.CutPrefix(strings.TrimPrefix(route, "access/"), "projects/")
	member, isMembership := strings.CutPrefix(route, "projects/")
	member, endsMembership := strings.CutSuffix(member, "/membership")
	isMembership = isMembership && endsMembership
	switch {
	case route == "access/person":
		s.mu.Lock()
		asOf := time.Now().UTC().Truncate(time.Microsecond)
		if !asOf.After(s.asOf) {
			asOf = s.asOf.Add(time.Microsecond)
		}
		s.asOf = asOf
		undeadlined := s.undeadlined[person]
		s.mu.Unlock()
		answer := map[string]any{"person": person, "member_kind": "full", "held": false, "as_of": asOf.Format(time.RFC3339Nano)}
		if !undeadlined {
			answer["not_held_until"] = asOf.Add(notHeldFor).Format(time.RFC3339Nano)
		}
		write(http.StatusOK, answer)
	case isProject && strings.HasSuffix(key, "/repositories"):
		write(http.StatusOK, map[string]any{"project": strings.TrimSuffix(key, "/repositories"), "repositories": []string{}})
	case isMembership && member != "" && !strings.Contains(member, "/"):
		write(http.StatusOK, map[string]any{"project": member, "visibility": "private", "owner": ada, "person": person,
			"member_kind": "full", "visible": true, "slack_channels": []string{}})
	default:
		write(http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "error": r.URL.Path})
	}
}
