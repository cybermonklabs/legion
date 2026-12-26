package rechook

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

// A profile is a gzipped protocol buffer, and the reader of it that the pprof tool uses is not in
// the standard library, so these tests read the fields they ask about out of the wire form:
// Profile.sample 2, Profile.location 4, Profile.function 5, Profile.string_table 6,
// Sample.location_id 1, Sample.label 3, Label.key 1, Label.str 2, Location.id 1, Location.line 4,
// Line.function_id 1, Function.id 1 and Function.name 2.
type profile struct {
	strings   []string
	functions map[uint64]string
	locations map[uint64][]uint64
	samples   []sample
}

type sample struct {
	labels    map[string]string
	locations []uint64
}

// stacks are the functions of each sample that carries that label.
func (p *profile) stacks(key, value string) [][]string {
	var held [][]string
	for _, s := range p.samples {
		if s.labels[key] != value {
			continue
		}
		var names []string
		for _, at := range s.locations {
			for _, function := range p.locations[at] {
				names = append(names, p.functions[function])
			}
		}
		held = append(held, names)
	}
	return held
}

func readProfile(t *testing.T, data []byte) *profile {
	t.Helper()
	unzip, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("the profile does not unzip: %v", err)
	}
	plain, err := io.ReadAll(unzip)
	if err != nil {
		t.Fatalf("the profile does not unzip: %v", err)
	}
	p := &profile{functions: map[uint64]string{}, locations: map[uint64][]uint64{}}
	type rawSample struct {
		labels    [][2]int64
		locations []uint64
	}
	var raws []rawSample
	named := map[uint64]uint64{}
	err = fields(plain, func(number int, wire int, value uint64, data []byte) error {
		switch {
		case number == 6 && wire == 2:
			p.strings = append(p.strings, string(data))
		case number == 2 && wire == 2:
			raw := rawSample{}
			if err := fields(data, func(number int, wire int, value uint64, data []byte) error {
				switch {
				case number == 1 && wire == 0:
					raw.locations = append(raw.locations, value)
				case number == 1 && wire == 2:
					return packed(data, func(at uint64) { raw.locations = append(raw.locations, at) })
				case number == 3 && wire == 2:
					var pair [2]int64
					if err := fields(data, func(number int, wire int, value uint64, data []byte) error {
						if wire == 0 && number >= 1 && number <= 2 {
							pair[number-1] = int64(value)
						}
						return nil
					}); err != nil {
						return err
					}
					raw.labels = append(raw.labels, pair)
				}
				return nil
			}); err != nil {
				return err
			}
			raws = append(raws, raw)
		case number == 4 && wire == 2:
			var id uint64
			var functions []uint64
			if err := fields(data, func(number int, wire int, value uint64, data []byte) error {
				switch {
				case number == 1 && wire == 0:
					id = value
				case number == 4 && wire == 2:
					return fields(data, func(number int, wire int, value uint64, data []byte) error {
						if number == 1 && wire == 0 {
							functions = append(functions, value)
						}
						return nil
					})
				}
				return nil
			}); err != nil {
				return err
			}
			p.locations[id] = functions
		case number == 5 && wire == 2:
			var id, name uint64
			if err := fields(data, func(number int, wire int, value uint64, data []byte) error {
				switch {
				case number == 1 && wire == 0:
					id = value
				case number == 2 && wire == 0:
					name = value
				}
				return nil
			}); err != nil {
				return err
			}
			named[id] = name
		}
		return nil
	})
	if err != nil {
		t.Fatalf("the profile does not read: %v", err)
	}
	for id, name := range named {
		p.functions[id] = p.text(name)
	}
	for _, raw := range raws {
		s := sample{labels: map[string]string{}, locations: raw.locations}
		for _, pair := range raw.labels {
			s.labels[p.text(uint64(pair[0]))] = p.text(uint64(pair[1]))
		}
		p.samples = append(p.samples, s)
	}
	return p
}

func (p *profile) text(at uint64) string {
	if at >= uint64(len(p.strings)) {
		return ""
	}
	return p.strings[at]
}

// fields reads each field of one message, giving the field number, its wire type, the value of a
// varint field and the bytes of a length-delimited one.
func fields(data []byte, each func(number, wire int, value uint64, held []byte) error) error {
	for at := 0; at < len(data); {
		key, size := binary.Uvarint(data[at:])
		if size <= 0 {
			return errors.New("a field key does not read")
		}
		at += size
		number, wire := int(key>>3), int(key&7)
		switch wire {
		case 0:
			value, size := binary.Uvarint(data[at:])
			if size <= 0 {
				return errors.New("a number does not read")
			}
			at += size
			if err := each(number, wire, value, nil); err != nil {
				return err
			}
		case 1:
			if at+8 > len(data) {
				return errors.New("eight bytes do not read")
			}
			at += 8
		case 2:
			length, size := binary.Uvarint(data[at:])
			if size <= 0 || at+size+int(length) > len(data) {
				return errors.New("a length does not read")
			}
			at += size
			if err := each(number, wire, 0, data[at:at+int(length)]); err != nil {
				return err
			}
			at += int(length)
		case 5:
			if at+4 > len(data) {
				return errors.New("four bytes do not read")
			}
			at += 4
		default:
			return errors.New("a field is of a wire type this reader does not know")
		}
	}
	return nil
}

func packed(data []byte, each func(uint64)) error {
	for at := 0; at < len(data); {
		value, size := binary.Uvarint(data[at:])
		if size <= 0 {
			return errors.New("a packed number does not read")
		}
		at += size
		each(value)
	}
	return nil
}

// burn holds a goroutine on the processor, in a function of its own so that a CPU profile names
// it, until the record it marks has samples.
func burn(until time.Time) int {
	held := 0
	for at := 0; ; at++ {
		held += at * at
		if at&0xffff == 0 && time.Now().After(until) {
			return held
		}
	}
}

func TestACPUProfileOfARecordedTestCarriesItsLabel(t *testing.T) {
	recordInto(t)
	done := Enter(table(t, 1), "TestCPUProfile", pass)
	defer done()

	var out bytes.Buffer
	if err := pprof.StartCPUProfile(&out); err != nil {
		t.Fatal(err)
	}
	burn(time.Now().Add(500 * time.Millisecond))
	pprof.StopCPUProfile()

	held := readProfile(t, out.Bytes()).stacks(labelKey, "TestCPUProfile")
	if len(held) == 0 {
		t.Fatalf("no sample of the profile carries %s=TestCPUProfile", labelKey)
	}
	for _, names := range held {
		if slicesContainsSuffix(names, ".burn") {
			return
		}
	}
	t.Fatalf("the samples the record labelled are %v, and the work they did was burn", held)
}

func TestAGoroutineProfileOfARecordedTestCarriesItsLabel(t *testing.T) {
	recordInto(t)
	done := Enter(table(t, 1), "TestGoroutineProfile", pass)
	defer done()

	parked := make(chan struct{})
	release := make(chan struct{})
	go park(parked, release)
	<-parked
	defer close(release)

	var out bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&out, 0); err != nil {
		t.Fatal(err)
	}

	held := readProfile(t, out.Bytes()).stacks(labelKey, "TestGoroutineProfile")
	if len(held) < 2 {
		t.Fatalf("%d goroutines of the profile carry %s=TestGoroutineProfile, and the test and the goroutine it started both hold the record", len(held), labelKey)
	}
	for _, names := range held {
		if slicesContainsSuffix(names, ".park") {
			return
		}
	}
	t.Fatalf("the goroutines the record labelled are %v, and the one it started is parked in park", held)
}

// park holds a goroutine that the test started, so a goroutine profile shows the label it
// inherited on a stack of its own.
func park(parked chan<- struct{}, release <-chan struct{}) {
	close(parked)
	<-release
}

func TestTheRuntimeReadsOurLabelSetAsItsOwn(t *testing.T) {
	recordInto(t)
	done := Enter(table(t, 1), "TestTraceback", pass)
	defer done()

	var out bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&out, 1); err != nil {
		t.Fatal(err)
	}
	want := `# labels: {"` + labelKey + `":"TestTraceback"}`
	if !strings.Contains(out.String(), want) {
		t.Fatalf("the profile text holds no %s:\n%s", want, out.String())
	}
	if runtime.NumGoroutine() == 0 {
		t.Fatal("the process holds no goroutine")
	}
}

func slicesContainsSuffix(names []string, suffix string) bool {
	for _, name := range names {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}
