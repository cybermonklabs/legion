package leasetest

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/rolelease"
)

const maxBodyBytes = 64 << 10

// GenerationObject is the in-memory fake of rolelease.Object with the semantics of
// rolegeneration's object: Replace is a compare-and-set on the token of the copy read, refuses a
// lower generation and refuses a body that the object cannot hold, a generation above 2^26-1, a text
// that is not UTF-8 and an encoding over 64 KiB among them. Each write takes a new token, and no
// token is given twice. It records each call of Read and Replace, and can lose a Replace's answer. It
// also serves the states that the protocol does not write: a missing object, an unreadable one, a
// rollback by a writer outside the protocol, unreadable where the object cannot hold its body, and a
// creation after a delete.
type GenerationObject struct {
	mu         sync.Mutex
	exists     bool
	unreadable bool
	body       rolelease.GenerationBody
	token      string
	tokens     uint64
	calls      []ObjectCall
	loseNext   int
}

// ObjectCall is one call of Read or Replace. A Read's Token is the token it answered, "" for none;
// a Replace's is the token of the copy it read, Next the body it was to write and Landed whether it
// wrote it.
type ObjectCall struct {
	Replace bool
	Token   string
	Next    rolelease.GenerationBody
	Landed  bool
}

// NewGenerationObject returns a missing object.
func NewGenerationObject() *GenerationObject { return &GenerationObject{} }

// Calls returns every call of Read and Replace, in order.
func (o *GenerationObject) Calls() []ObjectCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	calls := make([]ObjectCall, len(o.calls))
	for i, call := range o.calls {
		call.Next = cloneBody(call.Next)
		calls[i] = call
	}
	return calls
}

// LoseNextAnswer lands the next Replace that the object accepts and answers it ErrAnswerLost.
func (o *GenerationObject) LoseNextAnswer() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.loseNext++
}

func cloneBody(b rolelease.GenerationBody) rolelease.GenerationBody {
	if b.From != nil {
		from := *b.From
		b.From = &from
	}
	if b.Stamp != nil {
		stamp := *b.Stamp
		b.Stamp = &stamp
	}
	return b
}

func (o *GenerationObject) writeLocked(body rolelease.GenerationBody) rolelease.GenerationCopy {
	o.tokens++
	o.exists, o.body, o.token = true, cloneBody(body), strconv.FormatUint(o.tokens, 10)
	return rolelease.GenerationCopy{Body: cloneBody(body), Token: o.token}
}

// Create writes body where no object exists, as an operator's creation does; ErrObjectConflict
// otherwise.
func (o *GenerationObject) Create(body rolelease.GenerationBody) (rolelease.GenerationCopy, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.exists {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: the object exists", rolelease.ErrObjectConflict)
	}
	if err := checkBody(body); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	return o.writeLocked(body), nil
}

// Rollback writes body with no condition, as a writer outside the protocol can.
func (o *GenerationObject) Rollback(body rolelease.GenerationBody) rolelease.GenerationCopy {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.writeLocked(body)
}

// Delete removes the object.
func (o *GenerationObject) Delete() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.exists = false
}

// SetUnreadable makes the object's body unreadable, or readable again.
func (o *GenerationObject) SetUnreadable(unreadable bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unreadable = unreadable
}

// Read answers the object's copy, ErrNoObject or ErrObjectUnreadable.
func (o *GenerationObject) Read(ctx context.Context) (rolelease.GenerationCopy, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	call := ObjectCall{}
	defer func() { o.calls = append(o.calls, call) }()
	switch {
	case !o.exists:
		return rolelease.GenerationCopy{}, rolelease.ErrNoObject
	case o.unreadable || checkBody(o.body) != nil:
		return rolelease.GenerationCopy{}, rolelease.ErrObjectUnreadable
	}
	call.Token = o.token
	return rolelease.GenerationCopy{Body: cloneBody(o.body), Token: o.token}, nil
}

// Replace writes next on the condition that the object is still the copy read.
func (o *GenerationObject) Replace(ctx context.Context, read rolelease.GenerationCopy, next rolelease.GenerationBody) (rolelease.GenerationCopy, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	call := ObjectCall{Replace: true, Token: read.Token, Next: cloneBody(next)}
	defer func() { o.calls = append(o.calls, call) }()
	if next.Generation < read.Body.Generation {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: generation %d is below the %d read", rolelease.ErrLowerGeneration, next.Generation, read.Body.Generation)
	}
	if err := checkBody(next); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	if !o.exists || o.token != read.Token {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: the token read was %q", rolelease.ErrObjectConflict, read.Token)
	}
	written := o.writeLocked(next)
	call.Landed = true
	if o.loseNext > 0 {
		o.loseNext--
		return rolelease.GenerationCopy{}, rolelease.ErrAnswerLost
	}
	return written, nil
}

type bodyWire struct {
	Generation uint64                    `json:"generation"`
	RecoveryID string                    `json:"recovery_id"`
	State      rolelease.GenerationState `json:"state"`
	From       *uint64                   `json:"from"`
	Stamp      *string                   `json:"stamp"`
}

func checkBody(b rolelease.GenerationBody) error {
	switch {
	case b.Generation < 1 || b.Generation > rolelease.MaxGeneration:
		return fmt.Errorf("%w: generation %d is not from 1 to 2^26-1", rolelease.ErrObjectRefused, b.Generation)
	case b.RecoveryID == "":
		return fmt.Errorf("%w: the recovery id is empty", rolelease.ErrObjectRefused)
	case b.State != rolelease.GenerationMoving && b.State != rolelease.GenerationServing:
		return fmt.Errorf("%w: the state %q is neither moving nor serving", rolelease.ErrObjectRefused, b.State)
	case b.From != nil && *b.From > rolelease.MaxGeneration:
		return fmt.Errorf("%w: from %d is above 2^26-1", rolelease.ErrObjectRefused, *b.From)
	case !utf8.ValidString(b.RecoveryID) || b.Stamp != nil && !utf8.ValidString(*b.Stamp):
		return fmt.Errorf("%w: the recovery id or the stamp is not UTF-8", rolelease.ErrObjectRefused)
	}
	raw, err := json.Marshal(bodyWire(b))
	if err != nil {
		return fmt.Errorf("%w: %w", rolelease.ErrObjectRefused, err)
	}
	if len(raw) > maxBodyBytes {
		return fmt.Errorf("%w: its encoding is %d bytes, over %d", rolelease.ErrObjectRefused, len(raw), maxBodyBytes)
	}
	return nil
}
