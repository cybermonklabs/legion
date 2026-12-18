package explaintest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Buffers reports accesses, not distinct pages. Planning never belongs to an
// execution's cost. A Plan node already includes all of its descendants.
type Buffers struct {
	SharedHitBlocks  float64 `json:"Shared Hit Blocks"`
	SharedReadBlocks float64 `json:"Shared Read Blocks"`
}

func (b Buffers) SharedBlocks() float64 { return b.SharedHitBlocks + b.SharedReadBlocks }

// PreparedPlanUse holds pg_prepared_statements counters for the underlying
// source statement, read after its measured execution and before deallocation.
// Counts include every same-name warmup plus the measured execution, not just
// the last execution. They describe this replay, never the original request.
type PreparedPlanUse struct {
	GenericPlans int64
	CustomPlans  int64
}

// Envelope keeps the original PostgreSQL JSON as well as the separately charged
// execution and planning counters. Serialization is the unmodified object, not
// only its counters, so format, time and output volume survive measurement.
type Envelope struct {
	Raw                 json.RawMessage
	Plan                json.RawMessage
	Root                Buffers
	OutsideRoot         Buffers
	Planning            Buffers
	Serialization       json.RawMessage
	SerializationFormat string
	// Mode is the requested plan_cache_mode, not the observed choice.
	Mode string
	// Warmups counts same-name executions before the measured execution.
	Warmups int
	// PreparedPlanUse is nil unless the backend counters were observed.
	PreparedPlanUse *PreparedPlanUse
}

func (e Envelope) SharedBlocks() float64 { return e.Root.SharedBlocks() + e.OutsideRoot.SharedBlocks() }

// ParseEnvelope reads an EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) execution
// envelope, not an estimated plan: one envelope whose Plan is an object with
// both Shared Hit Blocks and Shared Read Blocks, including explicit zeros.
// Outside Plan, every execution section is charged once; Planning is kept
// separate. The walk stops at an object's own counters because those include
// counters in its children, just as the Plan root includes its descendants.
// Objects without counters (including arrays of trigger reports) are traversed
// to find separately reported charges. A counter is a number: an answer it
// cannot read is an error, never an envelope that cost nothing.
// It does not observe a prepared execution: PreparedPlanUse remains nil.
func ParseEnvelope(raw []byte) (Envelope, error) {
	var answers []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		return Envelope{}, fmt.Errorf("decode the EXPLAIN answer: %w", err)
	}
	if len(answers) != 1 {
		return Envelope{}, fmt.Errorf("EXPLAIN answered %d envelopes; want one", len(answers))
	}
	answer := answers[0]
	plan, ok := answer["Plan"]
	if !ok {
		return Envelope{}, errors.New("the EXPLAIN envelope has no Plan")
	}
	e := Envelope{Raw: raw, Plan: plan}
	root, err := object(plan)
	if err == nil {
		e.Root, _, err = ownCounters(root)
	}
	if err != nil {
		return Envelope{}, fmt.Errorf("read the Plan root: %w", err)
	}
	for _, name := range [...]string{"Shared Hit Blocks", "Shared Read Blocks"} {
		if _, ok := root[name]; !ok {
			return Envelope{}, fmt.Errorf("the Plan root has no %q counter", name)
		}
	}
	if section, ok := answer["Planning"]; ok {
		planning, err := object(section)
		if err == nil {
			e.Planning, _, err = ownCounters(planning)
		}
		if err != nil {
			return Envelope{}, fmt.Errorf("read Planning: %w", err)
		}
	}
	if section, ok := answer["Serialization"]; ok {
		serial, err := object(section)
		if format, ok := serial["Format"]; ok && err == nil {
			err = json.Unmarshal(format, &e.SerializationFormat)
		}
		if err != nil {
			return Envelope{}, fmt.Errorf("read Serialization: %w", err)
		}
		e.Serialization = section
	}
	// Direct envelope counters, if supplied by PostgreSQL, are another
	// outside-root section. Do not walk Plan or Planning to obtain them.
	if e.OutsideRoot, _, err = ownCounters(answer); err != nil {
		return Envelope{}, fmt.Errorf("read the envelope's counters: %w", err)
	}
	for name, section := range answer {
		if name == "Plan" || name == "Planning" {
			continue
		}
		b, err := outside(section)
		if err != nil {
			return Envelope{}, fmt.Errorf("read %s: %w", name, err)
		}
		e.OutsideRoot.add(b)
	}
	return e, nil
}

// ReadEnvelope is ParseEnvelope for a test: an answer it refuses fails t.
func ReadEnvelope(t testing.TB, raw []byte) Envelope {
	t.Helper()
	e, err := ParseEnvelope(raw)
	if err != nil {
		t.Fatalf("want one complete EXPLAIN envelope: %v: %s", err, raw)
	}
	return e
}

func (b *Buffers) add(other Buffers) {
	b.SharedHitBlocks += other.SharedHitBlocks
	b.SharedReadBlocks += other.SharedReadBlocks
}

// outside charges one section outside Plan and Planning. A value decoded into a
// json.RawMessage starts at its own first byte, which tells an object, an array
// and a scalar apart without a failed decode; a scalar is no charge.
func outside(section json.RawMessage) (Buffers, error) {
	switch section[0] {
	case '{':
		o, err := object(section)
		if err != nil {
			return Buffers{}, err
		}
		if b, found, err := ownCounters(o); found || err != nil {
			return b, err
		}
		return sum(maps.Values(o))
	case '[':
		var parts []json.RawMessage
		if err := json.Unmarshal(section, &parts); err != nil {
			return Buffers{}, err
		}
		return sum(slices.Values(parts))
	}
	return Buffers{}, nil
}

func sum(sections iter.Seq[json.RawMessage]) (Buffers, error) {
	var total Buffers
	for section := range sections {
		b, err := outside(section)
		if err != nil {
			return Buffers{}, err
		}
		total.add(b)
	}
	return total, nil
}

// object decodes a section PostgreSQL reports as a JSON object; null is not one.
func object(section json.RawMessage) (map[string]json.RawMessage, error) {
	if len(section) == 0 || section[0] != '{' {
		return nil, errors.New("not a JSON object")
	}
	var o map[string]json.RawMessage
	err := json.Unmarshal(section, &o)
	return o, err
}

// ownCounters reads the counters an object reports itself; found is false when
// it reports neither.
func ownCounters(o map[string]json.RawMessage) (b Buffers, found bool, err error) {
	hit, hitFound, err := counter(o, "Shared Hit Blocks")
	if err != nil {
		return Buffers{}, true, err
	}
	read, readFound, err := counter(o, "Shared Read Blocks")
	if err != nil {
		return Buffers{}, true, err
	}
	return Buffers{SharedHitBlocks: hit, SharedReadBlocks: read}, hitFound || readFound, nil
}

// counter reads one counter, which PostgreSQL reports as a number. Decoding
// null into a number would leave it zero, so null is refused here.
func counter(o map[string]json.RawMessage, name string) (n float64, found bool, err error) {
	raw, found := o[name]
	switch {
	case !found:
	case string(raw) == "null":
		err = fmt.Errorf("%q is null", name)
	default:
		if err = json.Unmarshal(raw, &n); err != nil {
			err = fmt.Errorf("%q: %w", name, err)
		}
	}
	return n, found, err
}

// ExplainEnvelopeIn measures the actual prepared SQL and bindings on tx, inside
// the caller's rollback boundary. mode is force_custom_plan, force_generic_plan
// or auto; PreparedPlanUse reports the backend's choice independently of that
// setting. serialize is none, text or binary. Five warmups distinguish warmed
// auto behavior from a fresh preparation; they materialize the full payload on
// the same prepared name. Each warmup is rolled back to a savepoint before the
// measured execution, including for DML. The observed counters include all
// warmups and the measured execution.
func ExplainEnvelopeIn(t testing.TB, ctx context.Context, tx EnvelopeConn, statement Statement, mode, serialize string, warmups int) Envelope {
	t.Helper()
	if mode != "force_custom_plan" && mode != "force_generic_plan" && mode != "auto" {
		t.Fatalf("unknown prepared plan mode %q", mode)
	}
	serialize = strings.ToLower(serialize)
	if serialize != "none" && serialize != "text" && serialize != "binary" {
		t.Fatalf("unknown serialization format %q", serialize)
	}
	if warmups < 0 {
		t.Fatal("negative prepared warmup count")
	}
	planUse := &PreparedPlanUse{}
	raw, err := explainExecutedEnvelope(t, ctx, tx, statement.SQL, statement.Args, mode,
		"analyze, buffers, serialize "+serialize, "json", warmups, planUse)
	if err != nil {
		t.Fatalf("%v\n%s", err, statement.SQL)
	}
	e := ReadEnvelope(t, raw)
	e.Mode, e.Warmups = mode, warmups
	e.PreparedPlanUse = planUse
	if serialize != "none" && e.SerializationFormat != serialize {
		t.Fatalf("EXPLAIN requested %s serialization but reported %q: %s", serialize, e.SerializationFormat, raw)
	}
	return e
}

// ExplainEnvelope is ExplainEnvelopeIn in its own rolled-back transaction.
func ExplainEnvelope(t testing.TB, ctx context.Context, db Beginner, statement Statement, mode, serialize string, warmups int) Envelope {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin complete EXPLAIN: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	return ExplainEnvelopeIn(t, ctx, tx, statement, mode, serialize, warmups)
}
