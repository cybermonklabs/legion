package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/oidc"
)

type testSessionStore struct {
	mu                     sync.Mutex
	generations            map[string]int64
	currentGenerationCalls int
	ensureSessionCalls     int
}

func (s *testSessionStore) CurrentSessionGeneration(_ context.Context, login string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentGenerationCalls++
	generation, found := s.generations[login]
	return generation, found, nil
}

func (s *testSessionStore) EnsureSession(_ context.Context, login string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSessionCalls++
	generation, found := s.generations[login]
	if !found {
		s.generations[login] = 0
	}
	return generation, nil
}

func (s *testSessionStore) RevokeSessions(_ context.Context, login string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generations[login]++
	return nil
}

func (s *testSessionStore) generation(login string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generations[login]
}

type testPeopleStore struct {
	mu       sync.Mutex
	people   map[string]testPerson
	sessions *testSessionStore
	now      func() time.Time
}

type testPerson struct {
	RefreshToken string
	Subject      string
	ConfirmedAt  time.Time
	SignedInAt   time.Time
}

func newTestPeopleStore(sessions *testSessionStore) *testPeopleStore {
	return &testPeopleStore{people: map[string]testPerson{}, sessions: sessions}
}

func (s *testPeopleStore) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

func (s *testPeopleStore) Record(_ context.Context, email string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, found := s.people[email]; !found {
		s.people[email] = testPerson{}
	}
	return nil
}

func (s *testPeopleStore) SignIn(_ context.Context, email, refreshToken, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	person := s.people[email]
	person.RefreshToken, person.ConfirmedAt = refreshToken, s.clock()
	person.SignedInAt = person.ConfirmedAt
	s.people[email] = person
	return nil
}

func (s *testPeopleStore) SignInSubject(ctx context.Context, email, subject, refreshToken, _, _ string, _ auth.SignInOutlivingAsk) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person, existed := s.people[email]
	if existed && person.Subject != subject {
		if err := s.sessions.RevokeSessions(ctx, email); err != nil {
			return false, err
		}
	}
	person.Subject = subject
	person.RefreshToken, person.ConfirmedAt = refreshToken, s.clock()
	person.SignedInAt = person.ConfirmedAt
	s.people[email] = person
	return false, nil
}

func (s *testPeopleStore) Membership(_ context.Context, email string) (auth.PersonMembership, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person, found := s.people[email]
	membership := auth.PersonMembership{RefreshToken: person.RefreshToken, TokenRead: person.RefreshToken, Subject: person.Subject, SignedInAt: person.SignedInAt}
	if !person.ConfirmedAt.IsZero() {
		membership.Confirmed, membership.ConfirmedAge = true, s.clock().Sub(person.ConfirmedAt)
	}
	return membership, found, nil
}

func (s *testPeopleStore) ConfirmJudged(_ context.Context, email string, judged auth.PersonMembership, refreshToken, _ string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person := s.people[email]
	if person.RefreshToken == "" || person.RefreshToken != judged.RefreshToken || person.Subject != judged.Subject {
		return false, nil
	}
	person.RefreshToken, person.ConfirmedAt = refreshToken, s.clock()
	s.people[email] = person
	return true, nil
}

func (s *testPeopleStore) KeepAfterSignOut(_ context.Context, email string, signedInAt time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person, found := s.people[email]
	return found && person.SignedInAt.Equal(signedInAt), nil
}

func (s *testPeopleStore) ForgetAfterSignOut(_ context.Context, email string, signedInAt time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person, found := s.people[email]
	if !found || !person.SignedInAt.Equal(signedInAt) {
		return false, nil
	}
	s.people[email] = testPerson{Subject: person.Subject, SignedInAt: person.SignedInAt}
	return true, nil
}

func (s *testPeopleStore) End(_ context.Context, email string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if person, found := s.people[email]; found {
		s.people[email] = testPerson{Subject: person.Subject}
	}
	return nil
}

func (s *testPeopleStore) get(email string) (testPerson, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person, found := s.people[email]
	return person, found
}

var testSigningKey = auth.SingleSigningKey("signing-key")

func cookieRequest(t *testing.T, email string, generation int64) *http.Request {
	t.Helper()
	cookie := strings.SplitN(auth.IssueSessionCookie(email, generation, testSigningKey, true), ";", 2)[0]
	name, value, ok := strings.Cut(cookie, "=")
	if !ok {
		t.Fatalf("invalid session cookie %q", cookie)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: name, Value: value})
	return request
}

func TestHeaderIdentityNamesThePersonLowercasedAndRecordsThem(t *testing.T) {
	people := newTestPeopleStore(nil)
	identity := HeaderIdentity{People: people}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Dispatch-User", " Sami@Example.com ")
	email, err := identity.Login(req)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if email != "sami@example.com" {
		t.Errorf("login: got %q, want sami@example.com", email)
	}
	if _, found := people.get("sami@example.com"); !found {
		t.Errorf("the person the header named was not recorded: %#v", people.people)
	}
}

func TestHeaderIdentityRejectsAMissingHeader(t *testing.T) {
	people := newTestPeopleStore(nil)
	identity := HeaderIdentity{People: people}
	for _, value := range []string{"", "   "} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Dispatch-User", value)
		if _, err := identity.Login(req); !errors.Is(err, ErrNoIdentity) {
			t.Errorf("header %q error: got %v, want ErrNoIdentity", value, err)
		}
	}
	if len(people.people) != 0 {
		t.Errorf("an unnamed request recorded people: %#v", people.people)
	}
}

func TestCookieIdentityNamesThePersonOfAValidCookie(t *testing.T) {
	sessions := &testSessionStore{generations: map[string]int64{"a.b+c@d.example": 0}}
	identity := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	if _, err := identity.Login(httptest.NewRequest(http.MethodGet, "/", nil)); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("missing cookie error: got %v, want ErrNoIdentity", err)
	}

	request := cookieRequest(t, "a.b+c@d.example", 0)
	email, err := identity.Login(request)
	if err != nil {
		t.Fatalf("valid cookie: %v", err)
	}
	if email != "a.b+c@d.example" {
		t.Errorf("login: got %q, want a.b+c@d.example", email)
	}

	if _, err := (CookieIdentity{SigningKey: testSigningKey}).Login(request); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("cookie identity without session store error: got %v, want ErrNoIdentity", err)
	}
	if err := sessions.RevokeSessions(context.Background(), "a.b+c@d.example"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := identity.Login(request); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("cookie of a revoked generation error: got %v, want ErrNoIdentity", err)
	}
}

func TestCookieIdentityReadsGenerationWithoutWriting(t *testing.T) {
	sessions := &testSessionStore{generations: map[string]int64{"sami@example.com": 0}}
	email, err := (CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}).Login(cookieRequest(t, "sami@example.com", 0))
	if err != nil || email != "sami@example.com" {
		t.Fatalf("cookie login = %q, %v; want sami@example.com, nil", email, err)
	}
	if sessions.ensureSessionCalls != 0 {
		t.Fatalf("cookie identity created the session row %d time(s)", sessions.ensureSessionCalls)
	}
	if sessions.currentGenerationCalls != 1 {
		t.Fatalf("cookie identity generation reads = %d, want 1", sessions.currentGenerationCalls)
	}
}

func TestCookieIdentityRejectsCookieWithoutSessionRow(t *testing.T) {
	sessions := &testSessionStore{generations: map[string]int64{}}
	if _, err := (CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}).Login(cookieRequest(t, "sami@example.com", 0)); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("cookie without session row error = %v, want ErrNoIdentity", err)
	}
}

func TestWriteErrorMapsNoIdentityToUnauthorized(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
	w := httptest.NewRecorder()
	WriteError(w, req, refusalform.V1, ErrNoIdentity)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"NO_IDENTITY"`) {
		t.Errorf("no identity: status %d body %s, want 401 NO_IDENTITY", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	WriteError(w, req, refusalform.V1, fmt.Errorf("%w: %w", ErrSignInUnavailable, fmt.Errorf("oidc: refresh: %w: oauth2: 503", oidc.ErrIssuerUnavailable)))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"code":"SIGNIN_UNAVAILABLE"`) || !strings.Contains(w.Body.String(), "try again in a minute") {
		t.Errorf("sign-in issuer unreachable: status %d body %s, want 503 SIGNIN_UNAVAILABLE", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	WriteError(w, req, refusalform.V1, fmt.Errorf("verify: %w", oidc.ErrIssuerUnavailable))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "SIGNIN_UNAVAILABLE") {
		t.Errorf("another issuer unreachable: status %d body %s, want 500 and not SIGNIN_UNAVAILABLE", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	WriteError(w, req, refusalform.V1, errors.New("database down"))
	if w.Code != http.StatusInternalServerError {
		t.Errorf("other error: status %d, want 500", w.Code)
	}
	w = httptest.NewRecorder()
	WriteError(w, httptest.NewRequest(http.MethodPost, "/api/v2/rum/forward", nil), refusalform.V2Problem, ErrNoIdentity)
	if contentType := w.Header().Get("Content-Type"); w.Code != http.StatusUnauthorized || contentType != refusalform.ProblemContentType ||
		!strings.Contains(w.Body.String(), `"code":"NO_IDENTITY"`) || !strings.Contains(w.Body.String(), `"title":"Unauthorized"`) {
		t.Errorf("no identity on /api/v2: status %d, %s, body %s, want a 401 NO_IDENTITY problem", w.Code, contentType, w.Body.String())
	}
}

func TestIdentityErrorsKeepTheirWireForm(t *testing.T) {
	for _, row := range []struct {
		name   string
		err    error
		fields *ErrorFields
		status int
		want   string
	}{
		{"no identity", ErrNoIdentity, nil, http.StatusUnauthorized, "{\"code\":\"NO_IDENTITY\",\"error\":\"unauthorized\"}\n"},
		{"issuer unavailable", ErrSignInUnavailable, nil, http.StatusServiceUnavailable, "{\"code\":\"SIGNIN_UNAVAILABLE\",\"error\":\"the sign-in issuer cannot be reached; try again in a minute\"}\n"},
		{"other error", errors.New("private detail"), nil, http.StatusInternalServerError, "{\"code\":\"IDENTITY_ERROR\",\"error\":\"identity resolution failed\"}\n"},
		{"former host", ErrNoIdentity, &ErrorFields{Former: true, Origins: []string{"https://dispatch.example"}}, http.StatusUnauthorized, "{\"code\":\"NO_IDENTITY\",\"error\":\"unauthorized\",\"former\":true,\"origins\":[\"https://dispatch.example\"]}\n"},
		{"null origins", ErrNoIdentity, &ErrorFields{Former: true, Origins: nil}, http.StatusUnauthorized, "{\"code\":\"NO_IDENTITY\",\"error\":\"unauthorized\",\"former\":true,\"origins\":null}\n"},
		{"empty origins", ErrNoIdentity, &ErrorFields{Former: false, Origins: []string{}}, http.StatusUnauthorized, "{\"code\":\"NO_IDENTITY\",\"error\":\"unauthorized\",\"former\":false,\"origins\":[]}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			WriteErrorWithFields(response, httptest.NewRequest(http.MethodGet, "/auth/me", nil), refusalform.V1, row.err, row.fields)
			if response.Code != row.status || response.Body.String() != row.want {
				t.Fatalf("identity refusal = %d %q, want %d %q", response.Code, response.Body.String(), row.status, row.want)
			}
			if got := response.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("identity refusal Content-Type = %q", got)
			}
		})
	}
}

func (s *testPeopleStore) EndJudged(ctx context.Context, email string, judged auth.PersonMembership, mode auth.EndMode) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	person := s.people[email]
	if person.RefreshToken == "" || person.RefreshToken != judged.RefreshToken || person.Subject != judged.Subject {
		return false, nil
	}
	if err := s.sessions.RevokeSessions(ctx, email); err != nil {
		return false, err
	}
	if mode == auth.EndKeep {
		person.ConfirmedAt = s.clock()
		s.people[email] = person
		return true, nil
	}
	s.people[email] = testPerson{Subject: person.Subject, SignedInAt: person.SignedInAt}
	return true, nil
}
