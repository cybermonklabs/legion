package queuetest

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
)

const (
	sqsRegion  = "us-east-1"
	sqsKey     = "intake-fixture-key"
	sqsSecret  = "intake-fixture-secret"
	sqsAddress = "https://sqs.us-east-1.amazonaws.com/000000000000/"
)

const sqsRequestHeader = "X-Fixture-Request"

// ErrSQSSendAccessDenied makes the stand-in reject a hooked SendMessage with HTTP 403 AccessDenied.
var ErrSQSSendAccessDenied = errors.New("access denied")

// NewSQS serves just the SQS message operations. The clock controls receipt
// expiry and may be advanced independently of the HTTP long poll: a receive
// that its client gave up takes no message after the client's call returned.
func NewSQS(t testing.TB, now func() time.Time, hook Hook) *Fixture {
	t.Helper()
	return newSQS(t, now, hook, true)
}

func newSQS(t testing.TB, now func() time.Time, hook Hook, longPoll bool) *Fixture {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	f := &Fixture{queues: make(map[string][2]string), hook: hook}
	store := &sqsFixture{now: now, queues: make(map[string][]*sqsFixtureMessage), fixture: f, longPoll: longPoll, givenUp: make(map[string]bool)}
	server := httptest.NewUnstartedServer(store)
	server.Config.SetKeepAlivesEnabled(false)
	server.Start()
	t.Cleanup(server.Close)
	f.env = []string{
		"AWS_REGION=" + sqsRegion,
		"AWS_ACCESS_KEY_ID=" + sqsKey,
		"AWS_SECRET_ACCESS_KEY=" + sqsSecret,
		"AWS_SESSION_TOKEN=",
		"AWS_ENDPOINT_URL_SQS=" + server.URL,
	}
	f.create = func(_ testing.TB, name string) [2]string {
		url := sqsAddress + name
		store.mu.Lock()
		store.queues[url] = nil
		store.mu.Unlock()
		return [2]string{url, url}
	}
	f.open = func(_ testing.TB, address string) queue.Queue {
		return queue.NewSQS(address, aws.Config{
			Region:       sqsRegion,
			Credentials:  credentials.NewStaticCredentialsProvider(sqsKey, sqsSecret, ""),
			BaseEndpoint: &server.URL,
			HTTPClient:   &http.Client{Transport: sqsClient{RoundTripper: server.Client().Transport, store: store}},
		})
	}
	return f
}

type sqsFixture struct {
	mu       sync.Mutex
	queues   map[string][]*sqsFixtureMessage
	next     uint64
	now      func() time.Time
	fixture  *Fixture
	longPoll bool
	givenUp  map[string]bool
}

type sqsClient struct {
	http.RoundTripper
	store *sqsFixture
}

func (c sqsClient) RoundTrip(r *http.Request) (*http.Response, error) {
	c.store.mu.Lock()
	c.store.next++
	id := strconv.FormatUint(c.store.next, 10)
	c.store.mu.Unlock()
	sent := r.Clone(r.Context())
	sent.Header.Set(sqsRequestHeader, id)
	answer, err := c.RoundTripper.RoundTrip(sent)
	if err != nil {
		c.store.mu.Lock()
		c.store.givenUp[id] = true
		c.store.mu.Unlock()
	}
	return answer, err
}

type sqsWireAttribute struct {
	DataType    string
	StringValue *string `json:",omitempty"`
	BinaryValue []byte  `json:",omitempty"`
}

type sqsWireRequest struct {
	QueueUrl                    string
	MessageBody                 string
	MessageAttributes           map[string]sqsWireAttribute
	MaxNumberOfMessages         int32
	MessageAttributeNames       []string
	MessageSystemAttributeNames []string
	WaitTimeSeconds             int32
	VisibilityTimeout           *int32
	ReceiptHandle               string
	id                          string
}

type sqsReceived struct {
	MessageId         string
	ReceiptHandle     string
	Body              string
	MD5OfBody         string
	MessageAttributes map[string]sqsWireAttribute `json:",omitempty"`
	Attributes        map[string]string           `json:",omitempty"`
}

type sqsFixtureMessage struct {
	message   sqsReceived
	visibleAt time.Time
}

func (s *sqsFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	operation, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), "AmazonSQS.")
	if !ok || r.Method != http.MethodPost {
		sqsError(w, "InvalidAction", "invalid SQS request")
		return
	}
	var req sqsWireRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		sqsError(w, "InvalidParameterValue", "invalid SQS request body")
		return
	}
	req.id = r.Header.Get(sqsRequestHeader)
	call := callRecord{
		operation:         operation,
		resource:          req.QueueUrl,
		maximum:           req.MaxNumberOfMessages,
		waitSeconds:       req.WaitTimeSeconds,
		visibilitySeconds: aws.ToInt32(req.VisibilityTimeout),
		attributeCount:    len(req.MessageAttributes),
		body:              strings.Clone(req.MessageBody[:min(64, len(req.MessageBody))]),
		id:                aws.ToString(req.MessageAttributes["id"].StringValue),
	}
	if err := s.fixture.record(r.Context(), call); err != nil {
		if operation == "SendMessage" && errors.Is(err, ErrSQSSendAccessDenied) {
			sqsErrorWithStatus(w, http.StatusForbidden, "AccessDenied", err.Error())
			return
		}
		sqsError(w, "InvalidParameterValue", err.Error())
		return
	}
	s.mu.Lock()
	_, exists := s.queues[req.QueueUrl]
	s.mu.Unlock()
	if !exists {
		sqsError(w, "AWS.SimpleQueueService.NonExistentQueue", "unknown SQS queue")
		return
	}
	switch operation {
	case "SendMessage":
		s.send(w, req)
	case "ReceiveMessage":
		s.receive(w, r.Context(), req)
	case "ChangeMessageVisibility", "DeleteMessage":
		s.settle(w, operation, req)
	default:
		sqsError(w, "AccessDenied", "fixture only allows message operations")
	}
}

func (s *sqsFixture) send(w http.ResponseWriter, req sqsWireRequest) {
	if req.MessageBody == "" || len(req.MessageAttributes) > 10 {
		sqsError(w, "InvalidParameterValue", "empty message body or too many message attributes")
		return
	}
	size := len(req.MessageBody)
	for name, attr := range req.MessageAttributes {
		value := aws.ToString(attr.StringValue)
		if len(value)+len(attr.BinaryValue) == 0 || strings.IndexFunc(value, rejectsSQSString) >= 0 {
			sqsError(w, "InvalidParameterValue", "invalid message attribute value")
			return
		}
		size += len(name) + len(attr.DataType) + len(value) + len(attr.BinaryValue)
	}
	if size > 1_048_576 {
		sqsError(w, "InvalidParameterValue", "message exceeds 1 MiB")
		return
	}
	digest := md5.Sum([]byte(req.MessageBody))
	checksum := hex.EncodeToString(digest[:])
	s.mu.Lock()
	s.next++
	id := strconv.FormatUint(s.next, 10)
	s.queues[req.QueueUrl] = append(s.queues[req.QueueUrl], &sqsFixtureMessage{
		message: sqsReceived{
			MessageId:         id,
			Body:              req.MessageBody,
			MD5OfBody:         checksum,
			MessageAttributes: req.MessageAttributes,
			Attributes:        map[string]string{"SentTimestamp": strconv.FormatInt(s.now().UnixMilli(), 10)},
		},
	})
	s.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]string{"MessageId": id, "MD5OfMessageBody": checksum})
}

func rejectsSQSString(r rune) bool {
	switch {
	case r == 9 || r == 10 || r == 13, r >= 32 && r <= 0xd7ff, r >= 0xe000 && r <= 0xfffd, r >= 0x10000:
		return false
	default:
		return true
	}
}

func (s *sqsFixture) receive(w http.ResponseWriter, ctx context.Context, req sqsWireRequest) {
	if req.MaxNumberOfMessages < 1 || req.MaxNumberOfMessages > 10 || req.WaitTimeSeconds < 0 || req.WaitTimeSeconds > 20 {
		sqsError(w, "InvalidParameterValue", "invalid message count or wait")
		return
	}
	wait := time.NewTimer(time.Duration(req.WaitTimeSeconds) * time.Second)
	defer wait.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		messages := s.take(req)
		if len(messages) != 0 || !s.longPoll || req.WaitTimeSeconds == 0 {
			_ = json.NewEncoder(w).Encode(struct{ Messages []sqsReceived }{messages})
			return
		}
		select {
		case <-wait.C:
			_ = json.NewEncoder(w).Encode(struct{}{})
			return
		case <-ctx.Done():
			return
		case <-poll.C:
		}
	}
}

func (s *sqsFixture) take(req sqsWireRequest) []sqsReceived {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.givenUp[req.id] {
		return nil
	}
	now := s.now()
	visibility := int32(30)
	if req.VisibilityTimeout != nil {
		visibility = *req.VisibilityTimeout
	}
	messages := make([]sqsReceived, 0, req.MaxNumberOfMessages)
	for _, stored := range s.queues[req.QueueUrl] {
		if stored.visibleAt.After(now) {
			continue
		}
		s.next++
		stored.message.ReceiptHandle = fmt.Sprintf("receipt-%d", s.next)
		stored.visibleAt = now.Add(time.Duration(visibility) * time.Second)
		msg := stored.message
		if !slices.Contains(req.MessageAttributeNames, "All") && !slices.Contains(req.MessageAttributeNames, ".*") {
			msg.MessageAttributes = nil
		}
		if !slices.Contains(req.MessageSystemAttributeNames, "All") && !slices.Contains(req.MessageSystemAttributeNames, "SentTimestamp") {
			msg.Attributes = nil
		}
		messages = append(messages, msg)
		if len(messages) == int(req.MaxNumberOfMessages) {
			break
		}
	}
	return messages
}

func (s *sqsFixture) settle(w http.ResponseWriter, operation string, req sqsWireRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	q := s.queues[req.QueueUrl]
	for i, stored := range q {
		if req.ReceiptHandle == "" || stored.message.ReceiptHandle != req.ReceiptHandle || !stored.visibleAt.After(now) {
			continue
		}
		if operation == "DeleteMessage" {
			s.queues[req.QueueUrl] = slices.Delete(q, i, i+1)
		} else {
			if req.VisibilityTimeout == nil || *req.VisibilityTimeout < 0 || *req.VisibilityTimeout > 43_200 {
				sqsError(w, "InvalidParameterValue", "invalid visibility timeout")
				return
			}
			stored.visibleAt = now.Add(time.Duration(*req.VisibilityTimeout) * time.Second)
		}
		_ = json.NewEncoder(w).Encode(struct{}{})
		return
	}
	sqsError(w, "ReceiptHandleIsInvalid", "receipt is not current")
}

func sqsError(w http.ResponseWriter, code, message string) {
	sqsErrorWithStatus(w, http.StatusBadRequest, code, message)
}

func sqsErrorWithStatus(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("X-Amzn-Errortype", code)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"__type": code, "message": message})
}
