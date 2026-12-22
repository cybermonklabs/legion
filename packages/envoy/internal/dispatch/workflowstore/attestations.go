package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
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

// Dispatch stores the testing and review verdicts the daemon reports from task_attestations.
// Each verdict is a node linked to its issue. Its key is fixed when it is made (AttestationID).
// Named pull requests use KindPullRequestAttestation and order writes by database time, then
// attempt and entry. Unnamed verdicts use KindAttestation and order by attempt and entry alone.
// A repeated fact adds no value tuple. Replacing it leaves the old verdict in the tuple log.
//
// These attributes supplement the issue, project, generation, task and report. The attester
// and place name the attesting step in the plan. The two block IDs distinguish tasks that reuse
// a slug. AttributeRun is the ID of the attesting step record, separate from the run's entry
// and attempt, the attested task's head and the head the step read.
const (
	AttributeAttester        = "attester"
	AttributeTaskBlockID     = "task_block_id"
	AttributeAttesterBlockID = "attester_block_id"
	AttributePlace           = "place"
	AttributeRun             = "run"
	AttributeEntry           = "entry"
	AttributeAttempt         = "attempt"
	AttributeSourceHead      = "source_head"
	AttributeReadHead        = "read_head"
	AttributeVerdict         = "verdict"
)

// The three verdicts of an attestation, the daemon's words. VerdictRead is a reviewer's completed
// read of the work, which is no approval: only a pass is.
const (
	VerdictPass = "pass"
	VerdictFail = "fail"
	VerdictRead = "read"
)

var attestationVerdicts = []string{VerdictPass, VerdictFail, VerdictRead}

var replaceableAttestationAttributes = []string{
	AttributeRun, AttributeEntry, AttributeAttempt, AttributeSourceHead, AttributeReadHead, AttributeVerdict, AttributeReport,
}

// AttestationWrite states the whole fact for one key (AttestationID). Step identifies the reporting
// run when known. Entry is the standing entry and Attempt is the join attempt, both zero or more.
// SourceHead and ReadHead are commits. Report is the handoff UUID or "" where none was named.
// PullRequest is nil when none was named. The route takes Project from the issue, not the request.
type AttestationWrite struct {
	Issue, Project                        string
	Generation                            int64
	Task, Attester                        string
	TaskBlockID                           string `json:"task_block_id,omitempty"`
	AttesterBlockID                       string `json:"attester_block_id,omitempty"`
	Place                                 int
	PullRequest                           *StepPullRequest
	Step                                  string
	Entry, Attempt                        int64
	SourceHead, ReadHead, Verdict, Report string
}

// Attestation is one attestation as its node holds it, with Writer and WrittenAt, the actor and
// the moment of the write that last set its fact (the newest of its value tuples). Report is ""
// where the attesting completion named no handoff.
//
// Attestation nodes keep evidence even after a task leaves the plan. With both block IDs in
// the key, a late report can update its own fact without replacing evidence for a recreated task.
type Attestation struct {
	ID, Issue, Project                    string
	Generation                            int64
	Task, Attester                        string
	TaskBlockID                           string `json:"task_block_id,omitempty"`
	AttesterBlockID                       string `json:"attester_block_id,omitempty"`
	Place                                 int
	PullRequest                           *StepPullRequest
	Step                                  string
	Entry, Attempt                        int64
	SourceHead, ReadHead, Verdict, Report string
	Writer                                model.Actor
	WrittenAt                             time.Time
}

// Record is the attestation as the routes give it: a Report of "" is none, which the record
// carries as null.
func (attestation Attestation) Record() model.AttestationRecord {
	record := model.AttestationRecord{
		Issue: attestation.Issue, Generation: attestation.Generation, Task: attestation.Task,
		Attester: attestation.Attester, TaskBlockID: attestation.TaskBlockID, AttesterBlockID: attestation.AttesterBlockID,
		Place: attestation.Place, Step: attestation.Step,
		Entry: attestation.Entry, Attempt: attestation.Attempt, SourceHead: attestation.SourceHead,
		ReadHead: attestation.ReadHead, Verdict: attestation.Verdict, Report: textOrNull(attestation.Report),
		Writer: attestation.Writer, WrittenAt: attestation.WrittenAt,
	}
	if attestation.PullRequest != nil {
		record.Repo = &attestation.PullRequest.Repo
		record.PullRequest = &attestation.PullRequest.Number
	}
	return record
}

// AttestationID keys a verdict by issue, plan generation, attested task, attesting task and the
// attesting step's place. The task slugs cannot contain `/`. If either block ID is present, the
// key adds both, escaped separately so delimiters in them cannot change the key's boundaries.
// A named pull request appends its lowercase repository and number. Omitting both block IDs
// and the pull request preserves the key older writers use.
func AttestationID(issue string, generation int64, task, attester string, place int, taskBlockID, attesterBlockID string, pull *StepPullRequest) string {
	id := fmt.Sprintf("%s/%d/%s/%s/%d", issue, generation, task, attester, place)
	if taskBlockID != "" || attesterBlockID != "" {
		id += "/task:" + url.PathEscape(taskBlockID) + "/attester:" + url.PathEscape(attesterBlockID)
	}
	if pull != nil {
		id += "/" + strings.ToLower(pull.Repo) + "/" + strconv.Itoa(pull.Number)
	}
	return id
}

// PutAttestation writes one attestation inside the caller's transaction and answers it as it
// stands after the write. A named pull request orders writes by time, then attempt and entry.
// Legacy writes retain the attempt and entry order used by older daemons.
func PutAttestation(ctx context.Context, tx pgx.Tx, write AttestationWrite, actor model.Actor, at time.Time) (Attestation, error) {
	id, stated, err := write.attributes()
	if err != nil {
		return Attestation{}, err
	}
	kind := write.kind()
	at = at.Truncate(time.Microsecond)
	if _, _, err := putNode(ctx, tx, nodeWrite{
		kind: kind, id: id, issue: write.Issue, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(held map[string]json.RawMessage) ([]string, error) {
			heldAttempt, attempted, err := heldNumber(held, AttributeAttempt)
			if err != nil {
				return nil, fmt.Errorf("decode the attempt of attestation %s: %w", id, err)
			}
			heldEntry, _, err := heldNumber(held, AttributeEntry)
			if err != nil {
				return nil, fmt.Errorf("decode the entry of attestation %s: %w", id, err)
			}
			if !attempted {
				return nil, nil
			}
			order := cmp.Or(cmp.Compare(write.Attempt, heldAttempt), cmp.Compare(write.Entry, heldEntry))
			if write.PullRequest != nil {
				var heldAt time.Time
				if err := tx.QueryRow(ctx, `select at from (`+latestAttestationTuple(`$1`, `$2`)+`) written`, kind, id).Scan(&heldAt); err != nil {
					return nil, fmt.Errorf("read the write time of attestation %s: %w", id, err)
				}
				order = cmp.Or(at.Compare(heldAt), order)
			}
			if order < 0 {
				return nil, nil
			}
			var differing []string
			for _, attribute := range stated {
				if !slices.Contains(replaceableAttestationAttributes, attribute.name) {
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
	}); err != nil {
		return Attestation{}, err
	}
	read, err := readAttestations(ctx, tx, write.Issue, &id)
	if err != nil {
		return Attestation{}, err
	}
	if len(read) != 1 {
		return Attestation{}, fmt.Errorf("the read of %s answers %d attestations of id %s, which this write holds", write.Issue, len(read), id)
	}
	return read[0], nil
}

// IssueAttestations reads the plan and evidence in one statement so a plan change cannot pair
// evidence with a plan from a different snapshot. If the latest plan of a generation has no task
// block IDs (or no plan has arrived), only legacy evidence is visible. Once that plan names any
// block ID, evidence is visible only where it states both block IDs and they are the IDs that plan
// gives its task and attester, without rechecking the roles at each place: a task the plan leaves
// unidentified cannot tell its own legacy evidence from an earlier occurrence's.
//
// Verdicts sort by generation, attested task, attesting task, place, repository and pull request
// number. The `part_of` lookups name the issue kind so they can use workflow_tuples_inbound. Each
// result gets its writer and time from the newest asserted value tuple, not the `part_of` tuple.
func IssueAttestations(ctx context.Context, q store.Queryer, issueKey string) ([]Attestation, error) {
	return readAttestations(ctx, q, issueKey, nil)
}

// kind is the node kind of the write's attestation. One that names a pull request has a kind of
// its own (KindPullRequestAttestation), which no earlier Dispatch reads.
func (write AttestationWrite) kind() string {
	if write.PullRequest != nil {
		return KindPullRequestAttestation
	}
	return KindAttestation
}

// latestAttestationTuple selects the newest value tuple of the attestation node whose kind and id
// the two expressions give: the actor and the moment of the write that last set its fact.
func latestAttestationTuple(kind, id string) string {
	return `select who, at from workflow_tuples
		where from_kind = ` + kind + ` and from_id = ` + id + ` and to_kind = '` + KindValue + `' and asserted
		order by seq desc limit 1`
}

// readAttestations serves IssueAttestations unless readBackNodeID names a single node. A write
// reads its own node back without the plan filter: the plan that uses the evidence may not have
// arrived yet or may no longer include the task.
func readAttestations(ctx context.Context, q store.Queryer, issue string, readBackNodeID *string) ([]Attestation, error) {
	rows, err := q.Query(ctx, `
		with latest_plans as (
			select distinct on (p.attributes->>'`+AttributeGeneration+`')
				p.attributes->>'`+AttributeGeneration+`' as generation, p.attributes->'`+AttributeTasks+`' as tasks
			from workflow_tuples t
			join workflow_nodes p on p.kind = t.from_kind and p.id = t.from_id
			where t.to_kind = '`+KindIssue+`' and t.to_id = $1 and t.kind = '`+RelationPartOf+`'
				and t.from_kind = '`+KindPlan+`' and t.asserted and $2::text is null
			order by p.attributes->>'`+AttributeGeneration+`', p.made_at desc, p.id desc
		), task_blocks as (
			select p.generation, jsonb_object_agg(task.id, coalesce(task.block_id, '')) as ids,
				bool_or(task.block_id <> '') as scoped
			from latest_plans p
			cross join lateral jsonb_to_recordset(p.tasks) as task(id text, block_id text)
			group by p.generation
		)
		select n.id, n.attributes, written.who, written.at
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join task_blocks p on p.generation = n.attributes->>'`+AttributeGeneration+`'
		cross join lateral (`+latestAttestationTuple(`n.kind`, `n.id`)+`) written
		where t.to_kind = '`+KindIssue+`' and t.to_id = $1 and t.kind = '`+RelationPartOf+`'
			and t.from_kind in ('`+KindAttestation+`', '`+KindPullRequestAttestation+`') and t.asserted
			and ($2::text is null or n.id = $2)
			and (
				$2::text is not null
				or (not coalesce(p.scoped, false)
					and coalesce(n.attributes->>'`+AttributeTaskBlockID+`', '') = ''
					and coalesce(n.attributes->>'`+AttributeAttesterBlockID+`', '') = '')
				or (n.attributes->>'`+AttributeTaskBlockID+`' <> '' and n.attributes->>'`+AttributeAttesterBlockID+`' <> ''
					and p.ids->>(n.attributes->>'`+AttributeTask+`') = n.attributes->>'`+AttributeTaskBlockID+`'
					and p.ids->>(n.attributes->>'`+AttributeAttester+`') = n.attributes->>'`+AttributeAttesterBlockID+`')
			)
	`, issue, readBackNodeID)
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
			strings.Compare(left.Attester, right.Attester), cmp.Compare(left.Place, right.Place),
			compareAttestationPull(left.PullRequest, right.PullRequest))
	})
	return attestations, nil
}

func compareAttestationPull(left, right *StepPullRequest) int {
	switch {
	case left == nil && right == nil:
		return 0
	case left == nil:
		return -1
	case right == nil:
		return 1
	default:
		return cmp.Or(strings.Compare(left.Repo, right.Repo), cmp.Compare(left.Number, right.Number))
	}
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
	// The key and the stored pair hold the repository in lower case, as Dispatch compares it.
	var pull *StepPullRequest
	if write.PullRequest != nil {
		pull = &StepPullRequest{Repo: strings.ToLower(write.PullRequest.Repo), Number: write.PullRequest.Number}
	}
	pulled, err := pull.attributes(ErrAttestationInput)
	if err != nil {
		return "", nil, err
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
	stated = append(stated, pulled...)
	text(AttributeAttester, write.Attester)
	if write.TaskBlockID != "" {
		text(AttributeTaskBlockID, write.TaskBlockID)
	}
	if write.AttesterBlockID != "" {
		text(AttributeAttesterBlockID, write.AttesterBlockID)
	}
	number(AttributePlace, int64(write.Place))
	text(AttributeRun, run.String())
	number(AttributeEntry, write.Entry)
	number(AttributeAttempt, write.Attempt)
	text(AttributeSourceHead, write.SourceHead)
	text(AttributeReadHead, write.ReadHead)
	text(AttributeVerdict, write.Verdict)
	text(AttributeReport, report)
	return AttestationID(write.Issue, write.Generation, write.Task, write.Attester, write.Place, write.TaskBlockID, write.AttesterBlockID, pull), stated, nil
}

// attestationAttributes is the node row's attributes as an attestation reads them.
type attestationAttributes struct {
	Issue           string `json:"issue"`
	Project         string `json:"project"`
	Generation      int64  `json:"generation"`
	Task            string `json:"task"`
	Attester        string `json:"attester"`
	TaskBlockID     string `json:"task_block_id"`
	AttesterBlockID string `json:"attester_block_id"`
	Place           int    `json:"place"`
	Repo            string `json:"repo"`
	PullRequest     int    `json:"pull_request"`
	Run             string `json:"run"`
	Entry           int64  `json:"entry"`
	Attempt         int64  `json:"attempt"`
	SourceHead      string `json:"source_head"`
	ReadHead        string `json:"read_head"`
	Verdict         string `json:"verdict"`
	Report          string `json:"report"`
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
	read := Attestation{
		ID: id, Issue: held.Issue, Project: held.Project, Generation: held.Generation, Task: held.Task,
		Attester: held.Attester, TaskBlockID: held.TaskBlockID, AttesterBlockID: held.AttesterBlockID,
		Place: held.Place, Step: held.Run, Entry: held.Entry, Attempt: held.Attempt,
		SourceHead: held.SourceHead, ReadHead: held.ReadHead, Verdict: held.Verdict, Report: held.Report,
		Writer: who, WrittenAt: at.UTC(),
	}
	if held.PullRequest != 0 {
		read.PullRequest = &StepPullRequest{Repo: held.Repo, Number: held.PullRequest}
	}
	return read, nil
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
