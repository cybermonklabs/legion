package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// attestations.go holds the attestation record: the verdict one testing or review step gave on the
// work of one task, as the Legion daemon recorded it (the daemon's task_attestations row). Dispatch's
// check of a Legion pull request reads it to know that each task the pull request carries was
// attested at a commit the pull request's head holds.
//
// An attestation is one node of kind KindAttestation, part of its issue, under one id per key: the
// issue, the plan's generation, the attested task, the attesting task and the place of the
// attesting step in that task (AttestationID). The key is the node's identity, set once by the
// write that makes it. The rest is one fact (attestationFact): the attesting run's step record, the
// entry and the attempt of that run, the attested task's head the step read (source_head), the head
// it read it at (read_head), its verdict and the handoff its completion named. A write whose
// attempt and entry are not below the ones the node holds replaces the fact, as the daemon's own
// row is replaced; a write below them changes nothing; a write that states the fact the node holds
// appends nothing. Nothing deletes a tuple, so every verdict a later attempt replaced stays in the
// log.

// The attributes of an attestation beside its issue, project, generation, task and report:
// the attesting task, the place of the attesting step in it, the attesting run's step record id,
// the run's entry and attempt, the two heads and the verdict.
const (
	AttributeAttester   = "attester"
	AttributePlace      = "place"
	AttributeRun        = "run"
	AttributeEntry      = "entry"
	AttributeAttempt    = "attempt"
	AttributeSourceHead = "source_head"
	AttributeReadHead   = "read_head"
	AttributeVerdict    = "verdict"
)

// The three verdicts of an attestation, the daemon's words. VerdictRead is a reviewer's completed
// read of the work, which is no approval: only a pass is.
const (
	VerdictPass = "pass"
	VerdictFail = "fail"
	VerdictRead = "read"
)

var attestationVerdicts = []string{VerdictPass, VerdictFail, VerdictRead}

// attestationFact is the one fact of an attestation that a write of a later attempt replaces whole.
var attestationFact = []string{
	AttributeRun, AttributeEntry, AttributeAttempt, AttributeSourceHead, AttributeReadHead, AttributeVerdict, AttributeReport,
}

// AttestationWrite is one write of an attestation: its key (Issue, Generation, Task, Attester and
// Place) and its fact, every field of which each write states. Step is the attesting run's step
// record id, a uuid; Entry and Attempt are that run's entry and join attempt, 0 or more; SourceHead
// and ReadHead are commits; Report is the id of the handoff the attesting completion named, a uuid,
// or "" for none. Project is the issue's project, which the route fills from the issue's row.
type AttestationWrite struct {
	Issue, Project                        string
	Generation                            int64
	Task, Attester                        string
	Place                                 int
	Step                                  string
	Entry, Attempt                        int64
	SourceHead, ReadHead, Verdict, Report string
}

// Attestation is one attestation as its node holds it, with Writer and WrittenAt, the actor and
// the moment of the write that last set its fact (the newest of its value tuples). Report is ""
// where the attesting completion named no handoff.
type Attestation struct {
	ID, Issue, Project                    string
	Generation                            int64
	Task, Attester                        string
	Place                                 int
	Step                                  string
	Entry, Attempt                        int64
	SourceHead, ReadHead, Verdict, Report string
	Writer                                model.Actor
	WrittenAt                             time.Time
}

// Record is the attestation as the routes give it: a Report of "" is none, which the record
// carries as null.
func (attestation Attestation) Record() model.AttestationRecord {
	return model.AttestationRecord{
		Issue: attestation.Issue, Generation: attestation.Generation, Task: attestation.Task,
		Attester: attestation.Attester, Place: attestation.Place, Step: attestation.Step,
		Entry: attestation.Entry, Attempt: attestation.Attempt, SourceHead: attestation.SourceHead,
		ReadHead: attestation.ReadHead, Verdict: attestation.Verdict, Report: textOrNull(attestation.Report),
		Writer: attestation.Writer, WrittenAt: attestation.WrittenAt,
	}
}

// AttestationID is the id of the attestation of task by place of attester in generation of issue:
// its key in one text, which each part's form keeps unambiguous (a task id holds no `/`).
func AttestationID(issue string, generation int64, task, attester string, place int) string {
	return fmt.Sprintf("%s/%d/%s/%s/%d", issue, generation, task, attester, place)
}

// PutAttestation writes one attestation inside the caller's transaction and answers it as it
// stands after the write, and whether the write set anything. The write that finds no node makes
// it and states its key and its `part_of` relation to the issue. A write whose attempt and entry,
// in that order, are not below the ones the node holds sets each attribute of the fact whose value
// differs from the node's, so the node holds the write's fact whole; a write below them sets
// nothing, and so does a write of the fact the node holds. A value outside its form is refused
// ErrAttestationInput and writes nothing.
func PutAttestation(ctx context.Context, tx pgx.Tx, write AttestationWrite, actor model.Actor, at time.Time) (Attestation, bool, error) {
	id, stated, err := write.attributes()
	if err != nil {
		return Attestation{}, false, err
	}
	_, set, err := putNode(ctx, tx, nodeWrite{
		kind: KindAttestation, id: id, issue: write.Issue, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(held map[string]json.RawMessage) ([]string, error) {
			heldAttempt, attempted, err := heldNumber(held, AttributeAttempt)
			if err != nil {
				return nil, fmt.Errorf("decode the attempt of attestation %s: %w", id, err)
			}
			heldEntry, _, err := heldNumber(held, AttributeEntry)
			if err != nil {
				return nil, fmt.Errorf("decode the entry of attestation %s: %w", id, err)
			}
			if !attempted || cmp.Or(cmp.Compare(write.Attempt, heldAttempt), cmp.Compare(write.Entry, heldEntry)) < 0 {
				return nil, nil
			}
			var differing []string
			for _, attribute := range stated {
				if !slices.Contains(attestationFact, attribute.name) {
					continue
				}
				text, err := heldValueText(held, attribute.name)
				if err != nil {
					return nil, fmt.Errorf("decode the %s of attestation %s: %w", attribute.name, id, err)
				}
				if text != attribute.text {
					differing = append(differing, attribute.name)
				}
			}
			return differing, nil
		},
	})
	if err != nil {
		return Attestation{}, false, err
	}
	read, err := readAttestations(ctx, tx, write.Issue, &id)
	if err != nil {
		return Attestation{}, false, err
	}
	if len(read) != 1 {
		return Attestation{}, false, fmt.Errorf("the read of %s answers %d attestations of id %s, which this write holds", write.Issue, len(read), id)
	}
	return read[0], len(set) > 0, nil
}

// IssueAttestations answers every attestation of one issue, of every generation, in the order of
// their generation, attested task, attesting task and place. An issue no daemon attested answers
// none. It reads the `part_of` tuples into the issue through workflow_tuples_inbound, as the reads
// of runs do, and the newest value tuple of each attestation for its writer and its moment.
func IssueAttestations(ctx context.Context, q store.Queryer, issueKey string) ([]Attestation, error) {
	return readAttestations(ctx, q, issueKey, nil)
}

// readAttestations reads the attestations of issue as IssueAttestations answers them, only the one
// of the id only names where it names one.
func readAttestations(ctx context.Context, q store.Queryer, issue string, only *string) ([]Attestation, error) {
	rows, err := q.Query(ctx, `
		select n.id, n.attributes, written.who, written.at
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		cross join lateral (
			select v.who, v.at from workflow_tuples v
			where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = '`+KindValue+`' and v.asserted
			order by v.seq desc
			limit 1
		) written
		where t.to_kind = '`+KindIssue+`' and t.to_id = $1 and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindAttestation+`' and t.asserted
			and ($2::text is null or n.id = $2)
	`, issue, only)
	if err != nil {
		return nil, fmt.Errorf("read the attestations of %s: %w", issue, err)
	}
	defer rows.Close()
	var attestations []Attestation
	for rows.Next() {
		var id string
		var attributes, writer []byte
		var at time.Time
		if err := rows.Scan(&id, &attributes, &writer, &at); err != nil {
			return nil, fmt.Errorf("read the attestations of %s: %w", issue, err)
		}
		attestation, err := attestationFrom(id, attributes, writer, at)
		if err != nil {
			return nil, err
		}
		attestations = append(attestations, attestation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the attestations of %s: %w", issue, err)
	}
	slices.SortFunc(attestations, func(left, right Attestation) int {
		return cmp.Or(cmp.Compare(left.Generation, right.Generation), strings.Compare(left.Task, right.Task),
			strings.Compare(left.Attester, right.Attester), cmp.Compare(left.Place, right.Place))
	})
	return attestations, nil
}

// attributes checks every field the attestation write states against its form and answers its id
// with every attribute it states: its key, then its fact, in one order.
func (write AttestationWrite) attributes() (string, []attribute, error) {
	if strings.TrimSpace(write.Issue) == "" {
		return "", nil, refusal(ErrAttestationInput, "issue is required: the key of the issue the attestation is part of")
	}
	if write.Generation < 1 {
		return "", nil, refusal(ErrAttestationInput, "generation %d is no run of an issue: an issue's generation counts from 1", write.Generation)
	}
	for _, field := range []struct{ name, value string }{{AttributeTask, write.Task}, {AttributeAttester, write.Attester}} {
		if !taskForm.MatchString(field.value) {
			return "", nil, refusal(ErrAttestationInput, "%s %q is not a task id: %s", field.name, field.value, taskRule)
		}
	}
	if write.Place < 1 {
		return "", nil, refusal(ErrAttestationInput, "place %d is no place of an attesting step: a plan's steps count from 1", write.Place)
	}
	run, err := uuid.Parse(write.Step)
	if err != nil {
		return "", nil, refusal(ErrAttestationInput, "step %q is not a uuid: it is the id of the attesting run's step record", write.Step)
	}
	for _, field := range []struct {
		name  string
		value int64
	}{{AttributeEntry, write.Entry}, {AttributeAttempt, write.Attempt}} {
		if field.value < 0 {
			return "", nil, refusal(ErrAttestationInput, "%s %d is below 0", field.name, field.value)
		}
	}
	for _, field := range []struct{ name, value string }{{AttributeSourceHead, write.SourceHead}, {AttributeReadHead, write.ReadHead}} {
		if !commitid.Valid(field.value) {
			return "", nil, refusal(ErrAttestationInput, "%s %q is not a commit: %s", field.name, field.value, commitRule)
		}
	}
	if !slices.Contains(attestationVerdicts, write.Verdict) {
		return "", nil, refusal(ErrAttestationInput, "verdict %q is not a verdict: one of %s", write.Verdict, strings.Join(attestationVerdicts, ", "))
	}
	report := ""
	if write.Report != "" {
		parsed, err := uuid.Parse(write.Report)
		if err != nil {
			return "", nil, refusal(ErrAttestationInput, "report %q is not a uuid: it is the id of the handoff the attesting completion named", write.Report)
		}
		report = parsed.String()
	}

	var stated []attribute
	text := func(name, value string) { stated = append(stated, attribute{name, value, value}) }
	number := func(name string, value int64) {
		stated = append(stated, attribute{name, value, strconv.FormatInt(value, 10)})
	}
	text(AttributeIssue, write.Issue)
	if write.Project != "" {
		text(AttributeProject, write.Project)
	}
	number(AttributeGeneration, write.Generation)
	text(AttributeTask, write.Task)
	text(AttributeAttester, write.Attester)
	number(AttributePlace, int64(write.Place))
	text(AttributeRun, run.String())
	number(AttributeEntry, write.Entry)
	number(AttributeAttempt, write.Attempt)
	text(AttributeSourceHead, write.SourceHead)
	text(AttributeReadHead, write.ReadHead)
	text(AttributeVerdict, write.Verdict)
	text(AttributeReport, report)
	return AttestationID(write.Issue, write.Generation, write.Task, write.Attester, write.Place), stated, nil
}

// attestationAttributes is the node row's attributes as an attestation reads them.
type attestationAttributes struct {
	Issue      string `json:"issue"`
	Project    string `json:"project"`
	Generation int64  `json:"generation"`
	Task       string `json:"task"`
	Attester   string `json:"attester"`
	Place      int    `json:"place"`
	Run        string `json:"run"`
	Entry      int64  `json:"entry"`
	Attempt    int64  `json:"attempt"`
	SourceHead string `json:"source_head"`
	ReadHead   string `json:"read_head"`
	Verdict    string `json:"verdict"`
	Report     string `json:"report"`
}

// attestationFrom reads one node row's attributes as the attestation they hold, writer and at being
// the who and the at of its newest value tuple.
func attestationFrom(id string, attributes, writer []byte, at time.Time) (Attestation, error) {
	var held attestationAttributes
	if err := json.Unmarshal(attributes, &held); err != nil {
		return Attestation{}, fmt.Errorf("decode the attributes of attestation %s: %w", id, err)
	}
	var who model.Actor
	if err := json.Unmarshal(writer, &who); err != nil {
		return Attestation{}, fmt.Errorf("decode the writer of attestation %s: %w", id, err)
	}
	return Attestation{
		ID: id, Issue: held.Issue, Project: held.Project, Generation: held.Generation, Task: held.Task,
		Attester: held.Attester, Place: held.Place, Step: held.Run, Entry: held.Entry, Attempt: held.Attempt,
		SourceHead: held.SourceHead, ReadHead: held.ReadHead, Verdict: held.Verdict, Report: held.Report,
		Writer: who, WrittenAt: at.UTC(),
	}, nil
}

// heldNumber is the whole-number attribute name of a node's held attributes, and whether the node
// holds it.
func heldNumber(held map[string]json.RawMessage, name string) (int64, bool, error) {
	raw, holds := held[name]
	if !holds {
		return 0, false, nil
	}
	var number int64
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false, err
	}
	return number, true, nil
}

// heldValueText is the attribute name of a node's held attributes as its value tuple's text holds
// it: a text as it is and a whole number in decimal, "" where the node holds none.
func heldValueText(held map[string]json.RawMessage, name string) (string, error) {
	raw, holds := held[name]
	if !holds {
		return "", nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return number.String(), nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", err
	}
	return text, nil
}
