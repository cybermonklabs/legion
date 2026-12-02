// classcorpus labels the SQL text census and detects new texts after it was labeled.
package main

import (
	"bufio"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlparse"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: classcorpus label --texts <dir> --out <tsv> | diff --texts <dir> --tsv <tsv[.gz]>")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := flags.String("texts", "", "directory of census text files")
	var tsv *string
	switch args[0] {
	case "label":
		tsv = flags.String("out", "", "path of the TSV to write")
	case "diff":
		tsv = flags.String("tsv", "", "path of the labeled TSV (plain or .gz)")
	default:
		return fmt.Errorf("unknown classcorpus command %q", args[0])
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || *tsv == "" || flags.NArg() != 0 {
		return fmt.Errorf("classcorpus %s requires two paths and no positional arguments", args[0])
	}
	corpus, err := readTexts(*dir)
	if err != nil {
		return err
	}
	texts := slices.Sorted(maps.Keys(corpus))
	if args[0] == "diff" {
		return diff(texts, *tsv, output)
	}
	return label(texts, corpus, *tsv, output)
}

func readTexts(dir string) (map[string]sqlclass.Class, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	corpus := make(map[string]sqlclass.Class)
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".txt" {
			continue
		}
		path := filepath.Join(dir, file.Name())
		if err := readTextFile(path, corpus); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return corpus, nil
}

func readTextFile(path string, corpus map[string]sqlclass.Class) error {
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
		text, observed, _ := strings.Cut(data, "\t")
		var sql string
		if err := json.Unmarshal([]byte(text), &sql); err != nil {
			return fmt.Errorf("line %d: read SQL text: %w", line, err)
		}
		var observations []txrecord.Observation
		if observed != "" {
			if err := json.Unmarshal([]byte(observed), &observations); err != nil {
				return fmt.Errorf("line %d: read observations: %w", line, err)
			}
		}
		class, found := corpus[sql]
		if !found {
			class = noObservation
		}
		for _, observation := range observations {
			next := evidence(observation)
			if slices.Index(evidenceOrder[:], next) > slices.Index(evidenceOrder[:], class) {
				class = next
			}
		}
		corpus[sql] = class
	}
}

// Prefer an observed effect to runs where the same text did less (for example,
// a writing function that found no row). Missing observations are distinct from Read.
const noObservation sqlclass.Class = 255

var evidenceOrder = [...]sqlclass.Class{sqlclass.Read, sqlclass.Lock, sqlclass.Bookkeeping, sqlclass.Write, sqlclass.Copy}

func evidence(obs txrecord.Observation) sqlclass.Class {
	verb, _, _ := strings.Cut(obs.Command, " ")
	if verb == "COPY" {
		return sqlclass.Copy
	}
	var bookkeeping, locked bool
	for _, lock := range obs.Locks {
		switch {
		case lock.Type == "relation" && (lock.RelKind == "r" || lock.RelKind == "p") && lock.Mode == "RowExclusiveLock":
			if !sqlclass.IsBookkeepingTable(lock.Relation) {
				return sqlclass.Write
			}
			bookkeeping = true
		case lock.Type == "tuple" || lock.Type == "advisory" || (lock.Type == "relation" && lock.Mode != "AccessShareLock"):
			locked = true
		}
	}
	if bookkeeping {
		return sqlclass.Bookkeeping
	}
	switch verb {
	case "INSERT", "UPDATE", "DELETE", "MERGE", "TRUNCATE":
		if obs.Rows > 0 || verb == "TRUNCATE" {
			return sqlclass.Write
		}
	}
	if locked {
		return sqlclass.Lock
	}
	return sqlclass.Read
}

func label(texts []string, observations map[string]sqlclass.Class, path string, output io.Writer) (err error) {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	w := csv.NewWriter(file)
	w.Comma = '\t'
	if err := w.Write([]string{"text", "parse", "observed", "class", "reason"}); err != nil {
		return err
	}
	for _, text := range texts {
		parsed, _ := sqlparse.ClassOf(text, store.MigrationFunctionClass)
		var observed string
		if class := observations[text]; class != noObservation {
			observed = class.String()
		}
		if err := w.Write([]string{text, parsed.String(), observed, "", ""}); err != nil {
			return err
		}
		if observed != parsed.String() {
			fmt.Fprintf(output, "parse=%s observed=%q %q\n", parsed, observed, text)
		}
	}
	w.Flush()
	return w.Error()
}

func diff(texts []string, path string, output io.Writer) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var input io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(file)
		if err != nil {
			return fmt.Errorf("%s gzip header: %w", path, err)
		}
		defer gz.Close()
		input = gz
	}
	r := csv.NewReader(input)
	r.Comma, r.Comment = '\t', '#'
	header, err := r.Read()
	if err != nil {
		return err
	}
	col := slices.Index(header, "text")
	if col < 0 {
		return errors.New("labeled TSV has no text column")
	}
	known := make(map[string]bool)
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		known[row[col]] = true
	}
	missing := 0
	for _, text := range texts {
		if !known[text] {
			fmt.Fprintf(output, "%q\n", text)
			missing++
		}
	}
	if missing != 0 {
		return fmt.Errorf("labeled TSV lacks %d SQL texts", missing)
	}
	return nil
}
