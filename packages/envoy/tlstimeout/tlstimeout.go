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

const timeoutWords = "net/http: TLS handshake timeout"

const canceledWords = "net/http: request canceled"

// ErrHandshakeTimeout is net/http's TLS handshake timeout and nothing more. An error that withholds
// its cause's text unwraps to it, so that IsTimeout still reports the timeout.
var ErrHandshakeTimeout = errors.New(timeoutWords)

func IsTimeout(err error) bool {
	if err == nil {
		return false
	}
	return strings.HasSuffix(err.Error(), ": "+timeoutWords) || holdsWords(err)
}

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

func HostInLine(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if host, ok := lineHost(strings.TrimRight(lines[i], "\r")); ok {
			return host, true
		}
	}
	return "", false
}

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

const cancelGrace = 50 * time.Millisecond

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
