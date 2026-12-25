// Package deplibs hands Lean's static archives to a Go link by the Zig C toolchain. The Lean
// toolchain's C++ runtime archives name pthread, rt and dl in dependent-library sections, which
// LLD resolves as libraries to search for and Zig's sysroot does not hold as files. A copy with
// those sections retyped as plain data links, and the libraries come from the link's own flags.
package deplibs

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	arMagic                   = "!<arch>\n"
	shtLLVMDependentLibraries = elf.SectionType(0x6fff4c04)
	LinkableArchives          = ".legion-link"
)

// LinkableCgo copies Lake's cgo directory source to dest for the Go link: each archive with
// dependent-library sections as a retyped copy, each linker script naming such an archive with
// the archive's retyped copy under dest, and every other entry as a symlink.
func LinkableCgo(source, dest string) error {
	if filepath.Clean(source) == filepath.Clean(dest) {
		return errors.New("the Go tree's cgo directory is Lake's own")
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	copies := 0
	for _, entry := range entries {
		from, to := filepath.Join(source, entry.Name()), filepath.Join(dest, entry.Name())
		if info, err := os.Stat(from); err == nil && info.Mode().IsRegular() && strings.HasSuffix(entry.Name(), ".a") {
			data, err := os.ReadFile(from)
			if err != nil {
				return err
			}
			var linkable []byte
			if bytes.HasPrefix(data, []byte(arMagic)) {
				var n int
				if n, err = RetypeArchive(data); n > 0 {
					linkable = data
				}
			} else {
				linkable, err = scriptWithoutDependentLibraries(data, func(original string, archive []byte) (string, error) {
					copies++
					path := filepath.Join(dest, LinkableArchives, fmt.Sprintf("%d-%s", copies, filepath.Base(original)))
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						return "", err
					}
					return path, os.WriteFile(path, archive, 0o644)
				})
			}
			if err != nil {
				return fmt.Errorf("%s: %w", from, err)
			}
			if linkable != nil {
				if err := os.WriteFile(to, linkable, 0o644); err != nil {
					return err
				}
				continue
			}
		}
		if err := os.Symlink(from, to); err != nil {
			return err
		}
	}
	return nil
}

func scriptWithoutDependentLibraries(script []byte, keep func(string, []byte) (string, error)) ([]byte, error) {
	var out bytes.Buffer
	changed := false
	for len(script) > 0 {
		start := bytes.IndexFunc(script, func(r rune) bool { return !scriptSeparator(r) })
		if start < 0 {
			out.Write(script)
			break
		}
		out.Write(script[:start])
		script = script[start:]
		end := bytes.IndexFunc(script, scriptSeparator)
		if end < 0 {
			end = len(script)
		}
		token := string(script[:end])
		script = script[end:]
		path := strings.Trim(token, `"`)
		if !filepath.IsAbs(path) {
			out.WriteString(token)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.HasPrefix(data, []byte(arMagic)) {
			out.WriteString(token)
			continue
		}
		n, err := RetypeArchive(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if n == 0 {
			out.WriteString(token)
			continue
		}
		kept, err := keep(path, data)
		if err != nil {
			return nil, err
		}
		if strings.ContainsFunc(kept, func(r rune) bool { return scriptSeparator(r) || r == '"' }) {
			return nil, fmt.Errorf("a linker script cannot name %q", kept)
		}
		out.WriteString(kept)
		changed = true
	}
	if !changed {
		return nil, nil
	}
	return out.Bytes(), nil
}

func scriptSeparator(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '(' || r == ')' || r == ','
}

// RetypeArchive retypes, in place, the dependent-library sections of each ELF member of archive as
// plain data, and returns how many it retyped.
func RetypeArchive(archive []byte) (int, error) {
	retyped := 0
	err := eachMember(archive, func(body []byte) error {
		n, err := dependentLibraries(body, true, nil)
		retyped += n
		return err
	})
	if err != nil {
		return 0, err
	}
	return retyped, nil
}

// DependentLibraries names, sorted and once each, the libraries that the ELF members of archive
// name in their dependent-library sections.
func DependentLibraries(archive []byte) ([]string, error) {
	names := map[string]bool{}
	err := eachMember(archive, func(body []byte) error {
		_, err := dependentLibraries(body, false, func(name string) { names[name] = true })
		return err
	})
	return slices.Sorted(maps.Keys(names)), err
}

func eachMember(archive []byte, visit func([]byte) error) error {
	if !bytes.HasPrefix(archive, []byte(arMagic)) {
		return errors.New("not an archive")
	}
	for at := len(arMagic); at < len(archive); {
		if archive[at] == '\n' {
			at++
			continue
		}
		if len(archive)-at < 60 || string(archive[at+58:at+60]) != "`\n" {
			return fmt.Errorf("archive member header at byte %d is malformed", at)
		}
		size, err := strconv.Atoi(strings.TrimSpace(string(archive[at+48 : at+58])))
		if err != nil || size < 0 || size > len(archive)-at-60 {
			return fmt.Errorf("archive member at byte %d has a bad size", at)
		}
		body := archive[at+60 : at+60+size]
		if name := strings.TrimSpace(string(archive[at : at+16])); strings.HasPrefix(name, "#1/") {
			skip, err := strconv.Atoi(name[3:])
			if err != nil || skip < 0 || skip > len(body) {
				return fmt.Errorf("archive member at byte %d has a bad name length", at)
			}
			body = body[skip:]
		}
		if err := visit(body); err != nil {
			return fmt.Errorf("archive member at byte %d: %w", at, err)
		}
		at += 60 + size
	}
	return nil
}

func dependentLibraries(object []byte, retype bool, name func(string)) (int, error) {
	if len(object) < elf.EI_NIDENT || string(object[:4]) != elf.ELFMAG {
		return 0, nil
	}
	var order binary.ByteOrder
	switch elf.Data(object[elf.EI_DATA]) {
	case elf.ELFDATA2LSB:
		order = binary.LittleEndian
	case elf.ELFDATA2MSB:
		order = binary.BigEndian
	default:
		return 0, errors.New("ELF object of unknown byte order")
	}
	var shoff, entsize, count, offsetAt, sizeAt uint64
	word := func(at uint64) uint64 { return uint64(order.Uint32(object[at:])) }
	switch elf.Class(object[elf.EI_CLASS]) {
	case elf.ELFCLASS32:
		if len(object) < 52 {
			return 0, errors.New("ELF header is cut short")
		}
		shoff, entsize, count, sizeAt = uint64(order.Uint32(object[32:])), uint64(order.Uint16(object[46:])), uint64(order.Uint16(object[48:])), 20
		offsetAt = 16
	case elf.ELFCLASS64:
		if len(object) < 64 {
			return 0, errors.New("ELF header is cut short")
		}
		shoff, entsize, count, sizeAt = order.Uint64(object[40:]), uint64(order.Uint16(object[58:])), uint64(order.Uint16(object[60:])), 32
		offsetAt = 24
		word = func(at uint64) uint64 { return order.Uint64(object[at:]) }
	default:
		return 0, errors.New("ELF object of unknown class")
	}
	if shoff == 0 {
		return 0, nil
	}
	if entsize < sizeAt+8 || shoff > uint64(len(object)) || entsize > uint64(len(object))-shoff {
		return 0, errors.New("ELF section headers lie outside the object")
	}
	if count == 0 {
		count = word(shoff + sizeAt)
	}
	if count > (uint64(len(object))-shoff)/entsize {
		return 0, errors.New("ELF section headers lie outside the object")
	}
	n := 0
	for i := range count {
		header := shoff + i*entsize
		if elf.SectionType(order.Uint32(object[header+4:])) != shtLLVMDependentLibraries {
			continue
		}
		if name != nil {
			offset, size := word(header+offsetAt), word(header+sizeAt)
			if offset > uint64(len(object)) || size > uint64(len(object))-offset {
				return 0, errors.New("a dependent-library section lies outside the object")
			}
			for library := range strings.SplitSeq(string(object[offset:offset+size]), "\x00") {
				if library != "" {
					name(library)
				}
			}
		}
		if retype {
			order.PutUint32(object[header+4:], uint32(elf.SHT_PROGBITS))
		}
		n++
	}
	return n, nil
}
