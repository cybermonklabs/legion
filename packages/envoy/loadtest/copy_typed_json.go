package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The kinds of value a stored document holds. They are what a scrub and a replica each need to
// know: a number (a bool among them), a time and a word of the server's protocol stay; a repository
// and a branch are shared by every replica, and so are a role and a task's steps; the others name
// rows, sessions or events of their own replica. An event stands as a number or as its digits.
const (
	copyJSONObject     = "object"
	copyJSONMap        = "map"
	copyJSONArray      = "array"
	copyJSONTuple      = "tuple"
	copyJSONNumber     = "number"
	copyJSONTime       = "time"
	copyJSONWord       = "word"
	copyJSONIdentity   = "identity"
	copyJSONSession    = "session"
	copyJSONTarget     = "target"
	copyJSONEvent      = "event"
	copyJSONRole       = "role"
	copyJSONSteps      = "steps"
	copyJSONRepository = "repository"
	copyJSONBranch     = "branch"
	copyJSONProse      = "prose"
)

const copyJSONWordMax = 80

// copyJSONShape says what each value of a stored document is. A map's keys are identities.
type copyJSONShape struct {
	Kind    string                    `json:"kind"`
	Fields  map[string]*copyJSONShape `json:"fields,omitempty"`
	Element *copyJSONShape            `json:"element,omitempty"`
	Tuple   []*copyJSONShape          `json:"tuple,omitempty"`
}

func copyJSONLeaf(kind string) *copyJSONShape { return &copyJSONShape{Kind: kind} }

func copyJSONList(element *copyJSONShape) *copyJSONShape {
	return &copyJSONShape{Kind: copyJSONArray, Element: element}
}

func copyJSONMapOf(element *copyJSONShape) *copyJSONShape {
	return &copyJSONShape{Kind: copyJSONMap, Element: element}
}

func copyJSONFields(leaves map[string]string, nested map[string]*copyJSONShape) *copyJSONShape {
	fields := map[string]*copyJSONShape{}
	maps.Copy(fields, nested)
	for kind, names := range leaves {
		for name := range strings.FieldsSeq(names) {
			fields[name] = copyJSONLeaf(kind)
		}
	}
	return &copyJSONShape{Kind: copyJSONObject, Fields: fields}
}

var copyJSONIdentities = copyJSONList(copyJSONLeaf(copyJSONIdentity))

// copyPlanTask is a task of a plan with every field that a column stores beside it: the slot key of
// a saved plan, and the authority and launch roles of an attempt.
var copyPlanTask = copyJSONFields(map[string]string{
	copyJSONIdentity:   "id block_id slot_key type agent model child_issue fixes_defect team_issue team_plan_attempt custody_previous",
	copyJSONRole:       "role",
	copyJSONWord:       "workspace",
	copyJSONRepository: "repository",
	copyJSONNumber:     "merges pull_request revoked_by_fold",
	copyJSONProse:      "text role_prompt",
}, map[string]*copyJSONShape{
	"steps":     copyJSONList(copyJSONLeaf(copyJSONSteps)),
	"needs":     copyJSONIdentities,
	"attests":   copyJSONIdentities,
	"attesters": copyJSONList(copyJSONFields(map[string]string{copyJSONIdentity: "task", copyJSONNumber: "place"}, nil)),
	"guidance":  copyJSONFields(map[string]string{copyJSONProse: "skills docs"}, nil),
	"qualified_needs": copyJSONList(copyJSONFields(map[string]string{
		copyJSONIdentity: "reference issue task_key",
	}, nil)),
	"dependency_inputs": copyJSONList(copyJSONFields(map[string]string{
		copyJSONIdentity: "issue task_key attempt revision", copyJSONRepository: "repository", copyJSONEvent: "evidence",
	}, nil)),
	"execution_capability": copyJSONFields(map[string]string{copyJSONRepository: "repository", copyJSONRole: "role"}, nil),
	"launch_role_types":    copyJSONMapOf(copyJSONLeaf(copyJSONRole)),
})

// copyJSONShapes are the stored documents the copy reads by their shape, by table and column: those
// that hold free text beside words the server reads, or name sessions, events, branches or
// repositories. Their fields are those of the target server's writers.
var copyJSONShapes = func() map[string]map[string]*copyJSONShape {
	pull := copyJSONFields(map[string]string{
		copyJSONRepository: "repository", copyJSONNumber: "number repository_id pull_id", copyJSONIdentity: "merge_commit",
	}, nil)
	placement := copyJSONFields(map[string]string{
		copyJSONWord: "workspace", copyJSONIdentity: "place_key revision", copyJSONRepository: "repository",
		copyJSONNumber: "pull_request repository_id pull_id",
	}, nil)
	receipt := copyJSONFields(map[string]string{
		copyJSONIdentity: "id issue run handoff_id commit", copyJSONSession: "session", copyJSONWord: "status verdict",
		copyJSONNumber: "launch handoff_version return_to rating", copyJSONProse: "reason summary body rating_reason",
	}, map[string]*copyJSONShape{"failed_tasks": copyJSONIdentities, "pull_request": pull})
	inputs := copyJSONList(copyJSONFields(map[string]string{copyJSONIdentity: "attempt", copyJSONNumber: "attests"}, nil))
	archive := copyJSONFields(map[string]string{
		copyJSONIdentity: "task commit", copyJSONRepository: "repository", copyJSONProse: "tag",
	}, nil)
	plan := copyJSONFields(map[string]string{
		copyJSONIdentity: "id issue artifact_id", copyJSONNumber: "generation version text_edit_base_version",
		copyJSONWord: "source plan_group", copyJSONRole: "production_check_role",
	}, map[string]*copyJSONShape{
		"tasks": copyJSONList(copyPlanTask),
		"attempts": copyJSONList(copyJSONFields(map[string]string{
			copyJSONIdentity: "task task_key attempt", copyJSONWord: "state",
		}, nil)),
	})
	planWrite := copyJSONFields(map[string]string{
		copyJSONIdentity: "artifact_id plan_attempt", copyJSONSession: "architect_session",
		copyJSONNumber: "generation version previous_version", copyJSONWord: "source plan_group", copyJSONRole: "production_check_role",
	}, map[string]*copyJSONShape{
		"actor":         copyJSONFields(nil, nil),
		"tasks":         copyJSONList(copyPlanTask),
		"archives":      copyJSONList(archive),
		"cancellations": copyJSONList(copyJSONFields(map[string]string{copyJSONIdentity: "task", copyJSONProse: "reason"}, nil)),
		"transfers":     copyJSONList(copyJSONFields(map[string]string{copyJSONIdentity: "task binding"}, nil)),
	})
	attempt := copyJSONFields(map[string]string{
		copyJSONIdentity: "id task team_run previous_attempt type model legacy_task", copyJSONTime: "started_at",
		copyJSONWord: "decision", copyJSONRole: "role",
		copyJSONNumber: "current result check_serial plan_version legacy_place legacy_review_id",
	}, map[string]*copyJSONShape{
		"inputs": inputs,
		"launches": copyJSONList(copyJSONFields(map[string]string{
			copyJSONNumber: "number retired readiness_revision", copyJSONSession: "session",
			copyJSONIdentity: "agent_key binding_id", copyJSONWord: "result",
		}, map[string]*copyJSONShape{"placement": placement})),
		"prepared_placement": placement,
		"report":             receipt,
	})
	imported := copyJSONFields(map[string]string{copyJSONIdentity: "import_id team_run"}, map[string]*copyJSONShape{
		"plan":                     plan,
		"attempts":                 copyJSONList(attempt),
		"stopped_tasks":            copyJSONIdentities,
		"completed_without_commit": copyJSONIdentities,
		"person_wait":              copyJSONFields(map[string]string{copyJSONIdentity: "id ask_id", copyJSONNumber: "ask_revision"}, nil),
		"waits": copyJSONList(copyJSONFields(map[string]string{
			copyJSONIdentity: "id attempt", copyJSONSession: "session", copyJSONProse: "waiting_on",
			copyJSONTime: "wake_at", copyJSONEvent: "source_event_id",
		}, nil)),
		"notices": copyJSONList(copyJSONFields(map[string]string{
			copyJSONIdentity: "id source_id", copyJSONWord: "kind state", copyJSONTarget: "recipient",
			copyJSONSession: "session original_session", copyJSONEvent: "source_event_id", copyJSONTime: "owed_at",
			copyJSONNumber: "attempt sequence thread_version",
		}, nil)),
	})
	measured := copyJSONFields(map[string]string{copyJSONBranch: "branch", copyJSONProse: "environment"}, nil)
	rules := copyJSONFields(map[string]string{copyJSONNumber: "Read MergeQueue"}, map[string]*copyJSONShape{
		"CheckApps": copyJSONMapOf(copyJSONList(copyJSONLeaf(copyJSONNumber))),
	})
	reviews := copyJSONFields(map[string]string{
		copyJSONNumber: "Approvals CodeOwners LastPushApproval ThreadResolution RequiredReviewers",
	}, nil)
	checks := copyJSONFields(map[string]string{copyJSONIdentity: "commit"}, map[string]*copyJSONShape{
		"contexts": copyJSONList(copyJSONFields(map[string]string{
			copyJSONIdentity: "name", copyJSONNumber: "app run", copyJSONWord: "state conclusion", copyJSONTime: "at",
		}, nil)),
	})
	readiness := copyJSONFields(map[string]string{
		copyJSONIdentity: "head base merge_commit", copyJSONBranch: "base_ref", copyJSONWord: "review conflict", copyJSONTime: "read_at",
		copyJSONNumber: "repository_id pull_id mergeability_pending non_candidate head_approvals all_approvals_current open_review_requests",
	}, map[string]*copyJSONShape{
		"rules": copyJSONFields(map[string]string{copyJSONBranch: "ref", copyJSONTime: "read_at policy_at"}, map[string]*copyJSONShape{
			"required": copyJSONIdentities, "checks": rules, "reviews": reviews,
		}),
		"head_checks": checks, "merge_checks": checks,
	})
	basis := &copyJSONShape{Kind: copyJSONTuple, Tuple: []*copyJSONShape{
		copyJSONLeaf(copyJSONBranch), copyJSONLeaf(copyJSONIdentity), copyJSONLeaf(copyJSONWord), copyJSONLeaf(copyJSONWord),
		copyJSONLeaf(copyJSONWord), copyJSONLeaf(copyJSONNumber), copyJSONLeaf(copyJSONNumber), copyJSONLeaf(copyJSONNumber),
		copyJSONLeaf(copyJSONBranch), checks, reviews, copyJSONIdentities, rules, copyJSONLeaf(copyJSONBranch),
		copyJSONLeaf(copyJSONTime), copyJSONLeaf(copyJSONIdentity), copyJSONLeaf(copyJSONTime),
	}}
	return map[string]map[string]*copyJSONShape{
		"check_result_supersessions": {"earlier_context": measured, "later_context": measured},
		"check_state_sets": {"pull_checks": copyJSONFields(map[string]string{copyJSONNumber: "event_seq verification_version"}, map[string]*copyJSONShape{
			"pulls": copyJSONList(copyJSONFields(map[string]string{
				copyJSONRepository: "repository", copyJSONNumber: "number", copyJSONBranch: "branch",
			}, map[string]*copyJSONShape{"checks": copyJSONIdentities})),
		})},
		"issue_close_requests": {"children": copyJSONList(copyJSONFields(map[string]string{copyJSONIdentity: "key project"}, map[string]*copyJSONShape{
			"delivery": copyJSONFields(map[string]string{copyJSONProse: "base"}, map[string]*copyJSONShape{
				"joins": copyJSONList(copyJSONFields(map[string]string{
					copyJSONRepository: "input pull", copyJSONIdentity: "project",
				}, nil)),
				"unknown_default_branches": copyJSONList(copyJSONLeaf(copyJSONRepository)),
			}),
		}))},
		"pull_request_window_facts": {"github_readiness": readiness},
		"workflow_nodes": {"plan_cancellation_answers": copyJSONMapOf(copyJSONFields(map[string]string{copyJSONEvent: "event_id"}, map[string]*copyJSONShape{
			"body": planWrite, "record": plan, "event_ids": copyJSONList(copyJSONLeaf(copyJSONEvent)),
		}))},
		"workflow_plan_cancellation_answers": {"request_body": planWrite, "answer": plan},
		"workflow_run_launches": {
			"placement": placement,
			"scope_end": copyJSONFields(map[string]string{
				copyJSONWord: "kind", copyJSONSession: "session", copyJSONNumber: "generation", copyJSONTime: "at",
			}, nil),
			"review_comparison": copyJSONFields(map[string]string{
				copyJSONRepository: "repository", copyJSONNumber: "repository_id pull_request previous_is_ancestor",
				copyJSONIdentity: "base head previous_receipt previous merge_base", copyJSONWord: "state",
			}, nil),
		},
		"workflow_run_report_acceptances": {"original_reply": receipt},
		"workflow_run_reports": {
			"result_pull_request": pull,
			"protected_test_evidence": copyJSONFields(map[string]string{
				copyJSONRepository: "CheckRepository", copyJSONEvent: "Finalization", copyJSONNumber: "Serial",
				copyJSONIdentity: "Agent", copyJSONSession: "Session",
			}, map[string]*copyJSONShape{
				"Delivery": copyJSONFields(map[string]string{
					copyJSONRepository: "Repository", copyJSONIdentity: "Head Merge", copyJSONBranch: "Base", copyJSONNumber: "Number",
				}, nil),
				"Inputs": copyJSONList(copyJSONFields(map[string]string{copyJSONIdentity: "Attempt Receipt", copyJSONNumber: "Attests"}, nil)),
			}),
		},
		"workflow_task_attempts": {"task": copyPlanTask},
		"workflow_task_carried_heads": {"joined_approvals": copyJSONList(copyJSONFields(map[string]string{
			copyJSONIdentity: "tree observed_merge", copyJSONTime: "approved_at confirmed_at ended_at",
		}, map[string]*copyJSONShape{
			"receipts": copyJSONIdentities, "verification": copyJSONIdentities,
			"verification_basis": copyJSONFields(map[string]string{
				copyJSONIdentity: "artifact", copyJSONBranch: "branch", copyJSONNumber: "sequence",
			}, map[string]*copyJSONShape{"checks": copyJSONMapOf(copyJSONLeaf(copyJSONWord))}),
		}))},
		"workflow_task_github_readiness_owed": {"basis": basis},
		"workflow_task_import_continuations": {"contents": copyJSONFields(map[string]string{
			copyJSONIdentity: "import_id plan_id", copyJSONNumber: "generation start",
		}, map[string]*copyJSONShape{"attempt": attempt})},
		"workflow_task_imports": {"contents": imported},
		"workflow_task_slots":   {"archive": archive},
	}
}()

type copyJSONImage func(kind, value string) (string, error)

func keepJSONValue(_, value string) (string, error) { return value, nil }

// rewrite answers the document with image of each of its strings and map keys, its fields and
// numbers as they stand and in their order. It refuses a value that the shape does not name, by the
// value's place and never its text.
func (s *copyJSONShape) rewrite(raw []byte, image copyJSONImage) ([]byte, error) {
	in := json.NewDecoder(bytes.NewReader(raw))
	in.UseNumber()
	var out bytes.Buffer
	if err := s.write(in, &out, "$", image); err != nil {
		return nil, err
	}
	if _, err := in.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more follows the document")
	}
	return out.Bytes(), nil
}

func (s *copyJSONShape) write(in *json.Decoder, out *bytes.Buffer, path string, image copyJSONImage) error {
	token, err := in.Token()
	if err != nil {
		return fmt.Errorf("%s is no JSON", path)
	}
	refused := func() error { return fmt.Errorf("its shape names no %T at %s", token, path) }
	if s == nil {
		return refused()
	}
	switch value := token.(type) {
	case nil:
		out.WriteString("null")
		return nil
	case bool:
		if s.Kind != copyJSONNumber {
			return refused()
		}
		out.WriteString(strconv.FormatBool(value))
		return nil
	case json.Number:
		if s.Kind != copyJSONNumber && s.Kind != copyJSONEvent {
			return refused()
		}
		out.WriteString(value.String())
		return nil
	case string:
		if !s.holds(value) {
			return refused()
		}
		return writeCopyJSONString(out, s.Kind, value, image)
	}
	switch {
	case token == json.Delim('{') && (s.Kind == copyJSONObject || s.Kind == copyJSONMap):
		out.WriteByte('{')
		for n := 0; in.More(); n++ {
			token, err := in.Token()
			key, named := token.(string)
			if err != nil || !named {
				return fmt.Errorf("%s is no JSON", path)
			}
			if n > 0 {
				out.WriteByte(',')
			}
			field, at, keyImage := s.Fields[key], path+"."+key, copyJSONImage(keepJSONValue)
			if s.Kind == copyJSONMap {
				field, at, keyImage = s.Element, path+".*", image
			}
			if err := writeCopyJSONString(out, copyJSONIdentity, key, keyImage); err != nil {
				return err
			}
			out.WriteByte(':')
			if err := field.write(in, out, at, image); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	case token == json.Delim('[') && (s.Kind == copyJSONArray || s.Kind == copyJSONTuple):
		out.WriteByte('[')
		for n := 0; in.More(); n++ {
			if n > 0 {
				out.WriteByte(',')
			}
			element := s.Element
			if s.Kind == copyJSONTuple {
				if n == len(s.Tuple) {
					return refused()
				}
				element = s.Tuple[n]
			}
			if err := element.write(in, out, fmt.Sprintf("%s[%d]", path, n), image); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	default:
		return refused()
	}
	if _, err := in.Token(); err != nil {
		return fmt.Errorf("%s is no JSON", path)
	}
	return nil
}

func (s *copyJSONShape) holds(value string) bool {
	switch s.Kind {
	case copyJSONObject, copyJSONMap, copyJSONArray, copyJSONTuple, copyJSONNumber:
		return false
	case copyJSONTime:
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	case copyJSONWord:
		return len(value) <= copyJSONWordMax && !strings.ContainsFunc(value, unicode.IsSpace)
	}
	return true
}

func writeCopyJSONString(out *bytes.Buffer, kind, value string, image copyJSONImage) error {
	if value != "" {
		var err error
		if value, err = image(kind, value); err != nil {
			return err
		}
	}
	text, err := json.Marshal(value)
	out.Write(text)
	return err
}

func (s *copyJSONShape) holdsText() bool {
	if s == nil {
		return false
	}
	switch s.Kind {
	case copyJSONProse, copyJSONRole, copyJSONSteps:
		return true
	}
	return s.Element.holdsText() || slices.ContainsFunc(s.Tuple, (*copyJSONShape).holdsText) ||
		slices.ContainsFunc(slices.Collect(maps.Values(s.Fields)), (*copyJSONShape).holdsText)
}

var copyJSONRepositoryForm = regexp.MustCompile(strings.TrimSuffix(copyRepoForm, "$") + `(?:#[0-9]+)?$`)

// privateJSONText is the first image of a private document: made-up prose, and the made-up word
// that each other rule gives a role no server names. Equal prose has equal images, since the server
// compares a plan's tasks with those an import and an attempt hold. The later rules rename a
// private repository by its form, so a value of no such form is replaced here.
func privateJSONText(seed uint64) copyJSONImage {
	role := copyKept{fields: map[string]copyKeptField{"": copyRoleKept}, seed: seed}
	return func(kind, value string) (string, error) {
		switch kind {
		case copyJSONProse:
			return replacePrivateString(value, hashScrubSeed(seed, "", value, 0)), nil
		case copyJSONRole:
			value, _ = role.value("", value)
		case copyJSONSteps:
			return copyPlanStepRoles(value, seed), nil
		case copyJSONRepository:
			if !copyJSONRepositoryForm.MatchString(value) {
				return strings.Repeat("x", len(value)), nil
			}
		}
		return value, nil
	}
}

func (s *copyJSONShape) scrub(orig any, ct colTypeInfo, seed uint64) (any, error) {
	raw, ok := orig.([]byte)
	if !ok {
		return nil, fmt.Errorf("unexpected JSON Go type %T", orig)
	}
	out, err := s.rewrite(raw, privateJSONText(seed))
	if ct.udtName == "bytea" {
		return out, err
	}
	return string(out), err
}

type copyJSONColumn struct {
	table, column string
	read, typ     string
	shape         *copyJSONShape
}

type copyJSONRow struct {
	rel     uint32
	tid     string
	raw     []byte
	private bool
}

func copyJSONColumns(ctx context.Context, pool *store.Pool) ([]copyJSONColumn, error) {
	types, err := loadColumnTypes(ctx, pool)
	if err != nil {
		return nil, err
	}
	var columns []copyJSONColumn
	for _, table := range slices.Sorted(maps.Keys(copyJSONShapes)) {
		for _, column := range slices.Sorted(maps.Keys(copyJSONShapes[table])) {
			held, ok := types[table][column]
			if !ok {
				continue
			}
			c := copyJSONColumn{table: table, column: column, read: "t." + quoteIdent(column), typ: held.udtName, shape: copyJSONShapes[table][column]}
			if c.typ != "bytea" {
				c.read += "::text"
			}
			columns = append(columns, c)
		}
	}
	return columns, nil
}

// copyPlanTaskColumns are the two places of a saved plan's tasks, which the rules of a node's
// attributes and values copy.
var copyPlanTaskColumns = []copyJSONColumn{
	{table: copyKindWorkflowNodes, column: "attributes", read: "(t.attributes->'tasks')::text", shape: copyJSONList(copyPlanTask)},
	{table: copyKindWorkflowTuples, column: "to_id", read: "case when t.kind = 'tasks' and t.to_kind = 'value' then t.to_id end", shape: copyJSONList(copyPlanTask)},
}

// owner is the predicate that a row is private, and its arguments. Each row of a table that no
// project or issue owns is rewritten as a private one is, as the id rule rewrites its columns.
func (c copyJSONColumn) owner(schema *copyIDSchema, privateProjects []string) (string, []any) {
	if !schema.holdsPrivateRows(c.table, nil) {
		return "true", nil
	}
	return "coalesce(" + schema.private(c.table, "t", 0, nil) + ", false)", []any{privateProjects}
}

func (c copyJSONColumn) each(ctx context.Context, q store.Queryer, private string, args []any, read func(row copyJSONRow) error) error {
	rows, err := q.Query(ctx, fmt.Sprintf("select t.tableoid, t.ctid::text, %s, %s from %s t where %s is not null",
		c.read, private, quoteIdent(c.table), c.read), args...)
	if err == nil {
		var row copyJSONRow
		_, err = pgx.ForEachRow(rows, []any{&row.rel, &row.tid, &row.raw, &row.private}, func() error { return read(row) })
	}
	if err != nil {
		return fmt.Errorf("read the documents of %s.%s: %w", c.table, c.column, err)
	}
	return nil
}

func (c copyJSONColumn) rewritePrivate(ctx context.Context, tx pgx.Tx, private string, args []any, image copyJSONImage) error {
	var changed []copyJSONRow
	if err := c.each(ctx, tx, private, args, func(row copyJSONRow) error {
		if !row.private {
			return nil
		}
		differs := false
		out, err := c.shape.rewrite(row.raw, func(kind, value string) (string, error) {
			out, err := image(kind, value)
			differs = differs || out != value
			return out, err
		})
		if err == nil && differs {
			row.raw = out
			changed = append(changed, row)
		}
		return err
	}); err != nil {
		return err
	}
	update := fmt.Sprintf("update %s t set %s = $1::%s where t.tableoid = $2 and t.ctid = $3::tid", quoteIdent(c.table), quoteIdent(c.column), quoteIdent(c.typ))
	for chunk := range slices.Chunk(changed, copyScrubBatchRows) {
		batch := &pgx.Batch{}
		for _, row := range chunk {
			var value any = row.raw
			if c.typ != "bytea" {
				value = string(row.raw)
			}
			batch.Queue(update, value, row.rel, row.tid)
		}
		if err := sendCopyBatch(ctx, tx, batch); err != nil {
			return fmt.Errorf("write the documents of %s.%s: %w", c.table, c.column, err)
		}
	}
	return nil
}

// checkCopyJSON reads every document of the source by its shape, so that a copy that no shape can
// read is refused before its first write.
func checkCopyJSON(ctx context.Context, pool *store.Pool) error {
	columns, err := copyJSONColumns(ctx, pool)
	if err != nil {
		return err
	}
	for _, c := range slices.Concat(columns, copyPlanTaskColumns) {
		if err := c.each(ctx, pool, "false", nil, func(row copyJSONRow) error {
			_, err := c.shape.rewrite(row.raw, keepJSONValue)
			return err
		}); err != nil {
			return fmt.Errorf("a stored document has a form that copyJSONShapes lacks, so the copy writes nothing: %w", err)
		}
	}
	return nil
}

// scrubPrivateJSON replaces the free text of the private documents that no rule names a text column.
func scrubPrivateJSON(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	columns, err := copyJSONColumns(ctx, pool)
	if err != nil {
		return err
	}
	schema, err := readCopyIDSchema(ctx, pool)
	if err != nil {
		return err
	}
	for _, c := range columns {
		if slices.Contains(copyRules[c.table].TextCols, c.column) || !c.shape.holdsText() {
			continue
		}
		stage := "json:" + c.table + "." + c.column
		if done, err := checkpoint.stage(ctx, stage, nil); err != nil {
			return err
		} else if done {
			continue
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		private, args := c.owner(schema, privateProjects)
		if err := c.rewritePrivate(ctx, tx, private, args, privateJSONText(seedBase)); err != nil {
			return err
		}
		if err := checkpoint.commitStage(ctx, tx, stage, nil); err != nil {
			return err
		}
	}
	return nil
}

func jsonRepositories(ctx context.Context, pool *store.Pool, privateProjects []string) (private map[string]bool, public []string, err error) {
	columns, err := copyJSONColumns(ctx, pool)
	if err != nil {
		return nil, nil, err
	}
	schema, err := readCopyIDSchema(ctx, pool)
	if err != nil {
		return nil, nil, err
	}
	private = map[string]bool{}
	for _, c := range slices.Concat(columns, copyPlanTaskColumns) {
		owner, args := c.owner(schema, privateProjects)
		if args == nil {
			continue
		}
		if err := c.each(ctx, pool, owner, args, func(row copyJSONRow) error {
			_, err := c.shape.rewrite(row.raw, func(kind, value string) (string, error) {
				if repo, _, _ := strings.Cut(strings.ToLower(value), "#"); kind == copyJSONRepository && copyJSONRepositoryForm.MatchString(repo) {
					if row.private {
						private[repo] = true
					} else {
						public = append(public, repo)
					}
				}
				return value, nil
			})
			return err
		}); err != nil {
			return nil, nil, err
		}
	}
	slices.Sort(public)
	return private, slices.Compact(public), nil
}

// readJSON gives collect the words and branches of the private documents, and answers the words
// the public ones hold, whose branches it adds to branches. No image takes a word that either holds.
func (x *copyPrivateIDs) readJSON(ctx context.Context, pool *store.Pool, columns []copyJSONColumn, schema *copyIDSchema, privateProjects []string, collect copyVersionMaps, branches map[string]bool) (map[string]bool, error) {
	public := map[string]bool{}
	for _, c := range columns {
		owner, args := c.owner(schema, privateProjects)
		if err := c.each(ctx, pool, owner, args, func(row copyJSONRow) error {
			_, err := c.shape.rewrite(row.raw, func(kind, value string) (string, error) {
				if kind == copyJSONProse || kind == copyJSONWord || kind == copyJSONTime {
					return value, nil
				}
				eachWord(value, func(word string) {
					x.taken[strings.ToLower(word)] = true
					if !row.private {
						public[word] = true
					}
				})
				switch {
				case args == nil || kind == copyJSONRepository:
				case !row.private:
					if kind == copyJSONBranch {
						branches[value] = true
					}
				case kind == copyJSONBranch:
					return collect.branch(value)
				default:
					collect.reference(value)
				}
				return value, nil
			})
			return err
		}); err != nil {
			return nil, err
		}
	}
	return public, nil
}

// rewriteJSON writes the image of each name in the private documents. A readiness that a public
// issue owes is rewritten with them, since the server compares it with the one its repository's
// window facts hold, which no issue owns.
func (m copyVersionMaps) rewriteJSON(ctx context.Context, tx pgx.Tx, columns []copyJSONColumn, schema *copyIDSchema, privateProjects []string) error {
	for _, c := range columns {
		owner, args := c.owner(schema, privateProjects)
		if c.table == "workflow_task_github_readiness_owed" {
			owner, args = "true", nil
		}
		if err := c.rewritePrivate(ctx, tx, owner, args, func(kind, value string) (string, error) {
			switch kind {
			case copyJSONProse, copyJSONWord, copyJSONTime:
				return value, nil
			case copyJSONRepository:
				return m.names(value), nil
			case copyJSONBranch:
				return m.branch(value)
			}
			return m.reference(value), nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// copyJSONFunctionSQL maps a document for a replica by its shape. A value of a kind that every
// replica shares stays, and so does an event no map holds, as loadtest_copy.ev keeps it.
const copyJSONFunctionSQL = `
create function loadtest_copy.typed_json(p jsonb, shape jsonb, r integer) returns jsonb language plpgsql stable as $f$
declare
	kind text := shape->>'kind';
	x text;
begin
	if p is null or p in ('null', '""') then
		return p;
	end if;
	case kind
	when 'object' then
		return (select coalesce(jsonb_object_agg(e.key, loadtest_copy.typed_json(e.value, shape->'fields'->e.key, r)), '{}') from jsonb_each(p) e);
	when 'map' then
		return (select coalesce(jsonb_object_agg(loadtest_copy.ids(e.key, r), loadtest_copy.typed_json(e.value, shape->'element', r)), '{}') from jsonb_each(p) e);
	when 'array' then
		return (select coalesce(jsonb_agg(loadtest_copy.typed_json(e.value, shape->'element', r) order by e.o), '[]')
			from jsonb_array_elements(p) with ordinality e(value, o));
	when 'tuple' then
		return (select coalesce(jsonb_agg(loadtest_copy.typed_json(e.value, shape->'tuple'->(e.o - 1)::integer, r) order by e.o), '[]')
			from jsonb_array_elements(p) with ordinality e(value, o));
	when 'number', 'time', 'word', 'role', 'steps', 'repository', 'branch' then
		return p;
	else
		x := p #>> '{}';
	end case;
	case
	when kind = 'session' then
		return to_jsonb(loadtest_copy.ses(x, r));
	when kind = 'target' then
		return to_jsonb(loadtest_copy.target(x, r));
	when kind = 'event' and jsonb_typeof(p) = 'number' then
		return to_jsonb(loadtest_copy.ev(x::bigint, r));
	when kind = 'event' and x ~ '^[0-9]+$' then
		return to_jsonb(loadtest_copy.ev(x::bigint, r)::text);
	when kind in ('identity', 'prose', 'event') then
		return to_jsonb(loadtest_copy.ids(x, r));
	else
		raise exception 'a stored document holds a % that its shape does not name', jsonb_typeof(p);
	end case;
end
$f$;`

func (s *copyJSONShape) replicaSQL(col, udt string) string {
	shape, _ := json.Marshal(s)
	document := col
	if udt == "bytea" {
		document = "convert_from(" + col + ", 'UTF8')::jsonb"
	}
	image := fmt.Sprintf("loadtest_copy.typed_json(%s, %s::jsonb, $1)", document, sqlLiteral(string(shape)))
	if udt == "bytea" {
		return "convert_to(" + image + "::text, 'UTF8')"
	}
	return image
}
