//go:build unix

package testnats

import (
	"bytes"
	"slices"
	"sync"
	"testing"
)

// StaleStreamAnswers replaces complete direct-get reply streams. Each chosen
// stream ends with a status reply; original replies are suppressed through their
// own terminator, including when the chosen stream ends earlier with an error.
func (p *Proxy) StaleStreamAnswers(t testing.TB, subject, contains string, n int, answers []Answer) *StreamAnswers {
	t.Helper()
	if len(answers) == 0 || !bytes.HasPrefix(answers[len(answers)-1].Header, []byte("NATS/1.0 ")) {
		t.Fatal("a replacement stream must end with a status reply")
	}
	r := &StreamAnswers{proxy: p, left: n, answers: slices.Clone(answers), replaced: make(chan struct{})}
	if n == 0 {
		close(r.replaced)
	}
	r.matcher = p.matchAnswers(subject, contains, r)
	return r
}

type StreamAnswers struct {
	proxy    *Proxy
	matcher  *Withheld
	answers  []Answer
	replaced chan struct{}
	once     sync.Once
	mu       sync.Mutex
	left     int
	released bool
}

func (r *StreamAnswers) Replaced() <-chan struct{} { return r.replaced }

func (r *StreamAnswers) Release() {
	r.mu.Lock()
	r.released = true
	r.mu.Unlock()
	r.proxy.stopWithholding(r.matcher)
}

func (r *StreamAnswers) take(reply string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released || r.left == 0 {
		return
	}
	if r.left > 0 {
		r.left--
	}
	r.proxy.awaitAnswer(&Withheld{proxy: r.proxy, subject: reply, stream: &streamReplacement{parent: r}})
}

type streamReplacement struct {
	parent *StreamAnswers
	sent   bool
}

func (r *streamReplacement) instead(w *Withheld, line, header []byte) []byte {
	var out []byte
	if !r.sent {
		r.sent = true
		for _, answer := range r.parent.answers {
			out = append(out, answer.in(line)...)
		}
		r.parent.once.Do(func() { close(r.parent.replaced) })
	}
	if bytes.HasPrefix(header, []byte("NATS/1.0 ")) {
		w.proxy.stopWithholding(w)
	}
	return out
}
