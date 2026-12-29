package filestest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
)

type Memory struct {
	mu      sync.Mutex
	objects map[string]memoryObject
	failure error
}

var _ files.Store = (*Memory)(nil)

type memoryObject struct {
	mime string
	body []byte
}

func NewMemory() *Memory {
	return &Memory{objects: map[string]memoryObject{}}
}

func (m *Memory) SetFailure(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failure = err
}

func (m *Memory) Put(_ context.Context, sha, mime string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failure != nil {
		return m.failure
	}
	if len(body) > files.MaxObjectSize {
		return fmt.Errorf("put file %s: %d bytes, limit %d", sha, len(body), files.MaxObjectSize)
	}
	if got := files.SHA256(body); got != sha {
		return fmt.Errorf("put file %s: the body's SHA-256 is %s", sha, got)
	}
	if _, held := m.objects[sha]; held {
		return nil
	}
	m.objects[sha] = memoryObject{mime: mime, body: append([]byte(nil), body...)}
	return nil
}

func (m *Memory) Get(_ context.Context, sha string) (*files.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failure != nil {
		return nil, m.failure
	}
	object, held := m.objects[sha]
	if !held {
		return nil, fmt.Errorf("get file %s: %w", sha, files.ErrNotFound)
	}
	body := append([]byte(nil), object.body...)
	size := int64(len(body))
	return &files.Object{Body: files.NewVerifyingReader(io.NopCloser(bytes.NewReader(body)), sha, size), Size: size}, nil
}

func (m *Memory) Healthy(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failure
}

func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.objects)
}

func (m *Memory) MIME(sha string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.objects[sha].mime
}

func (m *Memory) Delete(sha string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, sha)
}
