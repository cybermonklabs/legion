package authority_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/authority"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/rolegenerationtest"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type memoryBackend struct {
	current    rolegeneration.Version
	versions   map[string]rolegeneration.Version
	failure    error
	lose       error
	atOverride *rolegeneration.Version
	writes     int
}

func (b *memoryBackend) Address() string { return "postgres://writer@example.invalid/generation" }
func (b *memoryBackend) Current(ctx context.Context) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	if b.failure != nil {
		return rolegeneration.Version{}, b.failure
	}
	if b.current.Token == "" {
		return rolegeneration.Version{}, rolegeneration.ErrNoObject
	}
	return b.current, nil
}
func (b *memoryBackend) At(ctx context.Context, token string) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	if b.failure != nil {
		return rolegeneration.Version{}, b.failure
	}
	if b.atOverride != nil {
		return *b.atOverride, nil
	}
	v, ok := b.versions[token]
	if !ok {
		return rolegeneration.Version{}, rolegeneration.ErrNoObject
	}
	return v, nil
}
func (b *memoryBackend) Create(ctx context.Context, raw []byte) (rolegeneration.Version, error) {
	if b.current.Token != "" {
		return rolegeneration.Version{}, rolegeneration.ErrPrecondition
	}
	return b.store(ctx, raw)
}
func (b *memoryBackend) Replace(ctx context.Context, token string, raw []byte) (rolegeneration.Version, error) {
	if token != b.current.Token {
		return rolegeneration.Version{}, rolegeneration.ErrPrecondition
	}
	return b.store(ctx, raw)
}
func (b *memoryBackend) store(ctx context.Context, raw []byte) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	if b.failure != nil {
		return rolegeneration.Version{}, b.failure
	}
	b.writes++
	token := time.Unix(int64(b.writes), 0).UTC().Format("150405")
	v := rolegeneration.Version{Raw: raw, Token: token, Created: time.Date(2026, 12, 20, 1, b.writes, 0, 0, time.UTC)}
	if b.versions == nil {
		b.versions = make(map[string]rolegeneration.Version)
	}
	b.current, b.versions[token] = v, v
	if b.lose != nil {
		err := b.lose
		b.lose = nil
		return rolegeneration.Version{}, err
	}
	return v, nil
}

func TestObjectBindsCanonicalGenerationDecisions(t *testing.T) {
	ctx := context.Background()
	for _, fixture := range []struct {
		name string
		make func(*testing.T) (rolelease.Object, func())
	}{
		{"canonical", func(t *testing.T) (rolelease.Object, func()) {
			o := leasetest.NewGenerationObject()
			_, err := o.Create(rolelease.GenerationBody{Generation: 4, RecoveryID: "restore", State: rolelease.GenerationMoving})
			if err != nil {
				t.Fatal(err)
			}
			return o, o.LoseNextAnswer
		}},
		{"backend", func(t *testing.T) (rolelease.Object, func()) {
			b := &memoryBackend{}
			a := rolegeneration.NewAuthority(b)
			if _, err := a.Create(ctx, rolegeneration.Body{Generation: 4, RecoveryID: "restore", State: rolegeneration.Moving}); err != nil {
				t.Fatal(err)
			}
			return authority.New(a), func() { b.lose = errors.New("commit answer disconnected") }
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			o, lose := fixture.make(t)
			read, err := o.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			raise := rolelease.StartDecision{Answer: rolelease.StartRaise, Copy: read, Next: &rolelease.GenerationBody{Generation: 5, RecoveryID: "lease-bucket:none:" + read.Token, State: rolelease.GenerationMoving}}
			lose()
			if err := rolelease.RaiseStart(ctx, o, raise); err != nil {
				t.Fatalf("a committed raise with a lost answer remains unresolved: %v", err)
			}
			after, err := o.Read(ctx)
			if err != nil || after.Body.Generation != 5 || after.Token == read.Token {
				t.Fatalf("raise = %+v, %v", after, err)
			}
			if _, err := o.Replace(ctx, read, *raise.Next); !errors.Is(err, rolelease.ErrObjectConflict) {
				t.Fatalf("a stale writer can replace the raised generation: %v", err)
			}
			lower := after.Body
			lower.Generation = 3
			if _, err := o.Replace(ctx, after, lower); !errors.Is(err, rolelease.ErrLowerGeneration) {
				t.Fatalf("lower generation = %v", err)
			}
		})
	}
}

func TestAnchorUsesTheExactServingVersion(t *testing.T) {
	ctx := context.Background()
	b := &memoryBackend{}
	a := rolegeneration.NewAuthority(b)
	from, stamp := int64(0), "serving:4:move:0123456789abcdef0123456789abcdef"
	if _, err := a.Create(ctx, rolegeneration.Body{Generation: 4, RecoveryID: "recovery", State: rolegeneration.Serving, From: &from, Stamp: &stamp}); err != nil {
		t.Fatal(err)
	}
	o := authority.New(a)
	old, err := o.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	created := b.current.Created
	next := old.Body
	next.Generation, next.State, next.From, next.Stamp = 5, rolelease.GenerationMoving, nil, nil
	if _, err := o.Replace(ctx, old, next); err != nil {
		t.Fatal(err)
	}
	got, err := o.Anchor(ctx, old)
	if err != nil || !got.Equal(created) || got.Equal(b.current.Created) {
		t.Fatalf("old serving anchor = %s, %v; want %s, not current %s", got, err, created, b.current.Created)
	}
	mismatch := b.current
	b.atOverride = &mismatch
	if _, err := o.Anchor(ctx, old); err == nil {
		t.Fatal("different-token metadata granted a serving anchor")
	}
	mismatch = b.versions[old.Token]
	mismatch.Raw = b.current.Raw
	if _, err := o.Anchor(ctx, old); err == nil {
		t.Fatal("different-body metadata granted a serving anchor")
	}
	mismatch = b.versions[old.Token]
	mismatch.Created = time.Time{}
	if _, err := o.Anchor(ctx, old); err == nil {
		t.Fatal("missing server creation time granted a serving anchor")
	}
}

func TestObjectPreservesErrorClassesAndRejectsOverflow(t *testing.T) {
	ctx := context.Background()
	b := &memoryBackend{}
	a := rolegeneration.NewAuthority(b)
	o := authority.New(a)
	if _, err := o.Read(ctx); !errors.Is(err, rolelease.ErrNoObject) || !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := a.Create(ctx, rolegeneration.Body{Generation: 4, RecoveryID: "restore", State: rolegeneration.Moving}); err != nil {
		t.Fatal(err)
	}
	read, err := o.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"generation", "from"} {
		next := read.Body
		overflow := uint64(math.MaxUint64)
		if field == "generation" {
			next.Generation = overflow
		} else {
			next.From = &overflow
		}
		if _, err := o.Replace(ctx, read, next); !errors.Is(err, rolelease.ErrObjectRefused) {
			t.Fatalf("%s overflow = %v", field, err)
		}
	}
	for _, failure := range []struct {
		err    error
		target error
	}{
		{rolegeneration.ErrPrecondition, rolelease.ErrObjectConflict},
		{rolegeneration.ErrWriteRefused, rolelease.ErrObjectRefused},
		{rolegeneration.ErrLowerGeneration, rolelease.ErrLowerGeneration},
	} {
		b.failure = failure.err
		_, err := o.Replace(ctx, read, read.Body)
		if !errors.Is(err, failure.target) || !errors.Is(err, failure.err) || errors.Is(err, rolelease.ErrAnswerLost) {
			t.Fatalf("known write refusal %v became %v", failure.err, err)
		}
	}
	b.failure = nil
	if b.writes != 1 {
		t.Fatal("an overflowing conversion reached the backend")
	}
	unknown := errors.New("connection lost after commit")
	b.lose = unknown
	if _, err := o.Replace(ctx, read, read.Body); !errors.Is(err, rolelease.ErrAnswerLost) || !errors.Is(err, unknown) {
		t.Fatalf("uncertain write = %v", err)
	}
	b.current.Raw = []byte(`{"generation":"broken"}`)
	if _, err := o.Read(ctx); !errors.Is(err, rolelease.ErrObjectUnreadable) || !errors.Is(err, rolegeneration.ErrUnreadable) {
		t.Fatalf("unreadable = %v", err)
	}
}

func TestObjectUsesCurrentCloudStorageBackendOutsideSynctest(t *testing.T) {
	ctx := context.Background()
	server := rolegenerationtest.NewServer(t)
	a := rolegeneration.NewAuthority(rolegeneration.New(server.Client(t), "example-generation", "generation.json"))
	if _, err := a.CreateAt(ctx, "bootstrap", 1); err != nil {
		t.Fatal(err)
	}
	o := authority.New(a)
	read, err := o.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	from := uint64(0)
	read, err = o.Replace(ctx, read, rolelease.GenerationBody{Generation: 1, RecoveryID: "bootstrap", State: rolelease.GenerationMoving, From: &from})
	if err != nil {
		t.Fatal(err)
	}
	streams := rolelease.StreamIdentities{Lease: "1ea5e1ea5e1ea5e1ea5e1ea5e1ea5e1e", Mailbox: "0123456789abcdef0123456789abcdef"}
	serving, err := rolelease.MoveServe(ctx, o, read, rolelease.ServingStamp(1, read.Token, "0123456789abcdef0123456789abcdef", streams))
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := o.Anchor(ctx, serving)
	if err != nil || anchor.IsZero() {
		t.Fatalf("serving anchor = %s, %v", anchor, err)
	}
	var pinnedMetadata, pinnedBody bool
	for _, r := range server.Requests() {
		if r.Generation == serving.Token {
			pinnedMetadata = pinnedMetadata || r.Kind == rolegenerationtest.KindMetadata
			pinnedBody = pinnedBody || r.Kind == rolegenerationtest.KindRead
		}
	}
	if !pinnedMetadata || !pinnedBody {
		t.Fatal("serving readiness did not obtain both body and metadata pinned to the serving token")
	}
}
