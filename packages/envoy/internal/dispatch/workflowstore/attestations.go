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

// The newest fact per source has a node of its own. Keeping a node per run lets a
// correction withdraw a failure without forgetting other runs that still revoke a pass.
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

// attestationFact is the one fact of an attestation that a write of a later attempt replaces whole.
var attestationFact = []string{
	AttributeRun, AttributeEntry, AttributeAttempt, AttributeSourceHead, AttributeReadHead, AttributeVerdict, AttributeReport,
}

// AttestationWrite states the whole fact for one key (AttestationID). Step is the attesting run's
// step record id, a UUID. Entry and Attempt are its entry and join attempt, zero or more.
// SourceHead and ReadHead are commits. Report is the handoff UUID or "" where none was named.
// The route takes Project from the issue's row, not the request.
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
	if pull := attestation.PullRequest; pull != nil {
		record.Repo, record.PullRequest = &pull.Repo, &pull.Number
	}
	return record
}

// AttestationID keeps the escaped block identities before the optional pull request.
func AttestationID(issue string, generation int64, task, attester string, place int, taskBlockID, attesterBlockID string, pull *StepPullRequest) string {
	return attestationID(issue, generation, task, attester, place, taskBlockID, attesterBlockID, attestationPull(pull))
}

func attestationID(issue string, generation int64, task, attester string, place int, taskBlockID, attesterBlockID string, pull *StepPullRequest) string {
	id := fmt.Sprintf("%s/%d/%s/%s/%d", issue, generation, task, attester, place)
	if taskBlockID != "" || attesterBlockID != "" {
		id += "/task:" + url.PathEscape(taskBlockID) + "/attester:" + url.PathEscape(attesterBlockID)
	}
	if pull != nil {
		id += "/" + pull.Repo + "/" + strconv.Itoa(pull.Number)
	}
	return id
}

const nativeAttestationAttempt = `
	and not exists (
		select 1 from workflow_task_imports imported
		cross join lateral jsonb_array_elements(coalesce(nullif(imported.contents->'attempts', 'null'::jsonb), '[]'::jsonb)) attempt
		where imported.issue_key = target.issue_key and imported.plan_id::text = target.plan_id
			and (attempt->>'id')::uuid = target.id
			and (attempt ? 'legacy_task' or attempt ? 'legacy_place')
	)
	and not exists (
		select 1 from workflow_tuples positional
		where positional.from_kind = '` + KindStep + `' and positional.from_id = target.id::text
			and positional.to_kind = '` + KindIssue + `' and positional.to_id = target.issue_key
			and positional.kind = '` + RelationPartOf + `' and positional.asserted
	)`

// PutAttestation keeps a source's newest fact and its per-run fact in the caller's transaction.
// A correction to an older run must still update its node so the verification writer wakes.
func PutAttestation(ctx context.Context, tx pgx.Tx, write AttestationWrite, actor model.Actor, at time.Time) (Attestation, error) {
	id, stated, err := write.attributes()
	if err != nil {
		return Attestation{}, err
	}
	runID := fmt.Sprintf("%s/%d/%d", id, write.Attempt, write.Entry)
	if _, _, err := putNode(ctx, tx, nodeWrite{
		kind: KindAttestationRun, id: runID, issue: write.Issue, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(held map[string]json.RawMessage) ([]string, error) {
			return differingAttestationFact(stated, held)
		},
	}); err != nil {
		return Attestation{}, err
	}
	if _, _, err := putNode(ctx, tx, nodeWrite{
		kind: write.kind(), id: id, issue: write.Issue, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(held map[string]json.RawMessage) ([]string, error) {
			attempt, found, err := heldNumber(held, AttributeAttempt)
			if err != nil {
				return nil, fmt.Errorf("decode the attempt of attestation %s: %w", id, err)
			}
			entry, _, err := heldNumber(held, AttributeEntry)
			if err != nil {
				return nil, fmt.Errorf("decode the entry of attestation %s: %w", id, err)
			}
			if !found || compareAttestationRun(write.Attempt, write.Entry, attempt, entry) < 0 {
				return nil, nil
			}
			return differingAttestationFact(stated, held)
		},
	}); err != nil {
		return Attestation{}, err
	}
	key := AttestationID(write.Issue, write.Generation, write.Task, write.Attester, write.Place, write.TaskBlockID, write.AttesterBlockID, nil)
	read, err := readAttestations(ctx, tx, write.Issue, &id, &key, nil)
	if err != nil {
		return Attestation{}, err
	}
	if len(read) != 1 {
		return Attestation{}, fmt.Errorf("the read of %s answers %d attestations of id %s, which this write holds", write.Issue, len(read), id)
	}
	return read[0], nil
}

func (write AttestationWrite) kind() string {
	if write.PullRequest != nil {
		return KindPullRequestAttestation
	}
	return KindAttestation
}

func differingAttestationFact(stated []attribute, held map[string]json.RawMessage) ([]string, error) {
	var differing []string
	for _, attr := range stated {
		if !slices.Contains(attestationFact, attr.name) {
			continue
		}
		text, err := heldValueText(held, attr.name)
		if err != nil {
			return nil, fmt.Errorf("decode the attestation's %s: %w", attr.name, err)
		}
		if text != attr.text {
			differing = append(differing, attr.name)
		}
	}
	return differing, nil
}

// IssueAttestations reads the plan and evidence in one snapshot. The latest plan of each
// generation selects the current block IDs, so stale task incarnations cannot revoke evidence.
func IssueAttestations(ctx context.Context, q store.Queryer, issueKey string) ([]Attestation, error) {
	return readAttestations(ctx, q, issueKey, nil, nil, nil)
}

// IssueAttestationsWithCurrentPulls keeps saved attestations readable while deriving
// the current task plan's named evidence from Dispatch's original reports.
func IssueAttestationsWithCurrentPulls(ctx context.Context, q store.Queryer, issue string) ([]Attestation, error) {
	current, err := currentTaskPullAttestations(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	return readAttestations(ctx, q, issue, nil, nil, current)
}

func (a Attestation) sameFact(b Attestation) bool {
	return a.Step == b.Step && a.Attempt == b.Attempt && a.Entry == b.Entry &&
		a.SourceHead == b.SourceHead && a.ReadHead == b.ReadHead && a.Verdict == b.Verdict && a.Report == b.Report
}

// AttestationRecords uses the caller's native Step numbers after revocations
// have selected the returned facts. A native run without a visible Step has no
// displayed number. Legacy runs keep the number their writer supplied.
// The saved import identifies positional runs that share a workflow attempt ID.
func AttestationRecords(ctx context.Context, q store.Queryer, issue string, attestations []Attestation, visible func(string) bool) ([]model.AttestationRecord, error) {
	records := make([]model.AttestationRecord, len(attestations))
	if len(attestations) == 0 {
		return records, nil
	}
	ids := make([]string, 0, len(attestations))
	for i, attestation := range attestations {
		records[i] = attestation.Record()
		ids = append(ids, attestation.Step)
	}
	rows, err := q.Query(ctx, `select target.id::text from workflow_task_attempts target
		where target.issue_key = $1 and target.id::text = any($2::text[])`+nativeAttestationAttempt, issue, ids)
	if err != nil {
		return nil, err
	}
	native, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(native) == 0 {
		return records, err
	}
	numbers := make(map[string]int64, len(native))
	for _, id := range native {
		numbers[id] = 0
	}
	steps, err := IssueNativeSteps(ctx, q, issue, nil, visible)
	if err != nil {
		return nil, err
	}
	for _, step := range steps {
		if _, known := numbers[step.ID]; known {
			numbers[step.ID] = int64(step.Attempt)
		}
	}
	for i := range records {
		if number, native := numbers[records[i].Step]; native {
			records[i].Attempt = number
		}
	}
	return records, nil
}

func readAttestations(ctx context.Context, q store.Queryer, issue string, only, key *string, current map[string]Attestation) ([]Attestation, error) {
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
		select n.kind, n.id, n.attributes, written.who, written.at, written.seq
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join task_blocks p on p.generation = n.attributes->>'`+AttributeGeneration+`'
		cross join lateral (
			select v.who, v.at, v.seq from workflow_tuples v
			where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = '`+KindValue+`' and v.asserted
			order by v.seq desc
			limit 1
		) written
		where t.to_kind = '`+KindIssue+`' and t.to_id = $1 and t.kind = '`+RelationPartOf+`' and t.asserted
			and t.from_kind in ('`+KindAttestation+`', '`+KindPullRequestAttestation+`', '`+KindAttestationRun+`')
			and ($2::text is null or n.id = $2 or starts_with(n.id, $2 || '/'))
			and (
				$2::text is not null
				or (not coalesce(p.scoped, false)
					and coalesce(n.attributes->>'`+AttributeTaskBlockID+`', '') = ''
					and coalesce(n.attributes->>'`+AttributeAttesterBlockID+`', '') = '')
				or (n.attributes->>'`+AttributeTaskBlockID+`' <> '' and n.attributes->>'`+AttributeAttesterBlockID+`' <> ''
					and p.ids->>(n.attributes->>'`+AttributeTask+`') = n.attributes->>'`+AttributeTaskBlockID+`'
					and p.ids->>(n.attributes->>'`+AttributeAttester+`') = n.attributes->>'`+AttributeAttesterBlockID+`')
			)
	`, issue, key)
	if err != nil {
		return nil, fmt.Errorf("read the attestations of %s: %w", issue, err)
	}
	defer rows.Close()
	attestations := make(map[string]Attestation)
	runs := make(map[attestationRunKey]attestationRun)
	for rows.Next() {
		var kind, id string
		var attributes, writer []byte
		var at time.Time
		var seq int64
		if err := rows.Scan(&kind, &id, &attributes, &writer, &at, &seq); err != nil {
			return nil, fmt.Errorf("read the attestations of %s: %w", issue, err)
		}
		attestation, err := attestationFrom(id, attributes, writer, at)
		if err != nil {
			return nil, err
		}
		if kind != KindAttestationRun && (only == nil || id == *only) {
			attestations[id] = attestation
		}
		run := attestationRunKey{attestation.key(), attestation.source(), attestation.Attempt, attestation.Entry}
		if runs[run].seq < seq {
			runs[run] = attestationRun{attestation, seq}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the attestations of %s: %w", issue, err)
	}
	for id, attestation := range current {
		run := attestationRunKey{attestation.key(), attestation.source(), attestation.Attempt, attestation.Entry}
		saved := runs[run].fact
		if saved.ID != "" && saved.sameFact(attestation) {
			attestation.Writer, attestation.WrittenAt = saved.Writer, saved.WrittenAt
		}
		attestations[id] = attestation
		// A saved non-pass still revokes other pulls until its own run is corrected.
		if saved.ID == "" || attestation.Verdict != VerdictPass {
			runs[run] = attestationRun{fact: attestation}
		}
	}
	revocations := attestationRevocations(runs)
	var answer []Attestation
	for _, attestation := range attestations {
		if revoked, ok := revokedBy(attestation, revocations[attestation.key()]); ok {
			revoked.ID, revoked.PullRequest = attestation.ID, attestation.PullRequest
			attestation = revoked
		}
		answer = append(answer, attestation)
	}
	slices.SortFunc(answer, compareAttestations)
	return answer, nil
}

func compareAttestations(left, right Attestation) int {
	return cmp.Or(cmp.Compare(left.Generation, right.Generation), strings.Compare(left.Task, right.Task),
		strings.Compare(left.Attester, right.Attester), cmp.Compare(left.Place, right.Place),
		compareAttestationSource(left.source(), right.source()))
}

type attestationKey struct {
	generation                   int64
	task, attester               string
	taskBlockID, attesterBlockID string
	place                        int
}

func (a Attestation) key() attestationKey {
	return attestationKey{a.Generation, a.Task, a.Attester, a.TaskBlockID, a.AttesterBlockID, a.Place}
}

func (a Attestation) source() StepPullRequest {
	if a.PullRequest != nil {
		return *a.PullRequest
	}
	return StepPullRequest{}
}

type attestationRunKey struct {
	key            attestationKey
	source         StepPullRequest
	attempt, entry int64
}

type attestationRun struct {
	fact Attestation
	seq  int64
}

func compareAttestationRun(leftAttempt, leftEntry, rightAttempt, rightEntry int64) int {
	return cmp.Or(cmp.Compare(leftAttempt, rightAttempt), cmp.Compare(leftEntry, rightEntry))
}

func compareAttestationSource(left, right StepPullRequest) int {
	return cmp.Or(strings.Compare(left.Repo, right.Repo), cmp.Compare(left.Number, right.Number))
}

func compareAttestationRevocation(left, right Attestation) int {
	return cmp.Or(compareAttestationRun(left.Attempt, left.Entry, right.Attempt, right.Entry),
		compareAttestationSource(left.source(), right.source()))
}

func attestationRevocations(runs map[attestationRunKey]attestationRun) map[attestationKey][2]Attestation {
	byKey := make(map[attestationKey][2]Attestation)
	for run, stored := range runs {
		fact := stored.fact
		if fact.Verdict == VerdictPass {
			continue
		}
		best := byKey[run.key]
		switch {
		case best[0].ID == "":
			best[0] = fact
		case best[0].source() == run.source:
			if compareAttestationRevocation(fact, best[0]) > 0 {
				best[0] = fact
			}
		case compareAttestationRevocation(fact, best[0]) > 0:
			best[1], best[0] = best[0], fact
		case best[1].ID == "" || compareAttestationRevocation(fact, best[1]) > 0:
			best[1] = fact
		}
		byKey[run.key] = best
	}
	return byKey
}

func revokedBy(own Attestation, best [2]Attestation) (Attestation, bool) {
	for _, other := range best {
		if other.ID != "" && other.source() != own.source() &&
			compareAttestationRun(other.Attempt, other.Entry, own.Attempt, own.Entry) >= 0 {
			return other, true
		}
	}
	return Attestation{}, false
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
	if err := write.PullRequest.validate(ErrAttestationInput); err != nil {
		return "", nil, err
	}
	pull := attestationPull(write.PullRequest)

	var stated []attribute
	text := func(name, value string) { stated = append(stated, textAttribute(name, value)) }
	number := func(name string, value int64) {
		stated = append(stated, numberAttribute(name, value))
	}
	text(AttributeIssue, write.Issue)
	if write.Project != "" {
		text(AttributeProject, write.Project)
	}
	number(AttributeGeneration, write.Generation)
	text(AttributeTask, write.Task)
	text(AttributeAttester, write.Attester)
	if write.TaskBlockID != "" {
		text(AttributeTaskBlockID, write.TaskBlockID)
	}
	if write.AttesterBlockID != "" {
		text(AttributeAttesterBlockID, write.AttesterBlockID)
	}
	stated = append(stated, pull.attributes()...)
	number(AttributePlace, int64(write.Place))
	text(AttributeRun, run.String())
	number(AttributeEntry, write.Entry)
	number(AttributeAttempt, write.Attempt)
	text(AttributeSourceHead, write.SourceHead)
	text(AttributeReadHead, write.ReadHead)
	text(AttributeVerdict, write.Verdict)
	text(AttributeReport, report)
	return attestationID(write.Issue, write.Generation, write.Task, write.Attester, write.Place, write.TaskBlockID, write.AttesterBlockID, pull), stated, nil
}

func attestationPull(pull *StepPullRequest) *StepPullRequest {
	if pull == nil {
		return nil
	}
	return &StepPullRequest{Repo: strings.ToLower(pull.Repo), Number: pull.Number}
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
