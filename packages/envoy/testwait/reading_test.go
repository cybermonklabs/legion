package testwait

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// freshness is a reading shaped as the delivery hub's freshness (deliveryFreshnessHeard in
// internal/dispatch/api), with its pointer fields exported, one of them nil.
type freshness struct {
	LastEventAt, LastReconcileAt *time.Time
	LastError                    *string
	unfetchable                  int
}

// unexported is a reading that holds in unexported fields the pointers freshness holds in exported
// ones, and a value with a String method, beside one in an exported field.
type unexported struct {
	heardAt, missing *time.Time
	lastError        *string
	quiet            recorder
	Shown            recorder
}

// recorder prints by a String method that counts its calls, so a row can tell whether a printer
// called it.
type recorder struct {
	calls *int
}

func (r recorder) String() string {
	*r.calls++
	return "recorded"
}

// liveConnection stands for an object behind a pointer that code under test may still write.
type liveConnection struct {
	sequence int
}

// pair holds an int and, in an exported field, a pointer that can point at it, which then has
// pair's own address.
type pair struct {
	n int
	P *int
}

// A reading prints as %+v prints it at its top level: a pointer to a struct as & and its fields,
// a map as its entries in %+v's order, a string, an int and an error as %+v prints them, a pointer
// to a basic value as its address, and a nil pointer by a String, Format or Error method it can
// call. Below the top, an exported field's pointer to a time prints the time, one to a string the
// string, a nil one <nil>, and one to a struct its address, as %+v prints it, so a give-up reads
// nothing behind it. An unexported field prints as %+v prints it: a pointer there prints its
// address, and a value with a String method prints by no method. A slice or map met again inside
// its own printing prints <cycle>, a value only at the same address does not, and the text stops at
// 4 KiB with a mark that says so. Where a row's reading prints otherwise under %+v, its control
// says so, so the row proves Describe, not the reading, made the difference; the cycle rows, the
// pointer alias row and the 4 KiB rows have no control.
func TestAReadingPrintsWhatItsPointersHoldNotTheirAddresses(t *testing.T) {
	at := time.Date(2026, 11, 25, 10, 18, 6, 0, time.UTC)
	failed := "the listener's read failed"
	count := 3
	address := regexp.MustCompile(`0x[0-9a-f]+`)

	t.Run("a pointer to a struct at the top prints & and its fields", func(t *testing.T) {
		reading := &freshness{LastReconcileAt: &at, LastError: &failed, unfetchable: 2}
		if control := fmt.Sprintf("%+v", reading); !strings.HasPrefix(control, "&{") || !address.MatchString(control) {
			t.Fatalf("the control %%+v printed %s, not & and fields that hold addresses: this row tests nothing", control)
		}
		want := "&{LastEventAt:<nil> LastReconcileAt:2026-11-25 10:18:06 +0000 UTC LastError:the listener's read failed unfetchable:2}"
		if got := Describe(reading); got != want {
			t.Errorf("Describe printed\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("a map at the top prints its entries", func(t *testing.T) {
		byNumber := map[int]string{10: "ten", 9: "nine"}
		if got, want := Describe(byNumber), fmt.Sprintf("%+v", byNumber); got != want {
			t.Errorf("Describe printed %s, want what %%+v prints, its entries in its order: %s", got, want)
		}
		byName := map[string]*int{"b": nil, "a": &count}
		if control := fmt.Sprintf("%+v", byName); !address.MatchString(control) {
			t.Fatalf("the control %%+v printed %s, with no address: this row tests nothing", control)
		}
		if got, want := Describe(byName), "map[a:3 b:<nil>]"; got != want {
			t.Errorf("Describe printed %s, want %s", got, want)
		}
	})

	t.Run("a string, an int and an error print as %+v prints them", func(t *testing.T) {
		for _, reading := range []any{"a later\nreading", 3, errors.New("no reconcile yet")} {
			if got, want := Describe(reading), fmt.Sprintf("%+v", reading); got != want {
				t.Errorf("Describe printed %q, want what %%+v prints, %q", got, want)
			}
		}
		if got := Describe(nil); got != "<nil>" {
			t.Errorf("Describe(nil) printed %s, want <nil>", got)
		}
	})

	t.Run("an exported field's pointer prints the time or the string it points to, and a nil one <nil>", func(t *testing.T) {
		reading := freshness{LastReconcileAt: &at, LastError: &failed}
		if control := fmt.Sprintf("%+v", reading); !address.MatchString(control) {
			t.Fatalf("the control %%+v printed %s, with no address: this row tests nothing", control)
		}
		want := "{LastEventAt:<nil> LastReconcileAt:2026-11-25 10:18:06 +0000 UTC LastError:the listener's read failed unfetchable:0}"
		if got := Describe(reading); got != want {
			t.Errorf("Describe printed\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("an unexported field prints as %+v prints it: a pointer as its address, a value by no method", func(t *testing.T) {
		quiet, shown := 0, 0
		reading := unexported{heardAt: &at, lastError: &failed, quiet: recorder{&quiet}, Shown: recorder{&shown}}
		want := fmt.Sprintf("%+v", reading)
		if quiet != 0 || shown != 1 {
			t.Fatalf("the control %%+v called the unexported field's String method %d time(s) and the exported field's %d, not never and once: this row tests nothing", quiet, shown)
		}
		printed := regexp.MustCompile(`^\{heardAt:0x[0-9a-f]+ missing:<nil> lastError:0x[0-9a-f]+ quiet:\{calls:0x[0-9a-f]+\} Shown:recorded\}$`)
		if got := Describe(reading); got != want || !printed.MatchString(got) {
			t.Errorf("Describe printed\n%s\nwant what %%+v prints, each unexported pointer as its address and the unexported field's value by no method:\n%s", got, want)
		}
		if quiet != 0 || shown != 2 {
			t.Errorf("Describe called the unexported field's String method %d time(s) and the exported field's %d, want never and once", quiet, shown-1)
		}
	})

	t.Run("a pointer to a struct below the top prints its address", func(t *testing.T) {
		connection := &liveConnection{sequence: 7}
		for _, reading := range []any{struct{ Connection *liveConnection }{connection}, []*liveConnection{connection, nil}} {
			got, want := Describe(reading), fmt.Sprintf("%+v", reading)
			if got != want || !strings.Contains(got, fmt.Sprintf("%p", connection)) {
				t.Errorf("Describe printed %s, want what %%+v prints, the pointer's address: %s", got, want)
			}
		}
	})

	t.Run("a value met again inside its own printing prints <cycle>, keyed by its type and address", func(t *testing.T) {
		loop := map[string]any{"n": 1}
		loop["self"] = loop
		items := []any{nil, 1}
		items[0] = items
		halves := make([]any, 2)
		halves[0] = halves[:1]
		inner := map[string]int{"x": 1}
		first := &pair{n: 7}
		first.P = &first.n
		for _, row := range []struct {
			why     string
			reading any
			want    string
		}{
			{"a map that holds itself", loop, "map[n:1 self:<cycle>]"},
			{"a slice that holds itself", items, "[<cycle> 1]"},
			{"a slice that holds a shorter slice at its own address, which holds itself", halves, "[[<cycle>] <nil>]"},
			{"a map held twice beside itself, not inside", map[string]any{"a": inner, "b": inner}, "map[a:map[x:1] b:map[x:1]]"},
			{"a pointer alias, not a cycle: a struct's exported pointer to its first field, at the struct's address", first, "&{n:7 P:7}"},
		} {
			if got := Describe(row.reading); got != row.want {
				t.Errorf("%s: Describe printed %s, want %s", row.why, got, row.want)
			}
		}
	})

	t.Run("a pointer to a basic value at the top prints as %+v prints it, its address", func(t *testing.T) {
		readings := []any{new(bool), new(int), new(int8), new(int16), new(int32), new(int64), new(uint), new(uint8), new(uint16), new(uint32),
			new(uint64), new(uintptr), new(float32), new(float64), new(complex64), new(complex128), new(string)}
		pointsTo := map[reflect.Kind]bool{}
		for _, reading := range readings {
			pointsTo[reflect.TypeOf(reading).Elem().Kind()] = true
			want := fmt.Sprintf("%+v", reading)
			if !address.MatchString(want) {
				t.Fatalf("the control %%+v printed %s for a %T, not its address: this row tests nothing", want, reading)
			}
			if got := Describe(reading); got != want {
				t.Errorf("a %T printed %s, want what %%+v prints, its address: %s", reading, got, want)
			}
		}
		for kind := reflect.Invalid; kind <= reflect.UnsafePointer; kind++ {
			if basic(kind) && !pointsTo[kind] {
				t.Errorf("no reading points to a %s, which basic names", kind)
			}
		}
	})

	t.Run("a nil pointer at the top prints by a String, Format or Error method it can call, as %+v prints it", func(t *testing.T) {
		for _, reading := range []any{(*nilSafeStringer)(nil), (*nilSafeFormatter)(nil), (*nilSafeError)(nil)} {
			want := fmt.Sprintf("%+v", reading)
			if !strings.HasPrefix(want, "nil, by ") {
				t.Fatalf("the control %%+v printed %s for a nil %T, not by its method: this row tests nothing", want, reading)
			}
			if got := Describe(reading); got != want {
				t.Errorf("a nil %T printed %s, want what %%+v prints, by its method: %s", reading, got, want)
			}
		}
	})

	t.Run("the text stops at 4 KiB with a mark that says so", func(t *testing.T) {
		for _, row := range []struct {
			why     string
			reading any
			opens   string
		}{
			{"a long string", strings.Repeat("x", 5000), strings.Repeat("x", 100)},
			{"a string of two-byte runes", strings.Repeat("é", 3000), strings.Repeat("é", 100)},
			{"a long slice", make([]int, 3000), "[0 0 0 0"},
		} {
			got := Describe(row.reading)
			if len(got) > descriptionLimit || !strings.HasPrefix(got, row.opens) || !strings.HasSuffix(got, descriptionCut) || !utf8.ValidString(got) {
				t.Errorf("%s: Describe printed %d bytes, want at most %d that open with what the reading holds and end with %q, in whole runes; it ends %q",
					row.why, len(got), descriptionLimit, descriptionCut, got[max(len(got)-60, 0):])
			}
		}
	})
}

// nilSafeStringer, nilSafeFormatter and nilSafeError each print by a method whose pointer receiver
// may be nil, and say whether it is.
type (
	nilSafeStringer  struct{}
	nilSafeFormatter struct{}
	nilSafeError     struct{}
)

func (s *nilSafeStringer) String() string {
	if s == nil {
		return "nil, by String"
	}
	return "by String"
}

func (f *nilSafeFormatter) Format(state fmt.State, _ rune) {
	if f == nil {
		_, _ = fmt.Fprint(state, "nil, by Format")
		return
	}
	_, _ = fmt.Fprint(state, "by Format")
}

func (e *nilSafeError) Error() string {
	if e == nil {
		return "nil, by Error"
	}
	return "by Error"
}

// An exported field of an interface type prints by the Format, String or Error method of the value
// it holds, as %+v prints it, a nil pointer's method among them. An unexported one prints by none:
// a reading's unexported field calls no method of what it holds, and holds a nil pointer as <nil>.
func TestAnInterfaceFieldPrintsByItsDynamicMethod(t *testing.T) {
	for _, held := range []any{&nilSafeFormatter{}, &nilSafeStringer{}, &nilSafeError{}, (*nilSafeFormatter)(nil), (*nilSafeStringer)(nil), (*nilSafeError)(nil)} {
		reading := struct{ Held any }{held}
		want := fmt.Sprintf("%+v", reading)
		if !strings.Contains(want, "by ") {
			t.Fatalf("the control %%+v printed %s for a field holding a %T, not by its method: this row tests nothing", want, held)
		}
		if got := Describe(reading); got != want {
			t.Errorf("an exported field holding a %T printed %s, want what %%+v prints, by its method: %s", held, got, want)
		}
	}
	calls := 0
	quiet := struct{ held any }{recorder{&calls}}
	want := fmt.Sprintf("%+v", quiet)
	if got := Describe(quiet); got != want || calls != 0 {
		t.Errorf("an unexported field holding a value with a String method printed %s and called it %d time(s), want what %%+v prints, by no method, and no call: %s", got, calls, want)
	}
	if got := Describe(struct{ held any }{(*nilSafeStringer)(nil)}); got != "{held:<nil>}" {
		t.Errorf("an unexported field holding a nil pointer with a String method printed %s, want {held:<nil>}", got)
	}
}
