// Command classcorpus keeps the corpus of SQL statements that the store's class test reads
// (testdata/classof_sent.tsv.zst). Its input is a census: *.txt files under a directory, one
// statement a line, each a JSON string.
//
// label writes a corpus from a census. It refuses a census that holds a text on which the store's
// reader (sqlclass.Inspect) and libpg_query disagree, and names each one. diff names each text of a
// census that a corpus lacks.
//
// Many texts of a census differ in a constant alone or repeat one clause, so a corpus holds a text
// only for the runs of tokens that no shorter text in it has. Neither command asks for a record of
// a Write that is a utility statement or that libpg_query cannot parse: Write is the class of each
// text that the reader does not know.
package main

import (
	"bufio"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlclass"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlparse"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: classcorpus label --texts <dir> --out <tsv> | diff --texts <dir> --tsv <tsv[.zst]>")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("texts", "", "directory of census text files")
	var tsv *string
	switch args[0] {
	case "label":
		tsv = flags.String("out", "", "path of the TSV to write")
	case "diff":
		tsv = flags.String("tsv", "", "path of the labeled TSV (plain or .zst)")
	default:
		return fmt.Errorf("unknown classcorpus command %q", args[0])
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || *tsv == "" || flags.NArg() != 0 {
		return fmt.Errorf("classcorpus %s requires two paths and no positional arguments", args[0])
	}
	texts, files, err := readTexts(*dir)
	if err != nil {
		return err
	}
	if len(texts) == 0 {
		return fmt.Errorf("classcorpus %s read no SQL text: %d census text files (*.txt) under %s", args[0], files, *dir)
	}
	fmt.Fprintf(stderr, "read %d SQL texts from %d census text files under %s\n", len(texts), files, *dir)
	if args[0] == "diff" {
		return diff(texts, *tsv, stdout)
	}
	return label(texts, *tsv, stdout, stderr)
}

func readTexts(dir string) ([]string, int, error) {
	texts := make(map[string]bool)
	files := 0
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".txt" {
			return nil
		}
		files++
		if err := readTextFile(path, texts); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return slices.SortedFunc(maps.Keys(texts), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	}), files, nil
}

func readTextFile(path string, texts map[string]bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for line := 1; ; line++ {
		data, err := r.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if data == "" && err == io.EOF {
			return nil
		}
		var sql string
		if err := json.Unmarshal([]byte(data), &sql); err != nil {
			return fmt.Errorf("line %d: read SQL text: %w", line, err)
		}
		texts[sql] = true
	}
}

const runLength = 8

type covered struct {
	seed maphash.Seed
	runs map[uint64]bool
}

func (c covered) add(sql string) (added bool) {
	tokens := []string{"^"}
	reader := pgmigrate.Tokens(sql)
	for t := reader.Next(); t.Kind != pgmigrate.TokenEnd; t = reader.Next() {
		text := sql[t.Start:t.End]
		switch {
		case t.Kind == pgmigrate.TokenString, t.Kind == pgmigrate.TokenOther && strings.ContainsAny(text, "0123456789"):
			text = "?"
		case t.Kind == pgmigrate.TokenWord:
			text = strings.ToLower(text)
		}
		tokens = append(tokens, text)
	}
	tokens = append(tokens, "$")
	for i := range max(1, len(tokens)-runLength+1) {
		run := maphash.String(c.seed, strings.Join(tokens[i:min(i+runLength, len(tokens))], " "))
		if !c.runs[run] {
			c.runs[run], added = true, true
		}
	}
	return added
}

func classOf(sql string) store.Class {
	return sqlclass.Inspect(sql, store.MigrationFunctionClass).SentClass()
}

func needsNoRecord(sql string) bool {
	if classOf(sql) != store.Write {
		return false
	}
	utility, err := sqlparse.Utility(sql)
	return err != nil || utility
}

type disagreementsError int

func (n disagreementsError) Error() string {
	return fmt.Sprintf("store.ClassOf and libpg_query disagree on %d SQL texts", int(n))
}

func label(texts []string, path string, stdout, stderr io.Writer) error {
	seen := covered{seed: maphash.MakeSeed(), runs: make(map[uint64]bool)}
	records := [][]string{{"text", "class"}}
	disagreements, unrecorded := 0, 0
	for _, text := range texts {
		class := classOf(text)
		if parsed, err := sqlparse.ClassOf(text, store.MigrationFunctionClass); class != parsed {
			disagreements++
			fmt.Fprintf(stdout, "store.ClassOf=%s libpg_query=%s (%v): %q\n", class, parsed, err, text)
			continue
		}
		if needsNoRecord(text) {
			unrecorded++
		} else if seen.add(text) {
			records = append(records, []string{text, class.String()})
		}
	}
	if disagreements != 0 {
		return disagreementsError(disagreements)
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(file)
	w.Comma = '\t'
	err = errors.Join(w.WriteAll(records), file.Close())
	fmt.Fprintf(stderr, "wrote %d records; %d texts are utility statements or do not parse, and are classed Write\n", len(records)-1, unrecorded)
	return err
}

type missingTextsError int

func (n missingTextsError) Error() string {
	return fmt.Sprintf("the corpus lacks %d SQL texts", int(n))
}

func diff(texts []string, path string, stdout io.Writer) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var input io.Reader = file
	if strings.HasSuffix(path, ".zst") {
		text, err := zstd.NewReader(file)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		defer text.Close()
		input = text
	}
	r := csv.NewReader(input)
	r.Comma, r.Comment = '\t', '#'
	if header, err := r.Read(); err != nil || !slices.Equal(header, []string{"text", "class"}) {
		return fmt.Errorf("%s has the columns %q (%v), want text and class", path, header, err)
	}
	seen := covered{seed: maphash.MakeSeed(), runs: make(map[uint64]bool)}
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		seen.add(row[0])
	}
	missing := 0
	for _, text := range texts {
		if !needsNoRecord(text) && seen.add(text) {
			fmt.Fprintf(stdout, "%q\n", text)
			missing++
		}
	}
	if missing != 0 {
		return missingTextsError(missing)
	}
	return nil
}
