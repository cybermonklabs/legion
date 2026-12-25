// Package deplibstest builds ELF objects and archives that carry dependent-library sections, the
// shape of the Lean toolchain's C++ runtime archives, for tests of the Go link of Lean archives.
package deplibstest

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"runtime"
	"slices"
	"testing"
)

// DataObject is a relocatable ELF object of the running architecture defining the 4-byte symbol
// with value, and, unless library is empty, naming library in a dependent-library section.
func DataObject(t testing.TB, symbol string, value uint32, library string) []byte {
	t.Helper()
	machine, ok := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[runtime.GOARCH]
	if !ok {
		t.Fatalf("no ELF machine for GOARCH %s", runtime.GOARCH)
	}
	symtab := make([]byte, 48)
	binary.LittleEndian.PutUint32(symtab[24:], 1)
	symtab[28] = byte(elf.STB_GLOBAL)<<4 | byte(elf.STT_OBJECT)
	binary.LittleEndian.PutUint16(symtab[30:], 1)
	binary.LittleEndian.PutUint64(symtab[40:], 4)
	type section struct {
		name, link, info uint32
		kind             elf.SectionType
		flags            elf.SectionFlag
		body             []byte
		align, entsize   uint64
	}
	sections := []section{
		{name: 1, kind: elf.SHT_PROGBITS, flags: elf.SHF_ALLOC | elf.SHF_WRITE, body: binary.LittleEndian.AppendUint32(nil, value), align: 4},
		{name: 7, kind: elf.SectionType(0x6fff4c04), flags: elf.SHF_MERGE | elf.SHF_STRINGS, body: []byte(library + "\x00"), align: 1, entsize: 1},
		{name: 16, kind: elf.SHT_SYMTAB, body: symtab, link: 4, info: 1, align: 8, entsize: 24},
		{name: 24, kind: elf.SHT_STRTAB, body: []byte("\x00" + symbol + "\x00"), align: 1},
		{name: 32, kind: elf.SHT_STRTAB, body: []byte("\x00.data\x00.deplibs\x00.symtab\x00.strtab\x00.shstrtab\x00"), align: 1},
	}
	if library == "" {
		sections[1] = section{name: 7, kind: elf.SHT_PROGBITS, align: 1}
	}
	var out bytes.Buffer
	out.Write(make([]byte, 64))
	headers := []elf.Section64{{}}
	for _, s := range sections {
		for out.Len()%8 != 0 {
			out.WriteByte(0)
		}
		headers = append(headers, elf.Section64{Name: s.name, Type: uint32(s.kind), Flags: uint64(s.flags), Off: uint64(out.Len()),
			Size: uint64(len(s.body)), Link: s.link, Info: s.info, Addralign: s.align, Entsize: s.entsize})
		out.Write(s.body)
	}
	for out.Len()%8 != 0 {
		out.WriteByte(0)
	}
	shoff := out.Len()
	if err := binary.Write(&out, binary.LittleEndian, headers); err != nil {
		t.Fatal(err)
	}
	var header bytes.Buffer
	if err := binary.Write(&header, binary.LittleEndian, elf.Header64{
		Ident: [elf.EI_NIDENT]byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)},
		Type:  uint16(elf.ET_REL), Machine: uint16(machine), Version: uint32(elf.EV_CURRENT), Shoff: uint64(shoff),
		Ehsize: 64, Shentsize: 64, Shnum: uint16(len(headers)), Shstrndx: uint16(len(headers) - 1),
	}); err != nil {
		t.Fatal(err)
	}
	object := out.Bytes()
	copy(object, header.Bytes())
	if _, err := elf.NewFile(bytes.NewReader(object)); err != nil {
		t.Fatal(err)
	}
	return object
}

// Member is one object of an archive, with the one symbol its index lists.
type Member struct {
	Name, Symbol string
	Object       []byte
}

// Archive is a System V archive of members with a symbol index.
func Archive(t testing.TB, members ...Member) []byte {
	t.Helper()
	entry := func(name string, body []byte) []byte {
		b := fmt.Appendf(nil, "%-16s%-12s%-6s%-6s%-8s%-10d`\n", name, "0", "0", "0", "644", len(body))
		b = append(b, body...)
		if len(body)%2 == 1 {
			b = append(b, '\n')
		}
		return b
	}
	index := binary.BigEndian.AppendUint32(nil, uint32(len(members)))
	index = append(index, make([]byte, 4*len(members))...)
	for _, m := range members {
		index = append(index, m.Symbol+"\x00"...)
	}
	symbols := entry("/", index)
	const magic = "!<arch>\n"
	out := slices.Concat([]byte(magic), symbols)
	for i, m := range members {
		binary.BigEndian.PutUint32(out[len(magic)+60+4+4*i:], uint32(len(out)))
		out = append(out, entry(m.Name+"/", m.Object)...)
	}
	return out
}
