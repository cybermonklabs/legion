package rolegeneration_test

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/rolegeneration"
	"google.golang.org/api/googleapi"
)

// ParseURI reads gs://<bucket>/<name>, the name holding any further slashes, and refuses every
// other form with ErrInvalidURI.
func TestParseURIReadsABucketAndAName(t *testing.T) {
	t.Parallel()
	for uri, want := range map[string][2]string{
		"gs://b/n":                 {"b", "n"},
		"gs://bucket/roles/g.json": {"bucket", "roles/g.json"},
		"gs://b/n/":                {"b", "n/"},
	} {
		bucket, name, err := rolegeneration.ParseURI(uri)
		if err != nil || bucket != want[0] || name != want[1] {
			t.Errorf("ParseURI(%q) = %q, %q, %v; want %q, %q", uri, bucket, name, err, want[0], want[1])
		}
	}
	for _, uri := range []string{"", "gs://", "gs://b", "gs://b/", "gs:///n", "gs:/b/n", "b/n", "s3://b/n", "https://storage.googleapis.com/b/n", "GS://b/n"} {
		if bucket, name, err := rolegeneration.ParseURI(uri); !errors.Is(err, rolegeneration.ErrInvalidURI) {
			t.Errorf("ParseURI(%q) = %q, %q, %v; want ErrInvalidURI", uri, bucket, name, err)
		}
	}
}

// A creation against an existing object answers Cloud Storage's 412 as an error that is both
// ErrPrecondition and the client's *googleapi.Error, and leaves the object as it was.
func TestCreateOfAnExistingObjectIsAPreconditionFailure(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.put(t, moving(7, "A"))
	raw, generation := r.stored(t)

	_, err := r.object.Create(t.Context(), moving(1, "C"))
	if !errors.Is(err, rolegeneration.ErrPrecondition) {
		t.Fatalf("Create on an existing object = %v, want ErrPrecondition", err)
	}
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusPreconditionFailed {
		t.Fatalf("Create on an existing object = %v, want it to wrap a *googleapi.Error with code 412", err)
	}
	if again, againGeneration := r.stored(t); !bytes.Equal(again, raw) || againGeneration != generation {
		t.Fatalf("Create changed the object from %s (object generation %d) to %s (%d)", raw, generation, again, againGeneration)
	}
}

// Replace refuses a lower generation, and a copy with no object generation to match, before any
// request.
func TestReplaceRefusesALowerGenerationBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	r.put(t, moving(5, "A"))
	read, err := r.object.Read(ctx)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	before := len(r.server.Requests())

	if _, err := r.object.Replace(ctx, read, moving(4, "B")); !errors.Is(err, rolegeneration.ErrLowerGeneration) {
		t.Errorf("Replace of {5, A} with {4, B} = %v, want ErrLowerGeneration", err)
	}
	for _, objectGeneration := range []int64{0, -1} {
		stale := read
		stale.ObjectGeneration = objectGeneration
		if _, err := r.object.Replace(ctx, stale, moving(6, "B")); err == nil {
			t.Errorf("Replace of a copy with object generation %d landed, want a refusal", objectGeneration)
		}
	}
	if lines := r.requestsSince(before); len(lines) != 0 {
		t.Errorf("the refused replaces made %v, want no request", lines)
	}
	if got := r.storedBody(t); got.Generation != 5 || got.RecoveryID != "A" {
		t.Errorf("the object holds {%d, %s}, want {5, A}", got.Generation, got.RecoveryID)
	}
}
