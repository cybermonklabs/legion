package program

import (
	"bytes"
	"encoding/gob"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAStopPinsTheWholeStatement(t *testing.T) {
	t.Parallel()
	_, pinned := readStatement("select title from rows where key = $1 limit 1")
	if len(pinned.Hash) != 16 {
		t.Fatalf("a SELECT hashes to %q, want 16 hexadecimal digits", pinned.Hash)
	}
	for _, each := range []struct {
		sql  string
		same bool
	}{
		{sql: "SELECT title\n  FROM rows -- the row\n WHERE key = $1 LIMIT 1", same: true},
		{sql: "select title from rows where key = $1 limit 0"},
		{sql: "select title from rows where key = $2 limit 1"},
		{sql: "select name from rows where key = $1 limit 1"},
	} {
		if _, pin := readStatement(each.sql); (pin.Hash == pinned.Hash) != each.same {
			t.Errorf("%q hashes to %q beside %q; want the same hash %t", each.sql, pin.Hash, pinned.Hash, each.same)
		}
	}
	for _, each := range []struct {
		sql              string
		one, pin, oneRow bool
		insert           string
	}{
		{sql: "select now()", one: true},
		{sql: "select coalesce(count(*), 0) from rows where key = $1", one: true},
		{sql: "select generate_series(1, count(*)) from rows", pin: true, oneRow: true},
		{sql: "with a as (select 1) select (select 1 from a)", pin: true, oneRow: true},
		{sql: "insert into rows (key) values ($1) returning key", pin: true, oneRow: true, insert: "rows"},
		{sql: "insert into public.rows (key) values ($1) returning key", pin: true, oneRow: true, insert: "public.rows"},
		{sql: "insert into rows (key) values ($1), ($2) returning key", pin: true},
		{sql: "insert into rows (key) values ($1) on conflict do nothing returning key", pin: true},
		{sql: "insert into rows (key) values ($1) on conflict (key) do update set key = excluded.key returning key", pin: true},
		{sql: "insert into rows (key) select $1 returning key", pin: true},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1 returning n", pin: true, oneRow: true, insert: "rows"},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1 having max(n) > 0 returning n", pin: true},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1 on conflict do nothing returning n", pin: true},
		{sql: "insert into rows (key, n) select key, max(n) from rows group by key returning n", pin: true},
		{sql: "insert into rows (key, n) select $1, n from rows where key = $1 returning n", pin: true},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1", pin: true},
		{sql: "insert into rows (key) values ($1)", pin: true},
		{sql: "update rows set key = $1 returning key", pin: true},
		{sql: "delete from rows returning key", pin: true},
		{sql: "select 1; select 2"},
		{sql: "select from where"},
	} {
		one, pin := readStatement(each.sql)
		if one != each.one || (pin.Hash != "") != each.pin || pin.OneRow != each.oneRow || pin.Insert != each.insert {
			t.Errorf("%q reads as one row %t with hash %q, a one-row pin %t, into %q; want one row %t, a hash %t, a one-row pin %t, into %q",
				each.sql, one, pin.Hash, pin.OneRow, pin.Insert, each.one, each.pin, each.oneRow, each.insert)
		}
	}
}

func TestRetainedVariadicFunctionsKeepBackingSliceProvenance(t *testing.T) {
	for _, row := range []struct {
		name, caller string
		open         bool
		unknown      bool
	}{
		{name: "literal", caller: `func use() { New(func() {}) }`},
		{name: "local literal", caller: `func use() { options := []Option{func() {}}; New(options...) }`},
		{name: "append", caller: `func use(extra ...Option) { New(append([]Option{func() {}}, extra...)...) }`},
		{name: "mutated backing slice", caller: `func use() { options := []Option{func() {}}; New(options...); options[0] = func() {} }`, open: true},
		{name: "aliased backing slice", caller: `func use() { options := []Option{func() {}}; New(options...); alias := options; alias[0] = func() {} }`, open: true},
		{name: "escaped backing slice", caller: `func use(send func([]Option)) { options := []Option{func() {}}; New(options...); send(options) }`, open: true},
		{name: "addressed backing slice", caller: `func use() { options := []Option{func() {}}; New(options...); _ = &options[0] }`, open: true},
		{name: "unknown supplier", caller: `func use(supply func() []Option) { New(supply()...) }`, unknown: true},
		{name: "nested append destination", caller: `func use() { options := []Option{func() {}}; New(options...); groups := append([][]Option{}, options[:0]); _ = append(groups[0], func() {}) }`, open: true},
		{name: "nested copy destination", caller: `func use() { options := []Option{func() {}}; New(options...); groups := append([][]Option{}, options); copy(groups[0], []Option{func() {}}) }`, open: true},
		{name: "append aggregate element", caller: `func use(send func(any)) { options := []Option{func() {}}; New(options...); send(append([][]Option{}, options[:0])) }`, open: true},
		{name: "exported aggregate field", caller: `func use(send func(any)) { options := []Option{func() {}}; New(options...); send(struct{ Options []Option }{Options: options}) }`, open: true},
		{name: "generic aggregate field", caller: `type Box[T any] struct{ options T }; func use(send func(any)) { options := []Option{func() {}}; New(options...); send(Box[[]Option]{options: options}) }`, open: true},
		{name: "canonical alias mutation", caller: `type Alias = Option; func use() { options := []Option{func() {}}; New(options...); mutate([]Alias{func() {}}) }; func mutate(options []Alias) { options[0] = func() {} }`, open: true},
		{name: "tuple argument", caller: `func pair() (int, Option) { return 1, func() {} }; func use() { NewTupleReader(pair()) }`},
		{name: "private aggregate generic transfer", caller: `func overwrite[T any](dst, src struct{ options []T }) { copy(dst.options, src.options) }; func use() { reader := New(func() {}); overwrite[Option](*reader, Ordinary{options: []Option{func() {}}}) }`, open: true},
		{name: "private aggregate pointer transfer", caller: `func overwrite[T any](dst, src *struct{ options []T }) { copy(dst.options, src.options) }; func use() { reader := New(func() {}); other := Ordinary{options: []Option{func() {}}}; overwrite[Option]((*struct{ options []Option })(reader), (*struct{ options []Option })(&other)) }`, open: true},
		{name: "recursive slice without callback", caller: `type Nodes []Nodes; func empty() Nodes { return Nodes{} }; func use() { _ = empty(); New(func() {}) }`},
	} {
		t.Run(row.name, func(t *testing.T) {
			const path = "github.com/sjawhar/envoy/internal/retained"
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/retained.go": `package retained
type Option func()
type Reader struct { options []Option }
func New(options ...Option) *Reader { return &Reader{options: options} }
func (r *Reader) Run() { for _, option := range r.options { option() } }
type Ordinary struct { options []Option }
func ordinary() { _ = &Ordinary{options: []Option{func() {}}} }
type TupleReader struct { options []Option }
func NewTupleReader(_ int, options ...Option) *TupleReader { return &TupleReader{options: options} }
type UnnamedReader struct { options []func(int) }
func NewUnnamedReader(options ...func(int)) *UnnamedReader { return &UnnamedReader{options: options} }
func mutateEquivalent(options []func(n int)) { options[0] = func(int) {} }
func useEquivalent() { options := []func(int){func(int) {}}; NewUnnamedReader(options...); mutateEquivalent(options) }
` + row.caller})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			inspect := &analysis.Analyzer{
				Name:     "retainedstores",
				Doc:      "checks retained variadic function stores",
				Requires: []*analysis.Analyzer{Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					result := pass.ResultOf[Analyzer].(*Result)
					prog := result.Program()
					_, params, open, written := prog.StoredIn(path + ".Reader.options")
					if !written || open != row.open || len(params) != 1 || params[0].Param != 0 {
						t.Errorf("retained options: written %t, open %t, params %+v; want written, open %t, constructor parameter 0", written, open, params, row.open)
					}
					_, _, ordinaryOpen, _ := prog.StoredIn(path + ".Ordinary.options")
					if ordinaryOpen {
						t.Error("retained provenance changed an ordinary literal store")
					}
					_, _, unnamedOpen, unnamedWritten := prog.StoredIn(path + ".UnnamedReader.options")
					if !unnamedWritten || !unnamedOpen {
						t.Error("unsupported unnamed function elements must leave a retained store open")
					}
					var marked, unread bool
					for _, pkg := range result.Summary.Packages {
						if pkg.Path != path {
							continue
						}
						for _, store := range pkg.Stores {
							if pkg.Strings[store.Var] == path+".Reader.options" {
								marked = store.Retained
							}
						}
						for _, fn := range pkg.Functions {
							if row.name == "tuple argument" && fn.Name == "use" {
								var tuple bool
								for _, call := range fn.Calls {
									if !call.TupleArgs {
										continue
									}
									tuple = true
									var slot bool
									for _, arg := range call.Funcs {
										slot = slot || arg.Index == 1 && len(arg.From) == 1 && arg.From[0].Kind == ReadUnread
									}
									if call.Arity != 1 || !slot {
										t.Errorf("tuple constructor: syntax arity %d, func args %+v; want syntax arity 1 and unread actual option slot 1", call.Arity, call.Funcs)
									}
								}
								if !tuple {
									t.Error("tuple constructor was not marked as having tuple arguments")
								}
							}
							if fn.Name != "use" {
								continue
							}
							for _, call := range fn.Calls {
								for _, arg := range call.Funcs {
									for _, from := range arg.From {
										unread = unread || from.Kind == ReadUnread
									}
								}
							}
						}
					}
					if !marked || !row.open && unread != row.unknown && row.name != "tuple argument" {
						t.Errorf("retained marker %t, unread supplier %t; want true, %t", marked, unread, row.unknown)
					}
					return nil, nil
				},
			}
			analysistest.Run(t, dir, inspect, path)
		})
	}
}

func TestASummaryOfOnePackageKeepsOneByteOrder(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/conversions"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/conversions.go": `package conversions
type runner interface { run() }
type base struct{}
func (base) run() {}
func (base) stop() {}
type (r1 struct{ base }; r2 struct{ base }; r3 struct{ base }; r4 struct{ base }; r5 struct{ base }; r6 struct{ base }; r7 struct{ base }; r8 struct{ base })
type (s1 struct{ base }; s2 struct{ base }; s3 struct{ base }; s4 struct{ base }; s5 struct{ base }; s6 struct{ base }; s7 struct{ base }; s8 struct{ base })
func runners() []runner { return []runner{r1{}, r2{}, r3{}, r4{}, r5{}, r6{}, r7{}, r8{}} }
func stoppers() []interface{ stop() } { return []interface{ stop() }{s1{}, s2{}, s3{}, s4{}, s5{}, s6{}, s7{}, s8{}} }
`})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	encode := &analysis.Analyzer{
		Name:     "encodedsummary",
		Doc:      "encodes one package's summary repeatedly",
		Requires: Analyzer.Requires,
		Run: func(pass *analysis.Pass) (any, error) {
			var first []byte
			for run := range 16 {
				var encoded bytes.Buffer
				if err := gob.NewEncoder(&encoded).Encode(summarise(pass, nil)); err != nil {
					return nil, err
				}
				if run == 0 {
					first = encoded.Bytes()
				} else if !bytes.Equal(encoded.Bytes(), first) {
					t.Errorf("run %d of one package's summary encodes to other bytes than the first", run)
					break
				}
			}
			return nil, nil
		},
	}
	analysistest.Run(t, dir, encode, path)
}
