// Command specifier-corpus compares transform.ScanSpecifiers with TypeScript 5.9.3's parser across
// a list of tracked repository files and open pull request files.
//
//	specifier-corpus list -C <checkout> --head <commit> [--pull-requests <file>]
//	specifier-corpus -C <checkout> --typescript <typescript.js> --out <dir> < list.tsv
//	specifier-corpus compare <scanner.jsonl> <typescript.jsonl>
package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

//go:embed walk.mjs
var walkScript []byte

var tsSuffixes = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

var setBTrees = []string{
	"packages/dispatch",
	"packages/proof-editor",
	"docs/site/media",
	"packages/pi-legion/scripts",
	"scripts/e2e",
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "list":
			return runList(args[1:], stdout, stderr)
		case "compare":
			return runCompare(args[1:], stdout, stderr)
		}
	}
	return runDefault(args, stdin, stdout, stderr)
}

func isTSPath(p string) bool {
	for _, s := range tsSuffixes {
		if strings.HasSuffix(p, s) {
			return true
		}
	}
	return false
}

func inSetBTree(p string) bool {
	for _, dir := range setBTrees {
		if strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	return false
}

func runList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	checkout := fs.String("C", ".", "path to git checkout")
	headRev := fs.String("head", "", "commit rev for set (a)")
	prFile := fs.String("pull-requests", "", "TSV file of <number>\\t<headRefOid>\\t<baseRefOid> for set (b)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *headRev == "" {
		_, _ = fmt.Fprintln(stderr, "usage: specifier-corpus list -C <checkout> --head <commit> [--pull-requests <file>]")
		return 2
	}

	ctx := context.Background()
	r, err := gitx.Open(ctx, *checkout)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus list: %v\n", err)
		return 2
	}

	headOID, err := r.Commit(ctx, *headRev)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus list: head %s: %v\n", *headRev, err)
		return 1
	}

	var out bytes.Buffer
	seen := map[fileKey]bool{}

	// Set (a): every non-symlink blob of head's tree with one of R1's eight suffixes.
	headEntries, err := r.LsTree(ctx, headOID)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus list: ls-tree %s: %v\n", headOID, err)
		return 1
	}
	for _, e := range headEntries {
		if e.Type != "blob" || e.Mode == "120000" || !isTSPath(e.Path) {
			continue
		}
		k := fileKey{set: "a", commit: headOID, path: e.Path}
		if !seen[k] {
			seen[k] = true
			_, _ = fmt.Fprintf(&out, "a\t%s\t%s\n", headOID, e.Path)
		}
	}

	// Set (b): changed files of each open pull request under the five trees.
	if *prFile != "" {
		rawPRs, err := os.ReadFile(*prFile)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "specifier-corpus list: read %s: %v\n", *prFile, err)
			return 2
		}
		treeCache := map[string]map[string]gitx.Entry{}
		sc := bufio.NewScanner(bytes.NewReader(rawPRs))
		lineNo := 0
		for sc.Scan() {
			lineNo++
			line := strings.TrimRight(sc.Text(), "\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			fields := strings.Split(line, "\t")
			if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
				_, _ = fmt.Fprintf(stderr, "specifier-corpus list: %s:%d: expected <number>\\t<headRefOid>\\t<baseRefOid>\n", *prFile, lineNo)
				return 2
			}
			prNum, headRef, baseRef := fields[0], fields[1], fields[2]
			hOID, err := r.Commit(ctx, headRef)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "specifier-corpus list: pull request %s: missing head commit %s: %v\n", prNum, headRef, err)
				return 1
			}
			kOID, err := r.Commit(ctx, baseRef)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "specifier-corpus list: pull request %s: missing base commit %s: %v\n", prNum, baseRef, err)
				return 1
			}
			mergeBase, err := r.SingleMergeBase(ctx, hOID, kOID)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "specifier-corpus list: pull request %s: %v\n", prNum, err)
				return 1
			}
			changed, err := r.DiffPaths(ctx, mergeBase, hOID)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "specifier-corpus list: pull request %s: diff %s..%s: %v\n", prNum, mergeBase, hOID, err)
				return 1
			}
			if len(changed) == 0 {
				continue
			}
			byPath, ok := treeCache[hOID]
			if !ok {
				entries, err := r.LsTree(ctx, hOID)
				if err != nil {
					_, _ = fmt.Fprintf(stderr, "specifier-corpus list: pull request %s: ls-tree %s: %v\n", prNum, hOID, err)
					return 1
				}
				byPath = make(map[string]gitx.Entry, len(entries))
				for _, e := range entries {
					byPath[e.Path] = e
				}
				treeCache[hOID] = byPath
			}
			for _, p := range changed {
				e, exists := byPath[p]
				if !exists || e.Type != "blob" || e.Mode == "120000" || !inSetBTree(p) || !isTSPath(p) {
					continue
				}
				k := fileKey{set: "b", commit: hOID, path: p}
				if !seen[k] {
					seen[k] = true
					_, _ = fmt.Fprintf(&out, "b\t%s\t%s\n", hOID, p)
				}
			}
		}
		if err := sc.Err(); err != nil {
			_, _ = fmt.Fprintf(stderr, "specifier-corpus list: scan %s: %v\n", *prFile, err)
			return 2
		}
	}

	_, _ = stdout.Write(out.Bytes())
	return 0
}

type listItem struct {
	line   int
	set    string
	commit string
	path   string
}

func runDefault(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("specifier-corpus", flag.ContinueOnError)
	fs.SetOutput(stderr)
	checkout := fs.String("C", ".", "path to git checkout")
	tsPath := fs.String("typescript", "", "path to typescript.js")
	outDir := fs.String("out", "", "output directory for scanner.jsonl and typescript.jsonl")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *tsPath == "" || *outDir == "" {
		_, _ = fmt.Fprintln(stderr, "usage: specifier-corpus -C <checkout> --typescript <typescript.js> --out <dir> < list.tsv")
		return 2
	}

	bunPath, err := exec.LookPath("bun")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: bun is required on PATH: %v\n", err)
		return 2
	}
	absTS, err := filepath.Abs(*tsPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: typescript path %s: %v\n", *tsPath, err)
		return 2
	}
	if info, err := os.Stat(absTS); err != nil || info.IsDir() {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: missing typescript file %s\n", absTS)
		return 2
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: mkdir %s: %v\n", *outDir, err)
		return 2
	}

	// Read list from stdin.
	var items []listItem
	setCounts := map[string]int{}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			_, _ = fmt.Fprintf(stderr, "specifier-corpus: stdin line %d: expected <set>\\t<commit>\\t<path>\n", lineNo)
			return 2
		}
		items = append(items, listItem{line: lineNo, set: fields[0], commit: fields[1], path: fields[2]})
		setCounts[fields[0]]++
	}
	if err := sc.Err(); err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: read stdin: %v\n", err)
		return 2
	}

	ctx := context.Background()
	r, err := gitx.Open(ctx, *checkout)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: %v\n", err)
		return 2
	}

	// Read every blob in one git cat-file --batch.
	blobs, err := readBlobsBatch(ctx, r, items)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 2
	}

	scannerPath := filepath.Join(*outDir, "scanner.jsonl")
	tsJSONLPath := filepath.Join(*outDir, "typescript.jsonl")

	// Run Go scanner and write scanner.jsonl.
	if err := writeScannerJSONL(scannerPath, items, blobs); err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: write %s: %v\n", scannerPath, err)
		return 2
	}

	// Run bun on embedded walk.mjs to write typescript.jsonl.
	if err := runWalker(ctx, bunPath, absTS, tsJSONLPath, items, blobs); err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus: typescript walker: %v\n", err)
		return 2
	}

	return compareFiles(scannerPath, tsJSONLPath, setCounts, stdout, stderr)
}

func readBlobsBatch(ctx context.Context, r *gitx.Repo, items []listItem) (map[string][]byte, error) {
	if len(items) == 0 {
		return map[string][]byte{}, nil
	}
	type specEntry struct {
		spec string
		item listItem
	}
	seen := make(map[string]bool, len(items))
	specs := make([]specEntry, 0, len(items))
	var in bytes.Buffer
	for _, it := range items {
		spec := it.commit + ":" + it.path
		if seen[spec] {
			continue
		}
		seen[spec] = true
		specs = append(specs, specEntry{spec: spec, item: it})
		in.WriteString(spec)
		in.WriteByte('\n')
	}

	out, err := r.Run(ctx, in.Bytes(), "cat-file", "--batch")
	if err != nil {
		return nil, fmt.Errorf("UNKNOWN: git cat-file --batch failed: %w", err)
	}

	blobs := make(map[string][]byte, len(specs))
	reader := bufio.NewReader(bytes.NewReader(out))
	for _, se := range specs {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("UNKNOWN: line %d (%s\t%s\t%s): git cat-file --batch ended early: %v",
				se.item.line, se.item.set, se.item.commit, se.item.path, err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("UNKNOWN: line %d (%s\t%s\t%s): missing or non-blob object (%s)",
				se.item.line, se.item.set, se.item.commit, se.item.path, strings.TrimSpace(header))
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("UNKNOWN: line %d (%s\t%s\t%s): invalid blob size (%s)",
				se.item.line, se.item.set, se.item.commit, se.item.path, strings.TrimSpace(header))
		}
		content := make([]byte, size)
		if _, err := io.ReadFull(reader, content); err != nil {
			return nil, fmt.Errorf("UNKNOWN: line %d (%s\t%s\t%s): read blob content: %v",
				se.item.line, se.item.set, se.item.commit, se.item.path, err)
		}
		if _, err := reader.Discard(1); err != nil {
			return nil, fmt.Errorf("UNKNOWN: line %d (%s\t%s\t%s): read trailing newline: %v",
				se.item.line, se.item.set, se.item.commit, se.item.path, err)
		}
		blobs[se.spec] = content
	}
	return blobs, nil
}

type specifierJSON struct {
	Set    string `json:"set"`
	Commit string `json:"commit"`
	Path   string `json:"path"`
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Form   string `json:"form"`
	Text   string `json:"text"`
}

type refusedJSON struct {
	Set     string `json:"set"`
	Commit  string `json:"commit"`
	Path    string `json:"path"`
	Refused string `json:"refused"`
}

func writeScannerJSONL(outPath string, items []listItem, blobs map[string][]byte) error {
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 256*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	for _, it := range items {
		content := blobs[it.commit+":"+it.path]
		specs, scanErr := transform.ScanSpecifiers(it.path, content)
		if scanErr != nil {
			reason := scanErr.Error()
			var refusal *refuse.Refusal
			if errors.As(scanErr, &refusal) {
				reason = refusal.Reason
			}
			if err := enc.Encode(refusedJSON{
				Set:     it.set,
				Commit:  it.commit,
				Path:    it.path,
				Refused: reason,
			}); err != nil {
				_ = f.Close()
				return err
			}
			continue
		}
		for _, sp := range specs {
			if err := enc.Encode(specifierJSON{
				Set:    it.set,
				Commit: it.commit,
				Path:   it.path,
				Start:  sp.Start,
				End:    sp.End,
				Form:   sp.Form,
				Text:   sp.Text,
			}); err != nil {
				_ = f.Close()
				return err
			}
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func runWalker(ctx context.Context, bunPath, absTS, tsJSONLPath string, items []listItem, blobs map[string][]byte) error {
	tmpDir, err := os.MkdirTemp("", "specifier-corpus-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	scriptPath := filepath.Join(tmpDir, "walk.mjs")
	if err := os.WriteFile(scriptPath, walkScript, 0o600); err != nil {
		return err
	}

	absOut, err := filepath.Abs(tsJSONLPath)
	if err != nil {
		return err
	}

	cmd := exec.CommandContext(ctx, bunPath, scriptPath, absTS, absOut)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	bw := bufio.NewWriterSize(stdinPipe, 256*1024)
	var writeErr error
	for _, it := range items {
		content := blobs[it.commit+":"+it.path]
		if _, err := fmt.Fprintf(bw, "%s\t%s\t%s\t%d\n", it.set, it.commit, it.path, len(content)); err != nil {
			writeErr = err
			break
		}
		if _, err := bw.Write(content); err != nil {
			writeErr = err
			break
		}
		if err := bw.WriteByte('\n'); err != nil {
			writeErr = err
			break
		}
	}
	if writeErr == nil {
		writeErr = bw.Flush()
	}
	_ = stdinPipe.Close()

	waitErr := cmd.Wait()
	if waitErr != nil {
		return fmt.Errorf("%w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return writeErr
}

func runCompare(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: specifier-corpus compare <scanner.jsonl> <typescript.jsonl>")
		return 2
	}
	return compareFiles(fs.Arg(0), fs.Arg(1), nil, stdout, stderr)
}

type fileKey struct {
	set    string
	commit string
	path   string
}

type specKey struct {
	Start int
	End   int
	Form  string
	Text  string
}

type fileRecords struct {
	specs       []specKey
	refused     []string
	diagnostics []string
}

type rawRecord struct {
	Set        string `json:"set"`
	Commit     string `json:"commit"`
	Path       string `json:"path"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	Form       string `json:"form"`
	Text       string `json:"text"`
	Refused    string `json:"refused"`
	Diagnostic string `json:"diagnostic"`
}

func readJSONL(p string) (map[fileKey]*fileRecords, int, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()

	res := map[fileKey]*fileRecords{}
	specCount := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec rawRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, 0, fmt.Errorf("%s:%d: %w", p, lineNo, err)
		}
		k := fileKey{set: rec.Set, commit: rec.Commit, path: rec.Path}
		fr := res[k]
		if fr == nil {
			fr = &fileRecords{}
			res[k] = fr
		}
		if rec.Refused != "" {
			fr.refused = append(fr.refused, rec.Refused)
		} else if rec.Diagnostic != "" {
			fr.diagnostics = append(fr.diagnostics, rec.Diagnostic)
		} else {
			fr.specs = append(fr.specs, specKey{
				Start: rec.Start,
				End:   rec.End,
				Form:  rec.Form,
				Text:  rec.Text,
			})
			specCount++
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	for _, fr := range res {
		sortSpecs(fr.specs)
	}
	return res, specCount, nil
}

func sortSpecs(s []specKey) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Start != s[j].Start {
			return s[i].Start < s[j].Start
		}
		if s[i].End != s[j].End {
			return s[i].End < s[j].End
		}
		if s[i].Form != s[j].Form {
			return s[i].Form < s[j].Form
		}
		return s[i].Text < s[j].Text
	})
}

func compareFiles(scannerPath, tsPath string, knownSetCounts map[string]int, stdout, stderr io.Writer) int {
	scanMap, _, err := readJSONL(scannerPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus compare: %v\n", err)
		return 2
	}
	tsMap, tsSpecCount, err := readJSONL(tsPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specifier-corpus compare: %v\n", err)
		return 2
	}

	allKeysMap := map[fileKey]bool{}
	for k := range scanMap {
		allKeysMap[k] = true
	}
	for k := range tsMap {
		allKeysMap[k] = true
	}
	allKeys := make([]fileKey, 0, len(allKeysMap))
	for k := range allKeysMap {
		allKeys = append(allKeys, k)
	}
	sort.Slice(allKeys, func(i, j int) bool {
		if allKeys[i].set != allKeys[j].set {
			return allKeys[i].set < allKeys[j].set
		}
		if allKeys[i].commit != allKeys[j].commit {
			return allKeys[i].commit < allKeys[j].commit
		}
		return allKeys[i].path < allKeys[j].path
	})

	setCounts := knownSetCounts
	if setCounts == nil {
		setCounts = map[string]int{}
		for _, k := range allKeys {
			setCounts[k.set]++
		}
	}

	// Print file counts for sets a, b, and any other present set (such as p), then total specifiers.
	_, _ = fmt.Fprintf(stdout, "files (a): %d\n", setCounts["a"])
	_, _ = fmt.Fprintf(stdout, "files (b): %d\n", setCounts["b"])
	if setCounts["p"] > 0 {
		_, _ = fmt.Fprintf(stdout, "files (p): %d\n", setCounts["p"])
	}
	var extraSets []string
	for s, n := range setCounts {
		if s != "a" && s != "b" && s != "p" && n > 0 {
			extraSets = append(extraSets, s)
		}
	}
	sort.Strings(extraSets)
	for _, s := range extraSets {
		_, _ = fmt.Fprintf(stdout, "files (%s): %d\n", s, setCounts[s])
	}
	_, _ = fmt.Fprintf(stdout, "specifiers: %d\n", tsSpecCount)
	// A comparison of nothing proves nothing: with no file or no specifier read, it fails.
	files := 0
	for _, n := range setCounts {
		files += n
	}
	unknown := files == 0 || tsSpecCount == 0
	if unknown {
		_, _ = fmt.Fprintf(stdout, "UNKNOWN: the comparison counted %d files and %d specifiers, and it must count at least one of each\n", files, tsSpecCount)
	}

	diffCount := 0
	for _, k := range allKeys {
		sr := scanMap[k]
		tr := tsMap[k]
		var sSpecs, tSpecs []specKey
		var sRefused, tDiags []string
		if sr != nil {
			sSpecs = sr.specs
			sRefused = sr.refused
		}
		if tr != nil {
			tSpecs = tr.specs
			tDiags = tr.diagnostics
		}
		if len(sRefused) == 0 && len(tDiags) == 0 && slices.Equal(sSpecs, tSpecs) {
			continue
		}
		diffCount++
		_, _ = fmt.Fprintf(stdout, "differs: %s %s %s\n", k.set, k.commit, k.path)
		if len(sRefused) > 0 {
			for _, r := range sRefused {
				_, _ = fmt.Fprintf(stdout, "  scanner refused: %s\n", r)
			}
		} else {
			for _, sp := range sSpecs {
				_, _ = fmt.Fprintf(stdout, "  scanner: [%d:%d] %s %s\n", sp.Start, sp.End, sp.Form, sp.Text)
			}
		}
		if len(tDiags) > 0 {
			for _, d := range tDiags {
				_, _ = fmt.Fprintf(stdout, "  typescript diagnostic: %s\n", d)
			}
		}
		for _, sp := range tSpecs {
			_, _ = fmt.Fprintf(stdout, "  typescript: [%d:%d] %s %s\n", sp.Start, sp.End, sp.Form, sp.Text)
		}
	}

	if unknown || diffCount > 0 {
		return 1
	}
	return 0
}
