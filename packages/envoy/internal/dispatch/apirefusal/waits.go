package apirefusal

import (
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

// ErrDatabaseSlow is the error of a read that passed a limit of the server's own while it waited for
// the database. It answers apicode.DatabaseBusy, and counts as no refused wait.
var ErrDatabaseSlow = errors.New("the database did not answer in time")

// WaitRefusal is the answer to a request that got no database connection in time.
type WaitRefusal struct {
	Code    apicode.Code
	Message string
	wait    accesslog.RefusedWait
}

const (
	overloadedMessage   = "the server is overloaded and nothing of this request ran; send it again in a few seconds"
	databaseBusyMessage = "the server is overloaded and this request got no database connection in time; send it again in a few seconds"
	databaseSlowMessage = "the database is slow and did not answer this request in time; send it again in a few seconds"
)

// WaitRefusalOf is the answer to r where err holds a refused wait for a database connection
// (connwait.RefusedError) or ErrDatabaseSlow. It is apicode.Overloaded where the request has had no
// connection of its own and has called nothing outside, and else apicode.DatabaseBusy. It reads that as the answer
// is written, since another read of the request can have got a connection after the refused one.
func WaitRefusalOf(r *http.Request, err error) (WaitRefusal, bool) {
	refused, ok := connwait.Refused(err)
	if !ok {
		return WaitRefusal{Code: apicode.DatabaseBusy, Message: databaseSlowMessage}, errors.Is(err, ErrDatabaseSlow)
	}
	refusal := WaitRefusal{Code: apicode.Overloaded, Message: overloadedMessage, wait: accesslog.FirstWait}
	begun := refused.Later
	if r != nil {
		timing := accesslog.TimingOf(r.Context())
		begun = begun || timing.Started() || timing.CalledOutside()
	}
	if begun {
		refusal.Code, refusal.Message = apicode.DatabaseBusy, databaseBusyMessage
	}
	if refused.Later {
		refusal.wait = accesslog.LaterWait
	}
	return refusal, true
}

// IsWaitRefusal reports whether code, as an answer states it, refuses a request that waited too long
// for the database. Such an answer goes out before anything else that needs a connection.
func IsWaitRefusal(code string) bool {
	return code == apicode.Overloaded.Name() || code == apicode.DatabaseBusy.Name()
}

// Busy is a refusal of the wait as DatabaseBusy, for an answer that never says that nothing ran.
func (refusal WaitRefusal) Busy() WaitRefusal {
	refusal.Code, refusal.Message = apicode.DatabaseBusy, databaseBusyMessage
	return refusal
}

// Announce sets the answer's Retry-After and counts the refusal on r's line, before the caller writes
// the refusal's code in form.
func (refusal WaitRefusal) Announce(w http.ResponseWriter, r *http.Request, form Form) {
	RetrySoon(w)
	if r != nil && refusal.wait != "" {
		name, _, _, _ := RenderCode(form, refusal.Code, 0)
		accesslog.NoteOverloadRefusal(r.Context(), name, refusal.wait)
	}
}

// RetrySoon sets a Retry-After of 1 to 3 s, drawn anew for each answer so that the refused do not
// come back at once.
func RetrySoon(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(1+rand.IntN(3)))
}

// WriteWaitRefusal answers r in form where err holds a refused wait for a database connection, and
// reports whether it did.
func WriteWaitRefusal(w http.ResponseWriter, r *http.Request, form Form, err error) bool {
	refusal, refused := WaitRefusalOf(r, err)
	if refused {
		refusal.Announce(w, r, form)
		Write(w, r, form, refusal.Code, refusal.Message)
	}
	return refused
}
