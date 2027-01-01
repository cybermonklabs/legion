// Package legionran is a process' own record of which of its declarations ran at least once.
//
// Each rewritten package holds one byte for each of its declarations. A function begins with a call of F, which looks at the byte and
// sets it the first time. The first time it also sets a byte in a file that the process has mapped, so nothing has to be written when
// the process ends, and a process that is killed has said everything that it ran. Each package has a file of its own. All processes
// that run with the same directory share the files, so a child of a test adds to them.
//
// The race detector must see nothing of this: a lock or an atomic step that it saw would order two goroutines that nothing else
// orders, and so hide a race of the program. So there is none. Whatever two goroutines can do here at once, they do in the same way
// with the same values, and each can go on with what it did itself.
package legionran

import (
	"syscall"
	"unsafe"
)

// Table is one package's bytes. It is data of the program and needs no code at its start, which could move the start of other packages.
type Table struct {
	Flags *byte
	Len   int
	// File is the name of the package's file in the directory. It is another one where the declarations are others.
	File string

	file *byte
}

var (
	// place is the directory with a line's end behind it. A byte that is still zero is one that nobody has written yet.
	place [4096]byte
	// lost is a byte in a file, behind those of a package. It says that the file of another package could not be had.
	lost *byte
)

// F marks that the declaration whose byte p is ran.
//
//go:norace
func F(p *byte, t *Table) {
	if *p == 0 {
		first(p, t)
	}
}

//go:norace
//go:noinline
func first(p *byte, t *Table) {
	*p = 1
	file := t.file
	if file == nil {
		if file = open(t); file == nil {
			return
		}
	}
	*(*byte)(unsafe.Add(unsafe.Pointer(file), uintptr(unsafe.Pointer(p))-uintptr(unsafe.Pointer(t.Flags)))) = 1
}

// open maps the file of a package. Two goroutines that come here at once map it twice, which is the same file.
//
//go:norace
func open(t *Table) *byte {
	dir := directory()
	if dir == "" {
		return nil
	}
	file := mapped(dir+"/"+t.File, t.Len+1)
	if file == nil {
		// Such as where a test has used up all open files.
		if said := lost; said != nil {
			*said = 1
		}
		return nil
	}
	if lost == nil {
		lost = (*byte)(unsafe.Add(unsafe.Pointer(file), t.Len))
	}
	t.file = file
	return file
}

// mapped gives a file's bytes in memory, or nil. It does not call syscall.Mmap, which takes a lock that the race detector sees.
//
//go:norace
func mapped(name string, size int) *byte {
	fd, err := syscall.Open(name, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return nil
	}
	defer syscall.Close(fd)
	if syscall.Ftruncate(fd, int64(size)) != nil {
		return nil
	}
	at, _, failed := syscall.Syscall6(syscall.SYS_MMAP, 0, uintptr(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED, uintptr(fd), 0)
	if failed != 0 {
		return nil
	}
	return *(**byte)(unsafe.Pointer(&at))
}

// directory gives the directory for the record, or nothing where there is to be none. It is read once, because a test can change the
// variables of its process.
//
//go:norace
func directory() string {
	var name []byte
	for i := range place {
		c := place[i]
		if c == '\n' {
			return string(name)
		}
		if c == 0 {
			break
		}
		name = append(name, c)
	}
	dir, _ := syscall.Getenv("LEGION_RAN_DIR")
	if len(dir) >= len(place) {
		dir = ""
	}
	for i := range len(dir) {
		place[i] = dir[i]
	}
	place[len(dir)] = '\n'
	return dir
}
