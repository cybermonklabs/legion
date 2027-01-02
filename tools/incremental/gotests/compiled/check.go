package compiled

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
)

// Check compares the copies that count with the code of the linked program: how many, how many of them are another one there, and for how many the copy of the
// first package by name would have been.
func (p *Program) Check(program string) (seen, wrong, other int, example string, err error) {
	code, err := textOf(program)
	if err != nil {
		return 0, 0, 0, "", err
	}
	bare, missed := 0, 0
	for k, o := range p.objects {
		if o.defined() == 0 {
			bare++
		} else if k > 0 && p.objects[k-1].defined() == 0 {
			missed++
			example += "TAKEN FOR ANOTHER BEFORE THE REPAIR: symbol 0 of " + o.pkg + ", " + o.name(0) + "; "
		}
		for i := range o.defined() {
			if q, j := p.at(o.first + i); q != o || i != j {
				return 0, 0, 0, "", fmt.Errorf("symbol %d of %s is not found", i, o.pkg)
			}
		}
	}
	example += fmt.Sprintf("files without a symbol: %d, before others: %d; ", bare, missed)
	first, ours := map[string]bool{}, map[string]bool{}
	for _, o := range p.objects {
		for i := o.starts[3]; i < o.defined(); i++ {
			if name := o.name(i); !ours[name] && o.isText(i) && o.oneOfMany(i) && o.version(i) != staticABI {
				stands, is := code[name]
				ours[name] = is && sameCode(o, i, stands)
			}
		}
	}
	for _, o := range p.objects {
		for i := o.starts[3]; i < o.defined(); i++ {
			name := o.name(i)
			stands, is := code[name]
			if !is || first[name] || !o.isText(i) || !o.oneOfMany(i) || o.version(i) == staticABI {
				continue
			}
			first[name] = true
			seen++
			if q, j := p.at(int(o.used[i-o.starts[3]])); !sameCode(q, j, stands) {
				wrong++
				if ours[name] {
					example += "OURS WOULD FIT: " + name + " of " + q.pkg + "; "
				}
			}
			if !sameCode(o, i, stands) {
				other++
			}
		}
	}
	return seen, wrong, other, example, nil
}

// textOf gives the code of each function of a program.
func textOf(program string) (map[string][]byte, error) {
	f, err := elf.Open(program)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	symbols, err := f.Symbols()
	if err != nil {
		return nil, err
	}
	all, read := map[string][]byte{}, map[elf.SectionIndex][]byte{}
	for _, s := range symbols {
		if elf.ST_TYPE(s.Info) != elf.STT_FUNC || int(s.Section) >= len(f.Sections) {
			continue
		}
		section := f.Sections[s.Section]
		if read[s.Section] == nil {
			if read[s.Section], err = section.Data(); err != nil {
				return nil, err
			}
		}
		all[s.Name] = read[s.Section][s.Value-section.Addr:][:s.Size]
	}
	return all, nil
}

// sameCode compares a function of the compiler with one in the program, without the places that the linker fills in.
func sameCode(o *object, i int, stands []byte) bool {
	made := bytes.Clone(o.content(i))
	if int(o.size(i)) != len(stands) || len(made) != len(stands) {
		return false
	}
	stands = bytes.Clone(stands)
	for what := range o.lines(i) {
		if len(what) == 1 {
			continue
		}
		from := int(binary.LittleEndian.Uint32(what))
		clear(made[from:][:what[4]])
		clear(stands[from:][:what[4]])
	}
	return bytes.Equal(made, stands)
}
