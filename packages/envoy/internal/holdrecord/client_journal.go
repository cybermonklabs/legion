package holdrecord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/natsgrant"
)

func (c *Client) StartJournal(ctx context.Context, holdID string, w Workflow, step1 map[string]string) error {
	if len(current.rows[w]) == 0 {
		return fmt.Errorf("holdrecord: %q is no workflow of the hold's table", w)
	}
	return c.writeJournal(ctx, holdID, 0, Done{Workflow: w, Step1: step1})
}

func (c *Client) Journal(ctx context.Context, holdID string) (Done, uint64, error) {
	records, err := c.Records(ctx, holdID, JournalKind)
	if err != nil {
		return Done{}, 0, err
	}
	for _, record := range records {
		if record.Key != journalKey {
			continue
		}
		var d Done
		if err := json.Unmarshal(record.Value, &d); err != nil {
			return Done{}, 0, fmt.Errorf("holdrecord: hold %s's %s record does not decode: %s", holdID, JournalKind, jsonFailure(err))
		}
		return d, record.Gen, nil
	}
	return Done{}, 0, fmt.Errorf("holdrecord: hold %s has no done record", holdID)
}

func (c *Client) Admit(ctx context.Context, holdID string, req Request, inputs map[string]string) (Workflow, error) {
	for attempt := 1; ; attempt++ {
		row, err := c.Row(ctx)
		if err != nil {
			return "", err
		}
		released := req.Command == CommandAbort && row.Phase == natsgrant.OperatorPhaseReleased
		held := row.Phase == natsgrant.OperatorPhaseHeld || (req.Command == CommandSet && row.Phase == natsgrant.OperatorPhasePrepare) || released
		if row.HoldID != holdID || !held {
			return "", wrap(ErrNotHeld, fmt.Sprintf("the row is %s with hold id %s, and %s asks for hold %s", row.Phase, row.HoldID, req.Command, holdID))
		}
		if err := c.bindRow(row); err != nil {
			return "", err
		}
		d, gen, err := c.Journal(ctx, holdID)
		if err != nil {
			return "", err
		}
		req.RowReleased = released
		if err := Decide(d, req); err != nil {
			return d.Workflow, fmt.Errorf("holdrecord: %s in %s: %w", req.Command, d.Workflow, err)
		}
		if req.Command == CommandAbort {
			inputs = withStopRecords(inputs, d)
		}
		d.Ops = append(d.Ops, Operation{Command: req.Command, State: StateIntent, Inputs: inputs, Row: rowRef(row)})
		if req.Command != CommandRelease && req.Command != CommandAbort {
			d.Complete = false
		}
		err = c.writeJournal(ctx, holdID, gen, d)
		if err == nil || !c.again(ctx, err) || attempt == maxJournalWrites {
			return d.Workflow, err
		}
	}
}

func (c *Client) AppendDone(ctx context.Context, holdID, command string, outputs map[string]string) error {
	return c.appendEntry(ctx, holdID, command, func(d *Done, row Row) error {
		d.Ops = append(d.Ops, Operation{Command: command, State: StateDone, Outputs: outputs, Row: rowRef(row)})
		if command == CommandRelease {
			return nil
		}
		d.Complete = false
		if Final(d.Workflow, command) {
			d.Complete, d.HoldGen = true, row.Gen
		}
		return nil
	})
}

// AppendStop is the stop of command's pending intent. It records each of present that the hold
// excepts as absent (MadeOutputs).
func (c *Client) AppendStop(ctx context.Context, holdID, command, reason string, present ...string) error {
	return c.appendStop(ctx, holdID, command, map[string]string{"reason": reason}, present)
}

func (c *Client) AppendStopLeft(ctx context.Context, holdID, command, reason, left string, present ...string) error {
	if left == "" {
		return fmt.Errorf("holdrecord: %s's stop names nothing it left: give LeftUnchanged or what it changed", command)
	}
	return c.appendStop(ctx, holdID, command, map[string]string{"reason": reason, stopLeftKey: left}, present)
}

func (c *Client) appendStop(ctx context.Context, holdID, command string, outputs map[string]string, present []string) error {
	return c.appendEntry(ctx, holdID, command, func(d *Done, row Row) error {
		if !Stoppable(d.Workflow, command) {
			return fmt.Errorf("holdrecord: %s is not Stoppable in %s, so its refusal writes no stop entry", command, d.Workflow)
		}
		if outputs[stopLeftKey] == LeftUnchanged && d.CutRun(command) {
			return fmt.Errorf("holdrecord: %s's stop cannot record %q: an earlier run of %s in this hold ended with no entry, so what it left is unknown; the stop names what the runs left (LeftUnchanged's rule)",
				command, LeftUnchanged, command)
		}
		recorded := MadeOutputs(*d, present)
		maps.Copy(recorded, outputs)
		d.Ops = append(d.Ops, Operation{Command: command, State: StateStop, Outputs: recorded, Row: rowRef(row)})
		return nil
	})
}

func withStopRecords(inputs map[string]string, d Done) map[string]string {
	out := make(map[string]string, len(inputs))
	for k, v := range inputs {
		if !strings.HasPrefix(k, leftInputPrefix) {
			out[k] = v
		}
	}
	for i, o := range d.Ops {
		if o.State != StateStop {
			continue
		}
		items, _ := Entry{Index: i, Operation: o}.Left()
		for _, item := range items {
			left := item.Left
			if left == "" {
				left = leftNothing
			}
			out[leftInputPrefix+strconv.Itoa(item.Stop)] = item.Command + leftInputSeparator + left
		}
	}
	return out
}

func (c *Client) appendEntry(ctx context.Context, holdID, command string, change func(*Done, Row) error) error {
	for attempt := 1; ; attempt++ {
		d, gen, err := c.Journal(ctx, holdID)
		if err != nil {
			return err
		}
		latest := ""
		for _, o := range d.Ops {
			if o.Command == command {
				latest = o.State
			}
		}
		if latest != StateIntent {
			return wrap(ErrNoIntent, fmt.Sprintf("%s's latest entry is %q", command, latest))
		}
		row, err := c.HoldRow(ctx, holdID)
		if err != nil {
			return err
		}
		if err := change(&d, row); err != nil {
			return err
		}
		err = c.writeJournal(ctx, holdID, gen, d)
		if err == nil || !c.again(ctx, err) || attempt == maxJournalWrites {
			return err
		}
	}
}

func rowRef(row Row) *RowRef { return &RowRef{Gen: row.Gen, SignedAt: row.SignedAt} }

func (c *Client) writeJournal(ctx context.Context, holdID string, expectedGen uint64, d Done) error {
	if d.Ops == nil {
		d.Ops = []Operation{}
	}
	value, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("holdrecord: encode hold %s's done record: %s", holdID, jsonFailure(err))
	}
	_, err = c.PutRecord(ctx, holdID, JournalKind, journalKey, expectedGen, value)
	return err
}

func (c *Client) again(ctx context.Context, err error) bool {
	var refusal *RouteError
	switch {
	case !errors.As(err, &refusal):
		return false
	case refusal.Code == codeHoldGenMismatch:
		row, readErr := c.Row(ctx)
		c.seenMu.Lock()
		defer c.seenMu.Unlock()
		return readErr == nil && row.same(c.sent)
	}
	return refusal.Code == codeGenMismatch
}
