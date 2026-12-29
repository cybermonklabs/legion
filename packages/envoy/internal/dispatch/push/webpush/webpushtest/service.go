package webpushtest

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

type Subscription struct {
	Endpoint string
	P256dh   []byte
	Auth     []byte
}

type Request struct {
	Endpoint  string
	Header    http.Header
	Plaintext []byte
	Err       error
}

type receiver struct {
	key  *ecdh.PrivateKey
	auth [16]byte
}

type Service struct {
	server *httptest.Server

	mu       sync.Mutex
	status   int
	devices  map[string]receiver
	requests []Request
}

func New(t testing.TB) *Service {
	t.Helper()
	s := &Service{status: http.StatusCreated, devices: make(map[string]receiver)}
	s.server = httptest.NewServer(http.HandlerFunc(s.receive))
	t.Cleanup(s.server.Close)
	return s
}

func (s *Service) URL() string          { return s.server.URL }
func (s *Service) Client() *http.Client { return s.server.Client() }

func (s *Service) Subscribe(t testing.TB) Subscription {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var auth [16]byte
	_, _ = rand.Read(auth[:])
	s.mu.Lock()
	path := "/push/" + strconv.Itoa(len(s.devices)+1)
	s.devices[path] = receiver{key: key, auth: auth}
	s.mu.Unlock()
	return Subscription{Endpoint: s.URL() + path, P256dh: key.PublicKey().Bytes(), Auth: auth[:]}
}

// Rekey changes the registered keys at endpoint and returns that device's subscription.
func (s *Service) Rekey(t testing.TB, endpoint string, newKey, newAuth bool) Subscription {
	t.Helper()
	path := strings.TrimPrefix(endpoint, s.URL())
	s.mu.Lock()
	defer s.mu.Unlock()
	device, subscribed := s.devices[path]
	if !subscribed {
		t.Fatalf("no device is subscribed at %s", path)
	}
	if newKey {
		key, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		device.key = key
	}
	if newAuth {
		_, _ = rand.Read(device.auth[:])
	}
	s.devices[path] = device
	return Subscription{Endpoint: endpoint, P256dh: device.key.PublicKey().Bytes(), Auth: device.auth[:]}
}

func (s *Service) SetStatus(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = code
}

func (s *Service) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, len(s.requests))
	for i, req := range s.requests {
		req.Header = req.Header.Clone()
		req.Plaintext = bytes.Clone(req.Plaintext)
		out[i] = req
	}
	return out
}

func (s *Service) receive(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	device, subscribed := s.devices[r.URL.Path]
	status := s.status
	s.mu.Unlock()

	record := Request{Endpoint: s.URL() + r.URL.RequestURI(), Header: r.Header.Clone()}
	switch {
	case r.Method != http.MethodPost:
		record.Err = fmt.Errorf("want POST, got %s", r.Method)
		status = http.StatusMethodNotAllowed
	case !subscribed:
		record.Err = errors.New("unknown subscription")
		status = http.StatusNotFound
	case r.Header.Get("Content-Encoding") != "aes128gcm":
		record.Err = errors.New("want aes128gcm content encoding")
		status = http.StatusUnsupportedMediaType
	case r.Header.Get("TTL") == "":
		record.Err = errors.New("missing TTL")
		status = http.StatusBadRequest
	case !validTopics(r.Header.Values("Topic")):
		record.Err = errors.New("invalid Topic")
		status = http.StatusBadRequest
	default:
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err == nil {
			record.Plaintext, err = device.decrypt(body)
		}
		if err != nil {
			record.Err = err
			status = http.StatusBadRequest
		}
	}
	s.mu.Lock()
	s.requests = append(s.requests, record)
	s.mu.Unlock()
	w.WriteHeader(status)
}

func validTopics(values []string) bool {
	return len(values) == 0 || len(values) == 1 && topicPattern.MatchString(values[0])
}

func (r receiver) decrypt(body []byte) ([]byte, error) {
	const headerSize = 86
	if len(body) < headerSize+17 || body[20] != 65 {
		return nil, errors.New("invalid aes128gcm header or record")
	}
	if uint32(len(body)-headerSize) >= binary.BigEndian.Uint32(body[16:20]) {
		return nil, errors.New("expected one final aes128gcm record")
	}
	public, err := ecdh.P256().NewPublicKey(body[21:headerSize])
	if err != nil {
		return nil, err
	}
	shared, err := r.key.ECDH(public)
	if err != nil {
		return nil, err
	}
	info := "WebPush: info\x00" + string(r.key.PublicKey().Bytes()) + string(body[21:headerSize])
	ikm, err := hkdf.Key(sha256.New, shared, r.auth[:], info, 32)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plaintext, err := gcm.Open(nil, nonce, body[headerSize:], nil)
	if err != nil {
		return nil, err
	}
	plaintext = bytes.TrimRight(plaintext, "\x00")
	if len(plaintext) == 0 || plaintext[len(plaintext)-1] != 2 {
		return nil, errors.New("invalid final record delimiter")
	}
	return plaintext[:len(plaintext)-1], nil
}
