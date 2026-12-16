// Package validators keeps GitHub's validators of the gateway's reads (ETag, Last-Modified) with
// the answer each one replays, so that any replica can revalidate a read another replica made.
// A JSON validator answers 304 only to the Authorization text that received it, so a validator is
// keyed by its installation and the generation of the token that received it, and dies with that
// generation; generation 0 holds the validators that cross tokens.
package validators

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MaxBody is the largest body kept with a validator.
const MaxBody = 2 << 20

// Key names a request: its host, method, path, canonical query, canonical Accept and API version.
type Key [32]byte

// KeyOf is the key of a request. Each part is written with its length, so no two requests that
// differ only where one part ends and the next begins share a key.
func KeyOf(host, method, path, canonicalQuery, accept, apiVersion string) Key {
	digest := sha256.New()
	for _, part := range []string{host, method, path, canonicalQuery, accept, apiVersion} {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		digest.Write(length[:])
		digest.Write([]byte(part))
	}
	var key Key
	digest.Sum(key[:0])
	return key
}

// Entry is one validator and the answer it replays.
type Entry struct {
	Installation, Generation int64
	Key                      Key
	ETag, LastModified       string
	Status                   int
	Header                   http.Header
	Accepted                 string // X-Accepted-GitHub-Permissions the answer was made under
	Repository               string // "owner/name" the answer is of, "" for none
	Body                     []byte // shared with the store: a caller must not change it
}

// Store keeps validators in Postgres, shared by every replica, and the most recently used of them
// in memory, which keeps serving while the database is unreachable.
type Store struct {
	pool   *pgxpool.Pool
	memory *memory
}

// New keeps validators in pool's gateway.validators and up to memoryBytes of them in memory. A nil
// pool keeps them in memory alone.
func New(pool *pgxpool.Pool, memoryBytes int64) *Store {
	return &Store{pool: pool, memory: newMemory(memoryBytes)}
}

// Get answers the validator of k under the installation's token generation, from memory or else
// from Postgres, where the read marks it used. A miss with no error is a validator nobody stored;
// an error says the database could not be read.
func (s *Store) Get(ctx context.Context, installation, generation int64, k Key) (Entry, bool, error) {
	id := id{installation, generation, k}
	if e, ok := s.memory.get(id); ok {
		return e, true, nil
	}
	if s.pool == nil {
		return Entry{}, false, nil
	}
	e := Entry{Installation: installation, Generation: generation, Key: k}
	var header []byte
	err := s.pool.QueryRow(ctx, `update gateway.validators set used_at = now()
		where installation_id = $1 and generation = $2 and key = $3
		returning coalesce(etag, ''), coalesce(last_modified, ''), status, header, coalesce(accepted, ''), coalesce(repository, ''), body`,
		installation, generation, k[:]).Scan(&e.ETag, &e.LastModified, &e.Status, &header, &e.Accepted, &e.Repository, &e.Body)
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("validators: read: %w", err)
	}
	if err := json.Unmarshal(header, &e.Header); err != nil {
		return Entry{}, false, fmt.Errorf("validators: read the header of a stored validator: %w", err)
	}
	s.memory.put(id, e)
	e.Header = e.Header.Clone()
	return e, true, nil
}

// Put stores e. It refuses a body over MaxBody. stored is false when the key already holds the
// same validator, which another replica stored first, and that row is left as it is; a different
// validator for the key, from a resource that changed, replaces the stored one. While the database
// is unreachable, e is kept in memory alone and the error says so.
func (s *Store) Put(ctx context.Context, e Entry) (stored bool, err error) {
	if len(e.Body) > MaxBody {
		return false, fmt.Errorf("validators: a body of %d bytes is over the %d bytes kept", len(e.Body), MaxBody)
	}
	e.Header = e.Header.Clone()
	id := id{e.Installation, e.Generation, e.Key}
	if s.pool == nil {
		s.memory.put(id, e)
		return true, nil
	}
	header, err := json.Marshal(e.Header)
	if err != nil {
		return false, fmt.Errorf("validators: write the header: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `insert into gateway.validators
		(installation_id, generation, key, etag, last_modified, status, header, accepted, repository, body)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (installation_id, generation, key) do update set
			etag = excluded.etag, last_modified = excluded.last_modified, status = excluded.status,
			header = excluded.header, accepted = excluded.accepted, repository = excluded.repository,
			body = excluded.body, stored_at = now(), used_at = now()
		where (validators.etag, validators.last_modified) is distinct from (excluded.etag, excluded.last_modified)`,
		e.Installation, e.Generation, e.Key[:], e.ETag, e.LastModified, e.Status, header, e.Accepted, e.Repository, e.Body)
	if err != nil {
		s.memory.put(id, e)
		return false, fmt.Errorf("validators: write: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// The stored row is the one every replica reads; memory follows it at the next Get.
		s.memory.remove(id)
		return false, nil
	}
	s.memory.put(id, e)
	return true, nil
}
