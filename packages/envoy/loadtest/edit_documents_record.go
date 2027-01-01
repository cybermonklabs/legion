package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const editWindowReadTimeout = 5 * time.Minute

type editDocumentsRecord struct {
	Name       string             `json:"name,omitempty"`
	SHA256     string             `json:"sha256,omitempty"`
	Hour       time.Time          `json:"hour,omitzero"`
	SpecsOf    string             `json:"specs_of,omitempty"`
	StandIns   int                `json:"stand_ins,omitempty"`
	Production *editVersionReads  `json:"production,omitempty"`
	Planned    *editReadsByKind   `json:"planned,omitempty"`
	Run        *editVersionReads  `json:"run,omitempty"`
	Documents  int                `json:"documents,omitempty"`
	Busiest    float64            `json:"busiest_share,omitempty"`
	Unread     string             `json:"unread,omitempty"`
	Questions  *editQuestionCount `json:"document_scope_questions,omitempty"`
}

type editQuestionCount struct {
	Table  bool            `json:"table"`
	Specs  editQuestionRow `json:"specs"`
	Others editQuestionRow `json:"others"`
	Unread int64           `json:"unread,omitempty"`
}

type editQuestionRow struct {
	With    int64 `json:"with_a_row"`
	Without int64 `json:"without_a_row"`
}

type editQuestionState struct{ read, spec, row bool }

type editQuestionCounts struct {
	with, without [2]atomic.Int64
	unread        atomic.Int64
}

func (c *editQuestionCounts) add(s editQuestionState) {
	switch {
	case !s.read:
		c.unread.Add(1)
	case s.row:
		c.with[kindIndex(s.spec)].Add(1)
	default:
		c.without[kindIndex(s.spec)].Add(1)
	}
}

func (c *editQuestionCounts) record(table bool) *editQuestionCount {
	row := func(spec bool) editQuestionRow {
		return editQuestionRow{With: c.with[kindIndex(spec)].Load(), Without: c.without[kindIndex(spec)].Load()}
	}
	out := &editQuestionCount{Table: table, Unread: c.unread.Load()}
	if table {
		out.Specs, out.Others = row(true), row(false)
	}
	return out
}

func (ws *mixEditWalks) questionState(ctx context.Context, id string) editQuestionState {
	s := editQuestionState{}
	if !ws.questions {
		s.read = true
		return s
	}
	err := ws.pool.QueryRow(ctx, `select a.is_primary, exists (select 1 from public.document_scope_questions q where q.artifact_id = a.id)
		from public.artifacts a where a.id = $1::uuid`, id).Scan(&s.spec, &s.row)
	s.read = err == nil
	return s
}

func (s *mixSetup) editDocuments() *editDocumentsRecord {
	if s.acceptedPerSecond(mixDocumentEditRoute) == 0 {
		return nil
	}
	out := &editDocumentsRecord{}
	if plan := s.pools.edits; plan != nil {
		production := plan.input.File.reads()
		out.Name, out.SHA256, out.Hour, out.SpecsOf = plan.input.Name, plan.input.SHA256, plan.input.File.Hour, plan.input.File.specsOf()
		out.StandIns, out.Production, out.Planned = len(plan.standIns), &production, &plan.planned
	}
	return out
}

func (r *editDocumentsRecord) measure(ctx context.Context, pgURL string, from, to time.Time) {
	if r == nil {
		return
	}
	made, err := readEditedWindow(ctx, pgURL, from, to)
	if err != nil {
		r.Unread = withoutRowText(err).Error()
		return
	}
	var total, most int64
	for _, d := range made {
		if later := d.Hour - d.HourFirst; d.Kind == "doc" && !d.SessionFile && later > 0 {
			r.Documents++
			total, most = total+later, max(most, later)
		}
	}
	reads := (editDocumentsFile{Documents: made}).readsOf(editOfHour)
	r.Run, r.Busiest = &reads, float64(most)/float64(max(total, 1))
}

func readEditedWindow(ctx context.Context, pgURL string, from, to time.Time) ([]editedDocument, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, editDocumentsSQL("$1::timestamptz", "$2::timestamptz", "$1::timestamptz", "$2::timestamptz"), from, to)
	if err != nil {
		return nil, err
	}
	var out []editedDocument
	var line string
	_, err = pgx.ForEachRow(rows, []any{&line}, func() error {
		var d editedDocument
		if err := json.Unmarshal([]byte(line), &d); err != nil {
			return err
		}
		out = append(out, d)
		return nil
	})
	return out, err
}

func (r *editDocumentsRecord) markdown() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nTexts that the server reads after a new version: the comments, asks and messages in the scope of its document, without the document itself. " +
		"They are counted as they stood at the window's end, also where the server then read fewer.\n")
	if r.Production == nil {
		b.WriteString("The edits took any document that the load may edit, since the run had no `-" + editDocumentsFlag + "`; they do not follow production's.\n")
	} else {
		fmt.Fprintf(&b, "The edits, and the uploads to a document that exists, follow production's edited documents of `%s` (SHA-256 `%s`, hour %s; the specs are those of its %s), on %d documents of the copy. "+
			"The uploads of files, of new documents and of new versions take that hour's shares. Versions are those of an hour at multiple 1 for production and the plan, and those of the window for the run. "+
			"The edits of one document come at even steps and not in production's bursts; the server reads a waiting document once, so this can only make the load a little heavier.\n",
			r.Name, r.SHA256, r.Hour.UTC().Format(time.RFC3339), r.SpecsOf, r.StandIns)
	}
	if r.Unread != "" {
		fmt.Fprintf(&b, "The run's own new versions were not read: %s.\n", r.Unread)
	}
	b.WriteString("\n" + editTableHead())
	if r.Production != nil {
		r.Production.Later.table(&b, "production, later versions")
		r.Planned.table(&b, "planned, later versions")
	}
	if r.Run != nil {
		r.Run.Later.table(&b, "run, later versions")
		r.Run.Every.table(&b, "run, every version")
	}
	b.WriteByte('\n')
	if r.Run != nil {
		fmt.Fprintf(&b, "The run wrote later versions of %d documents; the busiest took %.1f%% of them.\n", r.Documents, 100*r.Busiest)
	}
	if r.Production != nil {
		b.WriteString(editDistance("The plan", *r.Planned, r.Production.Later))
		if r.Run != nil {
			b.WriteString(editDistance("The run", r.Run.Later, r.Production.Later))
		}
	}
	b.WriteString(r.Questions.text())
	return b.String()
}

func editDistance(of string, reads, production editReadsByKind) string {
	var off []string
	for _, kind := range []struct {
		name           string
		of, production editReads
	}{{"specs", reads.Specs, production.Specs}, {"other documents", reads.Others, production.Others}} {
		for i, class := range editClasses {
			if points := 100 * (kind.of.Shares[i] - kind.production.Shares[i]); math.Abs(points) > editSharePoints {
				off = append(off, fmt.Sprintf("%s %s %+.1f", kind.name, class.name, points))
			}
		}
	}
	shares := "no class is"
	if len(off) > 0 {
		shares = "these classes are"
	}
	text := fmt.Sprintf("%s's mean is %+.1f%% from production's for all and %+.1f%% for specs (limit %.0f%%, which the plan must meet); %s more than %.0f percentage points off",
		of, 100*editMeanOff(reads.All, production.All), 100*editMeanOff(reads.Specs, production.Specs), 100*editMeanLimit, shares, editSharePoints)
	if len(off) > 0 {
		text += ": " + strings.Join(off, ", ")
	}
	return text + ".\n"
}

func (q *editQuestionCount) text() string {
	switch {
	case q == nil:
		return ""
	case !q.Table:
		return "The server has no table `document_scope_questions`, so no edit was counted by it.\n"
	}
	text := fmt.Sprintf("Before the write, `document_scope_questions` held a row for the document of %d accepted new versions of specs and none for %d; of other documents %d and %d.",
		q.Specs.With, q.Specs.Without, q.Others.With, q.Others.Without)
	if q.Unread > 0 {
		text += fmt.Sprintf(" For %d it was not read.", q.Unread)
	}
	return text + "\n"
}
