package delivery

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/semaphore"
)

// Route identifies the webhook handler that receives the stored request.
type Route string

const (
	GitHub Route = "github"
	Slack  Route = "slack"
)

func Routes() []Route { return []Route{GitHub, Slack} }

// Lane identifies one of the queues that holds requests awaiting delivery.
type Lane string

const (
	LaneCI    Lane = "ci"
	LaneOther Lane = "other"
)

// LaneOf routes GitHub events whose handlers write to the CI record.
func LaneOf(route Route, event string) Lane {
	if route == GitHub {
		switch event {
		case "check_run", "check_suite", "status", "workflow_job", "workflow_run":
			return LaneCI
		}
	}
	return LaneOther
}

const (
	AttrID       = "id"
	AttrEvent    = "event"
	AttrRoute    = "route"
	AttrReceived = "received"
	AttrFailure  = "failure"
)

const attrRetryGeneration = "retry_generation"

const (
	FailureUnreadable    = "unreadable_delivery"
	FailureSetAside      = "operator_set_aside"
	FailureCITooOld      = "ci_too_old"
	FailureBadRequest    = "http_400"
	FailureTooLarge      = "http_413"
	FailureUnprocessable = "http_422"
	FailureRetryExpired  = "retry_time_exceeded"
)

// IsFailureReason reports whether the reader can write this reason on a failed delivery.
func IsFailureReason(reason string) bool {
	switch reason {
	case FailureUnreadable, FailureSetAside, FailureCITooOld, FailureBadRequest,
		FailureTooLarge, FailureUnprocessable, FailureRetryExpired:
		return true
	default:
		return false
	}
}

const (
	githubEventHeader    = "X-GitHub-Event"
	githubDeliveryHeader = "X-GitHub-Delivery"
	maxAttributeBytes    = 1024
	maxHeaderBlockBytes  = 2 * http.DefaultMaxHeaderBytes
	spilledHeader        = "@"
	headerSubfield       = "EH"
	maxExtraChunkBytes   = 65535 - 4
)

// KeptHeaders lists the only HTTP header fields that survive queue storage.
func KeptHeaders() []string {
	return []string{
		githubEventHeader,
		githubDeliveryHeader,
		"X-GitHub-Hook-ID",
		"X-GitHub-Hook-Installation-Target-Type",
		"X-GitHub-Hook-Installation-Target-ID",
		"Content-Type",
	}
}

// Stored is the original webhook request and the time the receiver first took it.
type Stored struct {
	Route    Route
	Header   http.Header
	Body     []byte
	Received time.Time
}

// Message holds a gzip body and the attributes used by either cloud queue.
type Message struct {
	Data       []byte
	Attributes map[string]string

	// EnqueuedAt comes from the provider when a stored message is taken.
	EnqueuedAt time.Time
}

// ForResend prepares a work message with a fresh retry generation.
// It copies the attributes and retains the body, original delivery ID and receipt time.
func (m Message) ForResend() Message {
	attrs := make(map[string]string, len(m.Attributes)+1)
	maps.Copy(attrs, m.Attributes)
	delete(attrs, AttrFailure)
	attrs[attrRetryGeneration] = rand.Text()
	m.Attributes = attrs
	m.EnqueuedAt = time.Time{}
	return m
}

// RetryGeneration identifies one retry history across redeliveries of a work message.
// It is empty when the message has no resend generation.
func (m Message) RetryGeneration() string {
	return m.Attributes[attrRetryGeneration]
}

// ErrUnreadable identifies messages whose stored request could not be recovered.
var ErrUnreadable = errors.New("intake delivery: not a stored delivery")

// ID returns the sender's exact ID, or a stable receipt token derived from the body.
func (s Stored) ID() string {
	id, _ := s.senderAndEvent()
	return s.idOrBodyToken(id)
}

// Event returns the GitHub event header or Slack's top-level event type.
func (s Stored) Event() string {
	_, event := s.senderAndEvent()
	return event
}

func (s Stored) idOrBodyToken(id string) string {
	if id != "" {
		return id
	}
	sum := sha256.Sum256(s.Body)
	return "body" + hex.EncodeToString(sum[:14])
}

func (s Stored) senderAndEvent() (id, event string) {
	switch s.Route {
	case GitHub:
		return firstHeader(s.Header, githubDeliveryHeader), firstHeader(s.Header, githubEventHeader)
	case Slack:
		var payload map[string]json.RawMessage
		if json.Unmarshal(s.Body, &payload) == nil {
			_ = json.Unmarshal(payload["event_id"], &id)
			_ = json.Unmarshal(payload["type"], &event)
		}
	}
	return id, event
}

func firstHeader(h http.Header, name string) string {
	values, _ := headerValues(h, name)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func headerValues(h http.Header, name string) ([]string, bool) {
	canonical := http.CanonicalHeaderKey(name)
	values, present := h[canonical]
	var variants []string
	for key := range h {
		if key != canonical && strings.EqualFold(key, name) {
			variants = append(variants, key)
		}
	}
	slices.Sort(variants)
	for _, key := range variants {
		if !present {
			values, present = h[key], true
			continue
		}
		values = slices.Concat(values, h[key])
	}
	return values, present
}

// LogID keeps short printable sender IDs and hashes IDs that are long or contain unsafe bytes.
func LogID(id string) string {
	return boundedHint(id, 128)
}

func attributeHint(value string) string {
	if value == "" {
		return "?"
	}
	return boundedHint(value, maxAttributeBytes)
}

func boundedHint(value string, maxBytes int) string {
	if len(value) <= maxBytes && strings.IndexFunc(value, func(c rune) bool { return c < '!' || c > '~' }) == -1 {
		return value
	}
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Message encodes the body as gzip. Header values too large for an attribute
// go in gzip extra fields so a standard gzip reader still returns the exact body.
func (s Stored) Message() Message {
	id, event := s.senderAndEvent()
	attrs := map[string]string{
		AttrRoute:    string(s.Route),
		AttrID:       attributeHint(s.idOrBodyToken(id)),
		AttrEvent:    attributeHint(event),
		AttrReceived: s.Received.UTC().Format(time.RFC3339Nano),
	}
	var spilled map[string][][]byte
	for _, name := range KeptHeaders() {
		values, present := headerValues(s.Header, name)
		if !present {
			continue
		}
		var raw [][]byte
		if values != nil {
			raw = make([][]byte, len(values))
			for i, value := range values {
				raw[i] = []byte(value)
			}
		}
		encoded, _ := json.Marshal(raw)
		if len(encoded) <= maxAttributeBytes {
			attrs[name] = string(encoded)
			continue
		}
		if spilled == nil {
			spilled = make(map[string][][]byte)
		}
		attrs[name], spilled[name] = spilledHeader, raw
	}

	var data bytes.Buffer
	w := gzip.NewWriter(&data)
	if spilled != nil {
		encoded, _ := json.Marshal(spilled)
		var compressed bytes.Buffer
		w.Reset(&compressed)
		_, _ = w.Write(encoded)
		_ = w.Close()
		for chunk := range slices.Chunk(compressed.Bytes(), maxExtraChunkBytes) {
			w.Reset(&data)
			w.Extra = append(binary.LittleEndian.AppendUint16([]byte(headerSubfield), uint16(len(chunk))), chunk...)
			_ = w.Close()
		}
		w.Reset(&data)
	}
	_, _ = w.Write(s.Body)
	_ = w.Close()
	return Message{Data: data.Bytes(), Attributes: attrs}
}

// Read reconstructs the request without changing the bytes or attributes a caller may need to forward.
func Read(m Message) (Stored, error) {
	return read(m, func(body io.Reader, limit int64) ([]byte, error) {
		return io.ReadAll(io.LimitReader(body, limit+1))
	})
}

// ReadBudgeted reserves space for the decoded body until the caller releases it.
func ReadBudgeted(ctx context.Context, m Message, budget *semaphore.Weighted) (Stored, func(), error) {
	var release func()
	stored, err := read(m, func(body io.Reader, limit int64) ([]byte, error) {
		// The last gzip trailer declares the decoded size. Check the actual body
		// against it before handing the reserved buffer to the caller.
		size := int64(binary.LittleEndian.Uint32(m.Data[len(m.Data)-4:]))
		if size > limit {
			return nil, errors.New("uncompressed body exceeds the route limit")
		}
		if err := budget.Acquire(ctx, size); err != nil {
			return nil, err
		}
		release = func() { budget.Release(size) }
		data := make([]byte, size)
		if _, err := io.ReadFull(body, data); err != nil {
			return nil, err
		}
		var extra [1]byte
		if _, err := io.ReadFull(body, extra[:]); err != io.EOF {
			if err == nil {
				return nil, errors.New("uncompressed body exceeds its gzip size")
			}
			return nil, err
		}
		return data, nil
	})
	if err != nil {
		if release != nil {
			release()
		}
		return Stored{}, nil, err
	}
	return stored, release, nil
}

func read(m Message, decode func(io.Reader, int64) ([]byte, error)) (Stored, error) {
	route := Route(m.Attributes[AttrRoute])
	var limit int64
	switch route {
	case GitHub:
		limit = 25 << 20
	case Slack:
		limit = 1 << 20
	default:
		return Stored{}, fmt.Errorf("%w: unknown route", ErrUnreadable)
	}
	received, err := time.Parse(time.RFC3339Nano, m.Attributes[AttrReceived])
	if err != nil || received.IsZero() {
		return Stored{}, fmt.Errorf("%w: invalid received time", ErrUnreadable)
	}
	body, overflow, err := readBody(m.Data, limit, decode)
	if err != nil {
		return Stored{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	header, err := readHeaders(m.Attributes, overflow)
	if err != nil {
		return Stored{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return Stored{Route: route, Header: header, Body: body, Received: received.UTC()}, nil
}

func readBody(data []byte, limit int64, decode func(io.Reader, int64) ([]byte, error)) (body, overflow []byte, err error) {
	input := bytes.NewReader(data)
	r, err := gzip.NewReader(input)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	for len(r.Extra) != 0 {
		extra := r.Extra
		if len(extra) <= 4 || string(extra[:2]) != headerSubfield || int(binary.LittleEndian.Uint16(extra[2:4])) != len(extra)-4 {
			return nil, nil, errors.New("invalid gzip header field")
		}
		if len(overflow)+len(extra)-4 > maxHeaderBlockBytes {
			return nil, nil, errors.New("compressed header block exceeds the limit")
		}
		r.Multistream(false)
		var probe [1]byte
		if n, err := r.Read(probe[:]); n != 0 || err != io.EOF {
			return nil, nil, errors.New("gzip header member must have an empty body")
		}
		overflow = append(overflow, extra[4:]...)
		if err := r.Reset(input); err != nil {
			return nil, nil, err
		}
	}
	r.Multistream(false)
	body, err = decode(r, limit)
	if err != nil {
		return nil, nil, err
	}
	if int64(len(body)) > limit {
		return nil, nil, errors.New("uncompressed body exceeds the route limit")
	}
	if input.Len() != 0 {
		return nil, nil, errors.New("unexpected data after gzip body")
	}
	return body, overflow, nil
}

func readHeaders(attrs map[string]string, overflow []byte) (http.Header, error) {
	var spilled map[string][][]byte
	if len(overflow) != 0 {
		r, err := gzip.NewReader(bytes.NewReader(overflow))
		if err != nil {
			return nil, errors.New("invalid compressed header block")
		}
		encoded, err := io.ReadAll(io.LimitReader(r, maxHeaderBlockBytes+1))
		_ = r.Close()
		if err != nil || len(encoded) > maxHeaderBlockBytes || json.Unmarshal(encoded, &spilled) != nil || len(spilled) == 0 {
			return nil, errors.New("invalid compressed header block")
		}
	}

	header := make(http.Header)
	for _, name := range KeptHeaders() {
		value, exists := attrs[name]
		if !exists {
			continue
		}
		var raw [][]byte
		if value == spilledHeader {
			var ok bool
			raw, ok = spilled[name]
			if !ok {
				return nil, fmt.Errorf("missing stored %s values", name)
			}
			delete(spilled, name)
		} else {
			if len(value) > maxAttributeBytes {
				return nil, fmt.Errorf("stored %s attribute exceeds the limit", name)
			}
			if json.Unmarshal([]byte(value), &raw) != nil {
				return nil, fmt.Errorf("invalid stored %s values", name)
			}
		}
		var values []string
		if raw != nil {
			values = make([]string, len(raw))
			for i, v := range raw {
				values[i] = string(v)
			}
		}
		header[http.CanonicalHeaderKey(name)] = values
	}
	if len(spilled) != 0 {
		return nil, errors.New("unreferenced stored header values")
	}
	return header, nil
}
