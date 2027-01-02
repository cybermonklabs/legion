package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	editDocumentsSchema = 1
	editDocumentsFlag   = "edit-documents"
	editSpecsOfHour     = 200
	editMeanLimit       = 0.10
	editSharePoints     = 2.0
	editLongLength      = 100_000
	editHeavyDay        = 100.0 / 7
	editOtherProjects   = 4
	editOfHour          = "hour"
	editOfDay           = "day"
)

type editedDocument struct {
	N               int    `json:"n"`
	Kind            string `json:"kind"`
	Spec            bool   `json:"spec"`
	ProjectDocument bool   `json:"project_document"`
	SessionFile     bool   `json:"session_file"`
	Open            bool   `json:"open"`
	Hour            int64  `json:"hour"`
	HourFirst       int64  `json:"hour_first"`
	Day             int64  `json:"day"`
	DayFirst        int64  `json:"day_first"`
	Texts           int64  `json:"texts"`
	TextsDay        *int64 `json:"texts_day"`
	Length          *int64 `json:"length,omitempty"`
	LengthDay       *int64 `json:"length_day,omitempty"`
	ProjectRank     int    `json:"project_rank,omitempty"`
}

func (d editedDocument) written() bool { return d.Kind == "doc" && !d.SessionFile }

func (d editedDocument) weight(versions float64, day bool) editWeight {
	texts, length := &d.Texts, d.Length
	if day {
		texts, length = d.TextsDay, d.LengthDay
	}
	w := editWeight{versions: versions, texts: *texts, rank: d.ProjectRank}
	if length != nil {
		w.length = *length
	}
	return w
}

type editDocumentsFile struct {
	Schema    int              `json:"schema"`
	Hour      time.Time        `json:"hour"`
	Documents []editedDocument `json:"documents"`
}

type editDocumentsInput struct {
	Name   string
	SHA256 string
	File   editDocumentsFile
}

var editClasses = [...]struct {
	name string
	most int64
}{{"none", 0}, {"1-5", 5}, {"6-20", 20}, {"21-100", 100}, {"101-500", 500}, {"501-2000", 2000}, {"more than 2000", math.MaxInt64}}

func editClassOf(texts int64) int {
	for i, class := range editClasses {
		if texts <= class.most {
			return i
		}
	}
	return len(editClasses) - 1
}

func editScopeTexts(documents string) string {
	askScope, askJoin := refs.AskScopeColumn("k", "ks"), refs.AskScopeJoin("k", "ks")
	ownScope := `coalesce(` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `, c.artifact_id, ` + askScope + `)`
	ownJoin := `left join asks k on k.id = c.ask_id ` + askJoin
	joins := ownJoin + ` ` + refs.AskScopeJoin("c", "cs")
	scoped := `(` + ownScope + ` = d.id or (` + ownScope + ` is null and c.reply_to is null and cs.id = d.id))`
	return `with recursive documents as materialized (
		select a.id, case when a.is_primary then a.issue_key end as spec from ` + documents + ` e join artifacts a on a.id = e.id
	), scoped_asks(id, ask, created_at) as materialized (
		select distinct d.id, k.id, k.created_at from documents d cross join lateral (
			select * from asks where coalesce(block_artifact_id, (anchor->>'artifact_id')::uuid) = d.id
			union all select * from asks where artifact_id = d.id
			union all select * from asks where issue_key = d.spec
		) k ` + askJoin + ` where ` + askScope + ` = d.id
	), scoped_comments(id, comment, created_at) as (
		select d.id, c.id, c.created_at from documents d cross join lateral (
			select * from comments where (anchor->>'artifact_id')::uuid = d.id
			union all select * from comments where artifact_id = d.id
			union all select * from comments where issue_key = d.spec
		) c ` + joins + ` where ` + scoped + `
		union select d.id, c.id, c.created_at from scoped_asks d cross join lateral (select * from comments where ask_id = d.ask offset 0) c ` + joins + ` where ` + scoped + `
		union select p.id, c.id, c.created_at from scoped_comments p cross join lateral (select * from comments where reply_to = p.comment offset 0) c ` + ownJoin + ` where ` + ownScope + ` is null
	)
	select id, created_at from scoped_asks union all select id, created_at from scoped_comments
	union all select d.id, m.created_at from documents d join messages m on m.issue_key = d.spec`
}

func editDocumentsSQL(form versions.Form, from, to, dayFrom, dayTo string) string {
	rounded := func(length string) string {
		return `round(` + length + `::numeric, 3 - length(` + length + `::text))::bigint`
	}
	return `with bounds as (
	select ` + from + ` as hour, ` + to + ` as hour_end, ` + dayFrom + ` as day, ` + dayTo + ` as day_end
), edited as materialized (
	select v.artifact_id as id, v.created_at >= b.hour and v.created_at < b.hour_end as in_hour, count(*) as versions, count(*) filter (where v.number = 1) as first
	from bounds b join public.artifact_versions v on v.created_at >= b.day and v.created_at < b.day_end group by 1, 2
), wanted as materialized (
	select a.id, a.kind, a.is_primary as spec, a.issue_key is null as project_document, i.project_key as project, a.session_id is not null as session_file, i.closed_at is null as open,
		coalesce(sum(e.versions) filter (where e.in_hour), 0) as hour, coalesce(sum(e.first) filter (where e.in_hour), 0) as hour_first,
		sum(e.versions) as day, sum(e.first) as day_first
	from edited e join public.artifacts a on a.id = e.id left join public.issues i on i.key = a.issue_key
	group by 1, 2, 3, 4, 5, 6, 7 having a.is_primary or bool_or(e.in_hour)
), texts as materialized (
	select q.id, count(*) filter (where q.created_at < b.hour_end) as hour, count(*) filter (where q.created_at < b.day_end) as day
	from bounds b cross join (` + editScopeTexts("wanted") + `) q group by 1
), sized as materialized (
	select d.*, d.kind = 'doc' and not d.session_file as written, coalesce(s.hour, 0) as texts, coalesce(s.day, 0) as texts_day, l.length, l.length_day
	from bounds b cross join wanted d left join texts s on s.id = d.id cross join lateral (
		select coalesce(max(w.length) filter (where w.number = newest.hour), 0) as length, coalesce(max(w.length) filter (where w.number = newest.day), 0) as length_day
		from (
			select max(v.number) filter (where v.created_at < b.hour_end) as hour, max(v.number) as day from public.artifact_versions v
			where v.artifact_id = d.id and v.created_at < b.day_end and d.kind = 'doc' and not d.session_file and ` + form.IsDocument("v") + `
		) newest left join lateral (
			select v.number, length(` + form.TextOf("v") + `) as length from public.artifact_versions v where v.artifact_id = d.id and v.number in (newest.hour, newest.day) offset 0
		) w on true
	) l
), ranked as (
	select d.project, case when sum(d.hour * d.length) > 0 then least(row_number() over (order by sum(d.hour * d.length) desc, d.project), ` + strconv.Itoa(editOtherProjects) + `) else ` + strconv.Itoa(editOtherProjects) + ` end as rank
	from sized d where d.project is not null group by 1
)
select jsonb_build_object('n', row_number() over (order by d.spec desc, d.texts desc, d.id), 'kind', d.kind, 'spec', d.spec,
	'project_document', d.project_document, 'session_file', d.session_file, 'open', d.open,
	'hour', d.hour, 'hour_first', d.hour_first, 'day', d.day, 'day_first', d.day_first,
	'texts', d.texts, 'texts_day', case when d.spec then d.texts_day end,
	'length', case when d.written then ` + rounded("d.length") + ` end, 'length_day', case when d.written and d.spec then ` + rounded("d.length_day") + ` end,
	'project_rank', case when d.written then coalesce(r.rank, 0) else 0 end)::text
from sized d left join ranked r on r.project = d.project
order by d.spec desc, d.texts desc, d.id`
}

func editDocumentsScript() string {
	const hour = `:'hour'::timestamptz`
	day := `date_trunc('day', ` + hour + `)`
	return `set default_transaction_read_only = on;
set statement_timeout = '20min';
set jit = off;
set timezone = 'UTC';
` + editDocumentsSQL(versions.HeadForm, hour, hour+` + interval '1 hour'`, day, day+` + interval '1 day'`) + ";\n"
}

func readEditedRows(raw []byte) ([]editedDocument, error) {
	var out []editedDocument
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(nil, 1<<20)
	for n := 1; lines.Scan(); n++ {
		line := bytes.TrimSpace(lines.Bytes())
		if len(line) == 0 || string(line) == "SET" {
			continue
		}
		var d editedDocument
		if err := json.Unmarshal(line, &d); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		out = append(out, d)
	}
	return out, lines.Err()
}

func (f editDocumentsFile) lengths() bool {
	return slices.ContainsFunc(f.Documents, func(d editedDocument) bool { return d.Length != nil })
}

func (f editDocumentsFile) check() error {
	if f.Schema != editDocumentsSchema {
		return fmt.Errorf("schema %d; this loadgen reads schema %d", f.Schema, editDocumentsSchema)
	}
	if f.Hour.IsZero() || !f.Hour.Equal(f.Hour.UTC().Truncate(time.Hour)) {
		return fmt.Errorf("hour %s is not the start of a UTC hour", f.Hour.Format(time.RFC3339))
	}
	later, lengths := int64(0), f.lengths()
	for i, d := range f.Documents {
		switch {
		case d.Hour < 0 || d.HourFirst < 0 || d.HourFirst > d.Hour || d.DayFirst < d.HourFirst || d.Day-d.DayFirst < d.Hour-d.HourFirst || d.Texts < 0:
			return fmt.Errorf("document %d: its counts do not fit together: %+v", i+1, d)
		case d.Spec && (d.TextsDay == nil || *d.TextsDay < d.Texts):
			return fmt.Errorf("document %d is a spec whose texts_day is missing or below its texts", i+1)
		case d.Spec && d.Kind != "doc":
			return fmt.Errorf("document %d is a spec of kind %q", i+1, d.Kind)
		case d.written() && (lengths != (d.Length != nil) || d.Spec && lengths != (d.LengthDay != nil)):
			return fmt.Errorf("document %d: each document of the file holds its length, and a spec also its length_day, or none does", i+1)
		case d.written() && lengths && (d.ProjectRank < 0 || d.ProjectRank > editOtherProjects || d.ProjectDocument != (d.ProjectRank == 0)):
			return fmt.Errorf("document %d: its project_rank is %d; a document of an issue has 1 to %d, and another document 0", i+1, d.ProjectRank, editOtherProjects)
		}
		later += d.Hour - d.HourFirst
	}
	if later == 0 {
		return errors.New("no document has a later version in the hour")
	}
	return nil
}

func readEditDocuments(path string) (*editDocumentsInput, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-%s: %w", editDocumentsFlag, err)
	}
	var f editDocumentsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("-%s %s: %w", editDocumentsFlag, path, err)
	}
	if err := f.check(); err != nil {
		return nil, fmt.Errorf("-%s %s: %w", editDocumentsFlag, path, err)
	}
	return &editDocumentsInput{Name: filepath.Base(path), SHA256: sha256Hex(b), File: f}, nil
}

// checkMix holds the file to the mix's day, and to the replayed hour unless anyHour says that another hour of that day will do.
func (in *editDocumentsInput) checkMix(doc mixDocument, hour int, anyHour bool) error {
	at := in.File.Hour.UTC()
	switch {
	case !anyHour && doc.Agents != nil && !at.Equal(doc.Agents.Hour):
		return fmt.Errorf("-%s %s is of the hour %s, and -mix holds a load by agents of the hour %s", editDocumentsFlag, in.Name, at.Format(time.RFC3339), doc.Agents.Hour.UTC().Format(time.RFC3339))
	case at.Before(doc.Source.From) || !at.Before(doc.Source.To):
		return fmt.Errorf("-%s %s: its hour %s is outside the mix's day, %s to %s", editDocumentsFlag, in.Name, at.Format(time.RFC3339), doc.Source.From.UTC().Format(time.RFC3339), doc.Source.To.UTC().Format(time.RFC3339))
	case !anyHour && hour >= 0 && hour != at.Hour():
		return fmt.Errorf("-%s %s is of the hour %s, and the replay is of hour %02d", editDocumentsFlag, in.Name, at.Format(time.RFC3339), hour)
	}
	return nil
}

type editWeight struct {
	versions float64
	texts    int64
	length   int64
	rank     int
}

type editReads struct {
	Versions   float64                        `json:"versions"`
	MeanTexts  float64                        `json:"mean_texts"`
	MeanLength float64                        `json:"mean_length,omitempty"`
	Long       float64                        `json:"over_100000,omitempty"`
	Shares     [len(editClasses)]float64      `json:"shares"`
	Projects   [editOtherProjects + 1]float64 `json:"characters_by_project_rank,omitzero"`
}

func editReadsOf(weights []editWeight) editReads {
	var r editReads
	for _, w := range weights {
		r.Versions += w.versions
		r.MeanTexts += w.versions * float64(w.texts)
		r.Shares[editClassOf(w.texts)] += w.versions
		characters := w.versions * float64(w.length)
		r.MeanLength += characters
		r.Projects[w.rank] += characters
		if w.length > editLongLength {
			r.Long += w.versions
		}
	}
	if r.MeanLength > 0 {
		for i := range r.Projects {
			r.Projects[i] /= r.MeanLength
		}
	}
	if r.Versions > 0 {
		r.MeanTexts /= r.Versions
		r.MeanLength /= r.Versions
		r.Long /= r.Versions
		for i := range r.Shares {
			r.Shares[i] /= r.Versions
		}
	}
	return r
}

func scaledEdits(weights []editWeight, versions float64) []editWeight {
	total := editReadsOf(weights).Versions
	if total <= 0 {
		return nil
	}
	out := slices.Clone(weights)
	for i := range out {
		out[i].versions *= versions / total
	}
	return out
}

type editReadsByKind struct {
	Specs  editReads `json:"specs"`
	Others editReads `json:"others"`
	All    editReads `json:"all"`
}

type editVersionReads struct {
	Later editReadsByKind `json:"later"`
	Every editReadsByKind `json:"every"`
}

type editUnit struct {
	editWeight
	spec    bool
	project bool
	heavy   bool
}

func (f editDocumentsFile) specsOf() string {
	var specs int64
	for _, d := range f.Documents {
		if d.Spec {
			specs += d.Hour
		}
	}
	if specs < editSpecsOfHour {
		return editOfDay
	}
	return editOfHour
}

func (f editDocumentsFile) later() []editUnit { return f.laterOf(f.specsOf()) }

func (f editDocumentsFile) laterOf(specs string) []editUnit {
	var out []editUnit
	day := specs == editOfDay
	var ofHour, ofDay int64
	for _, d := range f.Documents {
		if d.Spec {
			ofHour, ofDay = ofHour+d.Hour-d.HourFirst, ofDay+d.Day-d.DayFirst
		}
	}
	for _, d := range f.Documents {
		later := float64(d.Hour - d.HourFirst)
		if d.Spec && day {
			later = float64(d.Day-d.DayFirst) * float64(ofHour) / float64(max(ofDay, 1))
		}
		if d.written() && later > 0 {
			out = append(out, editUnit{editWeight: d.weight(later, d.Spec && day), spec: d.Spec, project: d.ProjectDocument, heavy: float64(d.Day-d.DayFirst) > editHeavyDay})
		}
	}
	return out
}

func (f editDocumentsFile) uploads(project bool, accepted float64) (files, documents, versions int64) {
	for _, d := range f.Documents {
		switch {
		case d.SessionFile || d.Spec || d.ProjectDocument != project:
		case d.Kind == "doc":
			documents += d.HourFirst
		default:
			files += d.Hour
		}
	}
	return files, documents, max(0, int64(math.Round(accepted))-files-documents)
}

func (f editDocumentsFile) reads() editVersionReads { return f.readsOf(f.specsOf()) }

func (f editDocumentsFile) readsOf(specs string) editVersionReads {
	day := specs == editOfDay
	var later, every [2][]editWeight
	var everySpecs float64
	for _, u := range f.laterOf(specs) {
		kind := kindIndex(u.spec)
		later[kind] = append(later[kind], u.editWeight)
	}
	for _, d := range f.Documents {
		w := d.weight(float64(d.Hour), false)
		if d.Spec {
			everySpecs += float64(d.Hour)
			if day {
				w = d.weight(float64(d.Day), true)
			}
		}
		every[kindIndex(d.Spec)] = append(every[kindIndex(d.Spec)], w)
	}
	return editVersionReads{Later: readsByKind(later, editReadsOf(later[0]).Versions), Every: readsByKind(every, everySpecs)}
}

func kindIndex(spec bool) int {
	if spec {
		return 0
	}
	return 1
}

func readsByKind(weights [2][]editWeight, specs float64) editReadsByKind {
	return editReadsByKind{Specs: editReadsOf(weights[0]), Others: editReadsOf(weights[1]),
		All: editReadsOf(slices.Concat(scaledEdits(weights[0], specs), weights[1]))}
}

func (r editReadsByKind) table(b *strings.Builder, of string) {
	for _, kind := range []struct {
		name  string
		reads editReads
	}{{"specs", r.Specs}, {"other documents", r.Others}, {"all", r.All}} {
		fmt.Fprintf(b, "| %s | %s | %.0f | %.1f |", kind.name, of, kind.reads.Versions, kind.reads.MeanTexts)
		if kind.reads.MeanLength > 0 {
			fmt.Fprintf(b, " %.0f | %.1f%% |", kind.reads.MeanLength, 100*kind.reads.Long)
		} else {
			b.WriteString(" — | — |")
		}
		for _, share := range kind.reads.Shares {
			fmt.Fprintf(b, " %.1f%% |", 100*share)
		}
		b.WriteByte('\n')
	}
}

func editTableHead() string {
	head, rule := "| documents | of | versions | mean texts | mean characters | over 100,000 characters |", "| --- | --- | --- | --- | --- | --- |"
	for _, class := range editClasses {
		head, rule = head+" "+class.name+" |", rule+" --- |"
	}
	return head + "\n" + rule + "\n"
}

func runEditDocuments(args []string) error { return editDocumentsCommand(args, os.Stdout) }

func editDocumentsCommand(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet(editDocumentsFlag, "-sql | -hour <hour> -rows <file> -out <file> | -choose <file> -pg-file <file> [-rate-multiple <n>] [-copies <n>]",
		"Makes the file of -"+editDocumentsFlag+": each document that got a new version in one production hour, with its versions and the number of comments, asks and\n"+
			"messages that the server reads after one. It holds counts, lengths and the rank of its project, and no id, key or title. -sql prints the read-only query for\n"+
			"psql -X -At -v ON_ERROR_STOP=1 -v hour=<hour>; run it once the hour's UTC day has ended, and give its output as -rows.\n"+
			"-choose reads such a file, chooses the documents that a run would write to on the database of -pg-file, and prints what it would write beside\n"+
			"production's: counts alone. characters_by_project_rank holds the documents of no issue, the three largest projects and all others. It sends no load and its session is read-only. The database holds each document once. It ends with exit 1 where a run would be refused.")
	sql := fs.Bool("sql", false, "print the query and end")
	hour := fs.String("hour", "", "the start of the hour that the query read, as 2006-01-02T15:00:00Z")
	rows := fs.String("rows", "", "file holding the query's output, one JSON object a line")
	out := fs.String("out", "", "file to write")
	choose := fs.String("choose", "", "file that this command made, to choose the documents of a run by")
	pgFile := fs.String("pg-file", "", "with -choose: file holding the Postgres URL of the database to read")
	rate := fs.Float64("rate-multiple", 1, "with -choose: the run's -rate-multiple")
	copies := fs.Int("copies", 1, "with -choose: how many times the run's copy holds each document")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *sql {
		_, err := io.WriteString(stdout, editDocumentsScript())
		return err
	}
	if *choose != "" {
		if *pgFile == "" || *rate <= 0 || *copies < 1 {
			return errors.New("-choose needs -pg-file, a -rate-multiple above 0 and -copies of at least 1")
		}
		return printStandIns(*choose, *pgFile, *rate, *copies, stdout)
	}
	if *hour == "" || *rows == "" || *out == "" {
		return errors.New("-hour, -rows and -out are required without -sql and -choose")
	}
	at, err := time.Parse(time.RFC3339, *hour)
	if err != nil {
		return fmt.Errorf("-hour: %w", err)
	}
	raw, err := os.ReadFile(*rows)
	if err != nil {
		return fmt.Errorf("-rows: %w", err)
	}
	f := editDocumentsFile{Schema: editDocumentsSchema, Hour: at.UTC()}
	if f.Documents, err = readEditedRows(raw); err != nil {
		return fmt.Errorf("-rows %s: %w", *rows, err)
	}
	if err := f.check(); err != nil {
		return fmt.Errorf("-rows %s: %w", *rows, err)
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(editTableHead())
	reads := f.reads()
	reads.Later.table(&b, "later versions")
	reads.Every.table(&b, "every version")
	fmt.Fprintf(&b, "The specs are those of the %s.\n", f.specsOf())
	_, err = io.WriteString(stdout, b.String())
	return err
}
