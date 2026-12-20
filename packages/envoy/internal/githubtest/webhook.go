package githubtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// appKey is the one App key Key answers every caller, generated once per test binary on first
// use: generating a 2048-bit key costs 70-200 ms, more on a loaded runner, and no caller needs a
// key of its own. A test only reads the key once it is made, and rsa.PrivateKey signs safely from
// many goroutines, so parallel tests share it.
var appKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// Key returns the test binary's RSA key and its PEM, the credential an App client under test signs with.
func Key(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := appKey()
	if err != nil {
		t.Fatalf("generate App key: %v", err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// WarmKey makes Key's key before timed tests run, so no test's own time carries its generation.
// An error making it stays with the key, and Key reports it to each test that asks.
func WarmKey() { _, _ = appKey() }

// Delivery is one attempt in the fake's delivery log, in the shape GitHub's list endpoint serves.
type Delivery struct {
	ID             int64     `json:"id"`
	GUID           string    `json:"guid"`
	DeliveredAt    time.Time `json:"delivered_at"`
	Redelivery     bool      `json:"redelivery"`
	Duration       float64   `json:"duration"`
	Status         string    `json:"status"`
	StatusCode     int       `json:"status_code"`
	Event          string    `json:"event"`
	Action         *string   `json:"action"`
	InstallationID *int64    `json:"installation_id"`
	RepositoryID   *int64    `json:"repository_id"`
}

// Attempt is what a redelivery re-sends: the original request's event, delivery GUID and body.
type Attempt struct {
	GUID    string
	Event   string
	Payload []byte
}

// Webhook serves the App webhook delivery API over an httptest server. It checks every call
// carries an App JWT signed by the key it was given, for the client id it was given.
type Webhook struct {
	t         testing.TB
	server    *httptest.Server
	publicKey *rsa.PublicKey
	clientID  string

	mu        sync.Mutex
	log       []Delivery // the reverse of the order GitHub lists them
	positions map[int64]int
	payloads  map[int64]Attempt
	nextID    int64
	redeliver func(Attempt) int
	refusals  map[int64]int
	answers   map[int64]int    // a redelivery request carried out, then answered with this status
	limits    map[string]limit // by method: the listing is GET, a redelivery request POST
	requests  []int64
	listings  int
	cursors   []string
	failAfter int
	failWith  int
	budget    int
	spent     int
	now       func() time.Time
}

// NewWebhook starts the fake. redeliver answers a redelivery request: it re-sends the attempt to
// the receiver and returns the HTTP status the receiver answered, which the fake records as the
// redelivery's outcome under the original GUID. A nil redeliver answers 200.
func NewWebhook(t testing.TB, publicKey *rsa.PublicKey, clientID string, redeliver func(Attempt) int) *Webhook {
	t.Helper()
	w := &Webhook{
		t:         t,
		publicKey: publicKey,
		clientID:  clientID,
		payloads:  map[int64]Attempt{},
		positions: map[int64]int{},
		nextID:    3_844_000_000_000_000_000,
		redeliver: redeliver,
		refusals:  map[int64]int{},
		answers:   map[int64]int{},
		limits:    map[string]limit{},
		now:       time.Now,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/hook/deliveries", w.list)
	mux.HandleFunc("POST /app/hook/deliveries/{id}/attempts", w.attempt)
	// The list handler reads w.server on the server's goroutines, so it is set before the server
	// serves: built unstarted, assigned, then started.
	w.server = httptest.NewUnstartedServer(mux)
	w.server.Start()
	t.Cleanup(w.server.Close)
	return w
}

// URL is the API origin an App client is pointed at.
func (w *Webhook) URL() string { return w.server.URL }

// Record appends an attempt to the log as GitHub records one it made, with the status code the
// receiver answered, and returns it with its id.
func (w *Webhook) Record(attempt Attempt, action string, repositoryID int64, statusCode int, at time.Time) Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.recordLocked(attempt, action, repositoryID, statusCode, at, false)
}

func (w *Webhook) recordLocked(attempt Attempt, action string, repositoryID int64, statusCode int, at time.Time, redelivery bool) Delivery {
	w.nextID += 17
	return w.insertLocked(len(w.log), newDelivery(w.nextID, attempt, action, repositoryID, statusCode, at, redelivery), attempt)
}

// RecordListedBelow records an attempt that GitHub lists right below newer, with an id one less
// than newer's, at at, with the status code the receiver answered: an attempt that reached GitHub's
// log after newer did, below it, so a listing that read newer before it never saw it.
func (w *Webhook) RecordListedBelow(newer Delivery, attempt Attempt, action string, repositoryID int64, statusCode int, at time.Time) Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	position, found := w.positions[newer.ID]
	if !found {
		w.t.Fatalf("RecordListedBelow: the log holds no attempt %d", newer.ID)
	}
	if _, taken := w.positions[newer.ID-1]; taken {
		w.t.Fatalf("RecordListedBelow: the log already holds an attempt %d", newer.ID-1)
	}
	return w.insertLocked(position, newDelivery(newer.ID-1, attempt, action, repositoryID, statusCode, at, false), attempt)
}

// insertLocked puts delivery into the log at position, ahead of the attempts from there on, keeps
// where each attempt now is (positions), and keeps the payload a redelivery of it sends.
func (w *Webhook) insertLocked(position int, delivery Delivery, attempt Attempt) Delivery {
	w.log = slices.Insert(w.log, position, delivery)
	for i := position; i < len(w.log); i++ {
		w.positions[w.log[i].ID] = i
	}
	w.payloads[delivery.ID] = attempt
	return delivery
}

// newDelivery is the attempt GitHub lists under id.
func newDelivery(id int64, attempt Attempt, action string, repositoryID int64, statusCode int, at time.Time, redelivery bool) Delivery {
	installation := int64(135459902)
	repo := repositoryID
	delivery := Delivery{
		ID:             id,
		GUID:           attempt.GUID,
		DeliveredAt:    at.UTC(),
		Redelivery:     redelivery,
		Duration:       0.3,
		Status:         statusText(statusCode),
		StatusCode:     statusCode,
		Event:          attempt.Event,
		InstallationID: &installation,
		RepositoryID:   &repo,
	}
	if action != "" {
		delivery.Action = &action
	}
	return delivery
}

// StartIDsAt makes the next attempt's id next plus the fake's step, so two fakes in one test give
// their attempts ids that never meet: each fake otherwise counts from the same first id.
func (w *Webhook) StartIDsAt(next int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nextID = next
}

// FailListingAfter makes GitHub answer status to the listing request that comes after the next
// served of them, once: a listing interrupted part way, after served pages.
func (w *Webhook) FailListingAfter(served, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failAfter, w.failWith = w.listings+served+1, status
}

// ListingCursors returns the cursor each listing request carried, in order, "" for a request of
// the first page.
func (w *Webhook) ListingCursors() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.cursors)
}

// statusText is the attempt's status: OK for a 2xx answer, and for any other the failure GitHub
// names. A status code of 0 is an attempt that got no HTTP answer (GitHub's own listing filter,
// status=failure, covers only 400-599, so it leaves such an attempt out).
func statusText(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "OK"
	case code == 0:
		return "timed out"
	}
	return fmt.Sprintf("Invalid HTTP Response: %d", code)
}

// Refuse makes GitHub answer a redelivery request for id with status instead of 202; status 0
// accepts it again.
func (w *Webhook) Refuse(id int64, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if status == 0 {
		delete(w.refusals, id)
		return
	}
	w.refusals[id] = status
}

// AnswerAfterRedelivering makes GitHub carry out a redelivery request for id, recording the
// redelivery as usual, and then answer the request with status instead of 202: the request did
// its work, and its answer says otherwise.
func (w *Webhook) AnswerAfterRedelivering(id int64, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answers[id] = status
}

type limit struct {
	status int
	header http.Header
}

// Limit makes GitHub answer every request of method (GET, the listing; POST, a redelivery
// request) with status and header, as it answers a request over a rate limit; status 0 lifts it.
func (w *Webhook) Limit(method string, status int, header http.Header) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if status == 0 {
		delete(w.limits, method)
		return
	}
	w.limits[method] = limit{status: status, header: header}
}

// limited answers r with its method's limit and reports whether it did.
func (w *Webhook) limited(rw http.ResponseWriter, r *http.Request) bool {
	w.mu.Lock()
	current, found := w.limits[r.Method]
	w.mu.Unlock()
	if !found {
		return false
	}
	primary := current.header.Get("X-RateLimit-Remaining") == "0"
	secondary := current.status == http.StatusForbidden && !primary
	for name, values := range current.header {
		if secondary && strings.EqualFold(name, "Retry-After") {
			continue // WriteSecondaryLimit writes this header.
		}
		rw.Header()[name] = values
	}
	if secondary {
		WriteSecondaryLimit(rw, current.header.Get("Retry-After"))
	} else if primary {
		http.Error(rw, `{"message":"API rate limit exceeded for installation ID 7."}`, current.status)
	} else {
		http.Error(rw, `{`+secondaryLimitMessage+`}`, current.status)
	}
	return true
}

// SetClock sets the time GitHub stamps on the attempts a redelivery makes.
func (w *Webhook) SetClock(now func() time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = now
}

// SetRedeliver replaces the function that answers a redelivery request.
func (w *Webhook) SetRedeliver(redeliver func(Attempt) int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.redeliver = redeliver
}

// Requests returns the delivery ids a redelivery was requested for, in order.
func (w *Webhook) Requests() []int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests)
}

// Log returns every attempt recorded, in the reverse of the order GitHub lists them.
func (w *Webhook) Log() []Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.log)
}

// SetRateBudget makes GitHub count each listing and redelivery request against a budget of limit
// calls, started afresh, and answer it with the X-RateLimit headers GitHub answers an App's calls
// with: the budget, what is left of it, what was used, a reset an hour on and the core resource.
// Zero sends no such headers, as the fake does until this is called.
func (w *Webhook) SetRateBudget(limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.budget, w.spent = limit, 0
}

// charge counts r against the budget SetRateBudget set and names what is left in rw's headers.
func (w *Webhook) charge(rw http.ResponseWriter) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.budget == 0 {
		return
	}
	w.spent++
	header := rw.Header()
	header.Set("X-RateLimit-Limit", strconv.Itoa(w.budget))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(max(w.budget-w.spent, 0)))
	header.Set("X-RateLimit-Used", strconv.Itoa(w.spent))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(w.now().Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
}

// Listings counts list requests served.
func (w *Webhook) Listings() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.listings
}

// list pages the log newest first, as GitHub does: per_page (default 30, at most 100), an
// opaque cursor carried in the Link header's rel="next" URL, and the optional status filter
// (success is 200-399, failure 400-599). It reads only the rows of the page it serves and the one
// after, so a log of a hundred thousand attempts costs a request no more than a short one.
func (w *Webhook) list(rw http.ResponseWriter, r *http.Request) {
	w.verifyAppJWT(r)
	w.charge(rw)
	query := r.URL.Query()
	w.mu.Lock()
	w.listings++
	w.cursors = append(w.cursors, query.Get("cursor"))
	fail := w.failAfter == w.listings
	if fail {
		w.failAfter = 0
	}
	failWith := w.failWith
	w.mu.Unlock()
	if fail {
		http.Error(rw, `{"message":"Server Error"}`, failWith)
		return
	}
	if w.limited(rw, r) {
		return
	}
	perPage := 30
	if raw := query.Get("per_page"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			http.Error(rw, "bad per_page", http.StatusBadRequest)
			return
		}
		perPage = min(parsed, 100)
	}
	status := query.Get("status")
	if status != "" && status != "success" && status != "failure" {
		http.Error(rw, "bad status", http.StatusUnprocessableEntity)
		return
	}
	matches := func(row Delivery) bool {
		switch status {
		case "success":
			return row.StatusCode >= 200 && row.StatusCode <= 399
		case "failure":
			return row.StatusCode >= 400 && row.StatusCode <= 599
		}
		return true
	}
	w.mu.Lock()
	from := len(w.log) - 1
	if cursor := query.Get("cursor"); cursor != "" {
		id, err := strconv.ParseInt(strings.TrimPrefix(cursor, "v1_"), 10, 64)
		if err != nil {
			w.mu.Unlock()
			http.Error(rw, "bad cursor", http.StatusBadRequest)
			return
		}
		position, found := w.positions[id]
		if !found || !matches(w.log[position]) {
			position = -1
		}
		from = position
	}
	page := make([]Delivery, 0, perPage)
	var next *Delivery
	for i := from; i >= 0; i-- {
		if row := w.log[i]; matches(row) {
			if len(page) == perPage {
				next = &row
				break
			}
			page = append(page, row)
		}
	}
	w.mu.Unlock()

	if next != nil {
		link := url.Values{"per_page": {strconv.Itoa(perPage)}, "cursor": {"v1_" + strconv.FormatInt(next.ID, 10)}}
		if status != "" {
			link.Set("status", status)
		}
		rw.Header().Set("Link", fmt.Sprintf(`<%s/app/hook/deliveries?%s>; rel="next"`, w.server.URL, link.Encode()))
	}
	rw.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(rw).Encode(page); err != nil {
		w.t.Errorf("encode deliveries: %v", err)
	}
}

// attempt answers a redelivery request: 202, then the fake re-sends the original attempt through
// redeliver and records the outcome as a new attempt under the same GUID, with redelivery set.
func (w *Webhook) attempt(rw http.ResponseWriter, r *http.Request) {
	w.verifyAppJWT(r)
	w.charge(rw)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(rw, "bad id", http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	w.requests = append(w.requests, id)
	w.mu.Unlock()
	if w.limited(rw, r) {
		return
	}
	w.mu.Lock()
	if status, refused := w.refusals[id]; refused {
		w.mu.Unlock()
		http.Error(rw, `{"message":"refused"}`, status)
		return
	}
	original, found := w.payloads[id]
	var action string
	var repo int64
	if position, recorded := w.positions[id]; recorded {
		row := w.log[position]
		if row.Action != nil {
			action = *row.Action
		}
		if row.RepositoryID != nil {
			repo = *row.RepositoryID
		}
	}
	redeliver := w.redeliver
	w.mu.Unlock()
	if !found {
		http.Error(rw, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	code := http.StatusOK
	if redeliver != nil {
		code = redeliver(original)
	}
	w.mu.Lock()
	w.recordLocked(original, action, repo, code, w.now(), true)
	answer, lost := w.answers[id]
	w.mu.Unlock()
	if lost {
		http.Error(rw, `{"message":"Server Error"}`, answer)
		return
	}
	rw.WriteHeader(http.StatusAccepted)
	_, _ = rw.Write([]byte("{}"))
}

// describableSchemes are the authentication schemes DescribeAuthorization names. The list is the
// whole of what a failure's text may quote, and each entry is written out here, so the text is
// this package's own words and never the caller's bytes.
var describableSchemes = []string{"Bearer", "Basic", "Digest", "DPoP", "Negotiate", "token"}

// DescribeAuthorization says what an Authorization header carried, for a test fake whose check of
// it failed: the scheme alone, never the credential behind it. Such a check is about the scheme,
// and a failure's text is kept by CI and pasted into issues.
//
// The first word of a header is the scheme only when the sender wrote one. A sender that wrote
// none sends the credential as that first word, with a trailing space or a second word after it
// as readily as alone, so a word this package does not know by name is counted rather than
// printed, in bytes, which is what a reader of a failure can compare against what it sent.
//
// A scheme the package knows is answered with the spelling in the list above, and a header that
// spells it in another case is said to do so: HTTP reads a scheme without regard to case, but
// the checks that call this read `Bearer ` exactly, so `bearer x` fails a check whose text would
// otherwise name the very scheme the sender appears to have used.
func DescribeAuthorization(header string) string {
	if header == "" {
		return "no Authorization header"
	}
	first, _, _ := strings.Cut(header, " ")
	for _, scheme := range describableSchemes {
		if first == scheme {
			return fmt.Sprintf("the %q scheme", scheme)
		}
		if strings.EqualFold(first, scheme) {
			return fmt.Sprintf("the %q scheme spelled in another case", scheme)
		}
	}
	return fmt.Sprintf("a header of %d bytes whose first word is no scheme this fake knows", len(header))
}

// verifyAppJWT checks the bearer is an RS256 JWT that verifies against the fake's public key and
// carries the claims GitHub requires of an App JWT.
func (w *Webhook) verifyAppJWT(r *http.Request) {
	w.t.Helper()
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		w.t.Errorf("%s %s called with %s, want an App JWT", r.Method, r.URL.Path,
			DescribeAuthorization(r.Header.Get("Authorization")))
		return
	}
	claims, err := appJWTClaims(raw, w.publicKey)
	if err != nil {
		w.t.Errorf("App JWT: %v", err)
		return
	}
	if claims.Iss != w.clientID {
		w.t.Errorf("App JWT iss %q, want %q", claims.Iss, w.clientID)
	}
	if now := time.Now().Unix(); claims.Exp <= now || claims.Exp > now+10*60 {
		w.t.Errorf("App JWT exp %d outside (now, now+10m]", claims.Exp)
	}
}

// JWTIssuer is the iss of token, an App JWT, and true where the token is an RS256 JWT that
// verifies against key and whose claims decode; false otherwise.
func JWTIssuer(token string, key *rsa.PublicKey) (iss string, ok bool) {
	claims, err := appJWTClaims(token, key)
	return claims.Iss, err == nil
}

// appJWT is the claims of an App JWT a fake reads.
type appJWT struct {
	Iss string `json:"iss"`
	Exp int64  `json:"exp"`
}

// appJWTClaims is the claims of token after its RS256 signature verifies against key.
func appJWTClaims(token string, key *rsa.PublicKey) (appJWT, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return appJWT{}, fmt.Errorf("%d segments, want 3", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return appJWT{}, fmt.Errorf("decode the signature: %w", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return appJWT{}, fmt.Errorf("does not verify against the App key: %w", err)
	}
	claimsJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return appJWT{}, fmt.Errorf("decode the claims: %w", err)
	}
	var claims appJWT
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		return appJWT{}, fmt.Errorf("parse the claims: %w", err)
	}
	return claims, nil
}
