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
//
// It is compiled as a part of the program's own module, so it says nothing that Go 1.17 does not know: unsafe.Add came with that one.
//
// It imports nothing that has start-up code. Every own package imports it, and would otherwise start only after that code, so the packages
// could start in another order than in the program that go test builds. That is why it makes its system calls itself.
package legionran

import "unsafe"

// Table is one package's bytes. It is data of the program and needs no code at its start.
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

// The flags of openat and mmap have one value on every processor that the numbers of the calls are written down for.
const (
	here       = ^uintptr(99)
	readWrite  = 0x2
	create     = 0x40
	closeOnRun = 0x80000
	bothWays   = 0x3
	shared     = 0x1
	tryAgain   = 4
)

// The package syscall lets others take this one by its name. Its error is a number too.
//
//go:linkname rawSyscall6 syscall.RawSyscall6
func rawSyscall6(number, a, b, c, d, e, f uintptr) (r, r2, failed uintptr)

// held keeps what a call reads or writes in memory until it is over: the call gets a number, which the collector of garbage does not see.
var held unsafe.Pointer

//go:norace
func call(number, a, b, c, d, e, f uintptr) (r uintptr, ok bool) {
	for {
		r, _, failed := rawSyscall6(number, a, b, c, d, e, f)
		if failed != tryAgain {
			return r, failed == 0
		}
	}
}

//go:norace
func opened(name string, how uintptr) (fd uintptr, ok bool) {
	path := make([]byte, len(name)+1)
	for i := 0; i < len(name); i++ {
		path[i] = name[i]
	}
	held = unsafe.Pointer(&path[0])
	fd, ok = call(callOpen, here, uintptr(unsafe.Pointer(&path[0])), how|closeOnRun, 0o644, 0, 0)
	held = unsafe.Pointer(&path[0])
	return fd, ok
}

// mapped gives a file's bytes in memory, or nil.
//
//go:norace
func mapped(name string, size int) *byte {
	fd, ok := opened(name, readWrite|create)
	if !ok {
		return nil
	}
	var at uintptr
	if _, ok = call(callTruncate, fd, uintptr(size), 0, 0, 0, 0); ok {
		at, ok = call(callMap, 0, uintptr(size), bothWays, shared, fd, 0)
	}
	call(callClose, fd, 0, 0, 0, 0, 0)
	if !ok {
		return nil
	}
	return *(**byte)(unsafe.Pointer(&at))
}

// directory gives the directory for the record, or nothing where there is to be none. It is read once.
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
	dir := given("LEGION_RAN_DIR=")
	if len(dir) >= len(place) {
		dir = ""
	}
	for i := 0; i < len(dir); i++ {
		place[i] = dir[i]
	}
	place[len(dir)] = '\n'
	return dir
}

// given finds a variable among those that the process began with, whatever a test has made of them since.
//
//go:norace
func given(variable string) string {
	fd, ok := opened("/proc/self/environ", 0)
	if !ok {
		return ""
	}
	// One variable after another ends with a zero. Of each, line holds what has been read so far.
	some, line, found := make([]byte, 4096), []byte(nil), ""
	for {
		held = unsafe.Pointer(&some[0])
		n, ok := call(callRead, fd, uintptr(unsafe.Pointer(&some[0])), uintptr(len(some)), 0, 0, 0)
		held = unsafe.Pointer(&some[0])
		if !ok || n == 0 {
			break
		}
		for _, c := range some[:n] {
			if c != 0 {
				line = append(line, c)
				continue
			}
			if len(line) >= len(variable) && string(line[:len(variable)]) == variable {
				found = string(line[len(variable):])
			}
			line = line[:0]
		}
	}
	call(callClose, fd, 0, 0, 0, 0, 0)
	return found
}
