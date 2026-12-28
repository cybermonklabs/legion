package pmdoc

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/maphash"
	"maps"
	"math"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/genbytealg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var countedStdPackages = []string{
	"bufio",
	"bytes",
	"cmp",
	"compress/flate",
	"compress/gzip",
	"container/list",
	"context",
	"crypto",
	"crypto/aes",
	"crypto/cipher",
	"crypto/des",
	"crypto/dsa",
	"crypto/ecdh",
	"crypto/ecdsa",
	"crypto/ed25519",
	"crypto/elliptic",
	"crypto/fips140",
	"crypto/hkdf",
	"crypto/hmac",
	"crypto/hpke",
	"crypto/internal/boring",
	"crypto/internal/boring/bbig",
	"crypto/internal/boring/sig",
	"crypto/internal/constanttime",
	"crypto/internal/entropy/v1.0.0",
	"crypto/internal/fips140",
	"crypto/internal/fips140/aes",
	"crypto/internal/fips140/aes/gcm",
	"crypto/internal/fips140/alias",
	"crypto/internal/fips140/bigmod",
	"crypto/internal/fips140/check",
	"crypto/internal/fips140/drbg",
	"crypto/internal/fips140/ecdh",
	"crypto/internal/fips140/ecdsa",
	"crypto/internal/fips140/ed25519",
	"crypto/internal/fips140/edwards25519",
	"crypto/internal/fips140/edwards25519/field",
	"crypto/internal/fips140/hkdf",
	"crypto/internal/fips140/hmac",
	"crypto/internal/fips140/mldsa",
	"crypto/internal/fips140/mlkem",
	"crypto/internal/fips140/nistec",
	"crypto/internal/fips140/nistec/fiat",
	"crypto/internal/fips140/rsa",
	"crypto/internal/fips140/sha256",
	"crypto/internal/fips140/sha3",
	"crypto/internal/fips140/sha512",
	"crypto/internal/fips140/subtle",
	"crypto/internal/fips140/tls12",
	"crypto/internal/fips140/tls13",
	"crypto/internal/fips140cache",
	"crypto/internal/fips140deps/byteorder",
	"crypto/internal/fips140deps/cpu",
	"crypto/internal/fips140deps/godebug",
	"crypto/internal/fips140deps/time",
	"crypto/internal/fips140hash",
	"crypto/internal/fips140only",
	"crypto/internal/impl",
	"crypto/internal/rand",
	"crypto/internal/randutil",
	"crypto/internal/sysrand",
	"crypto/md5",
	"crypto/mldsa",
	"crypto/mlkem",
	"crypto/rand",
	"crypto/rc4",
	"crypto/rsa",
	"crypto/sha1",
	"crypto/sha256",
	"crypto/sha3",
	"crypto/sha512",
	"crypto/subtle",
	"crypto/tls",
	"crypto/tls/internal/fips140tls",
	"crypto/x509",
	"crypto/x509/pkix",
	"database/sql/driver",
	"database/sql/internal",
	"embed",
	"encoding/asn1",
	"encoding/base32",
	"encoding/base64",
	"encoding/binary",
	"encoding/hex",
	"encoding/json",
	"encoding/json/internal",
	"encoding/json/internal/jsonflags",
	"encoding/json/internal/jsonopts",
	"encoding/json/internal/jsonwire",
	"encoding/json/jsontext",
	"encoding/json/v2",
	"encoding/pem",
	"errors",
	"fmt",
	"hash/crc32",
	"hash/maphash",
	"html",
	"internal/abi",
	"internal/bisect",
	"internal/filepathlite",
	"internal/fmtsort",
	"internal/godebug",
	"internal/oserror",
	"internal/poll",
	"internal/reflectlite",
	"internal/saferio",
	"internal/singleflight",
	"internal/strconv",
	"internal/stringslite",
	"internal/sync",
	"internal/synctest",
	"internal/syscall/execenv",
	"internal/syscall/unix",
	"internal/testlog",
	"internal/trace/tracev2",
	"io",
	"io/fs",
	"iter",
	"log",
	"log/internal",
	"log/slog",
	"log/slog/internal",
	"log/slog/internal/buffer",
	"maps",
	"math",
	"math/big",
	"math/rand",
	"math/rand/v2",
	"mime",
	"mime/multipart",
	"mime/quotedprintable",
	"net",
	"net/http",
	"net/http/cookiejar",
	"net/http/httptrace",
	"net/http/internal",
	"net/http/internal/ascii",
	"net/http/internal/http2",
	"net/http/internal/httpcommon",
	"net/http/internal/httpsfv",
	"net/netip",
	"net/textproto",
	"net/url",
	"os",
	"path",
	"path/filepath",
	"reflect",
	"regexp",
	"regexp/syntax",
	"runtime/debug",
	"slices",
	"sort",
	"strconv",
	"strings",
	"sync",
	"sync/atomic",
	"syscall",
	"time",
	"unicode",
	"unicode/utf16",
	"unicode/utf8",
	"unique",
	"uuid",
	"vendor/golang.org/x/crypto/chacha20",
	"vendor/golang.org/x/crypto/chacha20poly1305",
	"vendor/golang.org/x/crypto/cryptobyte",
	"vendor/golang.org/x/crypto/cryptobyte/asn1",
	"vendor/golang.org/x/crypto/internal/alias",
	"vendor/golang.org/x/crypto/internal/poly1305",
	"vendor/golang.org/x/net/dns/dnsmessage",
	"vendor/golang.org/x/net/http/httpguts",
	"vendor/golang.org/x/net/http/httpproxy",
	"vendor/golang.org/x/net/http2/hpack",
	"vendor/golang.org/x/net/idna",
	"vendor/golang.org/x/sys/cpu",
	"vendor/golang.org/x/text/secure/bidirule",
	"vendor/golang.org/x/text/transform",
	"vendor/golang.org/x/text/unicode/bidi",
	"vendor/golang.org/x/text/unicode/norm",
	"weak",
}

const countedStdDeclarationsOnly = "selected build inputs contain only imports, types and constants"

var uncountedStd = map[string]string{
	"encoding":                       countedStdDeclarationsOnly,
	"hash":                           countedStdDeclarationsOnly,
	"internal/goarch":                countedStdDeclarationsOnly,
	"internal/goexperiment":          countedStdDeclarationsOnly,
	"internal/goos":                  countedStdDeclarationsOnly,
	"internal/nettrace":              countedStdDeclarationsOnly,
	"internal/unsafeheader":          countedStdDeclarationsOnly,
	"internal/asan":                  "the selected non-asan hooks have empty bodies and read no caller input",
	"internal/bytealg":               "the overlay counts the caller-sized bytes its searches and order comparisons read, and runtime.memequal counts the bytes equality inspects",
	"internal/byteorder":             "each call reads or writes one fixed-width integer",
	"internal/chacha8rand":           "refills and marshals a fixed-size random state, never a caller's text",
	"internal/coverage/rtcov":        "registers coverage metadata before the measured window; counting it would account for coverage's own bookkeeping",
	"internal/cpu":                   "reads host CPU features and startup options once, independently of operation input",
	"internal/godebugs":              "looks one setting name up in the toolchain's fixed table",
	"internal/msan":                  "the selected non-msan hooks have empty bodies and read no caller input",
	"internal/profilerecord":         "its methods compute on fixed allocation counts and one object size",
	"internal/race":                  "the selected non-race hooks have empty bodies and read no caller input",
	"internal/runtime/atomic":        "fixed-width synchronization primitives, including contention retries; runtime scheduler and collector synchronization is not operation input work",
	"internal/runtime/cgroup":        "reads the host's cgroup files for the runtime's CPU limits, not the operation's input",
	"internal/runtime/exithook":      "runs registered hooks at process exit, after every window",
	"internal/runtime/gc":            "allocator size classes and heap layout, which bytes allocated bound",
	"internal/runtime/gc/scan":       "the collector's heap scan, which the window disables",
	"internal/runtime/maps":          "the overlay counts each group, slot and call a map operation visits, array and struct visits while checking keys, and every byte the runtime map hasher hashes, including growth rehashes and other callers; allocated bytes bound only table storage allocation and copying",
	"internal/runtime/math":          "computes on fixed-width machine words",
	"internal/runtime/pprof/label":   "NewSet keeps the caller's label slice without walking it",
	"internal/runtime/sys":           "compiler intrinsics on one machine word a call",
	"internal/runtime/syscall/linux": "the runtime's kernel calls; their work is reported apart from ordinary Go coverage",
	"math/bits":                      "computes on one or two fixed-width words a call",
	"runtime":                        "the overlay counts user copy, append, equality, clear, rune-counting and goroutine starts; ordinary runtime coverage would also credit allocator, scheduler, collector and profiling work instead of preserving the allocation/window accounting",
	"unsafe":                         "the compiler's own operations, with no package code to count",
}

type countedStdSource struct {
	Files  []string
	Inert  bool
	Bodies bool
}

var (
	countedStdImported    []string
	countedStdImports     map[string][]string
	countedStdSources     map[string]countedStdSource
	countedNativeFamilies map[string][]string
)

func countedStdReached(imported []string, imports map[string][]string) []string {
	reached := map[string]bool{}
	next := slices.Clone(imported)
	for len(next) != 0 {
		pkg := next[len(next)-1]
		next = next[:len(next)-1]
		if reached[pkg] {
			continue
		}
		reached[pkg] = true
		next = append(next, imports[pkg]...)
	}
	return slices.Sorted(maps.Keys(reached))
}

func countedStdDecided(imported []string, imports map[string][]string, sources map[string]countedStdSource) error {
	if len(imported) == 0 {
		return errors.New("the counted build lists none of the standard-library packages pmdoc imports: its overlay is not genbytealg's")
	}
	var both []string
	for _, pkg := range countedStdPackages {
		if _, ok := uncountedStd[pkg]; ok {
			both = append(both, pkg)
		}
	}
	if len(both) != 0 {
		return fmt.Errorf("countedStdPackages counts %s, which uncountedStd leaves out", strings.Join(both, ", "))
	}
	reached := countedStdReached(imported, imports)
	decided := append(slices.Collect(maps.Keys(uncountedStd)), countedStdPackages...)
	slices.Sort(decided)
	var undecided, unreached []string
	for _, pkg := range reached {
		source, listed := sources[pkg]
		if !listed || len(source.Files) == 0 {
			return fmt.Errorf("the counted build lists no selected source for %s, so its disposition rests on no inventory", pkg)
		}
		if uncountedStd[pkg] == countedStdDeclarationsOnly && !source.Inert {
			return fmt.Errorf("%s is left out as declarations-only, but its selected inputs %v hold executable input", pkg, source.Files)
		}
		if !slices.Contains(decided, pkg) {
			undecided = append(undecided, pkg)
		}
	}
	for _, pkg := range decided {
		if _, selected := sources[pkg]; selected && !slices.Contains(reached, pkg) {
			unreached = append(unreached, pkg)
		}
	}
	if len(undecided) != 0 {
		return fmt.Errorf("pmdoc reaches the standard-library packages %s, which countedStdPackages does not count and uncountedStd gives no reason to leave out",
			strings.Join(undecided, ", "))
	}
	if len(unreached) != 0 {
		return fmt.Errorf("countedStdPackages and uncountedStd name %s, which pmdoc no longer reaches", strings.Join(unreached, ", "))
	}
	return nil
}

func countedStdInstrumented(sources map[string]countedStdSource) []string {
	var selected []string
	for _, pkg := range countedStdPackages {
		if source, ok := sources[pkg]; ok && source.Bodies {
			selected = append(selected, pkg)
		}
	}
	return selected
}

var (
	countedBuiltinStart      = func() {}
	countedBuiltinRead       = func() [7]uint64 { return [7]uint64{} }
	countedBuiltinStop       = func() [7]uint64 { return [7]uint64{} }
	countedStatementsPrepare = func([]string) error { return nil }
	countedStatementsRead    = func(bool) [3]uint64 { return [3]uint64{} }
	countedNativePrepare     = func([]string) error { return nil }
	countedNativeName        = func(uint64) string { return "" }
	countedEmptyLoop         = func(s string) int {
		last := -1
		for last = range s {
		}
		return last
	}
)

type countedToolchain struct {
	binary, overlay string
	env             []string
}

func countedStdToolchain(t *testing.T, dir string) (countedToolchain, error) {
	t.Helper()
	env, err := countedCommand(t, "read the go command's GOROOT", nil, "go", "env", "GOROOT", "GOVERSION")
	if err != nil {
		return countedToolchain{}, err
	}
	lines := strings.Split(strings.TrimSuffix(string(env), "\n"), "\n")
	if len(lines) != 2 {
		return countedToolchain{}, fmt.Errorf("go env GOROOT GOVERSION printed %q, want two lines", env)
	}
	goroot, version := lines[0], lines[1]
	pmdoc, err := os.Getwd()
	if err != nil {
		return countedToolchain{}, err
	}
	generated := filepath.Join(dir, "bytealg")
	if err := os.Mkdir(generated, 0o755); err != nil {
		return countedToolchain{}, err
	}
	overlay := filepath.Join(generated, "overlay.json")
	if err := genbytealg.Write(testwait.Context(t), goroot, pmdoc, overlay); err != nil {
		return countedToolchain{}, fmt.Errorf("generate the counted build's overlay from %s's: %w", version, err)
	}
	root := genbytealg.GOROOT(overlay)
	return countedToolchain{binary: filepath.Join(root, "bin", "go"), overlay: overlay, env: []string{"GOROOT=" + root, "GOTOOLCHAIN=local"}}, nil
}

const (
	stdCheckMode          = "std-check"
	stdCheckBytes         = 1001
	stdCheckSmallMapSlots = 8
)

const (
	stdSearch = iota
	stdMoved
	stdCompared
	stdCleared
	stdMapSteps
	stdMapHashed
	stdSpawned
)

type stdCheckStep struct {
	name              string
	do                func()
	answer            func() string
	wantAnswer        string
	want              [7]uint64
	minMapSteps       bool
	allowMoved        bool
	minimumStatements uint64
}

type stdCheckResult struct {
	Work       [7]uint64
	Statements uint64
}

func checkStdResults(steps []stdCheckStep, checks map[string]stdCheckResult) error {
	if len(checks) != len(steps) {
		return fmt.Errorf("the counted build returned %d live checks, want %d", len(checks), len(steps))
	}
	seen := make(map[string]bool, len(steps))
	for _, step := range steps {
		if seen[step.name] {
			return fmt.Errorf("the live check names %q twice", step.name)
		}
		seen[step.name] = true
		result, ok := checks[step.name]
		if !ok {
			return fmt.Errorf("the counted build returned no live check for %s", step.name)
		}
		want, got := step.want, result.Work
		if step.minMapSteps && got[stdMapSteps] >= want[stdMapSteps] {
			want[stdMapSteps] = got[stdMapSteps]
		}
		if step.allowMoved {
			want[stdMoved] = got[stdMoved]
		}
		if got != want {
			return fmt.Errorf("the counted build counted %v for %s, want %v (Std, moved, compared, cleared, map steps, map hashed, goroutines): its overlay is not genbytealg's, or it credits work it should not",
				got, step.name, want)
		}
		if result.Statements < step.minimumStatements {
			return fmt.Errorf("the counted build counted %d statements for %s, want at least %d", result.Statements, step.name, step.minimumStatements)
		}
	}
	return nil
}

func countedStdLive(t *testing.T, binary string) error {
	t.Helper()
	what := "the counted build's standard-library check"
	profile := filepath.Join(t.TempDir(), "profile.txt")
	measured, err := runCountedChild(t, binary, what, profile, countedModeEnv+"="+stdCheckMode)
	if err != nil {
		return err
	}
	if err := countedStdDecided(measured.StdImported, measured.StdImports, measured.StdSources); err != nil {
		return err
	}
	if err := countedNativeDecided(measured.StdSources, measured.NativeFamilies); err != nil {
		return err
	}
	counted, err := readCountedProfile(profile, what)
	if err != nil {
		return err
	}
	if err := checkStdResults(newStdCheckWork().steps(), measured.Checks); err != nil {
		return err
	}
	if measured.Stages.StdStatements < stdCheckBytes {
		return fmt.Errorf("the counted build counted %d statements of the standard library in a window whose strings.LastIndexAny read %d bytes: coverage does not count them",
			measured.Stages.StdStatements, stdCheckBytes)
	}
	if want := stdCheckBuffers(); !slices.Equal(measured.Buffers, want) {
		return fmt.Errorf("bytes.Buffer answered %v in the counted build, want the invoking build's %v", measured.Buffers, want)
	}
	held := make(map[string]bool)
	for _, block := range counted.blocks {
		if block.std {
			held[block.pkg] = true
		}
	}
	for _, pkg := range countedStdInstrumented(measured.StdSources) {
		if !held[pkg] {
			return fmt.Errorf("the counted build's coverage holds no block of %s: its -coverpkg leaves it out", pkg)
		}
	}
	return nil
}

func countedStatementGrowth(t *testing.T, before, after [3]uint64) uint64 {
	t.Helper()
	if before[1] != 0 || after[1] != 0 {
		t.Fatalf("standard-library statement reader failed with status %d before and %d after the operation", before[1], after[1])
	}
	if after[0] < before[0] {
		t.Fatalf("standard-library statements fell from %d to %d inside one operation window", before[0], after[0])
	}
	return after[0] - before[0]
}

func countedNativeEntries(families map[string][]string) []string {
	var entries []string
	for _, names := range families {
		entries = append(entries, names...)
	}
	slices.Sort(entries)
	return entries
}

func countedNativeDecided(sources map[string]countedStdSource, families map[string][]string) error {
	known := []string{
		"crypto/md5", "crypto/sha1", "crypto/internal/fips140/sha512",
		"crypto/internal/fips140/subtle", "crypto/internal/fips140/aes/gcm",
		"math/big", "hash/crc32", "vendor/golang.org/x/crypto/internal/poly1305",
		"vendor/golang.org/x/crypto/chacha20poly1305",
	}
	for _, pkg := range known {
		source, selected := sources[pkg]
		entries, decided := families[pkg]
		if selected != decided {
			return fmt.Errorf("selected native family %s has source inventory %t and entry disposition %t", pkg, selected, decided)
		}
		native := false
		for _, file := range source.Files {
			native = native || strings.HasSuffix(file, ".s")
		}
		if selected && native != (len(entries) != 0) {
			return fmt.Errorf("selected native family %s has assembly input %t and entries %v", pkg, native, entries)
		}
	}
	seen := map[string]bool{}
	for pkg, entries := range families {
		if !slices.Contains(known, pkg) {
			return fmt.Errorf("native guard includes unselected family %s", pkg)
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry, pkg+".") || seen[entry] {
				return fmt.Errorf("selected native family %s has invalid or duplicate entry %s", pkg, entry)
			}
			seen[entry] = true
		}
	}
	return nil
}

func countedNativeWindowError(before, after uint64, entry string) error {
	if before == ^uint64(0) || after == ^uint64(0) {
		return errors.New("selected native invocation guard is unknown: preparation or hook registration is missing")
	}
	if before != 0 {
		if entry == "" {
			return fmt.Errorf("selected native invocation guard reported unknown active entry %d", before)
		}
		return fmt.Errorf("unaccounted native entry %s was already active at the process-wide operation window boundary", entry)
	}
	if after == 0 {
		return nil
	}
	if entry == "" {
		return fmt.Errorf("selected native invocation guard reported unknown entry %d", after)
	}
	return fmt.Errorf("unaccounted native entry %s executed inside the process-wide operation window", entry)
}

func checkCountedNativeWindow(t *testing.T, before, after uint64) {
	t.Helper()
	id := after
	if before != 0 {
		id = before
	}
	if err := countedNativeWindowError(before, after, countedNativeName(id)); err != nil {
		t.Fatal(err)
	}
}

//go:noinline
func stdCheckEqual(a, b string) bool { return a == b }

//go:noinline
func stdCheckLess(a, b string) bool { return a < b }

type stdCheckFloat32Key struct {
	floats [3]float32
	text   string
}

type stdCheckFloat64Key struct {
	floats [3]float64
	text   string
}

type stdCheckWalkKey struct {
	array [3]any
	value any
}

type stdCheckWork struct {
	text, other, differs, lookup string
	textBytes, otherBytes, same  []byte
	buffer                       []byte
	growth, reused               []byte
	grown                        *bytes.Buffer
	table, empty                 map[string]int
	key                          [32]byte
	generic                      map[[32]byte]int
	boxed                        map[any]int
	growing                      map[string]int
	indirect                     sync.Map
	boxedLookup                  any
	seed                         maphash.Seed
	flags                        []int
	fast32                       map[uint32]int
	fast64                       map[uint64]int
	boxed32, boxed64             any
	float32s                     map[stdCheckFloat32Key]int
	float64s                     map[stdCheckFloat64Key]int
	float32Key, nan32Key         stdCheckFloat32Key
	float64Key, nan64Key         stdCheckFloat64Key
	boxedNaN32, boxedNaN64       any
	walkKey                      stdCheckWalkKey
	nilWalk, emptyWalk           map[stdCheckWalkKey]int
}

func newStdCheckWork() *stdCheckWork {
	w := &stdCheckWork{
		text:    strings.Repeat("a", stdCheckBytes-1) + ";",
		other:   strings.Repeat("a", stdCheckBytes-1) + "#",
		lookup:  strings.Repeat("k", stdCheckBytes),
		buffer:  make([]byte, 0, stdCheckBytes),
		growth:  bytes.Repeat([]byte("x"), 64),
		reused:  bytes.Repeat([]byte("x"), stdCheckBytes),
		generic: map[[32]byte]int{{}: 7},
		table:   map[string]int{},
		empty:   map[string]int{},
		boxed:   map[any]int{},
		growing: map[string]int{},
		seed:    maphash.MakeSeed(),
		flags:   make([]int, stdCheckBytes),
	}
	w.fast32, w.fast64 = map[uint32]int{}, map[uint64]int{}
	w.float32s, w.float64s = map[stdCheckFloat32Key]int{}, map[stdCheckFloat64Key]int{}
	w.emptyWalk = map[stdCheckWalkKey]int{}
	w.differs = "b" + w.text[1:]
	w.textBytes, w.otherBytes, w.same = []byte(w.text), []byte(w.other), []byte(w.text)
	w.flags[len(w.flags)-1] = 7
	w.boxedLookup = w.lookup
	w.indirect.Load(w.boxedLookup)
	for i := range stdCheckSmallMapSlots {
		w.growing[strconv.Itoa(i)] = i
	}
	for i := range 64 {
		w.table[strconv.Itoa(i)] = i
		w.boxed[strconv.Itoa(i)] = i
		w.fast32[uint32(i)] = i
		w.fast64[uint64(i)] = i
	}
	w.boxed32, w.boxed64 = uint32(7), uint64(7)
	w.boxed[w.boxed32], w.boxed[w.boxed64] = 7, 7
	w.float32Key = stdCheckFloat32Key{floats: [3]float32{0, 1, 2}, text: w.lookup}
	w.float64Key = stdCheckFloat64Key{floats: [3]float64{0, 1, 2}, text: w.lookup}
	w.float32s[w.float32Key], w.float64s[w.float64Key] = 7, 7
	w.float32Key.floats[0] = math.Float32frombits(1 << 31)
	w.float64Key.floats[0] = math.Float64frombits(1 << 63)
	w.nan32Key = stdCheckFloat32Key{floats: w.float32Key.floats, text: w.float32Key.text}
	w.nan64Key = stdCheckFloat64Key{floats: w.float64Key.floats, text: w.float64Key.text}
	w.nan32Key.floats[1], w.nan64Key.floats[1] = float32(math.NaN()), math.NaN()
	w.boxedNaN32, w.boxedNaN64 = w.nan32Key, w.nan64Key
	w.walkKey = stdCheckWalkKey{array: [3]any{uint32(1), uint64(2), w.lookup}}
	return w
}

func (w *stdCheckWork) steps() []stdCheckStep {
	var index, order, copied, runes, selected, value int
	var sum uint64
	var less, equal, held bool
	var extension string
	steps := []stdCheckStep{
		{name: "strings.IndexByte", do: func() { index = strings.IndexByte(w.text, ';') }, answer: func() string { return strconv.Itoa(index) }, wantAnswer: "1000", want: [7]uint64{stdSearch: stdCheckBytes}},
		{name: "strings.Compare", do: func() { order = strings.Compare(w.text, w.other) }, answer: func() string { return strconv.Itoa(order) }, wantAnswer: "1", want: [7]uint64{stdSearch: stdCheckBytes}},
		{name: "bytes.Compare", do: func() { order = bytes.Compare(w.textBytes, w.otherBytes) }, answer: func() string { return strconv.Itoa(order) }, wantAnswer: "1", want: [7]uint64{stdSearch: stdCheckBytes}},
		{name: "<", do: func() { less = stdCheckLess(w.text, w.other) }, answer: func() string { return strconv.FormatBool(less) }, wantAnswer: "false", want: [7]uint64{stdSearch: stdCheckBytes}},
		{name: "copy", do: func() { copied = copy(w.buffer[:stdCheckBytes], w.textBytes) }, answer: func() string { return strconv.Itoa(copied) }, wantAnswer: "1001", want: [7]uint64{stdMoved: stdCheckBytes}},
		{name: "append within capacity", do: func() { w.buffer = append(w.buffer[:0], w.textBytes...) }, answer: func() string { return strconv.FormatBool(string(w.buffer) == w.text) }, wantAnswer: "true", want: [7]uint64{stdMoved: stdCheckBytes}},
		{name: "==", do: func() { equal = stdCheckEqual(w.text, string(w.same)) }, answer: func() string { return strconv.FormatBool(equal) }, wantAnswer: "true", want: [7]uint64{stdCompared: stdCheckBytes}},
		{name: "== of texts that differ at their first byte", do: func() { equal = stdCheckEqual(w.text, w.differs) }, answer: func() string { return strconv.FormatBool(equal) }, wantAnswer: "false", want: [7]uint64{stdCompared: 8}},
		{name: "bytes.Equal", do: func() { equal = bytes.Equal(w.textBytes, w.same) }, answer: func() string { return strconv.FormatBool(equal) }, wantAnswer: "true", want: [7]uint64{stdCompared: stdCheckBytes}},
		{name: "clear", do: func() { clear(w.buffer) }, answer: func() string { return strconv.Itoa(strings.Count(string(w.buffer), "\x00")) }, wantAnswer: "1001", want: [7]uint64{stdCleared: stdCheckBytes}},
		{name: "a lookup that misses a map", do: func() { _, held = w.table[w.lookup] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes}, minMapSteps: true},
		{name: "a generic array key lookup", do: func() { value = w.generic[w.key] }, answer: func() string { return strconv.Itoa(value) }, wantAnswer: "7", want: [7]uint64{stdCompared: 32, stdMapSteps: 1, stdMapHashed: 32}, minMapSteps: true},
		{name: "an interface key lookup that misses a map", do: func() { _, held = w.boxed[w.boxedLookup] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes}, minMapSteps: true},
		{name: "a fast32 key lookup", do: func() { value = w.fast32[7] }, answer: func() string { return strconv.Itoa(value) }, wantAnswer: "7", want: [7]uint64{stdMapSteps: 1, stdMapHashed: 4}, minMapSteps: true},
		{name: "a fast64 key lookup", do: func() { value = w.fast64[7] }, answer: func() string { return strconv.Itoa(value) }, wantAnswer: "7", want: [7]uint64{stdMapSteps: 1, stdMapHashed: 8}, minMapSteps: true},
		{name: "an interface uint32 key lookup", do: func() { value = w.boxed[w.boxed32] }, answer: func() string { return strconv.Itoa(value) }, wantAnswer: "7", want: [7]uint64{stdMapSteps: 1, stdMapHashed: 4}, minMapSteps: true},
		{name: "an interface uint64 key lookup", do: func() { value = w.boxed[w.boxed64] }, answer: func() string { return strconv.Itoa(value) }, wantAnswer: "7", want: [7]uint64{stdMapSteps: 1, stdMapHashed: 8}, minMapSteps: true},
		{name: "a composite float32 key lookup with signed zero", do: func() { value, held = w.float32s[w.float32Key] }, answer: func() string { return strconv.Itoa(value) + ":" + strconv.FormatBool(held) }, wantAnswer: "7:true", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + 12}, minMapSteps: true},
		{name: "a composite float64 key lookup with signed zero", do: func() { value, held = w.float64s[w.float64Key] }, answer: func() string { return strconv.Itoa(value) + ":" + strconv.FormatBool(held) }, wantAnswer: "7:true", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + 24}, minMapSteps: true},
		{name: "a composite float32 key lookup with NaN", do: func() { _, held = w.float32s[w.nan32Key] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + 12}, minMapSteps: true},
		{name: "a composite float64 key lookup with NaN", do: func() { _, held = w.float64s[w.nan64Key] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + 24}, minMapSteps: true},
		{name: "an interface composite float32 key lookup with NaN", do: func() { _, held = w.boxed[w.boxedNaN32] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + 12}, minMapSteps: true},
		{name: "an interface composite float64 key lookup with NaN", do: func() { _, held = w.boxed[w.boxedNaN64] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + 24}, minMapSteps: true},
		{name: "a nonpanicking composite key lookup in a nil map", do: func() { _, held = w.nilWalk[w.walkKey] }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapSteps: 6}},
		{name: "a nonpanicking composite key delete in an empty map", do: func() { delete(w.emptyWalk, w.walkKey) }, answer: func() string { return strconv.Itoa(len(w.emptyWalk)) }, wantAnswer: "0", want: [7]uint64{stdMapSteps: 5}},
		{name: "a lookup that misses a sync.Map", do: func() { _, held = w.indirect.Load(w.boxedLookup) }, answer: func() string { return strconv.FormatBool(held) }, wantAnswer: "false", want: [7]uint64{stdMapHashed: stdCheckBytes}, minMapSteps: true},
		{name: "an insert that grows a small map", do: func() { w.growing[w.lookup] = 7 }, answer: func() string { return strconv.Itoa(len(w.growing)) }, wantAnswer: strconv.Itoa(stdCheckSmallMapSlots + 1), want: [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes + stdCheckSmallMapSlots}, minMapSteps: true},
		{name: "maphash.String", do: func() { sum = maphash.String(w.seed, w.lookup) }, answer: func() string {
			var written maphash.Hash
			written.SetSeed(w.seed)
			written.WriteString(w.lookup)
			return strconv.FormatBool(sum == written.Sum64())
		}, wantAnswer: "true", want: [7]uint64{stdMapHashed: stdCheckBytes}, minMapSteps: true},
		{name: "clear of an empty map", do: func() { clear(w.empty) }, answer: func() string { return strconv.Itoa(len(w.empty)) }, wantAnswer: "0"},
		{name: "bytes.Buffer growth", do: func() {
			w.grown = bytes.NewBuffer(w.growth[:64:64])
			w.grown.Grow(1)
		}, answer: func() string { return w.grown.String() + ":" + strconv.Itoa(w.grown.Cap()) }, wantAnswer: strings.Repeat("x", 64) + ":128", want: [7]uint64{stdMoved: 64}},
		{name: "clear after growth", do: func() {
			w.grown = bytes.NewBuffer(w.growth[:64:64])
			w.grown.Grow(1)
			clear(w.grown.Bytes())
		}, answer: func() string { return strconv.Itoa(bytes.Count(w.grown.Bytes(), []byte{0})) }, wantAnswer: "64", want: [7]uint64{stdMoved: 64, stdCleared: 64}},
		{name: "clear of reused capacity", do: func() {
			w.reused = append(w.reused[:0], make([]byte, len(w.reused))...)
		}, answer: func() string { return strconv.Itoa(bytes.Count(w.reused, []byte{0})) }, wantAnswer: "1001", want: [7]uint64{stdCleared: stdCheckBytes}},
		{name: "len([]rune(runtime string))", do: func() { runes = len([]rune(w.text)) }, answer: func() string { return strconv.Itoa(runes) }, wantAnswer: "1001", want: [7]uint64{stdSearch: stdCheckBytes}},
		{name: "cmp.Or", do: func() { selected = cmp.Or(w.flags...) }, answer: func() string { return strconv.Itoa(selected) }, wantAnswer: "7", minimumStatements: stdCheckBytes},
		{name: "path.Ext", do: func() { extension = path.Ext(w.text) }, answer: func() string { return extension }, wantAnswer: "", minimumStatements: stdCheckBytes},
		{name: "go statement", do: func() {
			done := make(chan struct{})
			go func() { close(done) }()
			<-done
		}, answer: func() string { return "joined" }, wantAnswer: "joined", want: [7]uint64{stdSpawned: 1}},
	}
	for _, input := range []struct {
		name, text, answer string
		read               uint64
	}{
		{"abc", "abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", 64},
		{"1024 bytes", strings.Repeat("a", 1024), "2edc986847e209b4016e141a6dc8716d3207350f416969382d431539bf292e4a", 1088},
		{"4096 bytes", strings.Repeat("a", 4096), "c93eee2d0db02f10acc7460d9576e122dcf8cd53c4bf8dfcae1b3e74ebcfff5a", 4160},
	} {
		data := []byte(input.text)
		var sum [sha256.Size]byte
		steps = append(steps, stdCheckStep{name: "sha256.Sum256 of " + input.name,
			do: func() { sum = sha256.Sum256(data) }, answer: func() string { return hex.EncodeToString(sum[:]) },
			wantAnswer: input.answer, want: [7]uint64{stdSearch: input.read}, allowMoved: true})
	}
	return steps
}

func stdCheck(t *testing.T) countedMeasurement {
	t.Helper()
	measuredSteps, otherSteps := newStdCheckWork().steps(), newStdCheckWork().steps()
	repeat, done := make(chan func()), make(chan struct{})
	go func() {
		for do := range repeat {
			for range 100 {
				do()
			}
			done <- struct{}{}
		}
	}()
	defer close(repeat)
	if err := countedStatementsPrepare(countedStdInstrumented(countedStdSources)); err != nil {
		t.Fatalf("prepare live-check statement window: %v", err)
	}
	if err := countedNativePrepare(countedNativeEntries(countedNativeFamilies)); err != nil {
		t.Fatalf("prepare live-check native guard: %v", err)
	}
	checks := map[string]stdCheckResult{}
	for i, step := range measuredSteps {
		countedBuiltinStart()
		repeat <- otherSteps[i].do
		<-done
		before := countedStatementsRead(true)
		step.do()
		after := countedStatementsRead(false)
		work := countedBuiltinStop()
		checkCountedNativeWindow(t, before[2], after[2])
		checks[step.name] = stdCheckResult{Work: work, Statements: countedStatementGrowth(t, before, after)}
		if got, want := step.answer(), step.wantAnswer; got != want {
			t.Fatalf("%s answered %s in the counted build, want %s", step.name, got, want)
		}
	}
	var emptyLoopStatements [2]uint64
	for i, text := range []string{"", strings.Repeat("a", stdCheckBytes)} {
		before := countedStatementsRead(true)
		last := countedEmptyLoop(text)
		after := countedStatementsRead(false)
		checkCountedNativeWindow(t, before[2], after[2])
		emptyLoopStatements[i] = countedStatementGrowth(t, before, after)
		if last != len(text)-1 {
			t.Fatalf("the empty loop over %d ASCII bytes returned %d, want %d", len(text), last, len(text)-1)
		}
	}
	if emptyLoopStatements[1] != emptyLoopStatements[0]+stdCheckBytes {
		t.Fatalf("an empty loop counted %d then %d standard-library executions, want exactly %d added iterations",
			emptyLoopStatements[0], emptyLoopStatements[1], stdCheckBytes)
	}
	if err := countedStatementsPrepare([]string{"pmdoc/no-such-standard-package"}); err == nil {
		t.Fatal("the statement window accepted a package with no metadata")
	}
	stdCheckNativeGuard(t, repeat, done)
	empty := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		for range 10 {
			countedStatementsRead(false)
		}
		return countedResult{text: "empty"}
	}, true)
	if empty.Bytes != 0 || empty.Stages != (countedStages{}) {
		t.Fatalf("an empty statement window allocated %d bytes and counted %+v: its reader counts its own collection", empty.Bytes, empty.Stages)
	}
	buffer := bytes.NewBuffer(make([]byte, 64, 64))
	growth := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		buffer.Grow(1)
		return countedResult{text: "growth"}
	}, true)
	if growth.Bytes != 128 || growth.Stages.Moved != 64 || growth.Stages.Cleared != 0 {
		t.Fatalf("bytes.Buffer growth allocated %d bytes, moved %d and cleared %d; want 128 allocated, 64 copied and no explicit clear",
			growth.Bytes, growth.Stages.Moved, growth.Stages.Cleared)
	}
	shared := newStdCheckWork()
	missed := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		_, found := shared.indirect.Load(shared.boxedLookup)
		return countedResult{text: strconv.FormatBool(found)}
	}, true)
	if missed.Outcome != "false" || missed.Bytes != 0 || missed.Stages.MapHashed != stdCheckBytes {
		t.Fatalf("a sync.Map lookup of a %d-byte key answered found %s, allocated %d bytes and counted %d hashed bytes; want a miss, no allocation and each key byte once",
			stdCheckBytes, missed.Outcome, missed.Bytes, missed.Stages.MapHashed)
	}
	text := strings.Repeat("a", stdCheckBytes)
	window := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		found := strings.LastIndexAny(text, "#")
		return countedResult{text: strconv.Itoa(found)}
	}, true)
	if window.Outcome != "-1" {
		t.Fatalf("strings.LastIndexAny answered %s for %d bytes that hold no '#'", window.Outcome, len(text))
	}
	otherWork := func() {
		strings.LastIndexAny(text, "#")
		shared.indirect.Load(shared.boxedLookup)
	}
	other := measureCountedOperation(t, countedMeasurement{}, func() countedResult {
		repeat <- otherWork
		<-done
		return countedResult{text: "other goroutine"}
	}, true)
	if other.Stages.StdStatements < stdCheckBytes {
		t.Fatalf("process-wide statement growth counted %d statements while another goroutine scanned %d bytes", other.Stages.StdStatements, stdCheckBytes)
	}
	if other.Stages.Std != 0 || other.Stages.Moved != 0 || other.Stages.Compared != 0 || other.Stages.Cleared != 0 || other.Stages.MapSteps != 0 || other.Stages.MapHashed != 0 || other.Stages.Spawned != 0 {
		t.Fatalf("runtime counters credited another goroutine's statement-window work: %+v", other.Stages)
	}
	return countedMeasurement{Checks: checks, Buffers: stdCheckBuffers(), Stages: window.Stages,
		StdImported: countedStdImported, StdImports: countedStdImports, StdSources: countedStdSources, NativeFamilies: countedNativeFamilies}
}

func stdCheckNativeGuard(t *testing.T, repeat chan<- func(), done <-chan struct{}) {
	t.Helper()
	if err := countedStatementsPrepare(countedStdInstrumented(countedStdSources)); err != nil {
		t.Fatal(err)
	}
	expected := countedNativeEntries(countedNativeFamilies)
	if !slices.Contains(expected, "math/big.addVV") {
		t.Fatal("selected native live proof has no math/big.addVV entry")
	}
	if err := countedNativePrepare(append(slices.Clone(expected), "pmdoc/no-such-native-entry")); err == nil {
		t.Fatal("the native guard accepted unknown selected metadata")
	}
	if err := countedNativePrepare(expected); err != nil {
		t.Fatal(err)
	}
	var x, y, sum big.Int
	x.SetBits([]big.Word{1, 1})
	y.SetBits([]big.Word{2, 1})
	sum.SetBits(make([]big.Word, 3))
	add := func() { sum.Add(&x, &y) }
	for _, otherGoroutine := range []bool{false, true} {
		before := countedStatementsRead(true)
		if otherGoroutine {
			repeat <- add
			<-done
		} else {
			add()
		}
		after := countedStatementsRead(false)
		entry := countedNativeName(after[2])
		if before[2] != 0 || entry != "math/big.addVV" {
			t.Fatalf("native live proof (other goroutine %t) read %d then %d (%s), want math/big.addVV", otherGoroutine, before[2], after[2], entry)
		}
		if err := countedNativeWindowError(before[2], after[2], entry); err == nil {
			t.Fatal("an invoked native entry did not refuse the measurement")
		}
		if bits := sum.Bits(); len(bits) != 2 || bits[0] != 3 || bits[1] != 2 {
			t.Fatalf("native forwarding changed integer addition: %v, want [3 2]", bits)
		}
	}
}

type countedBufferResult struct {
	Text, Panic string
	Capacity    int
}

func stdCheckBuffers() []countedBufferResult {
	var results []countedBufferResult
	for _, size := range []int{0, 1, 63, 64, 65, 133, 261, 2048} {
		var buffer bytes.Buffer
		for range size {
			buffer.WriteByte('x')
		}
		results = append(results, countedBufferResult{Text: buffer.String(), Capacity: buffer.Cap()})
	}
	for _, growth := range []int{-1, int(^uint(0) >> 1)} {
		result := countedBufferResult{}
		func() {
			defer func() { result.Panic = fmt.Sprint(recover()) }()
			buffer := bytes.NewBuffer(make([]byte, 64))
			buffer.Grow(growth)
		}()
		results = append(results, result)
	}
	return results
}

func TestCountedOverlayWindows(t *testing.T) {
	modules := map[string]string{"example/pmdoc": "example"}
	prepared, err := parseCountedProfile(strings.NewReader("mode: count\nstrings/strings.go:1.1,2.1 1 200\nexample/pmdoc/doc.go:1.1,2.1 2 1\n"), modules)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := parseCountedProfile(strings.NewReader("mode: count\nstrings/strings.go:1.1,2.1 1 100\nexample/pmdoc/doc.go:1.1,2.1 2 2\n"), modules)
	if err != nil {
		t.Fatal(err)
	}
	op, err := countedWorkBetween(prepared, whole)
	if err != nil || op.total != 2 || op.busiest != 200 || op.busiestBlock != "strings/strings.go:1.1,2.1" {
		t.Fatalf("raw standard counters were subtracted or lost: %+v, %v", op, err)
	}
	if err := countedBuildReady(t); err != nil {
		t.Fatal(err)
	}
}

func TestCountedProfilesIncludeEmptyLoopExecutions(t *testing.T) {
	t.Parallel()
	modules := map[string]string{"example/pmdoc": "example"}
	prepared, err := parseCountedProfile(strings.NewReader("mode: count\nexample/pmdoc/doc.go:1.1,2.1 0 2\n"), modules)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := parseCountedProfile(strings.NewReader("mode: count\nexample/pmdoc/doc.go:1.1,2.1 0 1002\n"), modules)
	if err != nil {
		t.Fatal(err)
	}
	got, err := countedWorkBetween(prepared, whole)
	if err != nil || prepared.total != 2 || whole.total != 1002 || got.total != 1000 {
		t.Fatalf("empty blocks lost executions: prepared %d, whole %d, difference %+v, error %v", prepared.total, whole.total, got, err)
	}
}

func TestCountedStdResultsRefuseMissingAndWrongCounts(t *testing.T) {
	t.Parallel()
	spawned := [7]uint64{stdSpawned: 1}
	hashed := [7]uint64{stdMapSteps: 1, stdMapHashed: stdCheckBytes}
	doubled := hashed
	doubled[stdMapHashed] = 2 * stdCheckBytes
	steps := []stdCheckStep{{name: "zero"}, {name: "spawn", want: spawned}, {name: "hash", want: hashed, minMapSteps: true}}
	for _, tc := range []struct {
		name   string
		checks map[string]stdCheckResult
	}{
		{"missing zero case", map[string]stdCheckResult{"spawn": {Work: spawned}, "hash": {Work: hashed}}},
		{"wrong name with zero count", map[string]stdCheckResult{"unknown": {}, "spawn": {Work: spawned}, "hash": {Work: hashed}}},
		{"dead spawn counter", map[string]stdCheckResult{"zero": {}, "spawn": {}, "hash": {Work: hashed}}},
		{"missing hashed bytes", map[string]stdCheckResult{"zero": {}, "spawn": {Work: spawned}, "hash": {Work: [7]uint64{stdMapSteps: 1}}}},
		{"doubled hashed bytes", map[string]stdCheckResult{"zero": {}, "spawn": {Work: spawned}, "hash": {Work: doubled}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkStdResults(steps, tc.checks); err == nil {
				t.Fatal("accepted an incomplete or wrong live count")
			}
		})
	}
	if err := checkStdResults(steps, map[string]stdCheckResult{"zero": {}, "spawn": {Work: spawned}, "hash": {Work: hashed}}); err != nil {
		t.Fatal(err)
	}
}

func TestCountedNativeGuardRefusesUnknownAndExecutedEntries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status uint64
		entry  string
	}{
		{"missing selected hook", ^uint64(0), ""},
		{"unidentified invocation", 1, ""},
		{"selected invocation", 1, "math/big.addVV"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := countedNativeWindowError(0, tc.status, tc.entry)
			if err == nil || tc.entry != "" && !strings.Contains(err.Error(), tc.entry) {
				t.Fatalf("native guard accepted an unknown or executed entry: %v", err)
			}
		})
	}
	if err := countedNativeWindowError(0, 0, ""); err != nil {
		t.Fatalf("quiet native window refused: %v", err)
	}
	if err := countedNativeWindowError(^uint64(0), 0, ""); err == nil {
		t.Fatal("unprepared native window was treated as nonexecution")
	}
	if err := countedNativeWindowError(1, 0, "math/big.addVV"); err == nil || !strings.Contains(err.Error(), "math/big.addVV") {
		t.Fatalf("a native invocation spanning the start boundary was accepted: %v", err)
	}
}

func TestCountedNativeDispositionRequiresSelectedInventory(t *testing.T) {
	t.Parallel()
	sources := map[string]countedStdSource{
		"crypto/md5": {Files: []string{"md5.go", "md5block_decl.go", "md5block_amd64.s"}, Bodies: true},
	}
	if err := countedNativeDecided(sources, nil); err == nil {
		t.Fatal("a selected family without a disposition was treated as nonexecution")
	}
	families := map[string][]string{"crypto/md5": {}}
	if err := countedNativeDecided(sources, families); err == nil {
		t.Fatal("selected assembly without an entry was treated as nonexecution")
	}
	families["crypto/md5"] = []string{"crypto/md5.block"}
	if err := countedNativeDecided(sources, families); err != nil {
		t.Fatal(err)
	}
	sources["crypto/md5"] = countedStdSource{Files: []string{"md5block_generic.go"}, Bodies: true}
	families["crypto/md5"] = nil
	if err := countedNativeDecided(sources, families); err != nil {
		t.Fatalf("a generic selected build required another architecture's entry: %v", err)
	}
}

func TestCountedStdClosureCrossesExcludedPackages(t *testing.T) {
	t.Parallel()
	imports := map[string][]string{"encoding": {"future/executable"}}
	sources := map[string]countedStdSource{
		"encoding":          {Files: []string{"encoding.go"}, Inert: true},
		"future/executable": {Files: []string{"future.go"}, Bodies: true},
	}
	if err := countedStdDecided([]string{"encoding"}, imports, sources); err == nil || !strings.Contains(err.Error(), "future/executable") {
		t.Fatalf("an excluded package hid an undecided executable dependency: %v", err)
	}
	delete(imports, "encoding")
	delete(sources, "future/executable")
	if err := countedStdDecided([]string{"encoding"}, imports, sources); err != nil {
		t.Fatalf("an absent architecture-only package invalidated the selected source inventory: %v", err)
	}
	sources["encoding"] = countedStdSource{Files: []string{"encoding.go"}, Bodies: true}
	if err := countedStdDecided([]string{"encoding"}, imports, sources); err == nil {
		t.Fatal("an executable package kept its declarations-only exemption")
	}
	delete(sources, "encoding")
	if err := countedStdDecided([]string{"encoding"}, imports, sources); err == nil {
		t.Fatal("a missing source inventory justified an exclusion")
	}
}

func TestCountedStdRequiresMetadataForSelectedGoBodies(t *testing.T) {
	t.Parallel()
	sources := map[string]countedStdSource{
		"bytes": {Files: []string{"bytes.go"}, Bodies: true},
		"cmp":   {Files: []string{"cmp.go"}, Inert: true},
	}
	if got := countedStdInstrumented(sources); !slices.Equal(got, []string{"bytes"}) {
		t.Fatalf("metadata requirements = %v, want the selected package with a Go body", got)
	}
	sources["cmp"] = countedStdSource{Files: []string{"cmp.go"}, Bodies: true}
	if got := countedStdInstrumented(sources); !slices.Equal(got, []string{"bytes", "cmp"}) {
		t.Fatalf("new Go bodies lost their metadata requirement: %v", got)
	}
}
