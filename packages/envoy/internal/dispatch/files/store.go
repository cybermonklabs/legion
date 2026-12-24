package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"
)

const MaxObjectSize = 25 << 20

const (
	WriteTimeout  = 30 * time.Second
	OpenTimeout   = 30 * time.Second
	HealthTimeout = 2 * time.Second
)

var ErrNotFound = errors.New("file not found")

type Object struct {
	Body io.ReadCloser
	Size int64
}

type Store interface {
	Put(ctx context.Context, sha, mime string, body []byte) error
	Get(ctx context.Context, sha string) (*Object, error)
	Healthy(ctx context.Context) error
}

func Key(sha string) string {
	return "files/sha256/" + sha
}

func SHA256(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

type VerifyingReader struct {
	body   io.ReadCloser
	sha    string
	size   int64
	read   int64
	hash   hash.Hash
	buffer []byte
	held   []byte
	eof    bool
	err    error
}

func NewVerifyingReader(body io.ReadCloser, sha string, size int64) *VerifyingReader {
	return &VerifyingReader{body: body, sha: sha, size: size, hash: sha256.New(), buffer: make([]byte, 32<<10)}
}

const maxConsecutiveEmptyReads = 100

func (r *VerifyingReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	empties := 0
	for !r.eof && len(r.held) <= len(p) {
		n, err := r.body.Read(r.buffer)
		if n > 0 {
			empties = 0
			r.read += int64(n)
			if r.read > r.size {
				r.err = fmt.Errorf("object %s: body is longer than the %d bytes declared", r.sha, r.size)
				return 0, r.err
			}
			_, _ = r.hash.Write(r.buffer[:n])
			r.held = append(r.held, r.buffer[:n]...)
		}
		if errors.Is(err, io.EOF) {
			r.eof = true
			if r.read != r.size {
				r.err = fmt.Errorf("object %s: body ended after %d of %d bytes", r.sha, r.read, r.size)
				return 0, r.err
			}
			if got := hex.EncodeToString(r.hash.Sum(nil)); got != r.sha {
				r.err = fmt.Errorf("object %s reads back as %s (%d bytes)", r.sha, got, r.read)
				return 0, r.err
			}
		} else if err != nil {
			r.err = err
			return 0, err
		} else if n == 0 {
			empties++
			if empties >= maxConsecutiveEmptyReads {
				r.err = fmt.Errorf("object %s: %w", r.sha, io.ErrNoProgress)
				return 0, r.err
			}
		}
	}
	n := copy(p, r.held)
	r.held = r.held[n:]
	if r.eof && len(r.held) == 0 {
		return n, io.EOF
	}
	return n, nil
}

func (r *VerifyingReader) Close() error {
	return r.body.Close()
}

func Verify(ctx context.Context, store Store, sha string) error {
	object, err := store.Get(ctx, sha)
	if err != nil {
		return err
	}
	defer object.Body.Close()
	_, err = io.Copy(io.Discard, object.Body)
	return err
}

func ReadAll(ctx context.Context, store Store, sha string) ([]byte, error) {
	object, err := store.Get(ctx, sha)
	if err != nil {
		return nil, err
	}
	defer object.Body.Close()
	body := make([]byte, 0, object.Size)
	buffer := make([]byte, 32<<10)
	for {
		n, err := object.Body.Read(buffer)
		body = append(body, buffer[:n]...)
		if errors.Is(err, io.EOF) {
			return body, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
