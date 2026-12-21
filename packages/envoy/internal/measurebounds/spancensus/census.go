package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

type pattern struct {
	id string
	re *regexp.Regexp
}

func compile(s string) *regexp.Regexp {
	r := regexp.MustCompile(s)
	r.Longest() // POSIX leftmost-longest, as git grep -E reports a match
	return r
}

var patterns = []pattern{
	{"P1", compile(`time\.Now\(\)\.(Before|After)\(`)},
	{"P1s", compile(`^[[:space:]]*for[^{]*time\.(Since|Until)\(`)},
	{"P1i", compile(`^[[:space:]]*(\}[[:space:]]*else[[:space:]]+)?if[^{]*time\.Since\([^)]*\)[[:space:]]*[<>]`)},
	{"P2", compile(`=[[:space:]]*time\.(After|NewTimer)\(`)},
	{"P3", compile(`testwait\.Eventually\(`)},
	{"P4", compile(`storetest\.AwaitQuiet\(`)},
	{"P1d", compile(`\.(Before|After)\([[:alnum:]_.]*([dD]eadline|[gG]iveUp)\)`)},
	{"P1e", compile(`:=[[:space:]]*time\.Since\([^)]*\);`)},
	{"P1q", compile(`(&&|\|\||return)[^;{]*time\.Since\([^)]*\)[[:space:]]*[<>]`)},
	{"P5", compile(`testwait\.(Holds|HoldsOnChange|WithinPolling)\(`)},
	{"P7", compile(`testwait\.(Quiet|Within|Span)\(`)},
	{"P8", compile(`context\.WithTimeout\(`)},
	{"P9", nil},
	{"P10", compile(`roomWait\(`)},
	{"P11", compile(`\.Set(Read|Write)?Deadline\(`)},
	{"P12", compile(`\.HoldRoomPersistence\(`)},
	{"P13", compile(`time\.Now\(\)\.Add\(`)},
	{"P14", compile(`time\.AfterFunc\(`)},
	{"P15", compile(`time\.Sleep\(`)},
	{"P16", compile(`testwait\.Pause\(`)},
	{"P17", compile(`testwait\.Bounded\(`)},
	{"P18", compile(`context\.WithDeadline\(`)},
	{"P19", compile(`NextMsg\(`)},
	{"P20", compile(`ReadyForConnections\(`)},
	{"P21", compile(`FlushTimeout\(`)},
	{"P22", compile(`MaxWait\(`)},
	{"P23", nil},
	{"OLD", compile(`case[[:space:]]*<-[[:space:]]*time\.After\(`)},
}

// kind is a census record's kind; a line's records sort in this order.
type kind int

const (
	kindPattern kind = iota
	kindCall
	kindDefault
	kindForm
)

var kindNames = [...]string{kindPattern: "pattern", kindCall: "call", kindDefault: "default", kindForm: "form"}

func (k kind) String() string { return kindNames[k] }

// entry is one census record. flagKind is a call's flag without its value,
// and states holds a default's state of each of its spans: the footer
// counts them.
type entry struct {
	file      string
	line, col int
	kind      kind
	ids       []string
	flag      string
	text      string
	flagKind  string
	states    []string
}

func (f *srcFile) matchLines(syntax map[string]map[int]bool) {
	s := string(f.src)
	s = strings.TrimSuffix(s, "\n")
	f.lines = strings.Split(s, "\n")
	f.ids = make([][]string, len(f.lines))
	for i, l := range f.lines {
		for _, p := range patterns {
			if p.re == nil && !syntax[p.id][i+1] || p.re != nil && !p.re.MatchString(l) {
				continue
			}
			f.ids[i] = append(f.ids[i], p.id)
		}
	}
	f.identities()
}

func clean(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "\t", " ")
}

func (f *srcFile) identities() {
	f.functions = make([]string, len(f.lines))
	f.ordinals = make([]int, len(f.lines))
	for i := range f.functions {
		f.functions[i] = "<package>"
	}
	for _, decl := range f.ast.Decls {
		d, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := d.Name.Name
		if d.Recv != nil && len(d.Recv.List) > 0 {
			name = baseName(d.Recv.List[0].Type) + "." + name
		}
		for line := f.tf.Line(d.Pos()); line <= f.tf.Line(d.End()) && line <= len(f.lines); line++ {
			f.functions[line-1] = name
		}
	}
	type equalLine struct{ function, text string }
	counts := map[equalLine]int{}
	for i, line := range f.lines {
		key := equalLine{f.functions[i], clean(line)}
		counts[key]++
		f.ordinals[i] = counts[key]
	}
}

// records are the census records of every scope file, sorted.
func records(dirs []string, pkgs map[string]*pkgIndex, table *defaultTable) []entry {
	var out []entry
	for _, d := range dirs {
		pk := pkgs[d]
		names := pk.durationNames()
		for _, f := range pk.files {
			if !f.scope {
				continue
			}
			taken := map[int]bool{}
			for i, ids := range f.ids {
				if len(ids) > 0 {
					out = append(out, entry{file: f.path, line: i + 1, kind: kindPattern, ids: ids, flag: "-", text: clean(f.lines[i])})
					taken[i+1] = true
				}
			}
			calls := pk.calls(f)
			for _, e := range calls {
				taken[e.line] = true
			}
			out = append(out, calls...)
			out = append(out, pk.defaultCalls(f, table)...)
			out = append(out, pk.forms(f, names, taken)...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.file != b.file {
			return a.file < b.file
		}
		if a.line != b.line {
			return a.line < b.line
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.col < b.col
	})
	return out
}

func printCensus(dirs []string, pkgs map[string]*pkgIndex, table *defaultTable) {
	w := bufio.NewWriter(os.Stdout)
	c := footer{byID: map[string]int{}, byFlag: map[string]int{}, byState: map[string]int{}}
	for _, e := range records(dirs, pkgs, table) {
		c.count(e)
		f := pkgs[path.Dir(e.file)].sourceFile(e.file)
		owner := "-"
		if e.kind == kindPattern && slices.Contains(e.ids, "OLD") {
			owner = "INFRA-8086 rows 1127 and 1128"
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", e.file, e.line, e.kind, strings.Join(e.ids, ","), e.flag,
			f.functions[e.line-1], f.ordinals[e.line-1], owner, e.text)
	}
	wrappers := 0
	for _, d := range dirs {
		wrappers += len(pkgs[d].wrappers())
	}
	c.print(w, wrappers, countSetters(table))
	w.Flush()
}

// footer holds the totals of the census's "# counts" line.
type footer struct {
	kinds                 [len(kindNames)]int
	byID, byFlag, byState map[string]int
}

func (c *footer) count(e entry) {
	c.kinds[e.kind]++
	if e.kind == kindCall {
		c.byFlag[e.flagKind]++
		return
	}
	for _, id := range e.ids {
		c.byID[id]++
	}
	for _, st := range e.states {
		c.byState[st]++
	}
}

func (c *footer) print(w io.Writer, wrappers, setters int) {
	fmt.Fprintf(w, "# counts pattern=%d call=%d", c.kinds[kindPattern], c.kinds[kindCall])
	for _, p := range patterns {
		fmt.Fprintf(w, " %s=%d", p.id, c.byID[p.id])
	}
	fmt.Fprintf(w, " wrappers=%d", wrappers)
	for _, fl := range []string{flagOwn, flagDeadline, flagNone, flagAmbiguous} {
		fmt.Fprintf(w, " flag:%s=%d", fl, c.byFlag[fl])
	}
	fmt.Fprintf(w, " default=%d form=%d", c.kinds[kindDefault], c.kinds[kindForm])
	for _, id := range []string{"D1", "D2", "D3", "D4", "D5", "D6", "D7", "F1", "F2"} {
		fmt.Fprintf(w, " %s=%d", id, c.byID[id])
	}
	fmt.Fprintf(w, " setters=%d", setters)
	for _, st := range []string{stateLeft, stateSet, stateUnseen} {
		fmt.Fprintf(w, " default:%s=%d", st, c.byState[st])
	}
	fmt.Fprintln(w)
}
