package holdrecord

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type Config struct {
	BrokerURL  string
	Token      func(context.Context) (string, error)
	SigningKey ed25519.PrivateKey
	VerifyKeys []ed25519.PublicKey
	HTTP       *http.Client
	// PausedConsumersGate is asked before the client signs a row that lists paused consumers, and
	// its error refuses the row: a broker or auth replica of a build that knows no list refuses
	// such a row or reads it as unknown. With no gate the client signs none.
	PausedConsumersGate func(context.Context) error
}

type Client struct {
	cfg     Config
	seenMu  sync.Mutex
	seenGen uint64
}

type Row struct {
	Gen      uint64
	Phase    natsgrant.OperatorPhase
	HoldID   string
	SignedAt time.Time
	// PausedConsumers are the consumers the hold resumes, which only a held row lists.
	PausedConsumers []signedrecord.PausedConsumer
}

func (r Row) lines() []string {
	return signedrecord.HoldRow(r.Gen, string(r.Phase), r.HoldID, r.SignedAt, r.PausedConsumers...)
}

type Record struct {
	HoldID string
	Kind   string
	Key    string
	Gen    uint64
	Value  json.RawMessage
}

type CutoverRow struct {
	Family  string
	State   string
	HoldID  string
	HoldGen uint64
}

type RouteError struct {
	Status     int
	Code       string
	Row        *Row
	HoldID     string
	Message    string
	RetryAfter time.Duration
	// HeldEntry is, on a restore's 409 paused_mismatch, the hold's own held row as the broker's log
	// keeps it, verified: a restored held row lists the paused consumers it lists.
	HeldEntry    *Row
	method, path string
}

type RestoreGenError struct {
	RestoreGen uint64
	Route      *RouteError
}

func (e *RestoreGenError) Error() string {
	return fmt.Sprintf("holdrecord: 409 gen_mismatch: the route stores a restored row only at gen %d", e.RestoreGen)
}

func (e *RestoreGenError) Unwrap() error { return e.Route }

func (e *RouteError) Error() string {
	if e.method == "" {
		return fmt.Sprintf("holdrecord: %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("holdrecord: %s %s answered %d %s", e.method, e.path, e.Status, e.Code)
}

func New(cfg Config) (*Client, error) {
	switch {
	case cfg.BrokerURL == "":
		return nil, errors.New("holdrecord: the configuration names no broker URL")
	case cfg.Token == nil:
		return nil, errors.New("holdrecord: the configuration gives no way to get the operator's token")
	case len(cfg.VerifyKeys) == 0:
		return nil, errors.New("holdrecord: the configuration holds no key to verify an answer with, so every row would read as unknown")
	}
	if u, err := url.Parse(cfg.BrokerURL); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("holdrecord: the broker URL %s is not an absolute URL", redact.URL(cfg.BrokerURL))
	}
	for i, key := range cfg.VerifyKeys {
		if len(key) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("holdrecord: verify key %d is %d bytes, not an Ed25519 public key's %d", i+1, len(key), ed25519.PublicKeySize)
		}
	}
	return &Client{cfg: cfg}, nil
}

// SetPausedConsumersGate puts gate in place of the configuration's (Config.PausedConsumersGate), for
// a command that opens its client before it has read what the gate needs. A caller sets it before
// the client moves a row.
func (c *Client) SetPausedConsumersGate(gate func(context.Context) error) {
	c.cfg.PausedConsumersGate = gate
}

func (c *Client) VerifyKeys() []ed25519.PublicKey {
	out := make([]ed25519.PublicKey, len(c.cfg.VerifyKeys))
	for i, key := range c.cfg.VerifyKeys {
		out[i] = append(ed25519.PublicKey(nil), key...)
	}
	return out
}

func (c *Client) Row(ctx context.Context) (Row, error) {
	var answer rowWire
	if err := c.call(ctx, http.MethodGet, holdPath, nil, nil, &answer); err != nil {
		var refusal *RouteError
		if errors.As(err, &refusal) && refusal.Code == codeBelowFloor {
			return Row{}, wrap(ErrUnknown, "the broker answers the hold row below its floor: an older row put back, or another row at the gen it served")
		}
		return Row{}, err
	}
	return c.verifyRow(answer)
}

// MoveRow moves the hold row from expectedGen to phase. A held row may list the paused consumers
// that the hold resumes, once Config.PausedConsumersGate passes; a move that lists none leaves the
// row with none.
func (c *Client) MoveRow(ctx context.Context, expectedGen uint64, phase natsgrant.OperatorPhase, holdID, reason string, paused ...signedrecord.PausedConsumer) (Row, error) {
	if err := rowPhase(phase); err != nil {
		return Row{}, err
	}
	row, body, err := c.signRow(ctx, Row{Gen: expectedGen + 1, Phase: phase, HoldID: holdID, PausedConsumers: paused}, reason)
	if err != nil {
		return Row{}, err
	}
	body["expected_gen"] = expectedGen
	var answer rowWire
	if err := c.call(ctx, http.MethodPut, holdPath, nil, body, &answer); err != nil {
		return Row{}, err
	}
	return c.writtenRow(answer, row)
}

func (c *Client) RestoreRow(ctx context.Context, gen uint64, phase natsgrant.OperatorPhase, holdID, reason string) (Row, error) {
	if err := rowPhase(phase); err != nil {
		return Row{}, err
	}
	if phase == natsgrant.OperatorPhaseHeld && holdID != "" {
		d, _, err := c.Journal(ctx, holdID)
		if err != nil {
			return Row{}, err
		}
		for _, end := range []string{CommandRelease, CommandAbort} {
			if hasDone(d.Ops, end) {
				return Row{}, wrap(ErrAlreadyDone, fmt.Sprintf("hold %s has ended (%s is done), so its row is not restored held; restore the row released", holdID, end))
			}
		}
		if seen := c.seen(); seen != 0 {
			gen = seen + 1
		}
	}
	want := Row{Gen: gen, Phase: phase, HoldID: holdID}
	row, err := c.restore(ctx, want, reason)
	if phase != natsgrant.OperatorPhaseHeld || holdID == "" {
		return row, err
	}
	var mismatch *RestoreGenError
	if errors.As(err, &mismatch) && mismatch.RestoreGen != gen {
		want.Gen = mismatch.RestoreGen
		row, err = c.restore(ctx, want, reason)
	}
	var refused *RouteError
	if errors.As(err, &refused) && refused.HeldEntry != nil {
		entry := refused.HeldEntry
		if entry.Phase != natsgrant.OperatorPhaseHeld || entry.HoldID != holdID {
			return Row{}, wrap(ErrUnknown, fmt.Sprintf("the broker names the %s row of hold %q at gen %d as hold %s's held log entry", entry.Phase, entry.HoldID, entry.Gen, holdID))
		}
		want.PausedConsumers = entry.PausedConsumers
		return c.restore(ctx, want, reason)
	}
	return row, err
}

func (c *Client) seen() uint64 {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	return c.seenGen
}

func (c *Client) bounded(gen uint64) error {
	seen := c.seen()
	if seen == 0 || gen == seen+1 {
		return nil
	}
	return wrap(ErrUnknown, fmt.Sprintf("a restore at gen %d, and the latest hold row this client verified is at gen %d, so a restored row follows it at gen %d alone (restore_gen and the first row's gen 1 included)", gen, seen, seen+1))
}

func (c *Client) Bootstrap(ctx context.Context) error {
	_, err := c.restore(ctx, Row{Gen: 1, Phase: natsgrant.OperatorPhaseReleased}, "bootstrap: the first row")
	return err
}

func (c *Client) restore(ctx context.Context, want Row, reason string) (Row, error) {
	if err := c.bounded(want.Gen); err != nil {
		return Row{}, err
	}
	row, body, err := c.signRow(ctx, want, reason)
	if err != nil {
		return Row{}, err
	}
	body["gen"] = row.Gen
	status, header, data, err := c.exchange(ctx, http.MethodPost, restorePath, nil, body)
	if err != nil {
		return Row{}, err
	}
	if status/100 == 2 {
		var answer rowWire
		if err := decodeAnswer(http.MethodPost, restorePath, data, &answer); err != nil {
			return Row{}, err
		}
		return c.writtenRow(answer, row)
	}
	refused := c.refusal(http.MethodPost, restorePath, status, header, data)
	var refusal struct {
		Error      string  `json:"error"`
		RestoreGen *uint64 `json:"restore_gen"`
	}
	var route *RouteError
	if json.Unmarshal(data, &refusal) == nil && refusal.Error == codeGenMismatch && refusal.RestoreGen != nil && errors.As(refused, &route) {
		return Row{}, &RestoreGenError{RestoreGen: *refusal.RestoreGen, Route: route}
	}
	return Row{}, refused
}

func (c *Client) Records(ctx context.Context, holdID, kind string) ([]Record, error) {
	var answer struct {
		Records []recordWire `json:"records"`
	}
	query := url.Values{"hold_id": {holdID}, "kind": {kind}}
	if err := c.call(ctx, http.MethodGet, recordsPath, query, nil, &answer); err != nil {
		var refusal *RouteError
		if errors.As(err, &refusal) && refusal.Code == codeBelowFloor {
			return nil, wrap(ErrUnknown, fmt.Sprintf("the broker answers hold %s's %s records below their floor: an older record put back, or a record it has seen deleted outside the routes", holdID, kind))
		}
		return nil, err
	}
	out := make([]Record, 0, len(answer.Records))
	for _, wire := range answer.Records {
		wire.HoldID, wire.Kind = holdID, kind
		record, err := c.verifyRecord(wire)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, nil
}

func (c *Client) PutRecord(ctx context.Context, holdID, kind, key string, expectedGen uint64, value json.RawMessage) (Record, error) {
	if len(c.cfg.SigningKey) == 0 {
		return Record{}, errNoSigningKey
	}
	sig, err := signedrecord.Sign(c.cfg.SigningKey, signedrecord.Record(holdID, kind, key, expectedGen+1, value))
	if err != nil {
		return Record{}, fmt.Errorf("holdrecord: sign the %s record %s of hold %s: %w", kind, key, holdID, err)
	}
	body := map[string]any{"hold_id": holdID, "kind": kind, "key": key, "value": value, "expected_gen": expectedGen, "sig": sig}
	var answer recordWire
	if err := c.call(ctx, http.MethodPut, recordsPath, nil, body, &answer); err != nil {
		return Record{}, err
	}
	record, err := c.verifyRecord(answer)
	if err != nil {
		return Record{}, err
	}
	if record.HoldID != holdID || record.Kind != kind || record.Key != key || record.Gen != expectedGen+1 {
		return Record{}, wrap(ErrUnknown, fmt.Sprintf("the answer to the write of the %s record %s of hold %s at gen %d is the %s record %s of hold %s at gen %d",
			kind, key, holdID, expectedGen+1, record.Kind, record.Key, record.HoldID, record.Gen))
	}
	return record, nil
}

func (c *Client) DeleteCohort(ctx context.Context, holdID string) error {
	if len(c.cfg.SigningKey) == 0 {
		return errNoSigningKey
	}
	records, err := c.Records(ctx, holdID, CohortKind)
	if err != nil {
		return err
	}
	for _, record := range records {
		sig, err := signedrecord.Sign(c.cfg.SigningKey, signedrecord.RecordDelete(holdID, CohortKind, record.Key, record.Gen))
		if err != nil {
			return fmt.Errorf("holdrecord: sign the delete of hold %s's cohort record %s: %w", holdID, record.Key, err)
		}
		query := url.Values{"hold_id": {holdID}, "kind": {CohortKind}, "key": {record.Key}, "gen": {strconv.FormatUint(record.Gen, 10)}, "sig": {sig}}
		if err := c.call(ctx, http.MethodDelete, recordsPath, query, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) Cutovers(ctx context.Context) ([]CutoverRow, error) {
	var answer struct {
		Families []cutoverWire `json:"families"`
	}
	if err := c.call(ctx, http.MethodGet, cutoverPath, nil, nil, &answer); err != nil {
		return nil, err
	}
	out := make([]CutoverRow, 0, len(answer.Families))
	for _, wire := range answer.Families {
		row, err := c.verifyCutover(wire)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

func (c *Client) PutCutover(ctx context.Context, family, state, holdID string) (CutoverRow, error) {
	if len(c.cfg.SigningKey) == 0 {
		return CutoverRow{}, errNoSigningKey
	}
	current, err := c.Row(ctx)
	if err != nil {
		return CutoverRow{}, err
	}
	sig, err := signedrecord.Sign(c.cfg.SigningKey, signedrecord.Cutover(family, state, holdID, current.Gen))
	if err != nil {
		return CutoverRow{}, fmt.Errorf("holdrecord: sign the %s cutover row: %w", family, err)
	}
	body := map[string]any{"family": family, "state": state, "hold_id": holdID, "sig": sig}
	var answer cutoverWire
	if err := c.call(ctx, http.MethodPut, cutoverPath, nil, body, &answer); err != nil {
		return CutoverRow{}, err
	}
	row, err := c.verifyCutover(answer)
	if err != nil {
		return CutoverRow{}, err
	}
	if want := (CutoverRow{Family: family, State: state, HoldID: holdID, HoldGen: current.Gen}); row != want {
		return CutoverRow{}, wrap(ErrUnknown, fmt.Sprintf("the answer to the write of %+v is %+v", want, row))
	}
	return row, nil
}

// The kinds of the hold's records a caller lists (Records): JournalKind, whose one record, key
// journalKey, is the hold's journal (Journal), so a hold with none of it has no journal; and
// CohortKind, the records `hold abort` deletes (DeleteCohort).
const (
	JournalKind = "done"
	CohortKind  = "cohort"
)

const (
	holdPath           = "/v1/nats-hold"
	restorePath        = "/v1/nats-hold/restore"
	recordsPath        = "/v1/nats-hold/records"
	cutoverPath        = "/v1/nats-hold/cutover"
	journalKey         = "hold"
	codeGenMismatch    = "gen_mismatch"
	codePausedMismatch = "paused_mismatch"
	codeBelowFloor     = "below_floor"
	maxJournalWrites   = 16
	maxAnswer          = 16 << 20
)

// CodeRetirementWindow is the RouteError.Code of a hold's start that the broker's retirement window
// holds off, whose RetryAfter says when to ask again.
const CodeRetirementWindow = "retirement_window"

var routeCodes = struct{ hold, broker map[string]bool }{
	hold: map[string]bool{"bad_request": true, "too_large": true, "bad_signature": true, "bad_transition": true,
		"not_operator": true, "no_row": true, codeGenMismatch: true, "hold_mismatch": true, codePausedMismatch: true, "row_exists": true,
		codeBelowFloor: true, "clock_skew": true, CodeRetirementWindow: true, "issuer_unavailable": true},
	broker: map[string]bool{"DATABASE_UNAVAILABLE": true, "INTERNAL": true},
}

var errNoSigningKey = errors.New("holdrecord: the configuration holds no signing key, so this client only reads")

func rowPhase(phase natsgrant.OperatorPhase) error {
	switch phase {
	case natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld:
		return nil
	}
	return fmt.Errorf("holdrecord: the row holds released, prepare or held, not %q", phase)
}

// signRow signs row now, and answers it with the body the routes take it in, but for its gen. The
// signing time is read after the gate, whose wait can use up the broker's clock-skew allowance.
func (c *Client) signRow(ctx context.Context, row Row, reason string) (Row, map[string]any, error) {
	if len(c.cfg.SigningKey) == 0 {
		return Row{}, nil, errNoSigningKey
	}
	if len(row.PausedConsumers) > 0 {
		if err := c.mayListPaused(ctx, row); err != nil {
			return Row{}, nil, err
		}
	}
	row.SignedAt = time.Now().UTC().Truncate(time.Microsecond)
	sig, err := signedrecord.Sign(c.cfg.SigningKey, row.lines())
	if err != nil {
		return Row{}, nil, fmt.Errorf("holdrecord: sign the hold row at gen %d: %w", row.Gen, err)
	}
	body := map[string]any{"phase": row.Phase, "hold_id": row.HoldID, "reason": reason, "signed_at": row.SignedAt.Format(time.RFC3339Nano), "sig": sig}
	// A broker built before the list refuses a body that names it, so a row with none leaves it out.
	if len(row.PausedConsumers) > 0 {
		body["paused_consumers"] = row.PausedConsumers
	}
	return row, body, nil
}

func (c *Client) mayListPaused(ctx context.Context, row Row) error {
	if row.Phase != natsgrant.OperatorPhaseHeld {
		return fmt.Errorf("holdrecord: a %s row lists no paused consumer: only a held row resumes one", row.Phase)
	}
	for _, consumer := range row.PausedConsumers {
		if _, ok := natsgrant.PauseSubject(consumer); !ok {
			return fmt.Errorf("holdrecord: the paused consumer %q of stream %q is not one stream's one consumer: each name is one subject token", consumer.Consumer, consumer.Stream)
		}
	}
	if c.cfg.PausedConsumersGate == nil {
		return errors.New("holdrecord: the configuration holds no gate for paused consumers, so this client signs no hold row that lists any")
	}
	if err := c.cfg.PausedConsumersGate(ctx); err != nil {
		return fmt.Errorf("holdrecord: the hold row that lists paused consumers is not written: %w", err)
	}
	return nil
}

type rowWire struct {
	Gen      uint64 `json:"gen"`
	Phase    string `json:"phase"`
	HoldID   string `json:"hold_id"`
	SignedAt string `json:"signed_at"`
	Sig      string `json:"sig"`
	// PausedConsumers is absent from a broker that predates the list, whose answer for a row that
	// lists any then does not verify.
	PausedConsumers []signedrecord.PausedConsumer `json:"paused_consumers"`
}

func (c *Client) verifyRow(wire rowWire) (Row, error) {
	signedAt, err := time.Parse(time.RFC3339Nano, wire.SignedAt)
	if err != nil {
		return Row{}, wrap(ErrUnknown, fmt.Sprintf("the hold row at gen %d has a signed_at that is no RFC 3339 time", wire.Gen))
	}
	row := Row{Gen: wire.Gen, Phase: natsgrant.OperatorPhase(wire.Phase), HoldID: wire.HoldID, SignedAt: signedAt, PausedConsumers: wire.PausedConsumers}
	if err := signedrecord.Verify(c.cfg.VerifyKeys, wire.Sig, row.lines()); err != nil {
		return Row{}, wrap(ErrUnknown, fmt.Sprintf("the hold row at gen %d: %v", wire.Gen, err))
	}
	if err := rowPhase(row.Phase); err != nil {
		return Row{}, wrap(ErrUnknown, err.Error())
	}
	c.seenMu.Lock()
	c.seenGen = max(c.seenGen, wire.Gen)
	c.seenMu.Unlock()
	return row, nil
}

func (c *Client) writtenRow(wire rowWire, want Row) (Row, error) {
	got, err := c.verifyRow(wire)
	if err != nil {
		return Row{}, err
	}
	if !slices.Equal(got.lines(), want.lines()) {
		return Row{}, wrap(ErrUnknown, fmt.Sprintf("the answer to the write of %+v is %+v", want, got))
	}
	return got, nil
}

type recordWire struct {
	HoldID string          `json:"hold_id"`
	Kind   string          `json:"kind"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	Gen    uint64          `json:"gen"`
	Sig    string          `json:"sig"`
}

func (c *Client) verifyRecord(wire recordWire) (Record, error) {
	if err := signedrecord.Verify(c.cfg.VerifyKeys, wire.Sig, signedrecord.Record(wire.HoldID, wire.Kind, wire.Key, wire.Gen, wire.Value)); err != nil {
		return Record{}, wrap(ErrUnknown, fmt.Sprintf("the %s record %s of hold %s at gen %d: %v", wire.Kind, wire.Key, wire.HoldID, wire.Gen, err))
	}
	return Record{HoldID: wire.HoldID, Kind: wire.Kind, Key: wire.Key, Gen: wire.Gen, Value: wire.Value}, nil
}

type cutoverWire struct {
	Family  string `json:"family"`
	State   string `json:"state"`
	HoldID  string `json:"hold_id"`
	HoldGen uint64 `json:"hold_gen"`
	Sig     string `json:"sig"`
}

func (c *Client) verifyCutover(wire cutoverWire) (CutoverRow, error) {
	if err := signedrecord.Verify(c.cfg.VerifyKeys, wire.Sig, signedrecord.Cutover(wire.Family, wire.State, wire.HoldID, wire.HoldGen)); err != nil {
		return CutoverRow{}, wrap(ErrUnknown, fmt.Sprintf("the %s cutover row: %v", wire.Family, err))
	}
	return CutoverRow{Family: wire.Family, State: wire.State, HoldID: wire.HoldID, HoldGen: wire.HoldGen}, nil
}

func (c *Client) call(ctx context.Context, method, path string, query url.Values, body, answer any) error {
	status, header, data, err := c.exchange(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	if status/100 != 2 {
		return c.refusal(method, path, status, header, data)
	}
	if answer == nil {
		return nil
	}
	return decodeAnswer(method, path, data, answer)
}

func decodeAnswer(method, path string, data []byte, answer any) error {
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("holdrecord: %s %s answered a body that does not decode: %s", method, path, jsonFailure(err))
	}
	return nil
}

func jsonFailure(err error) string {
	var typed *json.UnmarshalTypeError
	var syntax *json.SyntaxError
	switch {
	case errors.As(err, &typed) && typed.Field != "":
		return fmt.Sprintf("its field %s does not fit %s (a type error)", typed.Field, typed.Type)
	case errors.As(err, &typed):
		return fmt.Sprintf("it does not fit %s (a type error)", typed.Type)
	case errors.As(err, &syntax):
		return fmt.Sprintf("it is not JSON at byte %d (a syntax error)", syntax.Offset)
	default:
		return "an error of another class"
	}
}

func (c *Client) exchange(ctx context.Context, method, path string, query url.Values, body any) (int, http.Header, []byte, error) {
	target := strings.TrimSuffix(c.cfg.BrokerURL, "/") + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("holdrecord: encode the body of %s %s: %s", method, path, jsonFailure(err))
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("holdrecord: %s %s: %w", method, path, withoutURL(err))
	}
	token, err := c.cfg.Token(ctx)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("holdrecord: the operator's token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := c.cfg.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("holdrecord: %s %s: %w", method, path, withoutURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("holdrecord: read the answer to %s %s: %w", method, path, withoutURL(err))
	}
	return resp.StatusCode, resp.Header, data, nil
}

func withoutURL(err error) error {
	var withURL *url.Error
	for errors.As(err, &withURL) {
		if withURL.Err == nil {
			return fmt.Errorf("the request failed: %s", withURL.Op)
		}
		err = withURL.Err
	}
	return err
}

func (c *Client) refusal(method, path string, status int, header http.Header, data []byte) error {
	var answer struct {
		Error     string   `json:"error"`
		Code      string   `json:"code"`
		Message   string   `json:"message"`
		Current   *rowWire `json:"current"`
		HoldID    string   `json:"hold_id"`
		HeldEntry *rowWire `json:"held_entry"`
	}
	var code string
	switch {
	case json.Unmarshal(data, &answer) != nil:
	case routeCodes.hold[answer.Error]:
		code = answer.Error
	case routeCodes.broker[answer.Code]:
		code = answer.Code
	}
	if code == "" {
		return fmt.Errorf("holdrecord: %s %s answered %d with an unrecognized body", method, path, status)
	}
	wait, _ := serverwait.Read(header, time.Now())
	refusal := &RouteError{Status: status, Code: code, Message: answer.Message, RetryAfter: wait, method: method, path: path}
	if code == "hold_mismatch" {
		refusal.HoldID = answer.HoldID
	}
	if answer.Current != nil {
		row, err := c.verifyRow(*answer.Current)
		if err != nil {
			return errors.Join(refusal, err)
		}
		refusal.Row = &row
	}
	if code == codePausedMismatch && answer.HeldEntry != nil {
		entry, err := c.verifyRow(*answer.HeldEntry)
		if err != nil {
			return errors.Join(refusal, err)
		}
		refusal.HeldEntry = &entry
	}
	if code == codeBelowFloor {
		return fmt.Errorf("%w: %w", ErrUnknown, refusal)
	}
	return refusal
}
