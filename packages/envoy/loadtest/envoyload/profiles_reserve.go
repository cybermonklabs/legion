package envoyload

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// fanoutWriterClass is the writer class of fan-out itself, which every native run starts on both
// reserved streams.
const fanoutWriterClass = "fanout"

// readNativeInput is input's value, refusing by name an input that is missing or that names no
// source or capture.
func readNativeInput(name string, input *NativeInput) (string, error) {
	if input == nil || strings.TrimSpace(input.Value) == "" {
		return "", fmt.Errorf("%s is missing: no default stands in for a declared input", name)
	}
	if strings.TrimSpace(input.Source) == "" || strings.TrimSpace(input.Capture) == "" {
		return "", fmt.Errorf("%s needs its source and its capture", name)
	}
	return strings.TrimSpace(input.Value), nil
}

// reservedLimits are a reserved stream's M, its checked S, and fan-out's B_w and declared writer
// count on it.
type reservedLimits struct {
	hard                      int64
	soft, writer, writerCells uint64
}

// readReservedStream reads stream's soft limit and its terms (INFRA-7055, "Reserved settling
// capacity"): O sums B_w × cells over the declared and provisioned writers of the inventory, C
// and D sum their owners' declared terms, and S must equal M − (O + C + D). Every term needs its
// source and capture, and a term of zero its evidence, since a writer class the run does not start
// keeps its reserve unless the declared topology and reservation state give it none.
func readReservedStream(stream string, input *ReservedStream) (reservedLimits, error) {
	name := "native_inputs.reserved_streams." + stream
	if input == nil {
		return reservedLimits{}, fmt.Errorf("%s is missing: S and each of its terms are declared inputs", name)
	}
	var errs []error
	read := func(path string, input *NativeInput, low uint64) uint64 {
		raw, err := readNativeInput(path, input)
		if err != nil {
			errs = append(errs, err)
			return 0
		}
		n, err := strconv.ParseUint(raw, 10, 63)
		switch {
		case err != nil || n < low:
			errs = append(errs, fmt.Errorf("%s %q: want a whole number from %d to %d", path, raw, low, int64(math.MaxInt64)))
		case n == 0 && strings.TrimSpace(input.Evidence) == "":
			errs = append(errs, fmt.Errorf("%s is 0 with no evidence: a zero term needs the evidence that the declared topology and reservation state give it nothing", path))
		}
		return n
	}
	var reserve uint64
	add := func(amount uint64, path string) {
		if amount > math.MaxInt64-reserve {
			errs = append(errs, fmt.Errorf("%s overflows a byte count", path))
			return
		}
		reserve += amount
	}
	hard := read(name+".hard_limit", input.HardLimit, 1)
	soft := read(name+".soft_limit", input.SoftLimit, 1)
	if strings.TrimSpace(input.InventorySource) == "" {
		errs = append(errs, fmt.Errorf("%s.inventory_source is missing: name the document that declares the stream's writer classes", name))
	}
	var writer, writerCells uint64
	classes := map[string]bool{}
	for i, w := range input.Writers {
		path := fmt.Sprintf("%s.writers[%d]", name, i)
		switch {
		case strings.TrimSpace(w.Class) == "":
			errs = append(errs, fmt.Errorf("%s.class is missing", path))
		case classes[w.Class]:
			errs = append(errs, fmt.Errorf("%s.class %s is declared twice", path, w.Class))
		}
		classes[w.Class] = true
		var low uint64
		if w.Class == fanoutWriterClass {
			low = 1
		}
		bytes := read(path+".writer_bytes", w.WriterBytes, low)
		cells := read(path+".cells", w.Cells, low)
		if w.Class == fanoutWriterClass {
			writer, writerCells = bytes, cells
		}
		if bytes != 0 && cells > math.MaxInt64/bytes {
			errs = append(errs, fmt.Errorf("%s: cells × writer_bytes overflows a byte count", path))
			continue
		}
		add(cells*bytes, path)
	}
	if !classes[fanoutWriterClass] {
		errs = append(errs, fmt.Errorf("%s.writers holds no class %s: fan-out writes the stream", name, fanoutWriterClass))
	}
	for _, term := range []struct {
		name  string
		terms []OwnerTerm
	}{{"c", input.C}, {"d", input.D}} {
		path := name + "." + term.name
		if len(term.terms) == 0 {
			errs = append(errs, fmt.Errorf("%s is missing: each owner's declared term, an evidenced zero among them", path))
		}
		owners := map[string]bool{}
		for i, t := range term.terms {
			entry := fmt.Sprintf("%s[%d]", path, i)
			switch {
			case strings.TrimSpace(t.Owner) == "":
				errs = append(errs, fmt.Errorf("%s.owner is missing", entry))
			case owners[t.Owner]:
				errs = append(errs, fmt.Errorf("%s.owner %s is declared twice", entry, t.Owner))
			}
			owners[t.Owner] = true
			add(read(entry, &t.NativeInput, 0), entry)
		}
	}
	if len(errs) > 0 {
		return reservedLimits{}, errors.Join(errs...)
	}
	if reserve >= hard {
		return reservedLimits{}, fmt.Errorf("%s: M %d is not above O + C + D %d, so no soft limit is left", name, hard, reserve)
	}
	if want := hard - reserve; soft != want {
		return reservedLimits{}, fmt.Errorf("%s.soft_limit %d is not M − (O + C + D) = %d − %d = %d", name, soft, hard, reserve, want)
	}
	return reservedLimits{hard: int64(hard), soft: soft, writer: writer, writerCells: writerCells}, nil
}
