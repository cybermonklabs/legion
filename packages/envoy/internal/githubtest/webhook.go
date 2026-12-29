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

var appKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

func Key(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := appKey()
	if err != nil {
		t.Fatalf("generate App key: %v", err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func WarmKey() { _, _ = appKey() }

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

type Attempt struct {
	GUID    string
	Event   string
	Payload []byte
}

type Webhook struct {
	t         testing.TB
	server    *httptest.Server
	publicKey *rsa.PublicKey
	clientID  string

	mu        sync.Mutex
	log       []Delivery
	positions map[int64]int
	payloads  map[int64]Attempt
	nextID    int64
	redeliver func(Attempt) int
	refusals  map[int64]int
	answers   map[int64]int
	limits    map[string]limit
	requests  []int64
	listings  int
	cursors   []string
	failAfter int
	failWith  int
	budget    int
	spent     int
	now       func() time.Time
	served    []time.Time
	redirects int
	dropAt    int
	arrived   func()
}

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
	w.server = httptest.NewUnstartedServer(w.serve(mux))
	w.server.Start()
	t.Cleanup(w.server.Close)
	return w
}

func (w *Webhook) URL() string { return w.server.URL }

// serve records the time of each request the server receives, by its clock (SetClock), after
// the function OnArrival names runs; it closes the connection of the one DropNth names without an
// answer, and answers the next ones RedirectNext names with a redirect, before mux sees them.
func (w *Webhook) serve(mux http.Handler) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		arrived := w.arrived
		w.mu.Unlock()
		if arrived != nil {
			arrived()
		}
		w.mu.Lock()
		w.served = append(w.served, w.now())
		drop := len(w.served) == w.dropAt
		redirect := !drop && w.redirects > 0
		if redirect {
			w.redirects--
		}
		w.mu.Unlock()
		if drop {
			conn, _, err := http.NewResponseController(rw).Hijack()
			if err != nil {
				w.t.Errorf("take the connection of the request to drop: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		if redirect {
			http.Redirect(rw, r, r.URL.RequestURI(), http.StatusTemporaryRedirect)
			return
		}
		mux.ServeHTTP(rw, r)
	}
}

// RedirectNext answers the next n requests with a 307 Temporary Redirect to the URL each asked for,
// on this server, so a client that follows it sends the request again.
func (w *Webhook) RedirectNext(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.redirects = n
}

// DropNth closes the connection of the n-th request from now, 1 the next one, once the server has
// read it, and answers nothing, as a server that closes a kept-alive connection as a request comes
// in does: a client may send the request again on a new connection. Served counts the dropped
// request.
func (w *Webhook) DropNth(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dropAt = len(w.served) + n
}

// OnArrival runs arrived as each request reaches the server, before the server reads its clock
// for Served, as for a test that moves its clock by the time a request takes to arrive; nil runs
// nothing.
func (w *Webhook) OnArrival(arrived func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.arrived = arrived
}

// Served is the time, by the server's clock, of every request it received, a redirected one too.
func (w *Webhook) Served() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.served)
}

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

func (w *Webhook) insertLocked(position int, delivery Delivery, attempt Attempt) Delivery {
	w.log = slices.Insert(w.log, position, delivery)
	for i := position; i < len(w.log); i++ {
		w.positions[w.log[i].ID] = i
	}
	w.payloads[delivery.ID] = attempt
	return delivery
}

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

func (w *Webhook) StartIDsAt(next int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nextID = next
}

func (w *Webhook) FailListingAfter(served, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failAfter, w.failWith = w.listings+served+1, status
}

func (w *Webhook) ListingCursors() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.cursors)
}

func statusText(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "OK"
	case code == 0:
		return "timed out"
	}
	return fmt.Sprintf("Invalid HTTP Response: %d", code)
}

func (w *Webhook) Refuse(id int64, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if status == 0 {
		delete(w.refusals, id)
		return
	}
	w.refusals[id] = status
}

func (w *Webhook) AnswerAfterRedelivering(id int64, status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answers[id] = status
}

type limit struct {
	status int
	header http.Header
}

func (w *Webhook) Limit(method string, status int, header http.Header) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if status == 0 {
		delete(w.limits, method)
		return
	}
	w.limits[method] = limit{status: status, header: header}
}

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
			continue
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

func (w *Webhook) SetClock(now func() time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = now
}

func (w *Webhook) SetRedeliver(redeliver func(Attempt) int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.redeliver = redeliver
}

func (w *Webhook) Requests() []int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests)
}

func (w *Webhook) Log() []Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.log)
}

func (w *Webhook) SetRateBudget(limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.budget, w.spent = limit, 0
}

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

func (w *Webhook) Listings() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.listings
}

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

var describableSchemes = []string{"Bearer", "Basic", "Digest", "DPoP", "Negotiate", "token"}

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

func JWTIssuer(token string, key *rsa.PublicKey) (iss string, ok bool) {
	claims, err := appJWTClaims(token, key)
	return claims.Iss, err == nil
}

type appJWT struct {
	Iss string `json:"iss"`
	Exp int64  `json:"exp"`
}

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
