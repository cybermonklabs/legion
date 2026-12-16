package validators

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/github/gateway/schema"
	"github.com/sjawhar/legion/github/internal/testpg/testdb"
)

var template testdb.Template

func TestMain(m *testing.M) {
	os.Exit(template.Main("gateway_validators", schema.Apply, m.Run))
}

func entry(generation int64, path string, body []byte) Entry {
	header := http.Header{}
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Add("Vary", "Accept")
	header.Add("Vary", "Authorization")
	digest := sha256.Sum256(body)
	return Entry{
		Installation: 171, Generation: generation,
		Key:  KeyOf("api.github.com", http.MethodGet, path, "", "application/vnd.github+json", "2022-11-28"),
		ETag: `"` + hex.EncodeToString(digest[:]) + `"`, LastModified: "Wed, 16 Dec 2026 17:00:00 GMT",
		Status: http.StatusOK, Header: header, Accepted: "pull_requests=read", Repository: "acme/widgets", Body: body,
	}
}

func put(t *testing.T, s *Store, e Entry) {
	t.Helper()
	stored, err := s.Put(context.Background(), e)
	if err != nil || !stored {
		t.Fatalf("Put = %v, %v, want stored", stored, err)
	}
}

func mustGet(t *testing.T, s *Store, e Entry) Entry {
	t.Helper()
	got, ok, err := s.Get(context.Background(), e.Installation, e.Generation, e.Key)
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v, want the entry", ok, err)
	}
	return got
}

func TestTheKeyNamesEachPartOfTheRequest(t *testing.T) {
	t.Parallel()
	parts := []string{"api.github.com", http.MethodGet, "/repos/acme/widgets/pulls", "page=2&state=open", "application/vnd.github+json", "2022-11-28"}
	key := func(p []string) Key { return KeyOf(p[0], p[1], p[2], p[3], p[4], p[5]) }
	base := key(parts)
	if base == (Key{}) {
		t.Fatal("KeyOf answered the zero key")
	}
	for i := range parts {
		changed := append([]string(nil), parts...)
		changed[i] += "x"
		if key(changed) == base {
			t.Errorf("a change of part %d (%q) left the key as it was", i, parts[i])
		}
	}
	if KeyOf("api.github.com", http.MethodGet, "/a", "b", "", "") == KeyOf("api.github.com", http.MethodGet, "/ab", "", "", "") {
		t.Error("two requests that differ only where one part ends and the next begins share a key")
	}
	if KeyOf("api.github.com", http.MethodHead, parts[2], parts[3], parts[4], parts[5]) == base {
		t.Error("a HEAD and a GET of one path share a key")
	}
}

func TestAPutIsReadByAnotherReplica(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_replicas")
	first, second := New(testdb.Pool(t, url), 1<<20), New(testdb.Pool(t, url), 1<<20)
	e := entry(1, "/repos/acme/widgets/pulls", []byte(`[{"number":1}]`))
	put(t, first, e)
	if got := mustGet(t, second, e); !reflect.DeepEqual(got, e) {
		t.Fatalf("the other replica read %+v, want %+v", got, e)
	}
}

func TestAGenerationIsItsOwnKey(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_generation")
	first, second := New(testdb.Pool(t, url), 1<<20), New(testdb.Pool(t, url), 1<<20)
	e := entry(1, "/repos/acme/widgets/pulls", []byte(`[]`))
	put(t, first, e)
	for name, s := range map[string]*Store{"the replica that put it": first, "another replica": second} {
		if got, ok, err := s.Get(context.Background(), e.Installation, 2, e.Key); ok || err != nil {
			t.Errorf("%s: Get at generation 2 = %+v, %v, %v, want a miss", name, got, ok, err)
		}
	}
	mustGet(t, second, e)
}

func TestABodyOver2MiBIsNotStored(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_bound")
	first, second := New(testdb.Pool(t, url), 8<<20), New(testdb.Pool(t, url), 8<<20)
	over := entry(1, "/repos/acme/widgets/pulls", bytes.Repeat([]byte("x"), MaxBody+1))
	if stored, err := first.Put(context.Background(), over); stored || err == nil {
		t.Fatalf("Put of a %d-byte body = %v, %v, want refused", len(over.Body), stored, err)
	}
	for name, s := range map[string]*Store{"the replica that put it": first, "another replica": second} {
		if _, ok, err := s.Get(context.Background(), over.Installation, over.Generation, over.Key); ok || err != nil {
			t.Errorf("%s: Get = %v, %v, want a miss", name, ok, err)
		}
	}
	at := entry(1, "/repos/acme/widgets/issues", bytes.Repeat([]byte("x"), MaxBody))
	put(t, first, at)
	mustGet(t, second, at)
}

func TestTheSecondPutOfAKeyReportsTheFirstWon(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_second")
	first, second := New(testdb.Pool(t, url), 1<<20), New(testdb.Pool(t, url), 1<<20)
	won := entry(1, "/repos/acme/widgets/pulls", []byte(`[{"number":1}]`))
	put(t, first, won)
	late := won
	late.Body = []byte(`[{"number":1} ]`)
	if stored, err := second.Put(context.Background(), late); stored || err != nil {
		t.Fatalf("the second Put of the same validator = %v, %v, want not stored and no error", stored, err)
	}
	for name, s := range map[string]*Store{"the second replica": second, "a third replica": New(testdb.Pool(t, url), 1<<20)} {
		if got := mustGet(t, s, won); !bytes.Equal(got.Body, won.Body) {
			t.Errorf("%s read %q, want the first Put's %q", name, got.Body, won.Body)
		}
	}
}

// A resource that changed answers 200 with a new validator, which must replace the old one, or
// every later read of it within the hour would be a charged 200 again.
func TestAChangedValidatorReplacesTheStoredOne(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_changed")
	first, second := New(testdb.Pool(t, url), 1<<20), New(testdb.Pool(t, url), 1<<20)
	old := entry(1, "/repos/acme/widgets/pulls", []byte(`[{"number":1}]`))
	put(t, first, old)
	changed := entry(1, "/repos/acme/widgets/pulls", []byte(`[{"number":1},{"number":2}]`))
	put(t, second, changed)
	for name, s := range map[string]*Store{"the replica that put it": second, "a third replica": New(testdb.Pool(t, url), 1<<20)} {
		if got := mustGet(t, s, changed); got.ETag != changed.ETag || !bytes.Equal(got.Body, changed.Body) {
			t.Errorf("%s read %s %q, want %s %q", name, got.ETag, got.Body, changed.ETag, changed.Body)
		}
	}
}

func TestMemoryServesWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t, template.Clone(t, "validators_outage"))
	s := New(pool, 1<<20)
	e := entry(1, "/repos/acme/widgets/pulls", []byte(`[]`))
	put(t, s, e)
	pool.Close()
	if got := mustGet(t, s, e); !reflect.DeepEqual(got, e) {
		t.Fatalf("Get from memory = %+v, want %+v", got, e)
	}
	never := entry(1, "/repos/acme/widgets/issues", []byte(`[]`))
	if _, ok, err := s.Get(context.Background(), never.Installation, never.Generation, never.Key); ok || err == nil {
		t.Fatalf("Get of a key memory lacks, with the database closed = %v, %v, want a miss that says why", ok, err)
	}
	if stored, err := s.Put(context.Background(), never); stored || err == nil {
		t.Fatalf("Put with the database closed = %v, %v, want not stored and its error", stored, err)
	}
	mustGet(t, s, never)

	alone := New(nil, 1<<20)
	put(t, alone, e)
	mustGet(t, alone, e)
}

func TestMemoryIsBoundedByBytes(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t, template.Clone(t, "validators_memory"))
	s := New(pool, 1<<20)
	var entries []Entry
	for i := range 10 {
		e := entry(1, "/repos/acme/widgets/pulls/"+string(rune('0'+i)), bytes.Repeat([]byte{byte('a' + i)}, 200<<10))
		put(t, s, e)
		entries = append(entries, e)
	}
	pool.Close()
	for i, e := range entries {
		_, ok, _ := s.Get(context.Background(), e.Installation, e.Generation, e.Key)
		if want := i >= 5; ok != want {
			t.Errorf("entry %d in memory = %v, want %v", i, ok, want)
		}
	}
	if used := s.memory.used(); used > 1<<20 {
		t.Fatalf("memory holds %d bytes, over its %d", used, 1<<20)
	}
}

func TestHeadersRoundTripInOrder(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_headers")
	first, second := New(testdb.Pool(t, url), 1<<20), New(testdb.Pool(t, url), 1<<20)
	e := entry(1, "/repos/acme/widgets/pulls", []byte(`[]`))
	e.Header["Link"] = []string{`<https://api.github.com/repositories/42/pulls?page=2>; rel="next"`, `<https://api.github.com/repositories/42/pulls?page=9>; rel="last"`}
	e.Header["Vary"] = []string{"Accept", "Authorization", "Cookie", "Accept-Encoding"}
	put(t, first, e)
	for name, s := range map[string]*Store{"memory": first, "the database": second} {
		got := mustGet(t, s, e)
		if !reflect.DeepEqual(got.Header, e.Header) {
			t.Errorf("from %s, the header = %v, want %v", name, got.Header, e.Header)
		}
		got.Header.Set("Vary", "changed by the caller")
		if again := mustGet(t, s, e); !reflect.DeepEqual(again.Header, e.Header) {
			t.Errorf("from %s, a caller's change to an answer's header reached the stored one: %v", name, again.Header)
		}
	}
}

// Rotation deletes generation 0's validators unused for seven days, so a read must mark its row used.
func TestAReadFromTheDatabaseTouchesItsValidator(t *testing.T) {
	t.Parallel()
	url := template.Clone(t, "validators_touch")
	pool := testdb.Pool(t, url)
	first, second := New(pool, 1<<20), New(testdb.Pool(t, url), 1<<20)
	e := entry(0, "/repos/acme/widgets/commits/main", []byte(`0123456789abcdef0123456789abcdef01234567`))
	put(t, first, e)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "update gateway.validators set used_at = now() - interval '8 days'"); err != nil {
		t.Fatal(err)
	}
	mustGet(t, second, e)
	var seconds int64
	if err := pool.QueryRow(ctx, "select extract(epoch from now() - used_at)::bigint from gateway.validators").Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	if age := time.Duration(seconds) * time.Second; age > time.Hour {
		t.Fatalf("after a read, the row was last used %s ago", age)
	}
}
