//go:build unix

package testnats

import (
	"bytes"
	"sync"
)

// RewriteAnswers lets each publish a client sends through the proxy on subject whose message
// contains contains reach the server, and passes the server's answer to each on as rewrite returns
// it, until Release: the server acts on each request, and its client hears the server's own answer
// with what rewrite changed in it, as a client hears a server whose answers differ from this one's
// in one field. rewrite takes a copy of the answer's header block and payload, runs on the proxy's
// relay of the answer, and returns the answer to send; the proxy sends it on the subject and the
// subscription of the server's answer, so the client takes it for that answer. A publish with no
// reply subject is not counted.
func (p *Proxy) RewriteAnswers(subject, contains string, rewrite func(Answer) Answer) *RewrittenAnswers {
	r := &RewrittenAnswers{proxy: p, rewrite: rewrite}
	r.matcher = p.matchAnswers(subject, contains, r)
	return r
}

// RewrittenAnswers is a RewriteAnswers in force.
type RewrittenAnswers struct {
	proxy *Proxy
	// matcher is the client's Withheld that takes the reply subject of each publish it matches, and
	// rewrite what each answer to one crosses as.
	matcher *Withheld
	rewrite func(Answer) Answer

	mu sync.Mutex
	// rewritten is how many answers it has rewritten; released says Release has run, from which on
	// it matches no publish.
	rewritten int
	released  bool
}

// Rewritten is how many of the server's answers the proxy has passed on rewritten so far.
func (r *RewrittenAnswers) Rewritten() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rewritten
}

// Release ends it: each publish the proxy reads after it is answered as the server answers it. A
// request the proxy read before it still gets its answer rewritten. Release acts once however
// often it is called.
func (r *RewrittenAnswers) Release() {
	r.mu.Lock()
	r.released = true
	r.mu.Unlock()
	r.proxy.stopWithholding(r.matcher)
}

// take has the server's next message to reply, a matched publish's reply subject, rewritten.
func (r *RewrittenAnswers) take(reply string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return
	}
	r.proxy.awaitAnswer(&Withheld{proxy: r.proxy, subject: reply, rewrites: r})
}

// instead takes answer, the server's Withheld that has met the answer it stands for (meet), out of
// force, counts that answer rewritten, and returns the message to send in its place: the server's
// header and data as rewrite returns them, on line, the control line of the server's message.
func (r *RewrittenAnswers) instead(answer *Withheld, line, header, data []byte) []byte {
	r.proxy.stopWithholding(answer)
	rewritten := r.rewrite(Answer{Header: bytes.Clone(header), Data: bytes.Clone(data)})
	r.mu.Lock()
	r.rewritten++
	r.mu.Unlock()
	return rewritten.in(line)
}
