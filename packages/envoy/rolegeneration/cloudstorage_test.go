package rolegeneration_test

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/rolegeneration"
	"google.golang.org/api/googleapi"
)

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

func TestAWriteIsConditionalOnTheObjectGenerationItRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)

	made, err := r.object.Create(ctx, encode(t, moving(1, "A")))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	_, err = r.object.Create(ctx, encode(t, moving(1, "B")))
	var apiErr *googleapi.Error
	if !errors.Is(err, rolegeneration.ErrPrecondition) || !errors.As(err, &apiErr) || apiErr.Code != http.StatusPreconditionFailed {
		t.Fatalf("Create over an object = %v, want ErrPrecondition wrapping a *googleapi.Error with code 412", err)
	}
	replaced, err := r.object.Replace(ctx, made.Token, encode(t, moving(2, "B")))
	if err != nil {
		t.Fatalf("Replace from %s: %v", made.Token, err)
	}
	if _, err := r.object.Replace(ctx, made.Token, encode(t, moving(3, "C"))); !errors.Is(err, rolegeneration.ErrPrecondition) {
		t.Fatalf("Replace from the replaced generation = %v, want ErrPrecondition", err)
	}
	want := []string{
		"POST upload ifGenerationMatch=0 200",
		"POST upload ifGenerationMatch=0 412",
		"POST upload ifGenerationMatch=" + made.Token + " 200",
		"POST upload ifGenerationMatch=" + made.Token + " 412",
	}
	if got := r.requestsSince(0); !slices.Equal(got, want) {
		t.Errorf("the writes sent %q, want %q", got, want)
	}
	if _, generation, _ := r.server.Get(testBucket, testName); strconv.FormatInt(generation, 10) != replaced.Token {
		t.Errorf("the object is at generation %d, want the replace's token %s", generation, replaced.Token)
	}
}

func TestAReadPinsTheBodyToTheGenerationItsMetadataNamed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	generation := strconv.FormatInt(r.put(t, moving(4, "A")), 10)

	read, err := r.object.Current(ctx)
	if err != nil || read.Token != generation || read.Created.IsZero() {
		t.Fatalf("Current = %+v, %v; want token %s with a creation time", read, err, generation)
	}
	want := []string{"GET metadata 200", "GET read generation=" + generation + " 200"}
	if got := r.requestsSince(0); !slices.Equal(got, want) {
		t.Errorf("Current sent %q, want %q", got, want)
	}

	r.put(t, moving(5, "B"))
	if v, err := r.object.At(ctx, generation); !errors.Is(err, rolegeneration.ErrNoObject) {
		t.Errorf("At the replaced generation %s = %+v, %v; want ErrNoObject, as Cloud Storage keeps no replaced generation here", generation, v, err)
	}
}

func TestATokenThatIsNoObjectGenerationSendsNoRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	r.put(t, moving(5, "A"))
	before := len(r.server.Requests())
	for _, token := range []string{"", "0", "-1", "07", "x", "1.5"} {
		if _, err := r.object.Replace(ctx, token, encode(t, moving(6, "B"))); err == nil {
			t.Errorf("Replace from token %q landed, want a refusal", token)
		}
		if _, err := r.object.At(ctx, token); err == nil {
			t.Errorf("At token %q answered, want a refusal", token)
		}
	}
	if lines := r.requestsSince(before); len(lines) != 0 {
		t.Errorf("the refused calls made %v, want no request", lines)
	}
}

func TestARateLimitedWriteIsSentAgainAndLandsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRig(t)
	made, err := r.object.Create(ctx, encode(t, moving(1, "A")))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	r.server.RateLimitUploads(2)
	before := len(r.server.Requests())
	replaced, err := r.object.Replace(ctx, made.Token, encode(t, moving(2, "B")))
	if err != nil {
		t.Fatalf("Replace that Cloud Storage rate-limited twice: %v", err)
	}
	want := []string{
		"POST upload ifGenerationMatch=" + made.Token + " 429",
		"POST upload ifGenerationMatch=" + made.Token + " 429",
		"POST upload ifGenerationMatch=" + made.Token + " 200",
	}
	if got := r.requestsSince(before); !slices.Equal(got, want) {
		t.Errorf("the replace sent %q, want %q", got, want)
	}
	if _, generation, _ := r.server.Get(testBucket, testName); strconv.FormatInt(generation, 10) != replaced.Token {
		t.Errorf("the object is at generation %d, want the replace's token %s", generation, replaced.Token)
	}
}
