package files_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"google.golang.org/api/googleapi"
	storage "google.golang.org/api/storage/v1"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// capturedGCSAnswer is one of Cloud Storage's own answers to a DELETE, as the capture beside the
// fake wrote it (filestest/testdata/README.md): the status line and the headers, a blank line,
// then the body.
func capturedGCSAnswer(t *testing.T, name string) (contentType string, body []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("filestest", "testdata", name))
	if err != nil {
		t.Fatalf("read the captured answer %s: %v", name, err)
	}
	head, body, ok := bytes.Cut(raw, []byte("\n\n"))
	if !ok {
		t.Fatalf("the captured answer %s has no blank line after its headers", name)
	}
	for _, line := range strings.Split(string(head), "\n")[1:] {
		if field, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(field, "Content-Type") {
			return strings.TrimSpace(value), body
		}
	}
	t.Fatalf("the captured answer %s has no Content-Type", name)
	return "", nil
}

// The store's delete through files.NewGCS against the fake bucket, which answers a DELETE as
// Cloud Storage answered the capture beside it: an object put then deleted is gone; a delete of
// an object that is gone is a success, since GCS's 404 notFound for an object is that answer; a
// delete that names a generation or makes one its precondition is refused 400 and keeps the
// object, so a store whose delete named one, removing the version a restore from the bucket's
// versioning reads, fails this test; a principal without storage.objects.delete is refused, and
// the refusal names the key and keeps the object; and a missing bucket, which GCS answers 404
// notFound too, is a failure, never an object already gone.
func TestFileDeleteGCS(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	ctx := context.Background()
	body := []byte("a file a person deleted")
	sha := files.SHA256(body)
	if err := store.Put(ctx, sha, "text/plain", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete of a stored object: %v", err)
	}
	if _, _, held := fake.Object(files.Key(sha)); held {
		t.Fatalf("the bucket still holds %s after its delete", files.Key(sha))
	}
	if _, err := store.Get(ctx, sha); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get after the delete: %v, want ErrNotFound", err)
	}
	want := "DELETE /storage/v1/b/" + testBucket + "/o/" + files.Key(sha)
	if requests := fake.Requests(); !slices.Contains(requests, want) {
		t.Fatalf("the bucket answered %q, want a %s", requests, want)
	}
	if err := store.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete of an object that is gone: %v, want nil", err)
	}

	// The fake's 404 is the captured one, its object's name the one asked for, as GCS writes it.
	service, err := storage.NewService(ctx, fake.ClientOptions()...)
	if err != nil {
		t.Fatalf("open a JSON API client on the fake: %v", err)
	}
	err = service.Objects.Delete(testBucket, files.Key(sha)).Context(ctx).Do()
	var missing *googleapi.Error
	if !errors.As(err, &missing) || missing.Code != http.StatusNotFound {
		t.Fatalf("a raw DELETE of a missing object: %v, want GCS's 404", err)
	}
	contentType, captured := capturedGCSAnswer(t, "gcs-delete-404.http")
	captured = bytes.ReplaceAll(captured, []byte("example-bucket/in/infra-4892/delete-probe-20261201173924"), []byte(testBucket+"/"+files.Key(sha)))
	if missing.Body != string(captured) || missing.Header.Get("Content-Type") != contentType {
		t.Fatalf("the fake's 404 = %q %q, want the captured answer %q %q", missing.Header.Get("Content-Type"), missing.Body, contentType, captured)
	}

	// The fake refuses each raw delete that names a generation, and the object stays.
	named := []byte("a file no generation deletes")
	namedKey := files.Key(files.SHA256(named))
	if err := store.Put(ctx, files.SHA256(named), "text/plain", named); err != nil {
		t.Fatalf("Put: %v", err)
	}
	for _, parameter := range []struct {
		name string
		call *storage.ObjectsDeleteCall
	}{
		{"generation", service.Objects.Delete(testBucket, namedKey).Generation(1)},
		{"ifGenerationMatch", service.Objects.Delete(testBucket, namedKey).IfGenerationMatch(1)},
		{"ifGenerationNotMatch", service.Objects.Delete(testBucket, namedKey).IfGenerationNotMatch(1)},
	} {
		err := parameter.call.Context(ctx).Do()
		var refused *googleapi.Error
		if !errors.As(err, &refused) || refused.Code != http.StatusBadRequest || !strings.Contains(refused.Message, parameter.name) {
			t.Fatalf("a raw DELETE naming %s: %v, want 400 naming it", parameter.name, err)
		}
	}
	if _, _, held := fake.Object(namedKey); !held {
		t.Fatal("a delete that named a generation removed the object")
	}

	kept := []byte("a file the bucket keeps")
	keptSHA := files.SHA256(kept)
	if err := store.Put(ctx, keptSHA, "text/plain", kept); err != nil {
		t.Fatalf("Put: %v", err)
	}
	fake.Grant("storage.objects.create", "storage.objects.get")
	err = store.Delete(ctx, keptSHA)
	if err == nil || !strings.Contains(err.Error(), files.Key(keptSHA)) || !strings.Contains(err.Error(), "storage.objects.delete") {
		t.Fatalf("Delete without storage.objects.delete: %v, want a refusal naming %s and the permission", err, files.Key(keptSHA))
	}
	if _, _, held := fake.Object(files.Key(keptSHA)); !held {
		t.Fatal("a refused delete removed the object")
	}

	elsewhere, _ := gcsStore(t, "no-such-bucket")
	if err := elsewhere.Delete(ctx, keptSHA); err == nil || !strings.Contains(err.Error(), "bucket does not exist") {
		t.Fatalf("Delete in a missing bucket: %v, want a failure naming it", err)
	}
}

// The store's delete through files.NewS3 against the fake bucket: S3 answers DeleteObject 204 with
// no body for a key it holds and for one it does not, so an object put then deleted is gone and a
// delete of an object that is gone is a success; a delete that names a version is refused 400
// InvalidArgument and keeps the object, so a store whose delete named one, removing the version a
// restore from the bucket's versioning reads, fails this test; a caller the bucket refuses
// (AccessDenied) gets an error naming the key, and the object stays; and a missing bucket, 404
// NoSuchBucket, is a failure, never an object already gone.
func TestFileDeleteS3(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (filestest.ServeS3).
	store, fake := s3Store(t, testBucket)
	ctx := context.Background()
	body := []byte("a file a person deleted")
	sha := files.SHA256(body)
	if err := store.Put(ctx, sha, "text/plain", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete of a stored object: %v", err)
	}
	if _, _, held := fake.Object(files.Key(sha)); held {
		t.Fatalf("the bucket still holds %s after its delete", files.Key(sha))
	}
	if _, err := store.Get(ctx, sha); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get after the delete: %v, want ErrNotFound", err)
	}
	want := "DELETE /" + testBucket + "/" + files.Key(sha)
	if requests := fake.Requests(); !slices.Contains(requests, want) {
		t.Fatalf("the bucket answered %q, want a %s", requests, want)
	}
	if err := store.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete of an object that is gone: %v, want nil", err)
	}

	kept := []byte("a file the bucket keeps")
	keptSHA := files.SHA256(kept)
	if err := store.Put(ctx, keptSHA, "text/plain", kept); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// The fake refuses a raw delete that names a version, and the object stays.
	client := s3.NewFromConfig(fake.Config(), func(options *s3.Options) { options.UsePathStyle = true })
	_, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(testBucket), Key: aws.String(files.Key(keptSHA)), VersionId: aws.String("3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrHY"),
	})
	var refused smithy.APIError
	if !errors.As(err, &refused) || refused.ErrorCode() != "InvalidArgument" || !strings.Contains(refused.ErrorMessage(), "versionId") {
		t.Fatalf("a raw DELETE naming a version: %v, want 400 InvalidArgument naming versionId", err)
	}
	if _, _, held := fake.Object(files.Key(keptSHA)); !held {
		t.Fatal("a delete that named a version removed the object")
	}
	fake.Deny()
	err = store.Delete(ctx, keptSHA)
	if err == nil || !strings.Contains(err.Error(), files.Key(keptSHA)) || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("Delete under AccessDenied: %v, want a refusal naming %s", err, files.Key(keptSHA))
	}
	if _, _, held := fake.Object(files.Key(keptSHA)); !held {
		t.Fatal("a refused delete removed the object")
	}

	elsewhere, err := files.NewS3(ctx, "no-such-bucket")
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	if err := elsewhere.Delete(ctx, keptSHA); err == nil || !strings.Contains(err.Error(), "NoSuchBucket") {
		t.Fatalf("Delete in a missing bucket: %v, want a failure naming it", err)
	}
}

// The in-memory store's delete, which the API's tests of the removal pass run against: an object
// put then deleted is gone, a delete of an object that is gone is a success, and SetFailure makes
// the delete fail and keeps the object.
func TestFileDeleteMemory(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	ctx := context.Background()
	body := []byte("a file a person deleted")
	sha := files.SHA256(body)
	if err := memory.Put(ctx, sha, "text/plain", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := memory.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete of a stored object: %v", err)
	}
	if _, err := memory.Get(ctx, sha); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get after the delete: %v, want ErrNotFound", err)
	}
	if err := memory.Delete(ctx, sha); err != nil {
		t.Fatalf("Delete of an object that is gone: %v, want nil", err)
	}

	if err := memory.Put(ctx, sha, "text/plain", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	refused := errors.New("the bucket refused the delete")
	memory.SetFailure(refused)
	if err := memory.Delete(ctx, sha); !errors.Is(err, refused) {
		t.Fatalf("Delete of a store that fails: %v, want %v", err, refused)
	}
	memory.SetFailure(nil)
	if memory.Len() != 1 {
		t.Fatal("a refused delete removed the object")
	}
}

// A delete owes each hash it clears once, whatever order and however often its versions name it,
// and owing a hash whose object a pass already removed makes it owed again: the pass then removes
// the object a later write put back, once no live version holds the hash.
func TestFileDeleteOwesEachHashOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	owe := func(hashes ...string) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		if err := files.OweRemovals(ctx, tx, hashes); err != nil {
			t.Fatalf("OweRemovals(%q): %v", hashes, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	owe()
	owe(second, first, second)
	rows, err := database.Pool.Query(ctx, `select sha256 from artifact_object_removals where removed_at is null order by sha256`)
	if err != nil {
		t.Fatalf("read the owed removals: %v", err)
	}
	var owed []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			t.Fatalf("read an owed removal: %v", err)
		}
		owed = append(owed, sha)
	}
	if err := rows.Err(); err != nil || len(owed) != 2 || owed[0] != first || owed[1] != second {
		t.Fatalf("owed removals = %q, %v; want %s and %s once each", owed, err, first, second)
	}

	if _, err := database.Pool.Exec(ctx, `update artifact_object_removals set removed_at = now(), owed_at = now() - interval '1 day' where sha256 = $1`, first); err != nil {
		t.Fatalf("mark the removal done: %v", err)
	}
	owe(first)
	var removed, owedNow bool
	if err := database.Pool.QueryRow(ctx, `
		select removed_at is not null, owed_at > now() - interval '1 hour'
		from artifact_object_removals where sha256 = $1
	`, first).Scan(&removed, &owedNow); err != nil {
		t.Fatalf("read the removal owed again: %v", err)
	}
	if removed || !owedNow {
		t.Fatalf("a removed hash owed again: removed %t, owed within the hour %t; want it owed from now", removed, owedNow)
	}
}
