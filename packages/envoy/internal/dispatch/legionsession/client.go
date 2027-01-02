// Package legionsession connects Dispatch's model features to the Legion harness.
package legionsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
)

const connectBound = 2 * time.Second

// Client controls workspace-free Dispatch sessions. Cancel requests turn cancellation,
// not session closure. Its success says only that the notification was sent.
type Client interface {
	Start(context.Context, StartRequest) (uuid.UUID, error)
	Prompt(context.Context, uuid.UUID, Input) (string, error)
	Submit(context.Context, uuid.UUID, Input) (int64, bool, error)
	Follow(context.Context, uuid.UUID, int64, func(Update) error) error
	BTW(context.Context, uuid.UUID, BTWQuestion) (legionacp.BTWResult, error)
	Cancel(context.Context, uuid.UUID) error
	Close(context.Context, uuid.UUID, string) error
}

// Settings names the local ACP listener, the caller's token file, and the Dispatch MCP endpoint.
// URL is tcp://<loopback-address>:<port>; it is not an HTTP URL.
type Settings struct {
	URL, TokenFile, MCPURL string
}

// StartRequest holds a run's immutable definition and, when MCP is configured, its run grant.
type StartRequest struct {
	Run                                 uuid.UUID
	Definition, Name, Bearer, BudgetKey string
	CreationAttempt                     uuid.UUID
}

// Input requires a delivery ID that the caller retains across retries.
// Prompt always wakes the session; Wake applies only to Submit.
type Input struct {
	DeliveryID, Text string
	Wake             bool
	Source           string
	AnswerOrigin     *listenerwire.AnswerOrigin
}

var (
	ErrQuarantined  = errors.New("the harness set the session aside")
	ErrDisconnected = errors.New("the harness connection ended")
)

// Refusal is a rejection sent by the harness. Code is the stable Agent Client
// Protocol extension code, without server detail that may include request data.
type Refusal struct {
	Method, Code string
}

func (e *Refusal) Error() string { return fmt.Sprintf("harness %s refused: %s", e.Method, e.Code) }

// ACPClient uses one authenticated connection per operation, so a slow follower
// cannot delay another run's prompt, retry, or cancellation.
type ACPClient struct {
	address, tokenFile, mcpURL string
}

var _ Client = (*ACPClient)(nil)

// ValidateURL checks the local transport boundary without opening a connection.
func ValidateURL(raw string) error {
	_, err := gatewayAddress(raw)
	return err
}

func gatewayAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "tcp" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("harness URL must be tcp://<loopback-address>:<port>")
	}
	host, port, err := net.SplitHostPort(u.Host)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 || !net.ParseIP(host).IsLoopback() {
		return "", errors.New("harness URL must name a numeric loopback address and port")
	}
	return u.Host, nil
}

func New(s Settings) (*ACPClient, error) {
	address, err := gatewayAddress(s.URL)
	if err != nil {
		return nil, err
	}
	if s.TokenFile == "" {
		return nil, errors.New("harness caller token file is required")
	}
	if s.MCPURL != "" {
		m, err := url.Parse(s.MCPURL)
		if err != nil || (m.Scheme != "http" && m.Scheme != "https") || m.Hostname() == "" || m.User != nil || m.Fragment != "" || m.RawQuery != "" || m.ForceQuery {
			return nil, errors.New("Dispatch MCP URL must name an HTTP endpoint without user information, query, or fragment")
		}
	}
	return &ACPClient{address: address, tokenFile: s.TokenFile, mcpURL: s.MCPURL}, nil
}

func (c *ACPClient) Start(ctx context.Context, req StartRequest) (uuid.UUID, error) {
	if req.Run == uuid.Nil || req.Definition == "" {
		return uuid.Nil, errors.New("start requires a run ID and agent definition")
	}
	if (req.Bearer != "") != (c.mcpURL != "") {
		return uuid.Nil, errors.New("start requires both the Dispatch MCP endpoint and run grant, or neither")
	}
	name := req.Name
	if name == "" {
		name = "dispatch"
	}
	p := acp.NewSessionRequest{Cwd: "/"}
	p.Meta = acp.Meta{
		legionacp.KeyWorkspace:       json.RawMessage("null"),
		legionacp.KeyDeliveryID:      jsonValue("run:" + req.Run.String()),
		legionacp.KeyAgentDefinition: jsonValue(legionacp.AgentDefinition{Name: name, Body: req.Definition}),
	}
	if req.BudgetKey != "" {
		p.Meta[legionacp.KeyBudgetKey] = jsonValue(req.BudgetKey)
	}
	if req.CreationAttempt != uuid.Nil {
		p.Meta[legionacp.KeyCreationAttempt] = jsonValue(req.CreationAttempt.String())
	}
	if c.mcpURL != "" {
		p.McpServers = []acp.McpServer{{Http: &acp.McpServerHttpInline{
			Name: "dispatch", Type: "http", Url: c.mcpURL, Headers: []acp.HttpHeader{{Name: "Authorization", Value: "Bearer " + req.Bearer}},
		}}}
	}
	ctx, cancel := context.WithTimeout(ctx, connectBound)
	defer cancel()
	resp, err := request[acp.NewSessionResponse](ctx, c, acp.AgentMethodSessionNew, p)
	if err != nil {
		return uuid.Nil, err
	}
	sid, err := uuid.Parse(string(resp.SessionId))
	if err != nil || sid == uuid.Nil {
		return uuid.Nil, errors.New("harness returned an invalid session ID")
	}
	return sid, nil
}

func (c *ACPClient) Prompt(ctx context.Context, sid uuid.UUID, in Input) (string, error) {
	if err := checkInput(sid, in); err != nil {
		return "", err
	}
	p := acp.PromptRequest{
		SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock(in.Text)},
		Meta: acp.Meta{legionacp.KeyDeliveryID: jsonValue(in.DeliveryID)},
	}
	resp, err := request[acp.PromptResponse](ctx, c, acp.AgentMethodSessionPrompt, p)
	if err != nil {
		return "", err
	}
	return string(resp.StopReason), nil
}

// Submit returns the committed receipt even when the session is quarantined.
// In that case the error is ErrQuarantined: the input is queued, not runnable.
func (c *ACPClient) Submit(ctx context.Context, sid uuid.UUID, in Input) (int64, bool, error) {
	if err := checkInput(sid, in); err != nil {
		return 0, false, err
	}
	p := legionacp.SubmitParams{SessionID: sid.String(), DeliveryID: in.DeliveryID,
		Prompt: []acp.ContentBlock{acp.TextBlock(in.Text)}, Wake: &in.Wake, Source: in.Source, AnswerOrigin: in.AnswerOrigin}
	ctx, cancel := context.WithTimeout(ctx, connectBound)
	defer cancel()
	resp, err := request[legionacp.SubmitResult](ctx, c, legionacp.MethodSubmit, p)
	if err == nil && resp.QuarantineReason != "" {
		err = quarantined(resp.QuarantineReason)
	}
	return resp.Seq, resp.Dup, err
}

// Close requests permanent session closure. The caller retains deliveryID
// across retries. A nil error confirms a committed request or an already-ended
// session, not that a newly committed request has been applied by the driver.
func (c *ACPClient) Close(ctx context.Context, sid uuid.UUID, deliveryID string) error {
	if sid == uuid.Nil || deliveryID == "" {
		return errors.New("close requires a session ID and delivery ID")
	}
	ctx, cancel := context.WithTimeout(ctx, connectBound)
	defer cancel()
	resp, err := request[legionacp.Committed](ctx, c, legionacp.MethodClose, legionacp.CloseParams{
		SessionID: sid.String(), DeliveryID: deliveryID,
	})
	if err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) && refusal.Code == legionacp.ErrSessionEnded {
			return nil
		}
		return err
	}
	if resp.Seq <= 0 {
		return errors.New("harness did not return a committed close receipt")
	}
	if resp.QuarantineReason != "" {
		return quarantined(resp.QuarantineReason)
	}
	return nil
}

func (c *ACPClient) Cancel(ctx context.Context, sid uuid.UUID) error {
	if sid == uuid.Nil {
		return errors.New("cancel requires a session ID")
	}
	ctx, cancel := context.WithTimeout(ctx, connectBound)
	defer cancel()
	p, err := c.connect(ctx, ignoreNotification)
	if err != nil {
		return err
	}
	defer p.close()
	// A new notification gets a new delivery ID at the gateway. Do not replay one
	// whose result is ambiguous: the next turn might already have started.
	err = p.rpc.SendNotification(ctx, acp.AgentMethodSessionCancel, acp.CancelNotification{SessionId: acp.SessionId(sid.String())})
	return p.error(ctx, acp.AgentMethodSessionCancel, err)
}

func checkInput(sid uuid.UUID, in Input) error {
	if sid == uuid.Nil || in.DeliveryID == "" || in.Text == "" {
		return errors.New("input requires a session ID, delivery ID, and text")
	}
	return nil
}

func quarantined(reason string) error { return fmt.Errorf("%w: %s", ErrQuarantined, reason) }

// Only the methods that carry stable create or delivery keys use request.
func request[T any](ctx context.Context, c *ACPClient, method string, params any) (result T, err error) {
	for range 2 {
		var p peer
		p, err = c.connect(ctx, ignoreNotification)
		if err == nil {
			result, err = acp.SendRequest[T](p.rpc, ctx, method, params)
			err = p.error(ctx, method, err)
			p.close()
		}
		if !errors.Is(err, ErrDisconnected) || ctx.Err() != nil {
			break
		}
	}
	return result, err
}

type peer struct {
	rpc   *acp.Connection
	close func()
}

func (c *ACPClient) connect(ctx context.Context, handler acp.MethodHandler) (peer, error) {
	if err := ctx.Err(); err != nil {
		return peer{}, err
	}
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return peer{}, fmt.Errorf("read harness caller token: %w", err)
	}
	value := strings.TrimSpace(string(token))
	if value == "" {
		return peer{}, errors.New("harness caller token file is empty")
	}
	handshake, cancel := context.WithTimeout(ctx, connectBound)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(handshake, "tcp", c.address)
	if err != nil {
		if handshake.Err() != nil {
			return peer{}, handshake.Err()
		}
		return peer{}, fmt.Errorf("%w: dial harness: %v", ErrDisconnected, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	p := peer{rpc: acp.NewConnection(handler, conn, conn), close: func() { stop(); _ = conn.Close() }}
	readyBy, _ := handshake.Deadline()
	_ = conn.SetDeadline(readyBy)
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	init.ClientCapabilities.Meta = acp.Meta{legionacp.KeyExtensions: jsonValue(struct {
		Version int `json:"version"`
	}{legionacp.Version})}
	if err := p.rpc.SendRequestNoResult(handshake, acp.AgentMethodInitialize, init); err != nil {
		err = p.error(handshake, acp.AgentMethodInitialize, err)
		p.close()
		return peer{}, err
	}
	auth := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken, Meta: acp.Meta{legionacp.KeyToken: jsonValue(value)}}
	if err := p.rpc.SendRequestNoResult(handshake, acp.AgentMethodAuthenticate, auth); err != nil {
		// Do not surface authentication errors that may include request metadata.
		err = p.error(handshake, acp.AgentMethodAuthenticate, err)
		p.close()
		if errors.Is(err, ErrDisconnected) || handshake.Err() != nil {
			return peer{}, err
		}
		return peer{}, errors.New("harness refused the caller token")
	}
	_ = conn.SetDeadline(time.Time{})
	return p, nil
}

func (p peer) error(ctx context.Context, method string, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var rpcErr *acp.RequestError
	if errors.As(err, &rpcErr) {
		var data legionacp.ErrorData
		if json.Unmarshal(rpcErr.Data, &data) == nil && data.Code != "" {
			if data.Code == legionacp.ErrSessionQuarantined {
				return quarantined(data.Detail)
			}
			// The gateway may quote rejected input in its detail. Keep the machine
			// code, not that input (session/new can hold a run's bearer).
			return &Refusal{Method: method, Code: data.Code}
		}
	}
	select {
	case <-p.rpc.Done():
		return fmt.Errorf("%w during %s", ErrDisconnected, method)
	default:
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%w during %s", ErrDisconnected, method)
		}
		return fmt.Errorf("harness %s failed", method)
	}
}

func ignoreNotification(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	if method == acp.ClientMethodSessionUpdate || method == legionacp.MethodTurnEnded || method == legionacp.MethodRewound {
		return nil, nil
	}
	return nil, acp.NewMethodNotFound(method)
}

// The callers pass only strings and fixed wire structures, which cannot fail to marshal.
func jsonValue(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
