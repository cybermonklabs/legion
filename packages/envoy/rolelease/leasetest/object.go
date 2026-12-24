package leasetest

import (
	"context"
	"fmt"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/rolelease"
)

// GenerationObject is the in-memory fake of rolelease.Object with the semantics of
// rolegeneration's object: Replace is a compare-and-set on the token of the copy read, refuses a
// lower generation and refuses a body that the object cannot hold, a generation above 2^53-1
// among them. Each write takes a new token, and no token is given twice. It also serves the
// states that the protocol does not write: a missing object, an unreadable one, a rollback by a
// writer outside the protocol and a creation after a delete.
type GenerationObject struct {
	mu         sync.Mutex
	exists     bool
	unreadable bool
	body       rolelease.GenerationBody
	token      string
	tokens     uint64
}

// NewGenerationObject returns a missing object.
func NewGenerationObject() *GenerationObject { return &GenerationObject{} }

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
	switch {
	case !o.exists:
		return rolelease.GenerationCopy{}, rolelease.ErrNoObject
	case o.unreadable:
		return rolelease.GenerationCopy{}, rolelease.ErrObjectUnreadable
	}
	return rolelease.GenerationCopy{Body: cloneBody(o.body), Token: o.token}, nil
}

// Replace writes next on the condition that the object is still the copy read.
func (o *GenerationObject) Replace(ctx context.Context, read rolelease.GenerationCopy, next rolelease.GenerationBody) (rolelease.GenerationCopy, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if next.Generation < read.Body.Generation {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: generation %d is below the %d read", rolelease.ErrLowerGeneration, next.Generation, read.Body.Generation)
	}
	if err := checkBody(next); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	if !o.exists || o.token != read.Token {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: the token read was %q", rolelease.ErrObjectConflict, read.Token)
	}
	return o.writeLocked(next), nil
}

func checkBody(b rolelease.GenerationBody) error {
	switch {
	case b.Generation < 1 || b.Generation > rolelease.MaxCounter:
		return fmt.Errorf("%w: generation %d is not from 1 to 2^53-1", rolelease.ErrObjectRefused, b.Generation)
	case b.RecoveryID == "":
		return fmt.Errorf("%w: the recovery id is empty", rolelease.ErrObjectRefused)
	case b.State != rolelease.GenerationMoving && b.State != rolelease.GenerationServing:
		return fmt.Errorf("%w: the state %q is neither moving nor serving", rolelease.ErrObjectRefused, b.State)
	case b.From != nil && *b.From > rolelease.MaxCounter:
		return fmt.Errorf("%w: from %d is above 2^53-1", rolelease.ErrObjectRefused, *b.From)
	}
	return nil
}
