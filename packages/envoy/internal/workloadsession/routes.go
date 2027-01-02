package workloadsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// MaxReleaseSessions is the most sessions one release names, as the broker's release of pod
	// sessions takes.
	MaxReleaseSessions = 4096
	// MaxWorkloadUIDBytes bounds a workload's UID.
	MaxWorkloadUIDBytes = 256

	maxRegistrationBytes = 64 << 10
	maxReleaseBytes      = 2 << 20
)

// thumbprintShape is an RFC 7638 SHA-256 thumbprint as an owner sends it: 32 bytes, base64url with
// no padding.
var thumbprintShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// Routes are a service's registration routes: the owner of an account registers where each of the
// account's sessions runs (Register), and releases sessions (Release).
type Routes struct {
	Config Config
	Store  *Store
	// Caller verifies the request's credential and answers the caller's identity, in the form the
	// accounts setting names owners in. It writes the refusal itself and answers false where the
	// credential does not verify.
	Caller func(w http.ResponseWriter, r *http.Request) (string, bool)
	// TiedElsewhere, where set, reports whether the service's own record of its sessions ties the
	// session to a principal other than the account's: another person, another project, a service,
	// or one it cannot name. A registration takes only a name of the account's own person or
	// project, so the owner of one account cannot take the name of a session another principal
	// uses.
	TiedElsewhere func(ctx context.Context, session string, account Account) (bool, error)
	Logger        *slog.Logger
}

// registration is the body of a registration: the members of the broker's pod-session
// registration where they mean the same.
type registration struct {
	Session     string `json:"session"`
	Principal   string `json:"principal"`
	Runtime     string `json:"runtime"`
	Issuer      string `json:"issuer"`
	Account     string `json:"account"`
	WorkloadUID string `json:"workload_uid"`
	Thumbprint  string `json:"thumbprint"`
	Generation  *int64 `json:"generation"`
}

// Registered is the answer of a registration: the row as stored, and whether the write changed it.
type Registered struct {
	Assignment
	Applied bool `json:"applied"`
}

// Released is the answer of a release.
type Released struct {
	Sessions []string `json:"sessions"`
	Released int      `json:"released"`
}

// Refusal is a registration route's refusal.
type Refusal struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Error  string `json:"error"`
}

func refuse(status int, code, format string, args ...any) *Refusal {
	return &Refusal{Status: status, Code: code, Error: fmt.Sprintf(format, args...)}
}

// Register takes a registration from the owner of its account, in the checks' order: the caller,
// the body, each member's form, the issuer, the account, the owner, the principal, whether the
// service's record ties the session to another principal (TiedElsewhere), and the store's order of
// writes (Store.Register).
func (rt *Routes) Register(w http.ResponseWriter, r *http.Request) {
	owner, ok := rt.Caller(w, r)
	if !ok {
		return
	}
	var body registration
	if refusal := decode(w, r, maxRegistrationBytes, &body); refusal != nil {
		rt.write(w, refusal.Status, refusal)
		return
	}
	next, account, refusal := rt.check(owner, body)
	if refusal != nil {
		rt.write(w, refusal.Status, refusal)
		return
	}
	if rt.TiedElsewhere != nil {
		tied, err := rt.TiedElsewhere(r.Context(), next.Session, account)
		if err != nil {
			rt.unavailable(w, r, err)
			return
		}
		if tied {
			rt.write(w, http.StatusConflict, refuse(http.StatusConflict, "SESSION_OF_ANOTHER_OWNER",
				"the session %q is a session of another person, project or service: an account of %s registers only a session of its own", next.Session, account.Principal))
			return
		}
	}
	stored, applied, err := rt.Store.Register(r.Context(), owner, next)
	switch {
	case errors.Is(err, ErrHeldByAnotherAccount):
		rt.write(w, http.StatusConflict, refuse(http.StatusConflict, "SESSION_HELD_BY_ANOTHER_ACCOUNT",
			"the session %q is registered under another account", next.Session))
		return
	case errors.Is(err, ErrGenerationReused):
		rt.write(w, http.StatusConflict, refuse(http.StatusConflict, "GENERATION_REUSED",
			"the session %q is stored at generation %d with other members; send a higher generation", next.Session, next.Generation))
		return
	case err != nil:
		rt.unavailable(w, r, err)
		return
	}
	if applied {
		rt.logger().InfoContext(r.Context(), "workloadsession: registered a session's assignment",
			"session", stored.Session, "record", stored.Record(), "runtime", stored.Runtime, "principal", stored.Principal,
			"workload_uid", stored.WorkloadUID, "generation", stored.Generation, "owner", owner, "in_force_at", stored.InForceAt)
	}
	rt.write(w, http.StatusOK, Registered{Assignment: stored, Applied: applied})
}

func (rt *Routes) check(owner string, body registration) (Assignment, Account, *Refusal) {
	switch {
	case !exchange.ValidStoredSession(body.Session):
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "SESSION_INVALID", "the session %q is no session name: %s", body.Session, exchange.SessionRule)
	case exchange.DaemonNamed(body.Session):
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "SESSION_RESERVED", "the session %q is a name %s", body.Session, exchange.DaemonSessionRule)
	case exchange.PersonPodNamed(body.Session):
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "SESSION_RESERVED", "the session %q is a name %s", body.Session, exchange.PersonPodSessionRule)
	case body.Runtime != RuntimeActor && body.Runtime != RuntimePod:
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "RUNTIME_INVALID", "the runtime is %q or %q, not %q", RuntimeActor, RuntimePod, body.Runtime)
	case !workloadUID(body.WorkloadUID):
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "WORKLOAD_UID_INVALID",
			"the workload_uid is 1 to %d printable bytes with no white space", MaxWorkloadUIDBytes)
	case body.Thumbprint != "" && !thumbprintShape.MatchString(body.Thumbprint):
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "THUMBPRINT_INVALID",
			"the thumbprint is an RFC 7638 SHA-256 thumbprint: 43 base64url characters with no padding")
	case body.Thumbprint == "" && body.Runtime == RuntimeActor:
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "THUMBPRINT_REQUIRED",
			"an actor's assignment names the thumbprint of the key its session's proofs are signed with")
	case body.Generation == nil || *body.Generation < 0:
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "GENERATION_INVALID", "the generation is a count of 0 or more")
	}
	if _, listed := rt.Config.Issuer(body.Issuer); !listed {
		return Assignment{}, Account{}, refuse(http.StatusForbidden, "ISSUER_NOT_LISTED", "the issuer %q is no listed issuer's URL", body.Issuer)
	}
	account, listed := rt.Config.Account(body.Issuer, body.Account)
	switch {
	case !listed:
		return Assignment{}, Account{}, refuse(http.StatusForbidden, "ACCOUNT_NOT_LISTED", "no accounts entry names the account %q of that issuer", body.Account)
	case account.Owner != owner:
		return Assignment{}, Account{}, refuse(http.StatusForbidden, "OWNER_NOT_LISTED", "the caller %q is not the owner the accounts entry names for the account %q", owner, body.Account)
	case body.Principal != account.Principal:
		return Assignment{}, Account{}, refuse(http.StatusForbidden, "PRINCIPAL_NOT_LISTED", "the principal %q is not the account's principal", body.Principal)
	case body.Runtime == RuntimePod && account.Person() == "":
		return Assignment{}, Account{}, refuse(http.StatusBadRequest, "RUNTIME_INVALID", "a project's account has no pod: only a person's pod has a Sandbox the secrets broker attests")
	}
	return Assignment{
		Session: body.Session, Principal: body.Principal, Runtime: body.Runtime, Issuer: body.Issuer, Account: body.Account,
		WorkloadUID: body.WorkloadUID, Thumbprint: body.Thumbprint, Generation: *body.Generation,
	}, account, nil
}

func workloadUID(uid string) bool {
	if uid == "" || len(uid) > MaxWorkloadUIDBytes || !utf8.ValidString(uid) {
		return false
	}
	return !strings.ContainsFunc(uid, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
}

// Release releases each named session whose account the caller owns (Store.Release).
func (rt *Routes) Release(w http.ResponseWriter, r *http.Request) {
	owner, ok := rt.Caller(w, r)
	if !ok {
		return
	}
	var body struct {
		Sessions []string `json:"sessions"`
	}
	if refusal := decode(w, r, maxReleaseBytes, &body); refusal != nil {
		rt.write(w, refusal.Status, refusal)
		return
	}
	if len(body.Sessions) == 0 || len(body.Sessions) > MaxReleaseSessions {
		rt.write(w, http.StatusBadRequest, refuse(http.StatusBadRequest, "SESSIONS_INVALID",
			"a release names 1 to %d sessions, not %d", MaxReleaseSessions, len(body.Sessions)))
		return
	}
	owns := func(a Assignment) bool {
		account, listed := rt.Config.Account(a.Issuer, a.Account)
		return listed && account.Owner == owner
	}
	released, err := rt.Store.Release(r.Context(), owner, owns, body.Sessions)
	if err != nil {
		rt.unavailable(w, r, err)
		return
	}
	if released > 0 {
		rt.logger().InfoContext(r.Context(), "workloadsession: released sessions", "released", released, "asked", len(body.Sessions), "owner", owner)
	}
	rt.write(w, http.StatusOK, Released{Sessions: body.Sessions, Released: released})
}

func (rt *Routes) unavailable(w http.ResponseWriter, r *http.Request, err error) {
	rt.logger().WarnContext(r.Context(), "workloadsession: the store of the sessions' assignments failed", "error", err)
	w.Header().Set("Retry-After", "1")
	rt.write(w, http.StatusServiceUnavailable, refuse(http.StatusServiceUnavailable, listenerwire.CodeAssignmentsUnavailable,
		"the store of the sessions' assignments could not be read or written; try again"))
}

func (rt *Routes) logger() *slog.Logger {
	if rt.Logger == nil {
		return slog.Default()
	}
	return rt.Logger
}

func (rt *Routes) write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// decode reads the body into v: one JSON object of v's members alone, within limit bytes.
func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) *Refusal {
	if r.Method != http.MethodPost {
		return refuse(http.StatusMethodNotAllowed, "INVALID_REQUEST", "the route takes POST")
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return refuse(http.StatusBadRequest, "INVALID_REQUEST", "the body is not the route's JSON object: %v", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return refuse(http.StatusBadRequest, "INVALID_REQUEST", "the body holds more than one JSON value")
	}
	return nil
}
