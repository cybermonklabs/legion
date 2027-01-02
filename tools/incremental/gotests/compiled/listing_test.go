package compiled

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// whole compares all symbols of all files of a program with the two other sources that there are: what the compiler itself lists of each package that it
// compiles (-gcflags=all=-S=2), and the program that the linker made.
type whole struct {
	// Listed is how many symbols of the files the listing has in the same way, of which Functions are instructions and Nameless have no name, and Lines how
	// many lines of theirs name something, with what.
	Listed, Functions, Nameless, Lines int
	// Debug is how many symbols are for a debugger alone, and Beside how many more have no name, which describe a function: where it begins, and which of its
	// instructions come from which line. The listing has none of these. The reader takes of them in which line of which file a function begins, and that is held
	// against the program (proof.line).
	Debug, Beside int
	// Left is how many symbols the program does not have.
	Left     int
	Packages int
	// Unlisted are packages of which the listing says nothing, and Linker is how many symbols the linker itself writes, or takes from the C compiler.
	Unlisted []string
	Linker   int
	// Assembled are symbols of the assembler's files, and Alone those of packages of which the listing says nothing. Both are held against the program alone.
	// So is the content of Embedded, which are files that the source embeds.
	Assembled, Alone, Embedded int
	Wrong                      []string
}

func (w *whole) wrong(format string, args ...any) {
	w.Wrong = append(w.Wrong, fmt.Sprintf(format, args...))
}

// listed is a symbol as the compiler lists it.
type listed struct {
	name    string
	version uint16
	kind    string
	size    uint32
	align   uint32
	dupok   bool
	content []byte
	lines   []string
}

// heading begins a symbol: its name, its version, its kind and what else is said of it.
var heading = regexp.MustCompile(`^(.*)<(\d+)> (?:(S[A-Z0-9_]+) )?((?:[a-z]+ )*)size=(\d+) align=(0x[0-9a-f]+)(?: args=.*)?$`)

// kinds are the names of the kinds of symbols by their number (cmd/internal/objabi, SymKind).
var kinds = []string{"", "STEXT", "STEXTFIPS", "SRODATA", "SRODATAFIPS", "SNOPTRDATA", "SNOPTRDATAFIPS", "SDATA", "SDATAFIPS", "SBSS", "SNOPTRBSS", "STLSBSS"}

// The kinds that only a debugger reads, from SDWARFCUINFO to SDWARFADDR.
const firstForDebugger, lastForDebugger = 12, 21

// toNames are the names of the kinds of places by their number (cmd/internal/objabi, RelocType), for these two processors.
var toNames = map[uint16]string{1: "R_ADDR", 3: "R_ADDRARM64", 5: "R_ADDROFF", 6: "R_SIZE", 7: "R_CALL", 9: "R_CALLARM64", 10: "R_CALLIND", 14: "R_PCREL", 15: "R_TLS_LE",
	21: "R_USEFIELD", 22: "R_USETYPE", 23: "R_USEIFACE", 24: "R_USEIFACEMETHOD", 25: "R_USENAMEDMETHOD", 26: "R_METHODOFF", 27: "R_KEEP", 29: "R_GOTPCREL",
	32: "R_ARM64_TLS_LE", 36: "R_ARM64_PCREL", 37: "R_ARM64_PCREL_LDST8", 38: "R_ARM64_PCREL_LDST16", 39: "R_ARM64_PCREL_LDST32", 40: "R_ARM64_PCREL_LDST64", 102: "R_INITORDER"}

func toName(kind uint16) string {
	if name, is := toNames[kind]; is {
		return name
	}
	return fmt.Sprintf("RelocType(%d)", int16(kind))
}

// unhashed is a name without the mark that the compiler has in it for a function whose code it puts in place of calls (cmd/internal/obj, TrimInlineHash).
func unhashed(name string) string {
	a, b, is := strings.Cut(name, "#")
	const long = 12
	if !is || len(b) <= long || b[long] != '#' {
		return name
	}
	return a + b[long+1:]
}

// listing reads what the go command showed of a build, and gives each symbol with its package.
func listing(from io.Reader, each func(pkg string, s *listed)) error {
	in := bufio.NewReaderSize(from, 1<<20)
	pkg := ""
	var s *listed
	end := func() {
		if s != nil {
			each(pkg, s)
		}
		s = nil
	}
	for {
		line, err := in.ReadSlice('\n')
		for err == bufio.ErrBufferFull {
			var rest []byte
			line = slices.Clone(line)
			rest, err = in.ReadSlice('\n')
			line = append(line, rest...)
		}
		if len(line) == 0 && err == io.EOF {
			end()
			return nil
		}
		if err != nil && err != io.EOF {
			return err
		}
		line = bytes.TrimSuffix(line, []byte("\n"))
		switch {
		case bytes.HasPrefix(line, []byte("# ")):
			end()
			pkg, _, _ = strings.Cut(string(line[2:]), " ")
		case bytes.HasPrefix(line, []byte("\trel ")):
			if s != nil {
				s.lines = append(s.lines, string(line[5:]))
			}
		case bytes.HasPrefix(line, []byte("\t0x")):
			// A line of content has 16 numbers of two digits, or blanks in their place. A line of an instruction has the place in the source.
			_, rest, _ := bytes.Cut(line[1:], []byte(" "))
			if s == nil || len(rest) < 48 || !isBytes(rest[:47]) {
				continue
			}
			s.content, err = hex.AppendDecode(s.content, bytes.ReplaceAll(rest[:47], []byte(" "), nil))
			if err != nil {
				return err
			}
		case len(line) > 0 && line[0] != '\t':
			m := heading.FindSubmatch(line)
			if m == nil {
				continue
			}
			end()
			version, _ := strconv.Atoi(string(m[2]))
			size, _ := strconv.ParseUint(string(m[5]), 10, 32)
			align, _ := strconv.ParseUint(string(m[6]), 0, 32)
			s = &listed{name: unhashed(string(m[1])), version: uint16(version), kind: string(m[3]), size: uint32(size), align: uint32(align)}
			for word := range strings.FieldsSeq(string(m[4])) {
				switch word {
				case "static":
					s.version = staticABI
				case "dupok":
					s.dupok = true
				}
			}
		}
	}
}

func isBytes(b []byte) bool {
	for i, c := range b {
		if digit := c >= '0' && c <= '9' || c >= 'a' && c <= 'f'; i%3 == 2 && c != ' ' || i%3 < 2 && !digit && c != ' ' {
			return false
		}
	}
	return true
}

// key is what two sources have to say alike of a symbol, without what it names.
func key(name string, version uint16, kind string, size, align uint32, dupok bool, content []byte) string {
	name = byCgo.ReplaceAllString(name, "C.")
	if embeds(name) {
		content = nil
	}
	h := fnv.New64a()
	_, _ = h.Write(content)
	return fmt.Sprint(version, kind, size, align, dupok, len(content), h.Sum64(), name)
}

// lineOf writes a line of a file as the compiler lists it.
func (o *object) lineOf(b []byte) (text string, number int) {
	r := refAt(b[15:])
	number = -1
	kind := uint16(b[5]) | uint16(b[6])<<8
	name := ""
	switch r.pkg {
	case 0:
		if kind == toThread {
			name = "TLS"
		}
	case builtin:
		name, number = "*", int(r.i)
	default:
		version := ""
		if n := o.node(r); n >= 0 && r.pkg != none {
			q, i := o.program.at(n)
			if q.version(i) != staticABI {
				version = fmt.Sprintf("<%d>", q.version(i))
			}
		} else if r.pkg == none {
			if v := o.version(o.starts[3] + int(r.i)); v != staticABI {
				version = fmt.Sprintf("<%d>", v)
			}
		}
		name = o.calls(r) + version
	}
	off := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
	var add uint64
	for i := range 8 {
		add |= uint64(b[7+i]) << (8 * i)
	}
	return fmt.Sprintf("%d+%d t=%s %s+%d", int32(off), b[4], toName(kind), name, int64(add)), number
}

func (o *object) align(i int) uint32 { return binary.LittleEndian.Uint32(o.symbol(i)[17:]) }

// compare holds all files against the listing and, after that, says what of it the program has (Program.hold, with whole).
func (w *whole) compare(p *Program, from io.Reader) error {
	type place struct{ o, i int }
	files := map[string][]int{}
	for k, o := range p.objects {
		files[o.pkg] = append(files[o.pkg], k)
	}
	waiting, seen := map[string]map[string][]place{}, make([]bool, len(p.of))
	builtins := map[int]string{}
	compiled := map[string]bool{}
	err := listing(from, func(pkg string, s *listed) {
		ks, is := files[pkg]
		if !is || strings.HasPrefix(s.kind, "SDWARF") {
			return
		}
		of := waiting[pkg]
		if of == nil {
			of = map[string][]place{}
			waiting[pkg] = of
			for _, k := range ks {
				o := p.objects[k]
				for i := range o.defined() {
					kind := fmt.Sprint(o.kind(i))
					if int(o.kind(i)) < len(kinds) {
						kind = kinds[o.kind(i)]
					}
					at := key(o.name(i), o.version(i), kind, o.size(i), o.align(i), o.oneOfMany(i), o.content(i))
					of[at] = append(of[at], place{k, i})
				}
			}
		}
		compiled[pkg] = true
		at := key(s.name, s.version, s.kind, s.size, s.align, s.dupok, s.content)
		why := "no symbol of its file has this content"
		for j, one := range of[at] {
			o := p.objects[one.o]
			all := o.part(blockRelocAt, blockRelocs, one.i, relocSize)
			if len(all) != len(s.lines)*relocSize {
				why = "its file has another number of places"
				continue
			}
			same := true
			for l, line := range s.lines {
				got, number := o.lineOf(all[l*relocSize:])
				got = byCgo.ReplaceAllString(got, "C.")
				want := byCgo.ReplaceAllString(plainLine(line), "C.")
				if number >= 0 {
					_, name, _ := strings.Cut(line, " ")
					_, name, _ = strings.Cut(name, " ")
					name = name[:strings.LastIndexByte(name, '+')]
					if was, is := builtins[number]; is && was != name {
						same, why = false, fmt.Sprintf("number %d is %s and %s", number, was, name)
						break
					}
					builtins[number] = name
					want = strings.Replace(want, " "+name+"+", " *+", 1)
				}
				if got != want && got != unversioned(want) {
					same, why = false, fmt.Sprintf("its file says %q where the compiler lists %q", got, want)
					break
				}
			}
			if !same {
				continue
			}
			if embeds(s.name) && len(s.content) == 0 {
				w.Embedded++
			} else if embeds(s.name) && !bytes.Equal(s.content, o.content(one.i)) {
				why = "its file has another content"
				continue
			}
			of[at] = slices.Delete(slices.Clone(of[at]), j, j+1)
			seen[o.first+one.i] = true
			w.Listed++
			w.Lines += len(s.lines)
			if o.isText(one.i) {
				w.Functions++
			}
			if s.name == "" {
				w.Nameless++
			}
			return
		}
		w.wrong("the listing of %s has %q (%s, %d bytes): %s", pkg, s.name, s.kind, s.size, why)
	})
	if err != nil {
		return err
	}
	w.Packages = len(compiled)
	for _, o := range p.objects {
		for i := range o.defined() {
			switch kind := o.kind(i); {
			case seen[o.first+i]:
			case kind >= firstForDebugger && kind <= lastForDebugger:
				w.Debug++
				continue
			case o.name(i) == "":
				w.Beside++
				continue
			case o != p.byPackage[o.pkg]:
				// The assembler lists nothing here, so what its files have is held against the program alone.
				w.Assembled++
			case !compiled[o.pkg]:
				w.Alone++
			default:
				w.wrong("the file of %s has %q (kind %d, %d bytes), and the listing does not", o.pkg, o.name(i), o.kind(i), o.size(i))
			}
			if p.proof.at[o.first+i] == 0 {
				w.Left++
			}
		}
	}
	for pkg := range files {
		if !compiled[pkg] {
			w.Unlisted = append(w.Unlisted, pkg)
		}
	}
	slices.Sort(w.Unlisted)
	for n, why := range p.proof.against {
		if o, i := p.at(n); o.pkg == "runtime/cgo" || byLinker[o.name(i)] || byC(o.name(i)) || o.pkg == "testing" && o.name(i) == `go:string."0"` {
			// The go command has the linker set testing.testBinary to another text.
			w.Linker++
			continue
		}
		w.wrong("the program has %s in another way: %v", p.title(n), why)
	}
	for _, name := range p.strangers {
		if byC(name) {
			w.Linker++
			continue
		}
		w.wrong("the program has the function %s, and no file does", name)
	}
	slices.Sort(w.Wrong)
	return nil
}

// plainLine is a line of the listing with the names as the files have them.
func plainLine(line string) string {
	head, rest, _ := strings.Cut(line, " ")
	kind, name, _ := strings.Cut(rest, " ")
	return head + " " + kind + " " + unhashed(name)
}

var version = regexp.MustCompile(`<\d+>(\+-?\d+)$`)

// unversioned leaves out the version of a name that a file keeps to itself: the file does not have it.
func unversioned(line string) string { return version.ReplaceAllString(line, "$1") }

// uncovered gives what the program has under a name and none of the files, which the linker made, or the C compiler.
func (p *Program) uncovered() (names []string) {
	has := map[uint64]bool{}
	for _, at := range p.proof.at {
		has[at] = true
	}
	for name, one := range p.proof.l.names {
		if !has[one.at] && one.size > 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// byLinker are things of Go's own packages that the compiler leaves for the linker to fill in (cmd/link/internal/ld, symtab.go, lib.go and fips140.go).
var byLinker = map[string]bool{"runtime.buildVersion": true, "runtime.defaultGOROOT": true, "runtime.modinfo": true, "runtime.firstmoduledata": true,
	"runtime.lastmoduledatap": true, "runtime.runtime_inittasks": true, "go:fipsinfo": true}

// embeds says whether a thing can be a file that the source embeds. Of such a file the compiler lists the name and the size and not the content.
func embeds(name string) bool {
	return strings.HasPrefix(name, "go:string..gostring.") || strings.Contains(name, "..gobytes.")
}

// byCgo is what the go command writes in another way where it shows what the compiler said (cmd/go/internal/work, cgoTypeSigRe).
var byCgo = regexp.MustCompile(`\b_C2?(type|func|var|macro)_\B`)

// byC says whether a name is one of what the C compiler makes for cgo.
// byC says whether a function is one of C or C++, such as those of the race detector.
func byC(name string) bool { return strings.Contains(name, "_cgo_") || strings.HasPrefix(name, "_Z") }

// way is a line of Wrong without what is special to one symbol.
func way(wrong string) string {
	return special.ReplaceAllString(wrong, "...")
}

var special = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|\d+|(of|has) \S+`)

func (w *whole) String() string {
	return fmt.Sprintf("%d symbols of %d packages are in the listing as in their files, %d functions among them and %d without a name, and %d lines of theirs; "+
		"the program has all but %d of these; the files have %d more for a debugger and %d that describe functions", w.Listed, w.Packages, w.Functions, w.Nameless, w.Lines, w.Left, w.Debug, w.Beside)
}
