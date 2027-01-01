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

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	editWindowReadTimeout = 5 * time.Minute
	editWaitShare         = 0.01
)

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
	RunMost    float64            `json:"run_most_versions,omitempty"`
	NoLengths  bool               `json:"length_not_held,omitempty"`
	Characters float64            `json:"planned_characters_a_second,omitempty"`
	Most       *editMostVersions  `json:"most_versions_an_hour,omitempty"`
	Worst      []editMatch        `json:"worst_stand_ins,omitempty"`
	Held       []editHeld         `json:"documents_of_the_copy,omitempty"`
	Waits      *editWaits         `json:"waits_for_an_earlier_save,omitempty"`
	Unread     string             `json:"unread,omitempty"`
	Questions  *editQuestionCount `json:"document_scope_questions,omitempty"`

	walks *mixEditWalks
}

type editWaits struct {
	Saves      int     `json:"saves"`
	Waited     int     `json:"waited"`
	WaitedS    float64 `json:"waited_s"`
	LongestS   float64 `json:"longest_s"`
	OverSecond int     `json:"over_a_second"`
}

func (w *editWaits) text() string {
	if w == nil || w.Saves == 0 {
		return ""
	}
	text := fmt.Sprintf("The load sends one save of a document at a time, so it never shows two agents who save one document at the same moment. Of %d saves, %d waited in the load for an earlier save of their document: %.1f s in all and at most %.1f s.",
		w.Saves, w.Waited, w.WaitedS, w.LongestS)
	if share := float64(w.OverSecond) / float64(w.Saves); share > editWaitShare {
		text += fmt.Sprintf(" **%.1f%% waited more than a second. The save times of this run do not hold these waits, and the server got its saves later than planned.**", 100*share)
	}
	return text + "\n"
}

type editMatch struct {
	Versions  float64 `json:"versions"`
	Spec      bool    `json:"spec"`
	Heavy     bool    `json:"over_14_versions_a_day"`
	Texts     int64   `json:"texts"`
	TextsOff  int64   `json:"texts_off"`
	Length    int64   `json:"length"`
	LengthOff int64   `json:"length_off"`
}

type editHeld struct {
	Spec      bool   `json:"spec"`
	Texts     string `json:"texts"`
	Documents int    `json:"documents"`
	Long      int    `json:"over_100000"`
}

func editHeldOf(held []editCandidate) []editHeld {
	var out []editHeld
	for _, spec := range []bool{true, false} {
		for class := range editClasses {
			row := editHeld{Spec: spec, Texts: editClasses[class].name}
			for _, c := range held {
				if c.spec == spec && editClassOf(c.texts) == class {
					row.Documents++
					if c.length > editLongLength {
						row.Long++
					}
				}
			}
			out = append(out, row)
		}
	}
	return out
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
	out := &editDocumentsRecord{walks: s.edits}
	if plan := s.pools.edits; plan != nil {
		plan.describe(out)
	}
	return out
}

func (plan *mixEditPlan) describe(out *editDocumentsRecord) {
	production := plan.input.File.reads()
	out.Name, out.SHA256, out.Hour, out.SpecsOf = plan.input.Name, plan.input.SHA256, plan.input.File.Hour, plan.input.File.specsOf()
	out.StandIns, out.Production, out.Planned = len(plan.standIns), &production, &plan.planned
	out.NoLengths, out.Most, out.Worst, out.Held = !plan.input.File.lengths(), &plan.most, plan.worst(), plan.held
	out.Characters = plan.planned.All.Versions * plan.planned.All.MeanLength * plan.multiple / time.Hour.Seconds()
}

func (r *editDocumentsRecord) measure(ctx context.Context, pgURL string, from, to time.Time) {
	if r == nil {
		return
	}
	r.Waits = r.walks.waits(from, to)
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
	r.RunMost = float64(most) * time.Hour.Seconds() / to.Sub(from).Seconds()
}

func readEditedWindow(ctx context.Context, pgURL string, from, to time.Time) ([]editedDocument, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	form, err := versions.ReadForm(ctx, conn)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, editDocumentsSQL(form, "$1::timestamptz", "$2::timestamptz", "$1::timestamptz", "$2::timestamptz"), from, to)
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
		fmt.Fprintf(&b, "The run wrote later versions of %d documents; the busiest took %.1f%% of them, %.1f an hour.\n", r.Documents, 100*r.Busiest, r.RunMost)
	}
	if r.Production != nil {
		b.WriteString(editDistance("The plan", *r.Planned, r.Production.Later))
		if r.Run != nil {
			b.WriteString(editDistance("The run", r.Run.Later, r.Production.Later))
		}
	}
	b.WriteString(r.lengthText())
	b.WriteString(r.Waits.text())
	b.WriteString(r.Questions.text())
	return b.String()
}

func (r *editDocumentsRecord) lengthText() string {
	if r.Production == nil {
		return ""
	}
	var b strings.Builder
	if r.Most != nil {
		fmt.Fprintf(&b, "The plan gives one document of the copy at most %.1f later versions an hour, and production's busiest had %.0f. A document may get as many as its real one had, or %.0f; %d get more.\n",
			r.Most.Planned, r.Most.Real, r.Most.Least, r.Most.Over)
	}
	if r.NoLengths {
		b.WriteString("The length of the documents is not held, since the file names none: the load may write shorter or longer versions than production.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "The mean length of a version is that of its document's newest text, counted for each version. The plan's is %+.1f%% from production's for all and %+.1f%% for specs (limit %.0f%%), and its share over %d characters %+.1f percentage points (limit %.0f).\n",
		100*editLengthOff(r.Planned.All, r.Production.Later.All), 100*editLengthOff(r.Planned.Specs, r.Production.Later.Specs), 100*editMeanLimit, editLongLength, 100*(r.Planned.All.Long-r.Production.Later.All.Long), editSharePoints)
	if r.Run != nil {
		fmt.Fprintf(&b, "What the run wrote in the window is %+.1f%% from production's for all, %+.1f%% for specs and %+.1f points over %d characters.\n",
			100*editLengthOff(r.Run.Later.All, r.Production.Later.All), 100*editLengthOff(r.Run.Later.Specs, r.Production.Later.Specs), 100*(r.Run.Later.All.Long-r.Production.Later.All.Long), editLongLength)
	}
	b.WriteString("\n| characters of later versions in | largest project | second | third | other projects | documents of no issue |\n| --- | --- | --- | --- | --- | --- |\n")
	projects := func(of string, reads editReadsByKind) {
		fmt.Fprintf(&b, "| %s |", of)
		for _, rank := range []int{1, 2, 3, editOtherProjects, 0} {
			fmt.Fprintf(&b, " %.1f%% |", 100*reads.All.Projects[rank])
		}
		b.WriteByte('\n')
	}
	projects("production", r.Production.Later)
	projects("planned", *r.Planned)
	if r.Run != nil {
		projects("run", r.Run.Later)
	}
	fmt.Fprintf(&b, "\nThe %d stand-ins that move the two means most. A document with more than %.1f versions in the day stands for one with more than 100 a week, and its length counts before its texts.\n\n"+
		"| | document | versions an hour at multiple 1 | texts | off by | characters | off by |\n| --- | --- | --- | --- | --- | --- | --- |\n", len(r.Worst), editHeavyDay)
	for i, match := range r.Worst {
		kind := "other"
		if match.Spec {
			kind = "spec"
		}
		fmt.Fprintf(&b, "| %d | %s | %.1f | %d | %+d | %d | %+d |\n", i+1, kind, match.Versions, match.Texts, match.TextsOff, match.Length, match.LengthOff)
	}
	b.WriteByte('\n')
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
