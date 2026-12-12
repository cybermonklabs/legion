package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// loadgen issue-reads-v1same compare is the comparison of c-v1-same (dispatch://INFRA-7290, plan
// task 6 step 5): the reads the Job captured with curl from the BASE server (-base) and from the
// HEAD server (-head), each over a clone of the same template with the same stub listener, every
// entry and variant of internal/dispatch/api/testdata/v1-same-routes.txt for each compared
// target. Each directory holds build.json (the server's <binary>.json), index.jsonl (one object a
// read: key, entry, variant, target, path, headers, expect) and, for each read, <key>.status (its
// status code on its first line, its Content-Type on the second) and <key>.body (the body as
// served). The reads pair by key.
//
// A read missing from one side fails. A read whose entry expects success must answer 200 on both
// sides; a read that expects refusal must answer 400 AS_OF_NOT_SERVED on both sides. A read that
// expects query-refusal is a decoded route's undeclared as_of: both sides must answer 400
// QUERY_KEY_UNKNOWN naming key=as_of. Any other status, code or refused key fails, the same on
// both sides included, and so does a body that names no code.
// Both sides' Content-Types must be the same, and so must both sides' bodies,
// byte for byte: a refusal's as a success's, the top-level referenced_by_count number of the
// answers of GET /api/v1/issues/{key} alone masked (R4's one exception). It prints the count of
// identical bodies, the count of equal refusals and each difference (key, entry, variant,
// target, and what differs: the statuses and codes, the Content-Types, or the first JSON path or
// byte offset where the bodies differ); any difference fails it.

// v1SameIssueEntry is the entry whose answers' top-level referenced_by_count is masked.
const v1SameIssueEntry = "GET /api/v1/issues/{key}"

// v1SameRead is one line of index.jsonl.
type v1SameRead struct {
	Key     string   `json:"key"`
	Entry   string   `json:"entry"`
	Variant string   `json:"variant"`
	Target  string   `json:"target"`
	Path    string   `json:"path"`
	Headers []string `json:"headers"`
	Expect  string   `json:"expect"`
}

// v1SameSide is one directory read.
type v1SameSide struct {
	commit string
	reads  map[string]v1SameRead
	order  []string
	dir    string
}

func readV1SameSide(dir string) (*v1SameSide, error) {
	side := &v1SameSide{reads: map[string]v1SameRead{}, dir: dir}
	var build struct {
		Commit string `json:"dispatch_commit"`
	}
	if err := readJSONFile(filepath.Join(dir, "build.json"), &build); err != nil {
		return nil, err
	}
	side.commit = build.Commit
	f, err := os.Open(filepath.Join(dir, "index.jsonl"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var r v1SameRead
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", f.Name(), n, err)
		}
		if r.Key == "" || (r.Expect != "success" && r.Expect != "refusal" && r.Expect != "query-refusal") {
			return nil, fmt.Errorf("%s line %d: a read needs its key and an expect of success, refusal or query-refusal", f.Name(), n)
		}
		if _, twice := side.reads[r.Key]; twice {
			return nil, fmt.Errorf("%s line %d: key %s read twice", f.Name(), n, r.Key)
		}
		side.reads[r.Key] = r
		side.order = append(side.order, r.Key)
	}
	return side, sc.Err()
}

// answer is one read's status, Content-Type and body.
func (s *v1SameSide) answer(key string) (status int, contentType string, body []byte, err error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, key+".status"))
	if err != nil {
		return 0, "", nil, err
	}
	first, second, _ := strings.Cut(strings.TrimRight(string(raw), "\n"), "\n")
	if status, err = strconv.Atoi(strings.TrimSpace(first)); err != nil {
		return 0, "", nil, fmt.Errorf("%s.status: no status on its first line", key)
	}
	body, err = os.ReadFile(filepath.Join(s.dir, key+".body"))
	if errors.Is(err, os.ErrNotExist) {
		body, err = nil, nil
	}
	return status, strings.TrimSpace(second), body, err
}

// v1SameResult is the comparison's outcome.
type v1SameResult struct {
	identical, refusals int
	differences         []string
}

// compareV1Same compares the two captures.
func compareV1Same(base, head *v1SameSide) (v1SameResult, error) {
	var res v1SameResult
	differ := func(r v1SameRead, format string, args ...any) {
		res.differences = append(res.differences, fmt.Sprintf("%s %s %s %s: %s", r.Key, r.Entry, r.Variant, r.Target, fmt.Sprintf(format, args...)))
	}
	for _, key := range base.order {
		if _, ok := head.reads[key]; !ok {
			differ(base.reads[key], "read at the base and not at the head")
		}
	}
	for _, key := range head.order {
		h := head.reads[key]
		b, ok := base.reads[key]
		if !ok {
			differ(h, "read at the head and not at the base")
			continue
		}
		if b.Entry != h.Entry || b.Variant != h.Variant || b.Target != h.Target || b.Path != h.Path || b.Expect != h.Expect {
			differ(b, "the two indexes name the key differently (head: %s %s %s %s %s)", h.Entry, h.Variant, h.Target, h.Path, h.Expect)
			continue
		}
		bs, bt, bb, err := base.answer(key)
		if err != nil {
			return res, fmt.Errorf("base %w", err)
		}
		hs, ht, hb, err := head.answer(key)
		if err != nil {
			return res, fmt.Errorf("head %w", err)
		}
		refusal := b.Expect == "refusal" || b.Expect == "query-refusal"
		if b.Expect == "refusal" {
			bc, hc := errorCodeOf(bb), errorCodeOf(hb)
			if bs != http.StatusBadRequest || hs != http.StatusBadRequest || bc != contracts.DispatchAsOfNotServed || hc != contracts.DispatchAsOfNotServed {
				differ(b, "a refusal %d %s expected, and the base answered %d %q, the head %d %q", http.StatusBadRequest, contracts.DispatchAsOfNotServed, bs, bc, hs, hc)
				continue
			}
		} else if b.Expect == "query-refusal" {
			// captureRefusal names a key only for a 400 QUERY_KEY_UNKNOWN that refuses a key the
			// query gave; the codes are read again only to name a failure.
			_, query, _ := strings.Cut(b.Path, "?")
			bk, _ := captureRefusal(bs, bb, query)
			hk, _ := captureRefusal(hs, hb, query)
			if bk != "as_of" || hk != "as_of" {
				differ(b, "a refusal of query key %q expected (%d QUERY_KEY_UNKNOWN), and the base answered %d %q, the head %d %q", "as_of", http.StatusBadRequest, bs, errorCodeOf(bb), hs, errorCodeOf(hb))
				continue
			}
		} else if bs != 200 || hs != 200 {
			differ(b, "a success expected, and the base answered %d, the head %d", bs, hs)
			continue
		}
		if bt != ht {
			differ(b, "Content-Type: the base %q, the head %q", bt, ht)
			continue
		}
		if !refusal && b.Entry == v1SameIssueEntry {
			bb, hb = maskTopLevelNumber(bb, "referenced_by_count"), maskTopLevelNumber(hb, "referenced_by_count")
		}
		if !bytes.Equal(bb, hb) {
			differ(b, "the bodies differ %s", firstDifference(bb, hb))
			continue
		}
		if refusal {
			res.refusals++
		} else {
			res.identical++
		}
	}
	return res, nil
}

// errorCodeOf is a refusal's code: its body's code, or its error's.
func errorCodeOf(body []byte) string {
	if code := errorCode(body); code != "" {
		return code
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Error.Code
}

// maskTopLevelNumber is body with the number member of its top-level object written as 0, and
// nothing else changed; a body with no such member is itself.
func maskTopLevelNumber(body []byte, member string) []byte {
	key := strconv.Quote(member)
	depth := 0
	for i := 0; i < len(body); i++ {
		switch c := body[i]; c {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case '"':
			end := i + 1
			for end < len(body) && body[end] != '"' {
				if body[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(body) {
				return body
			}
			token := string(body[i : end+1])
			i = end
			if depth != 1 || token != key {
				continue
			}
			j := end + 1
			for j < len(body) && isJSONSpace(body[j]) {
				j++
			}
			if j >= len(body) || body[j] != ':' {
				continue
			}
			j++
			for j < len(body) && isJSONSpace(body[j]) {
				j++
			}
			start := j
			for j < len(body) && strings.IndexByte("-+.0123456789eE", body[j]) >= 0 {
				j++
			}
			if j == start {
				continue
			}
			out := make([]byte, 0, len(body))
			out = append(out, body[:start]...)
			out = append(out, '0')
			return append(out, body[j:]...)
		}
	}
	return body
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// firstDifference names where two bodies first differ: the first JSON path (in the order of each
// object's sorted keys) where both are JSON and their values differ, else the first byte offset.
func firstDifference(a, b []byte) string {
	var av, bv any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&av) == nil && db.Decode(&bv) == nil {
		if path, ok := firstJSONDifference("$", av, bv); ok {
			return "at " + path
		}
	}
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return "at byte " + strconv.Itoa(i)
		}
	}
	return fmt.Sprintf("at byte %d (the base %d bytes, the head %d)", n, len(a), len(b))
}

func firstJSONDifference(path string, a, b any) (string, bool) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return path, true
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			xv, xok := x[k]
			yv, yok := y[k]
			if xok != yok {
				return path + "." + k, true
			}
			if p, differ := firstJSONDifference(path+"."+k, xv, yv); differ {
				return p, true
			}
		}
		return "", false
	case []any:
		y, ok := b.([]any)
		if !ok {
			return path, true
		}
		for i := range min(len(x), len(y)) {
			if p, differ := firstJSONDifference(path+"["+strconv.Itoa(i)+"]", x[i], y[i]); differ {
				return p, true
			}
		}
		if len(x) != len(y) {
			return path + "[" + strconv.Itoa(min(len(x), len(y))) + "]", true
		}
		return "", false
	}
	if a != b {
		return path, true
	}
	return "", false
}

// issueReadsV1Same is loadgen issue-reads-v1same compare, its lines to out.
func issueReadsV1Same(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "compare" {
		return errors.New("usage: loadgen issue-reads-v1same compare -base <dir> -head <dir>")
	}
	fs := flag.NewFlagSet("issue-reads-v1same compare", flag.ContinueOnError)
	baseDir := fs.String("base", "", "the BASE server's capture")
	headDir := fs.String("head", "", "the HEAD server's capture")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *baseDir == "" || *headDir == "" {
		return errors.New("-base and -head are required")
	}
	base, err := readV1SameSide(*baseDir)
	if err != nil {
		return err
	}
	head, err := readV1SameSide(*headDir)
	if err != nil {
		return err
	}
	res, err := compareV1Same(base, head)
	if err != nil {
		return err
	}
	for _, d := range res.differences {
		if _, err := fmt.Fprintln(out, "DIFFERENT "+d); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "issue-reads-v1same: the base %s, the head %s: %d identical bodies and %d equal refusals of %d reads, %d differences\n",
		base.commit, head.commit, res.identical, res.refusals, len(head.order), len(res.differences)); err != nil {
		return err
	}
	if len(res.differences) > 0 {
		return fmt.Errorf("%d differences", len(res.differences))
	}
	return nil
}

// runIssueReadsV1Same is loadgen issue-reads-v1same.
func runIssueReadsV1Same(args []string) error { return issueReadsV1Same(args, os.Stdout) }
