// Package tlstimeout records, in the process that met it and at that moment, what stood around a
// Go client's `net/http: TLS handshake timeout`: the phases of a fresh Go handshake to the same
// host beside one curl handshake, the process's CPU, and the cgroup's CPU quota, usage and process
// count (Recorder). In busy issue pods every gh call failed its handshake for hours while curl and
// git finished theirs in under a second (dispatch://INFRA-3562), and nothing in the pod said why;
// a record is that measurement, made where the failure was.
//
// Three clients record: `legion gh` around the real gh, which reads gh's own line (HostInLine);
// agent-secrets; and `legion`'s own HTTP clients, which wrap their transport (Transport). `legion
// gh` and `legion leak-check pre-push` also record for the Legion leak guard's own gh read: on
// gh's line, and where the guard's own bound stops that read before GitHub sent any answer, and
// the line names which of the two events it records (Event). The record changes nothing of the
// call that failed: not its error, its response or its status, and not what the leak guard allows.
//
// Each caller names how the record's curl starts (Recorder.Start), and this package names no
// start of its own: the pod's launcher, its container's PID 1, reaps every exited child it does
// not hold, so its curl starts through the launcher's guard. A Recorder with no Start runs no
// curl, and its line writes `-` for each curl figure.
//
// A record is made on a unix system alone: on any other, windows among them (agent-secrets builds
// for it), Record writes nothing and returns, since the stamp its rate limit keeps needs flock and
// a file's owner, and the process's CPU getrusage, which such a system lacks.
//
// It is public so that the Legion daemon (packages/daemon, module github.com/sjawhar/legion/daemon),
// which Go's internal rule bars from this module's internal packages, records as agent-secrets
// does, as githubrate and httpoutage are.
package tlstimeout

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// timeoutWords is net/http's own text for a handshake its transport's TLSHandshakeTimeout ended
// (its unexported tlsHandshakeTimeoutError), which no other error of the standard library says.
const timeoutWords = "net/http: TLS handshake timeout"

// canceledWords is net/http's own text for a request it canceled, and the start of its text for
// one canceled while it waited for a connection: its errRequestCanceled and
// errRequestCanceledConn, which it exports no value for.
const canceledWords = "net/http: request canceled"

// IsTimeout reports whether err is a TLS handshake timeout: err, or an error it wraps (through
// Unwrap() error and Unwrap() []error), whose whole text is net/http's own words, or an err whose
// text ends with `: ` and those words, as an error made from another program's line does. nil, an
// HTTP status, a name that does not resolve, a refused dial and a context's end are not, and
// neither is the client's own Timeout, which net/http words as a context's end.
func IsTimeout(err error) bool {
	if err == nil {
		return false
	}
	return strings.HasSuffix(err.Error(), ": "+timeoutWords) || holdsWords(err)
}

// holdsWords reports whether err or an error down its chain reads exactly timeoutWords.
func holdsWords(err error) bool {
	for err != nil {
		if err.Error() == timeoutWords {
			return true
		}
		switch wrapped := err.(type) {
		case interface{ Unwrap() []error }:
			for _, each := range wrapped.Unwrap() {
				if holdsWords(each) {
					return true
				}
			}
			return false
		case interface{ Unwrap() error }:
			err = wrapped.Unwrap()
		default:
			return false
		}
	}
	return false
}

// HostInLine is the host, with its port where the URL names one, of the last line of text that
// reads `<Method> "<https URL>": net/http: TLS handshake timeout`: what Go's *url.Error prints for
// a request whose handshake its transport's TLSHandshakeTimeout ended, and so what gh prints on its
// standard error for one, `Get "https://api.github.com/repos/<owner>/<name>": net/http: TLS
// handshake timeout` (leakguard's ghTransportFailure reads the same line). The method is one word,
// a capital and lower-case letters, as *url.Error writes it; the URL is Go-quoted, as *url.Error
// quotes it, and must be https with a host that is a plain host (plainHost). Nothing of the URL's
// user, path, query or fragment is answered, and any other line is none: another cause, the words
// with more after them, and the proxyconnect form of a handshake to a proxy among them.
func HostInLine(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if host, ok := lineHost(strings.TrimRight(lines[i], "\r")); ok {
			return host, true
		}
	}
	return "", false
}

// lineHost is HostInLine for one line.
func lineHost(line string) (string, bool) {
	rest, ok := strings.CutSuffix(line, ": "+timeoutWords)
	if !ok {
		return "", false
	}
	method, quoted, ok := strings.Cut(rest, " ")
	if !ok || !methodWord(method) {
		return "", false
	}
	if prefix, err := strconv.QuotedPrefix(quoted); err != nil || prefix != quoted {
		return "", false
	}
	address, err := strconv.Unquote(quoted)
	if err != nil {
		return "", false
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Scheme != "https" || !plainHost(parsed.Host) {
		return "", false
	}
	return parsed.Host, true
}

// methodWord reports whether word is a method as *url.Error writes one: a capital and then lower
// case (`Get`, `Post`).
func methodWord(word string) bool {
	if word == "" || word[0] < 'A' || word[0] > 'Z' {
		return false
	}
	for _, r := range word[1:] {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// plainHost reports whether host is a host and port a record may print as it stands and probe:
// not empty, at most 261 bytes (a name of 255 and a port), and letters, digits and `.-_:[]%` alone,
// which a DNS name, an IPv4 address, a bracketed IPv6 address with its zone and a port are made
// of. A host holding anything else, a space, a quote, a `/`, `@`, `?` or `#`, is none, so no host
// can add a field to a line or another part to the URL the probes ask.
func plainHost(host string) bool {
	if host == "" || len(host) > 261 {
		return false
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune(".-_:[]%", r):
		default:
			return false
		}
	}
	return true
}

// Transport is base with a record of each TLS handshake timeout it meets: RoundTrip calls base and,
// where its error IsTimeout, records for the request URL's host (Recorder.Record), then hands back
// base's own response and error, recorded or not, unchanged but at the deadline of http.Client's
// own Timeout: there it hands back the error that client meets over base itself, and it returns
// once the client has marked that Timeout (clientTimeout). A nil base is http.DefaultTransport,
// read at each call as http.Client reads it; a nil r records nothing. CloseIdleConnections reaches
// base where base has it, so a client's CloseIdleConnections still closes base's.
//
// http.DefaultTransport itself is never replaced: code that asserts it is an *http.Transport
// (packages/daemon/internal/workspace/cache_packs.go, cmd/cipherd) would then fail. A client
// wraps its own.
func Transport(base http.RoundTripper, r *Recorder) http.RoundTripper {
	return &transport{base: base, recorder: r}
}

type transport struct {
	base     http.RoundTripper
	recorder *Recorder
}

func (t *transport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.roundTripper().RoundTrip(request)
	if t.recorder != nil && IsTimeout(err) {
		t.recorder.Record(request.URL.Host)
	}
	return response, clientTimeout(request, err)
}

// cancelGrace is how long clientTimeout waits, once a request's deadline has passed, for
// http.Client's own timer to close the request's Cancel at that deadline.
const cancelGrace = 50 * time.Millisecond

// clientTimeout is the error RoundTrip hands back for base's err on request: where base ended
// request at http.Client's own Timeout, the error that client meets over base itself, and err
// otherwise. For a RoundTripper that is not its own *http.Transport, the client's setRequestCancel
// sets the deadline of request's context and also request's Cancel, a channel its own timer closes
// at the same deadline once it has marked the call timed out, and base answers whichever it meets
// first; the client adds ` (Client.Timeout exceeded while awaiting headers)` only to a call it has
// marked. Over base itself the client sets the deadline alone, and the call fails with `context
// deadline exceeded (Client.Timeout exceeded while awaiting headers)`, the one text of a client's
// Timeout that redact's contextEnd takes as a context's end. So where err is base's `net/http:
// request canceled` (canceledWords) or a context.DeadlineExceeded, request's Cancel is not nil and
// its context's deadline has passed, clientTimeout waits up to cancelGrace for Cancel to close, and
// once it is closed hands back a request canceled as context.DeadlineExceeded. Any other err, and
// an err whose Cancel is still open after cancelGrace, is err.
func clientTimeout(request *http.Request, err error) error {
	canceled := err != nil && strings.HasPrefix(err.Error(), canceledWords)
	if (!canceled && !errors.Is(err, context.DeadlineExceeded)) || request.Cancel == nil {
		return err
	}
	if deadline, ok := request.Context().Deadline(); !ok || time.Now().Before(deadline) {
		return err
	}
	grace := time.NewTimer(cancelGrace)
	defer grace.Stop()
	select {
	case <-request.Cancel:
	case <-grace.C:
		return err
	}
	if canceled {
		return context.DeadlineExceeded
	}
	return err
}

func (t *transport) CloseIdleConnections() {
	if closer, ok := t.roundTripper().(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t *transport) roundTripper() http.RoundTripper {
	if t.base == nil {
		return http.DefaultTransport
	}
	return t.base
}
