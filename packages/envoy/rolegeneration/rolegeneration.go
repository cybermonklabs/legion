// Package rolegeneration keeps a role's holder generation in one copy outside NATS, the generation authority.
//
// A Backend stores the copy: Cloud Storage for a gs:// address, Postgres for a postgres:// or postgresql:// address.
// Each stored version of the copy has an opaque token and a creation time, both set by the store, never by the writer.
// A backend never gives two versions one token, not when a write repeats earlier bytes and not when the copy is deleted
// and created again, so a write from a token that was read lands only on the exact version that was read.
// Advance and CreateAt are written once, over the Backend, and import no NATS.
package rolegeneration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrNoObject        = errors.New("rolegeneration: the generation copy does not exist")
	ErrUnreadable      = errors.New("rolegeneration: the generation copy's body is unreadable")
	ErrWriteRefused    = errors.New("rolegeneration: the write was refused")
	ErrInvalidURI      = errors.New("rolegeneration: the address is neither gs://<bucket>/<name> nor a postgres:// address")
	ErrPrecondition    = errors.New("rolegeneration: the generation copy is not the copy the write expected")
	ErrLowerGeneration = errors.New("rolegeneration: the write would lower the generation")
	ErrMaxGeneration   = errors.New("rolegeneration: the generation is at its maximum")
)

const MaxBodyBytes = 64 << 10

// Version is one stored version of the copy, as its Backend answers it.
type Version struct {
	Raw     []byte
	Token   string
	Created time.Time
}

// Backend stores the copy. Each method that writes takes the whole body and writes it in one step.
type Backend interface {
	// Current reads the version the store holds now, or fails with ErrNoObject where it holds none.
	Current(ctx context.Context) (Version, error)
	// At reads the version that token names, its bytes and its creation time together. It fails with ErrNoObject
	// where the store holds no such version; a store may keep a version it replaced, or drop it.
	At(ctx context.Context, token string) (Version, error)
	// Create stores raw where no copy exists, or fails with ErrPrecondition where one does.
	Create(ctx context.Context, raw []byte) (Version, error)
	// Replace stores raw where the current version is the one token names, or fails with ErrPrecondition.
	Replace(ctx context.Context, token string, raw []byte) (Version, error)
	// Address names the copy in messages, with no credential.
	Address() string
}

// Copy is one version of the copy with its body decoded.
type Copy struct {
	Body    Body
	Raw     []byte
	Token   string
	Created time.Time
}

// Authority reads and writes the holder generation through a Backend.
type Authority struct {
	backend Backend
}

func NewAuthority(backend Backend) *Authority { return &Authority{backend: backend} }

// StoreMaker is a Backend whose store the provisioning step makes, with a user that may, before it creates the copy.
// Nothing that reads or replaces the copy makes it.
type StoreMaker interface {
	MakeStore(ctx context.Context) error
}

// Open opens the authority that address names: gs://<bucket>/<name>, or a postgres:// or postgresql:// address.
// The returned function closes it.
func Open(ctx context.Context, address string) (*Authority, func() error, error) {
	var (
		backend Backend
		closer  func() error
		err     error
	)
	switch {
	case strings.HasPrefix(address, "gs://"):
		backend, closer, err = openCloudStorage(ctx, address)
	case strings.HasPrefix(address, "postgres://"), strings.HasPrefix(address, "postgresql://"):
		backend, closer, err = openPostgres(ctx, address)
	default:
		return nil, nil, fmt.Errorf("%w: it names neither scheme", ErrInvalidURI)
	}
	if err != nil {
		return nil, nil, err
	}
	return NewAuthority(backend), closer, nil
}

// IsCloudStorage reports whether address names a Cloud Storage object, whose token is its object generation.
func IsCloudStorage(address string) bool { return strings.HasPrefix(address, "gs://") }

func (a *Authority) Address() string { return a.backend.Address() }

// MakeStore makes the store of a Backend that is a StoreMaker where it is missing, and does nothing for another.
func (a *Authority) MakeStore(ctx context.Context) error {
	if maker, ok := a.backend.(StoreMaker); ok {
		return maker.MakeStore(ctx)
	}
	return nil
}

func (a *Authority) Read(ctx context.Context) (Copy, error) {
	v, err := a.backend.Current(ctx)
	if err != nil {
		return Copy{}, fmt.Errorf("read %s: %w", a.backend.Address(), err)
	}
	return a.decode(v)
}

// ReadToken reads the version that token names, its body and its creation time from that one version.
func (a *Authority) ReadToken(ctx context.Context, token string) (Copy, error) {
	v, err := a.backend.At(ctx, token)
	if err != nil {
		return Copy{}, fmt.Errorf("read %s at token %s: %w", a.backend.Address(), token, err)
	}
	return a.decode(v)
}

func (a *Authority) decode(v Version) (Copy, error) {
	body, err := Decode(v.Raw)
	if err != nil {
		return Copy{}, fmt.Errorf("read %s (token %s): %w", a.backend.Address(), v.Token, err)
	}
	return Copy{Body: body, Raw: v.Raw, Token: v.Token, Created: v.Created}, nil
}

func (a *Authority) Create(ctx context.Context, b Body) (string, error) {
	raw, err := b.Encode()
	if err != nil {
		return "", fmt.Errorf("write %s: %w", a.backend.Address(), err)
	}
	v, err := a.backend.Create(ctx, raw)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", a.backend.Address(), err)
	}
	return v.Token, nil
}

func (a *Authority) Replace(ctx context.Context, read Copy, next Body) (string, error) {
	if read.Token == "" {
		return "", fmt.Errorf("replace %s: the copy read has no token to match", a.backend.Address())
	}
	if next.Generation < read.Body.Generation {
		return "", fmt.Errorf("replace %s: %w: generation %d is below the %d read", a.backend.Address(), ErrLowerGeneration, next.Generation, read.Body.Generation)
	}
	raw, err := next.Encode()
	if err != nil {
		return "", fmt.Errorf("write %s: %w", a.backend.Address(), err)
	}
	v, err := a.backend.Replace(ctx, read.Token, raw)
	if err != nil {
		return "", fmt.Errorf("replace %s: %w", a.backend.Address(), err)
	}
	return v.Token, nil
}

func (a *Authority) Advance(ctx context.Context, recoveryID string) (int64, error) {
	if recoveryID == "" {
		return 0, fmt.Errorf("advance %s: the recovery id is empty", a.backend.Address())
	}
	for {
		current, err := a.Read(ctx)
		if err != nil {
			return 0, fmt.Errorf("advance: %w", err)
		}
		if current.Body.RecoveryID == recoveryID {
			return current.Body.Generation, nil
		}
		if current.Body.Generation >= MaxGeneration {
			return 0, fmt.Errorf("advance %s: %w: generation %d", a.backend.Address(), ErrMaxGeneration, current.Body.Generation)
		}
		next := Body{Generation: current.Body.Generation + 1, RecoveryID: recoveryID, State: Moving}
		_, err = a.Replace(ctx, current, next)
		if err == nil {
			return next.Generation, nil
		}
		if !errors.Is(err, ErrPrecondition) {
			return 0, fmt.Errorf("advance: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return 0, fmt.Errorf("advance %s: %w", a.backend.Address(), err)
		}
	}
}

func (a *Authority) CreateAt(ctx context.Context, recoveryID string, at int64) (int64, error) {
	if at < 1 || at > MaxGeneration {
		return 0, fmt.Errorf("create %s: generation %d is not from 1 to %d", a.backend.Address(), at, MaxGeneration)
	}
	if recoveryID == "" {
		return 0, fmt.Errorf("create %s: the recovery id is empty", a.backend.Address())
	}
	_, err := a.Create(ctx, Body{Generation: at, RecoveryID: recoveryID, State: Moving})
	if err == nil {
		return at, nil
	}
	if !errors.Is(err, ErrPrecondition) {
		return 0, fmt.Errorf("create: %w", err)
	}
	existing, err := a.Read(ctx)
	if err != nil {
		return 0, fmt.Errorf("create %s, which exists already: %w", a.backend.Address(), err)
	}
	return existing.Body.Generation, nil
}
