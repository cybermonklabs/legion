// Package validators keeps GitHub's validators for the gateway's reads.
package validators

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
)

const MaxBody = 2 << 20

type Key [32]byte

func KeyOf(host, method, path, canonicalQuery, accept, apiVersion string) Key { return Key{} }

type Entry struct {
	Installation, Generation int64
	Key                      Key
	ETag, LastModified       string
	Status                   int
	Header                   http.Header
	Accepted                 string
	Repository               string
	Body                     []byte
}

type memory struct{}

func (m *memory) used() int64 { return 0 }

type Store struct{ memory *memory }

func New(pool *pgxpool.Pool, memoryBytes int64) *Store { return &Store{memory: &memory{}} }

func (s *Store) Get(ctx context.Context, installation, generation int64, k Key) (Entry, bool, error) {
	return Entry{}, false, nil
}

func (s *Store) Put(ctx context.Context, e Entry) (bool, error) { return false, nil }
