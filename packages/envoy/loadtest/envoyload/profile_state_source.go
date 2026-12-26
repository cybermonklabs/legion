package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
)

const profileStateProject = "PROFILE1"
const profileStateIssue = "PROFILE1-1"
const profileStateSchema int64 = 20261126163320

type profileStateSource struct {
	mu          sync.Mutex
	stateID     string
	run         string
	dispatchURL string
	origin      string
	sequence    int64
	published   bool
	committedAt time.Time
	snapshot    []byte
	baseline    int64
}

func newProfileStateSource(ctx context.Context, dispatchURL string) (*profileStateSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parsed, err := url.Parse(dispatchURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Path != "" && parsed.Path != "/" {
		return nil, errors.New("profile state: Dispatch URL must be an HTTP origin")
	}
	source := &profileStateSource{
		stateID: uuid.NewString(), run: uuid.NewString(), dispatchURL: strings.TrimSuffix(dispatchURL, "/"),
		sequence: 1,
	}
	source.snapshot, err = source.wholeState(1)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("profile state: listen: %w", err)
	}
	source.origin = "http://" + listener.Addr().String()
	server := &http.Server{Handler: source, ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	go func() {
		_ = server.Serve(listener)
		stop()
	}()
	return source, nil
}

func (s *profileStateSource) URL() string { return s.origin }

func (s *profileStateSource) committed() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sequence
}

func (s *profileStateSource) wholeState(seq int64) ([]byte, error) {
	return json.Marshal(map[string]any{
		"daemon": map[string]any{
			"project": profileStateProject, "schemaVersion": profileStateSchema,
			"stateSeq": seq, "stateId": s.stateID, "stateRun": s.run,
		},
		"settings": map[string]any{"project": profileStateProject, "dispatch_url": s.dispatchURL, "admission_cap": 1},
		"admission": map[string]any{
			"cap": 1, "active": []string{profileStateIssue}, "waiting": []string{},
			"trees": []string{profileStateIssue}, "blocked": []any{}, "held": []any{},
		},
		"issues": map[string]any{profileStateIssue: map[string]any{
			"key": profileStateIssue, "phase": "planning", "tree": profileStateIssue,
			"generation": seq, "workers": map[string]any{},
		}},
	})
}

func (s *profileStateSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/legion/v1/state" || r.URL.RawQuery != "view=observed" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	body := s.snapshot
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

func profileStateBody(stateID, run string, seq int64, at time.Time) any {
	var before any
	if seq > 1 {
		before = seq - 1
	}
	return map[string]any{
		"project": profileStateProject, "stateId": stateID, "run": run,
		"firstSeq": seq, "seq": seq, "at": at.UTC().Format(time.RFC3339Nano),
		"events": []any{map[string]any{
			"seq": seq, "kind": "change", "issue": profileStateIssue,
			"changes": []any{map[string]any{"field": "generation", "old": before, "new": seq}},
		}},
	}
}

func validateProfileState(body map[string]any) error {
	positive := func(value any) int64 {
		switch number := value.(type) {
		case int64:
			if number > 0 {
				return number
			}
		case float64:
			if number > 0 && number < math.MaxInt64 && number == math.Trunc(number) {
				return int64(number)
			}
		}
		return 0
	}
	seq := positive(body["seq"])
	stateID, _ := body["stateId"].(string)
	run, _ := body["run"].(string)
	stamp, _ := body["at"].(string)
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if body["project"] != profileStateProject || stateID == "" || run == "" || seq == 0 ||
		positive(body["firstSeq"]) != seq || err != nil || at.IsZero() {
		return errors.New("profile state: invalid project, identity, sequence or timestamp")
	}
	if _, present := body["more"]; present {
		return errors.New("profile state: a complete single-event message omits more")
	}
	events, ok := body["events"].([]any)
	if !ok || len(events) != 1 {
		return errors.New("profile state: expected one generation event")
	}
	event, ok := events[0].(map[string]any)
	if !ok || positive(event["seq"]) != seq || event["kind"] != "change" || event["issue"] != profileStateIssue {
		return errors.New("profile state: event does not match its sequence and issue")
	}
	changes, ok := event["changes"].([]any)
	if !ok || len(changes) != 1 {
		return errors.New("profile state: expected one generation change")
	}
	change, ok := changes[0].(map[string]any)
	if !ok || change["field"] != "generation" || positive(change["new"]) != seq {
		return errors.New("profile state: generation does not match its committed sequence")
	}
	old, present := change["old"]
	if !present || seq == 1 && old != nil || seq > 1 && positive(old) != seq-1 {
		return errors.New("profile state: generation predecessor is not the previous commit")
	}
	return nil
}

func (s *profileStateSource) Commit(seq int64, at time.Time) (listenerwire.Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at = at.UTC().Truncate(time.Microsecond)
	if seq < 1 || s.published && seq != s.sequence+1 || !s.published && seq != 1 || at.IsZero() ||
		!s.committedAt.IsZero() && !at.After(s.committedAt) {
		return listenerwire.Envelope{}, errors.New("profile state: commit must advance one sequence and its timestamp")
	}
	body, err := json.Marshal(profileStateBody(s.stateID, s.run, seq, at))
	if err != nil {
		return listenerwire.Envelope{}, err
	}
	snapshot, err := s.wholeState(seq)
	if err != nil {
		return listenerwire.Envelope{}, err
	}
	identity := fmt.Sprintf("profile-state-%s-%d", s.stateID, seq)
	envelope := listenerwire.Envelope{
		EventID: identity, TraceID: identity, Source: "agent", SourceEventID: identity,
		Topic: "notifications.legion." + profileStateProject + ".state", DedupeKey: identity,
		IssuedAt: at.UnixMilli(), PayloadSummary: "Load synthetic single-event state", Payload: string(body),
	}
	s.sequence, s.committedAt, s.snapshot, s.published = seq, at, snapshot, true
	return envelope, nil
}

func (s *profileStateSource) Await(ctx context.Context, dsn string, seq int64, since time.Time) (map[string]any, error) {
	s.mu.Lock()
	committed, at, baseline := s.sequence, s.committedAt, s.baseline
	s.mu.Unlock()
	if seq < 1 || seq != committed || at.IsZero() || since.IsZero() || !at.After(since) && !at.Equal(since) {
		return nil, errors.New("profile state: admission gate needs the committed sequence and its window")
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return nil, errors.New("profile state: admission gate requires an in-window deadline")
	}
	connection, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("profile state: connect for admission witness: %w", err)
	}
	defer func() { _ = connection.Close(context.WithoutCancel(ctx)) }()
	for {
		evidence, err := s.readAdmission(ctx, connection, seq, at, since, baseline)
		if err != nil {
			return nil, err
		}
		if evidence != nil {
			if seq == 1 {
				s.mu.Lock()
				s.baseline = evidence["read_id"].(int64)
				s.mu.Unlock()
			}
			return evidence, nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("profile state: sequence %d not admitted within its window: %w", seq, ctx.Err())
		case <-timer.C:
		}
	}
}

func (s *profileStateSource) readAdmission(ctx context.Context, connection *pgx.Conn, seq int64, at, since time.Time, baseline int64) (map[string]any, error) {
	tx, err := connection.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	kind := "events"
	if seq == 1 {
		kind = "read"
	}
	var stateURL, stateID, run string
	var lastSeq, readID int64
	var generation json.RawMessage
	var changedAt, readAt, recordedAt time.Time
	var readOwed bool
	var reasons []string
	var holder *int64
	err = tx.QueryRow(ctx, `
		select c.state_url, c.state_id, c.run, c.last_seq, c.read_owed, c.read_reasons, c.read_holder,
		       g.value, g.changed_at, r.id, r.read_at, r.recorded_at
		from legion_event_cursors c
		join legion_current g on g.project=c.project and g.issue_key=$2 and g.field='generation'
		join lateral (
		  select id, read_at, recorded_at from legion_reads
		  where project=c.project and kind=$3 and ok and error is null and recorded_at >= $4
		    and ($3='read' or read_at=$5) and id > $6
		  order by recorded_at desc, id desc limit 1
		) r on true
		where c.project=$1 and c.state_id=$7 and c.run=$8 and c.last_seq=$9
	`, profileStateProject, profileStateIssue, kind, since, at, baseline, s.stateID, s.run, seq).
		Scan(&stateURL, &stateID, &run, &lastSeq, &readOwed, &reasons, &holder, &generation, &changedAt, &readID, &readAt, &recordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("profile state: read admission witness: %w", err)
	}
	var actualGeneration int64
	if err := json.Unmarshal(generation, &actualGeneration); err != nil {
		return nil, fmt.Errorf("profile state: read admitted generation: %w", err)
	}
	if stateURL != s.origin || readOwed || len(reasons) != 0 || holder != nil || actualGeneration != seq || seq > 1 && !changedAt.Equal(at) {
		return nil, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	observedAt := time.Now().UTC()
	deadline, _ := ctx.Deadline()
	if observedAt.After(deadline) {
		return nil, fmt.Errorf("profile state: sequence %d admission observed after its window", seq)
	}
	return map[string]any{
		"project": profileStateProject, "state_url": stateURL, "state_id": stateID, "run": run,
		"last_seq": lastSeq, "generation": actualGeneration, "read_owed": readOwed,
		"read_reasons": reasons, "read_holder": holder, "read_id": readID, "kind": kind,
		"read_at": readAt, "recorded_at": recordedAt, "changed_at": changedAt, "observed_at": observedAt,
	}, nil
}
