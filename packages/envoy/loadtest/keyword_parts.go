package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	keywordPartsBeforeFile = "keyword-parts-before.json"
	keywordPartsAfterFile  = "keyword-parts-after.json"
	keywordPartsTimeout    = time.Minute
)

// pg_textsearch puts a part that a join made at a level by its size, and levels from levelOver512MB on hold more than
// 512 MB. It leaves the part that an index's build made at level 0, whatever its size, and no join makes a part of more
// than largestJoinedPart.
const (
	levelOver512MB    = 3
	megabyte          = 1 << 20
	largePart         = 512 * megabyte
	largestJoinedPart = 4095 * megabyte
)

var restartJudgeInput = regexp.MustCompile(`^judge-input-((?:restart|stop)(?:-[0-9]+)?)\.json$`)

// keywordIndexParts is one bm25 index of search_items. FileBytes is zero in a reading that did not ask for it.
type keywordIndexParts struct {
	Index     string  `json:"index"`
	Levels    []int64 `json:"levels"`
	FileBytes int64   `json:"file_bytes,omitempty"`
}

type keywordParts struct {
	At      time.Time           `json:"at"`
	Indexes []keywordIndexParts `json:"indexes"`
	Unread  string              `json:"unread,omitempty"`
}

func keywordIndexesOf(levels []backgroundCount) []keywordIndexParts {
	indexes := []keywordIndexParts{}
	for _, level := range levels {
		name, _, _ := strings.Cut(level.Name, ", level ")
		if len(indexes) == 0 || indexes[len(indexes)-1].Index != name {
			indexes = append(indexes, keywordIndexParts{Index: name})
		}
		index := &indexes[len(indexes)-1]
		index.Levels = append(index.Levels, level.Owed)
	}
	return indexes
}

func sumOf(counts []int64) (sum int64) {
	for _, n := range counts {
		sum += n
	}
	return sum
}

func (p keywordIndexParts) joinedOver512MB() int64 {
	return sumOf(p.Levels[min(levelOver512MB, len(p.Levels)):])
}

// over512MB counts the joined parts, and the build's part where it is that large and no join took it. built is the index
// before any server wrote to it, when its file shows the size of the build's part. The first join takes that part if the
// result fits into largestJoinedPart, so the first joined part over 512 MB is read as the one that holds it.
func (p keywordIndexParts) over512MB(built *keywordIndexParts) (n int64, how string) {
	n = p.joinedOver512MB()
	switch {
	case built == nil || built.FileBytes == 0:
		return n, "joined ones alone: the size of the build's part was not read"
	case sumOf(built.Levels[min(1, len(built.Levels)):]) > 0:
		return n, "joined ones alone: the index had joined parts before the servers started, so its file does not show the size of the build's part"
	case built.FileBytes <= largePart:
		return n, ""
	case built.FileBytes > largestJoinedPart:
		return n + 1, "1 is the build's part, too large for any join"
	case n > 0 || sumOf(p.Levels[:min(1, len(p.Levels))]) == 0:
		return n, "a join took the build's part, which no longer counts by itself"
	}
	return n + 1, "1 is the build's part, which no join has taken yet"
}

func (p *keywordParts) text(built *keywordParts) string {
	switch {
	case p == nil:
		return "not read"
	case len(p.Indexes) == 0:
		return "not read: " + cmp.Or(p.Unread, "the database has no such index")
	}
	var indexes []string
	for _, index := range p.Indexes {
		var was *keywordIndexParts
		if built != nil {
			if i := slices.IndexFunc(built.Indexes, func(b keywordIndexParts) bool { return b.Index == index.Index }); i >= 0 {
				was = &built.Indexes[i]
			}
		}
		n, how := index.over512MB(was)
		s := fmt.Sprintf("%s %d, %d over 512 MB", index.Index, sumOf(index.Levels), n)
		if how != "" {
			s += " (" + how + ")"
		}
		if index.FileBytes > 0 {
			s += fmt.Sprintf(", in a file of %.0f MB", math.Ceil(float64(index.FileBytes)/megabyte))
		}
		indexes = append(indexes, s)
	}
	if p.Unread != "" {
		indexes = append(indexes, p.Unread)
	}
	return strings.Join(indexes, "; ")
}

func keywordPartsIn(file *backgroundFile) *keywordParts {
	if file == nil {
		return nil
	}
	p := keywordParts{At: file.At}
	loop := loopOf(file, searchIndexCompactionLoop)
	switch {
	case loop == nil:
		p.Unread = "the count of the background work lacks the loop " + searchIndexCompactionLoop
	case loop.Unmeasured != "":
		p.Unread = loop.Unmeasured
	default:
		p.Indexes = keywordIndexesOf(loop.Parts)
	}
	return &p
}

// keywordPartsText has a line for each reading that a run took of the parts of its keyword indexes.
func keywordPartsText(dir string) []string {
	const what = "keyword index parts "
	own := func(file string) *keywordParts {
		p, found, err := readStepFile[keywordParts](filepath.Join(dir, file), "keyword index parts", "a "+file, true)
		switch {
		case err != nil:
			return &keywordParts{Unread: err.Error()}
		case !found:
			return &keywordParts{Unread: "the run shipped no " + file}
		}
		return &p
	}
	window := func(file string) (start, end *keywordParts) {
		in, found, err := readStepFile[struct {
			Background reportBackground `json:"background"`
		}](filepath.Join(dir, file), "keyword index parts", "a "+file, true)
		unread := ""
		switch {
		case err != nil:
			unread = err.Error()
		case !found:
			unread = "the run shipped no " + file
		}
		if unread != "" {
			return &keywordParts{Unread: unread}, &keywordParts{Unread: unread}
		}
		return keywordPartsIn(in.Background.Start), keywordPartsIn(in.Background.End)
	}
	built := own(keywordPartsBeforeFile)
	var lines []string
	add := func(when string, p *keywordParts) {
		if p != nil && !p.At.IsZero() {
			when += ", " + clockTime(p.At)
		}
		lines = append(lines, what+when+": "+p.text(built))
	}
	add("before the servers started", built)
	start, end := window(judgeInputFile)
	add("at the hour's start", start)
	add("at the hour's end", end)
	files, err := filepath.Glob(filepath.Join(dir, "judge-input-*.json"))
	if err != nil {
		return append(lines, what+"around the restarts: not read: "+err.Error())
	}
	type restart struct {
		step       string
		start, end *keywordParts
	}
	var restarts []restart
	for _, file := range files {
		if m := restartJudgeInput.FindStringSubmatch(filepath.Base(file)); m != nil {
			start, end := window(filepath.Base(file))
			restarts = append(restarts, restart{m[1], start, end})
		}
	}
	slices.SortStableFunc(restarts, func(a, b restart) int {
		at := func(r restart) (t time.Time) {
			if r.start != nil {
				t = r.start.At
			}
			return t
		}
		return at(a).Compare(at(b))
	})
	for _, r := range restarts {
		add("before the restart in the step prewarm-"+r.step+", at the start of its window", r.start)
		add("after the restart in the step prewarm-"+r.step+", at the end of its window", r.end)
	}
	add("at the end of the run", own(keywordPartsAfterFile))
	return lines
}

func joinSpeedText(dir string) []string {
	rep, found, err := readStepFile[struct {
		Background struct {
			KeywordIndex *keywordIndexReading `json:"keyword_index"`
		} `json:"background"`
	}](filepath.Join(dir, reportFile), "report", "the judge's report.json", true)
	k := rep.Background.KeywordIndex
	switch {
	case err != nil:
		return []string{"speed of the joins lost: " + err.Error()}
	case !found || k == nil:
		return []string{"speed of the joins lost: the judge read no line of the keyword index"}
	case k.Unmeasured != "":
		return []string{"speed of the joins lost: " + k.Unmeasured}
	}
	return []string{k.firstLargeJoinText(), k.joinStepsText()}
}

func writeShapeKeywordParts(b *strings.Builder, sum shapesSummary) {
	b.WriteString("\n## Parts of the keyword indexes in each run\n\n" +
		"How many parts each keyword index of `search_items` has, and how many of them are over 512 MB, which the server's steps never join. This moves no verdict.\n\n")
	row := func(name string, r shapeRun) {
		for _, line := range r.KeywordParts {
			fmt.Fprintf(b, "- %s, %s: %s\n", name, r.Dir, line)
		}
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			row(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		row(c.Name, c.shapeRun)
	}
}

func runKeywordParts(args []string) error { return keywordPartsCommand(args, os.Stdout) }

func keywordPartsCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("keyword-parts", "-dsn-file <file>",
		"Reads, on one of Dispatch's databases, the parts of each bm25 index of search_items, and prints them as JSON\n"+
			"("+keywordPartsBeforeFile+", "+keywordPartsAfterFile+"): at and indexes (index, levels, the number of parts\n"+
			"at each level from 0 on, and file_bytes), and unread, why an index is missing.")
	dsnFile := fs.String("dsn-file", "", "file holding the login as a Postgres DSN that names Dispatch's database (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file that holds the login")
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), keywordPartsTimeout)
	defer cancel()
	parts, err := readKeywordParts(ctx, dsn)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(parts)
}

func readKeywordParts(ctx context.Context, dsn string) (parts keywordParts, err error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return parts, fmt.Errorf("connect to the database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	parts.At = time.Now().UTC()
	count, err := countSearchIndexSegments(ctx, conn)
	if err != nil {
		return parts, err
	}
	parts.Indexes, parts.Unread = keywordIndexesOf(count.parts), count.unmeasured+strings.TrimPrefix(count.unread, "; ")
	for i := range parts.Indexes {
		index := &parts.Indexes[i]
		if err := conn.QueryRow(ctx, `select pg_relation_size(quote_ident($1)::regclass)`, index.Index).Scan(&index.FileBytes); err != nil {
			return parts, fmt.Errorf("read the size of %s: %w", index.Index, err)
		}
	}
	return parts, nil
}
