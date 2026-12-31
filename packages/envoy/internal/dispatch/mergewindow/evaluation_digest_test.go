package mergewindow_test

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"
)

// recordEvaluations is whether MERGEWINDOW_DIGEST_OUT names a file: the table tests then write
// one line for each evaluation they make (recordEvaluation), so two builds of the window can be
// shown to give the same output for every input the tables give them. Unset, as in CI, the tests
// write nothing and spend one branch on it.
var recordEvaluations = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR") != ""

var digestFile struct {
	sync.Mutex
	once sync.Once
	out  *os.File
}

// recordEvaluation writes "<kind> <digest of input> <digest of output>" to the file that
// MERGEWINDOW_DIGEST_OUT names. The digests read every field, unexported
// ones too, follow pointers and sort map keys, so equal lines mean equal values; the lines are
// written in the order the workers finish, so compare the sorted files.
func recordEvaluation(kind string, input, output any) {
	digestFile.once.Do(func() {
		f, err := os.OpenFile(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "evaluation-digest.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			panic(err)
		}
		digestFile.out = f
	})
	in, out := digestOf(input), digestOf(output)
	digestFile.Lock()
	defer digestFile.Unlock()
	if _, err := fmt.Fprintf(digestFile.out, "%s %x %x\n", kind, in, out); err != nil {
		panic(err)
	}
}

// digestOf is the SHA-256 of v's value. The root is copied to an addressable value, so each
// time.Time inside a struct or a slice can be read as a time.
func digestOf(v any) []byte {
	h := sha256.New()
	root := reflect.New(reflect.TypeOf(v)).Elem()
	root.Set(reflect.ValueOf(v))
	digestValue(h, root)
	return h.Sum(nil)
}

var timeType = reflect.TypeOf(time.Time{})

func digestValue(h hash.Hash, v reflect.Value) {
	word := func(x uint64) {
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], x)
		h.Write(b[:])
	}
	text := func(s string) {
		word(uint64(len(s)))
		h.Write([]byte(s))
	}
	if !v.IsValid() {
		text("invalid")
		return
	}
	text(v.Type().String())
	if v.Type() == timeType {
		if !v.CanAddr() {
			panic("evaluation digest: a time.Time that cannot be addressed, as in a map value")
		}
		t := reflect.NewAt(timeType, v.Addr().UnsafePointer()).Elem().Interface().(time.Time)
		text(t.Format(time.RFC3339Nano))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			word(1)
		} else {
			word(0)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		word(uint64(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		word(v.Uint())
	case reflect.Float32, reflect.Float64:
		word(math.Float64bits(v.Float()))
	case reflect.String:
		text(v.String())
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			text("nil")
			return
		}
		word(uint64(v.Len()))
		for k := range v.Len() {
			digestValue(h, v.Index(k))
		}
	case reflect.Struct:
		for k := range v.NumField() {
			text(v.Type().Field(k).Name)
			digestValue(h, v.Field(k))
		}
	case reflect.Map:
		if v.IsNil() {
			text("nil")
			return
		}
		type entry struct{ key, value []byte }
		entries := make([]entry, 0, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			k, e := sha256.New(), sha256.New()
			digestValue(k, iter.Key())
			digestValue(e, iter.Value())
			entries = append(entries, entry{k.Sum(nil), e.Sum(nil)})
		}
		slices.SortFunc(entries, func(a, b entry) int { return slices.Compare(a.key, b.key) })
		word(uint64(len(entries)))
		for _, e := range entries {
			h.Write(e.key)
			h.Write(e.value)
		}
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			text("nil")
			return
		}
		digestValue(h, v.Elem())
	default:
		panic(fmt.Sprintf("evaluation digest: no digest for a %s", v.Kind()))
	}
}
