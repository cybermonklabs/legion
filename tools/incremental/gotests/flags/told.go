package flags

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

//go:embed told.go.txt
var toldGo []byte

// asksGo goes into each of these packages, sameGo into os and syscall, and the others into one alone: standsGo into syscall, hiddenGo into
// os, logGo into internal/testlog, fitsGo into path/filepath and outGo into testing.
const (
	asksGo = `
import _ "unsafe" // for go:linkname

//go:linkname legionHears runtime.legionHears
func legionHears(kind, name string)
`
	// A child of a test that is the same program can begin in another directory, and then its names mean other files. No package opens a file
	// before syscall is ready.
	standsGo = sameGo + `
var _ = legionStands()

func legionStands() bool {
	legionHears("D", legionWhere())
	return true
}

// legionStarts says which program a process starts and where, and gives what to start it with. That program is silent if its variables do not
// say where to write. Where they say nothing of it and the program is the process's own, it gets the directory and a mark that it got it,
// which it takes out again before anybody reads its variables (legionKeepDir in package runtime).
func legionStarts(name string, attr *ProcAttr) *ProcAttr {
	legionHears("P", name)
	legionHears("O", name)
	const where = "` + DirVariable + `="
	var env []string
	if attr != nil {
		if legionHears("S", attr.Dir); attr.Dir != "" && name != "" && name[0] != '/' {
			legionHears("O", attr.Dir+"/"+name)
		}
		if attr.Sys != nil && attr.Sys.Chroot != "" {
			legionHears("O", legionNowhere)
		}
		env = attr.Env
	}
	dir, named := legionOwnDir(), false
	for _, one := range env {
		if len(one) >= len(where) && one[:len(where)] == where {
			// Another directory is as silent as none.
			if one[len(where):] != dir {
				legionHears("H", name)
				return attr
			}
			named = true
		}
	}
	if named || dir == "" {
		return attr
	}
	if !legionOwn(name, attr) {
		legionHears("H", name)
		return attr
	}
	var with ProcAttr
	if attr != nil {
		with = *attr
	}
	with.Env = append(append(make([]string, 0, len(env)+2), env...), where+dir, "LEGION_RAN_ADDED=1")
	return &with
}

// legionOwn says whether a process starts its own program, by the numbers of both files. It asks the system itself, as this is no
// question of the program's.
func legionOwn(name string, attr *ProcAttr) bool {
	if name != "" && name[0] != '/' && attr != nil && attr.Dir != "" {
		name = attr.Dir + "/" + name
	}
	var it, own Stat_t
	return fstatat(_AT_FDCWD, name, &it, 0) == nil && fstatat(_AT_FDCWD, "/proc/self/exe", &own, 0) == nil && it.Dev == own.Dev && it.Ino == own.Ino
}

//go:linkname legionOwnDir runtime.legionOwnDir
func legionOwnDir() string

//go:linkname legionLook runtime.legionLook
func legionLook(kind, name string) uintptr

//go:linkname legionGot runtime.legionGot
func legionGot(first uintptr, name string, absent, made bool)

//go:linkname legionWent runtime.legionWent
func legionWent(name string)

//go:linkname legionMade runtime.legionMade
func legionMade(name string) bool

//go:linkname legionUnder runtime.legionUnder
func legionUnder(name string) bool

// legionGone says whether nothing stands at a name. It asks the system itself, as this is no question of the program's.
func legionGone(name string) bool {
	var it Stat_t
	return name != "" && legionOwnDir() != "" && fstatat(_AT_FDCWD, name, &it, _AT_SYMLINK_NOFOLLOW) == ENOENT
}

// legionNone says whether a call that could make something at a name, where nothing was, failed for another reason than that something is there now.
func legionNone(failed error, gone bool, name string) bool {
	return failed != nil && failed != EEXIST && failed != EADDRINUSE && gone && legionGone(name)
}

// legionHere says whether a name means the same without the directory from which a call looks for it.
func legionHere(dirfd int, name string) bool {
	return name != "" && (name[0] == '/' || dirfd == _AT_FDCWD)
}

// legionFinds is legionFrom for a call that does not say itself whether something stood at the name. It gives whether nothing did at the first look.
func legionFinds(kind string, dirfd int, name string) (gone bool) {
	if !legionHere(dirfd, name) {
		legionFrom(kind, dirfd, name)
		return false
	}
	if first := legionLook(kind, name); first != 0 {
		gone = legionGone(name)
		legionGot(first, name, gone, false)
	}
	return gone
}

// legionLists says that the program reads the names in a directory that is open. Where filepath.Glob does that for it, legionFits says what it asked.
//
//go:linkname legionLists
func legionLists(fd int) {
	if legionOwnDir() != "" && !legionUnder("path/filepath.glob") {
		legionHears("I", legionPath(fd))
	}
}

// legionNowhere is a name that fits into no line, for where nobody can say what a process asks for. A line's end in a name stands as this byte
// in the file, and a name that holds the byte itself is written as one that fits into no line (legionSay).
const legionNowhere = "\xff"

// legionWhere is the directory in which the process is.
func legionWhere() string {
	var dir [PathMax]byte
	if n, err := Getcwd(dir[:]); err == nil && n > 1 && dir[0] == '/' {
		return string(dir[:n-1])
	}
	return legionNowhere
}

// legionFrom is legionHears for a call that looks for a name from a directory that is open.
func legionFrom(kind string, dirfd int, name string) {
	if name != "" && name[0] != '/' && dirfd != _AT_FDCWD {
		if dir := legionPath(dirfd); dir == legionNowhere {
			name = dir
		} else {
			name = dir + "/" + name
		}
	}
	legionHears(kind, name)
}

// legionPath is the name of a directory that is open.
func legionPath(fd int) string {
	link, digits := []byte("/proc/self/fd/"), 1
	for fd/digits > 9 {
		digits *= 10
	}
	for ; digits > 0; digits /= 10 {
		link = append(link, byte('0'+fd/digits%10))
	}
	var dir [PathMax]byte
	if n, err := readlinkat(_AT_FDCWD, string(link), dir[:]); err == nil && n > 0 && dir[0] == '/' {
		return string(dir[:n])
	}
	return legionNowhere
}
`
	sameGo = `
//go:linkname legionSame runtime.legionSame
func legionSame() bool
`
	hiddenGo = `
//go:linkname legionHidden runtime.legionHidden
func legionHidden(pkg string) bool

//go:linkname legionLists syscall.legionLists
func legionLists(fd int)

// legionHolds hears that the program takes the number of an open file. With the one of a directory it can read the names there by calls that nobody
// hears.
func legionHolds(f *File) {
	var it syscall.Stat_t
	if f != nil && syscall.Fstat(f.pfd.Sysfd, &it) == nil && it.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		legionLists(f.pfd.Sysfd)
	}
}
`
	// What filepath.Glob asks of a directory is only which names there fit the pattern. Names that come or go beside them are nothing to it.
	fitsGo = `
func legionFits(dir, pattern string, found []string) {
	text := append(append([]byte(dir), 1), pattern...)
	for _, name := range found {
		text = append(append(text, 1), Base(name)...)
	}
	legionHears("Q", string(text))
}
`
	// Package testing prints in which line a test says something, which counts for nothing where only people read it. But a TestMain can put
	// something else in the place of the output before it runs the tests, and read there what they print.
	outGo = `
var legionOut, legionOutFile = os.Stdout, legionOutIs()

func legionOutIs() (is [2]uint64) {
	var of syscall.Stat_t
	if syscall.Fstat(1, &of) == nil {
		is = [2]uint64{uint64(of.Dev), uint64(of.Ino)}
	}
	return is
}

func legionRuns() {
	if os.Stdout != legionOut || legionOutIs() != legionOutFile {
		legionHears("V", "output")
	}
}
`
	// Package os tells a logger of each file that it opens or looks at, once there is one. With this there always is one, and the one of
	// package testing hears of everything that it would hear of otherwise. Most of it comes from syscall as well, which has callers beside
	// os. What an os.Root asks for comes from here alone, because it makes its system calls itself.
	logGo = `
//go:linkname legionQuiet runtime.legionQuiet
func legionQuiet(kind, name string)

type legionLog struct{}

func (legionLog) Getenv(name string) {
	if log := logger.Load(); log != nil {
		(*log).Getenv(name)
	}
}

func (legionLog) Open(name string) {
	legionQuiet("O", name)
	if log := logger.Load(); log != nil {
		(*log).Open(name)
	}
}

func (legionLog) Stat(name string) {
	legionQuiet("S", name)
	if log := logger.Load(); log != nil {
		(*log).Stat(name)
	}
}

func (legionLog) Chdir(name string) {
	legionHears("C", name)
	if log := logger.Load(); log != nil {
		(*log).Chdir(name)
	}
}
`
)

const (
	toldFile = "told"
	// ranFile begins the name of the file that lies under the bytes of one process.
	ranFile  = "ran-"
	toldSize = 1 << 26
)

// At is a place in the source of which a process was told. Name says that it was told the name of the function there, and not the line.
type At struct {
	File string
	Line int
	Name bool
}

// Said is what the processes of a program said that wrote into one directory.
type Said struct {
	// Ran are the declarations that ran, and Generic those of which nobody says it (Tables).
	Ran, Generic []string
	Told         []At
	// Anything says why the process can have been told the place of everything that ran in it, or is empty.
	Anything string
	// Started is a program that a process started, or is empty. Nobody here hears what that one used.
	Started string
}

// Ask is what a process asked of the file system or of its variables. By is the number of the process, and 0 is the first one. The verb is one
// of those in the test log of package testing, or one more:
//   - getenv is for a variable, stat for a file or directory that it looked at or changed, readlink for a link that it only read, and open for
//     a file or directory that it opened. lists is for a directory in which it read the names, and fits for one of which it only asked which names
//     there fit a pattern. Fitted takes that apart.
//   - chdir is for a directory that it went to, and begins for the one in which a child began.
//   - hides is for a program that it started without the variable that says where to write, so that nobody hears that one even if it could
//     say what it uses.
//   - link is for a link that it made. Linked takes the name apart.
//   - absent is for a name at whose first look it found nothing, and made for one that it made where nothing was. found is for one at which it
//     found something that it had not made, and again is for one that it made and took away, and where it found something all the same.
//   - times is for a file whose time it asked for, and numbers for one of which it asked for all numbers. The name is the one by which package os
//     knows the file, of which only the last part says anything, or AnyFile.
//   - given is for a name that it gave itself to a file that was open.
type Ask struct {
	Verb, Name string
	By         int
}

// Linked gives the name of a link that a process made, and where it leads.
func (a Ask) Linked() (name, to string) {
	to, name, _ = strings.Cut(a.Name, between)
	return name, to
}

// Fitted gives the directory, the pattern, and the names there that did fit it when the process asked.
func (a Ask) Fitted() (dir, pattern string, names []string) {
	parts := strings.Split(a.Name, between)
	return parts[0], parts[1], parts[2:]
}

// between stands between the two names of a link. A name that holds it counts as one that fits into no line.
const between = "\x01"

// makes is for a call that makes something at a name only where nothing is, and that says in failed whether it did.
func makes(name, failed string) string {
	return fmt.Sprintf(`{ first, gone := legionLook("S", %[1]s), legionGone(%[1]s); defer func() { legionGot(first, %[1]s, legionNone(%[2]s, gone, %[1]s), %[2]s == nil) }() }; `, name, failed)
}

// AnyFile goes with the verb numbers where nobody knows of which file they are. No file has this name, as it ends with a slash.
const AnyFile = "any file/"

var verbs = map[byte]string{'S': "stat", 'R': "readlink", 'O': "open", 'C': "chdir", 'D': "begins", 'H': "hides", 'M': "link", 'A': "absent", 'G': "made", 'K': "found", 'Y': "again", 'I': "lists", 'Q': "fits"}

// hook is a statement for one function of a package of Go's own, made of the names of its receiver, its parameters and its results.
type hook struct {
	pkg, receiver, name string
	// atEnd puts it before the last statement, which has to be a return.
	atEnd bool
	text  func(fn *ast.FuncDecl) (string, error)
}

var allHooks = []hook{
	{"runtime", "", "main", false, func(*ast.FuncDecl) (string, error) { return "legionBegin(); ", nil }},
	{"runtime", "Frames", "Next", true, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Results, 2)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("legionFrame(%[1]s.PC, %[1]s.File, %[1]s.Line); ", names[0]), nil
	}},
	{"runtime", "Func", "Name", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Recv, 1)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("if %[1]s != nil { legionName(%[1]s) }; ", names[0]), nil
	}},
	{"runtime", "Func", "FileLine", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Results, 2)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(`defer func() { legionLine("L", %s, %s) }(); `, names[0], names[1]), nil
	}},
	{"runtime", "", "GOROOT", false, with(`legionHears("E", "GOROOT"); `)},
	{"runtime", "", "Stack", true, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Params, 2)
		if err != nil {
			return "", err
		}
		back := fn.Body.List[len(fn.Body.List)-1].(*ast.ReturnStmt)
		if len(back.Results) != 1 {
			return "", errors.New("it gives back something else")
		}
		size, ok := back.Results[0].(*ast.Ident)
		if !ok {
			return "", errors.New("it gives back something else")
		}
		return fmt.Sprintf("legionText(%s[:%s]); ", names[0], size.Name), nil
	}},
	{"syscall", "", "Getenv", false, hearsFirst("E", 1)},
	// Who opens a directory by itself can read the names there by calls that nobody hears.
	{"syscall", "", "Open", false, with(`{ first, gone := legionLook("O", %[1]s), %[2]s&O_CREAT != 0 && legionGone(%[1]s); itself := %[2]s&(O_WRONLY|O_RDWR|O_CREAT) == 0 && legionSame(); defer func() { legionGot(first, %[1]s, %[5]s == ENOENT || legionNone(%[5]s, gone, %[1]s), %[5]s == nil && gone); if itself && %[5]s == nil { legionHears("I", %[1]s) } }() }; `, params(3), results(2))},
	{"syscall", "", "Openat", false, with(`if %[3]s&(O_WRONLY|O_RDWR|O_CREAT) == 0 && legionSame() { defer func() { if %[6]s == nil { legionFrom("I", %[1]s, %[2]s) } }() }; if legionHere(%[1]s, %[2]s) { first, gone := legionLook("O", %[2]s), %[3]s&O_CREAT != 0 && legionGone(%[2]s); defer func() { legionGot(first, %[2]s, %[6]s == ENOENT || legionNone(%[6]s, gone, %[2]s), %[6]s == nil && gone) }() } else { legionFrom("O", %[1]s, %[2]s) }; `, params(4), results(2))},
	{"syscall", "", "Getdents", false, with("legionLists(%[1]s); ", params(2))},
	// These give all numbers of a file. Package os takes them too, and says apart who takes them from there.
	{"syscall", "", "Stat", false, with(`{ first := legionLook("S", %[1]s); defer func() { legionGot(first, %[1]s, %[3]s == ENOENT, false) }() }; if legionSame() { legionHears("U", %[1]s) }; `, params(2), results(1))},
	{"syscall", "", "Lstat", false, with(`{ first := legionLook("S", %[1]s); defer func() { legionGot(first, %[1]s, %[3]s == ENOENT, false) }() }; if legionSame() { legionHears("U", %[1]s) }; `, params(2), results(1))},
	{"syscall", "", "Fstat", false, with(`if legionSame() { legionHears("U", "` + AnyFile + `") }; `)},
	{"syscall", "", "Statfs", false, hearsFirst("S", 2)},
	{"syscall", "", "Readlink", false, with(`{ first := legionLook("R", %[1]s); defer func() { legionGot(first, %[1]s, %[4]s == ENOENT, false) }() }; `, params(2), results(2))},
	// What these do depends on what is there, and a program can see whether they could. Access, Chmod, Chown, Lchown, Mkdir, Mknod and Rename
	// call one of those that take a directory.
	{"syscall", "", "Faccessat", false, hearsFrom("S", 4)},
	{"syscall", "", "Mkdirat", false, with(`if legionHere(%[1]s, %[2]s) { first := legionLook("S", %[2]s); defer func() { legionGot(first, %[2]s, %[4]s == ENOENT || legionNone(%[4]s, true, %[2]s), %[4]s == nil) }() } else { legionFrom("S", %[1]s, %[2]s) }; `, params(3), results(1))},
	{"syscall", "", "Fchmodat", false, hearsFrom("S", 4)},
	{"syscall", "", "Truncate", false, hearsFirst("S", 2)},
	{"syscall", "", "Utime", false, hearsFirst("S", 2)},
	{"syscall", "", "Utimes", false, hearsFirst("S", 2)},
	{"syscall", "", "UtimesNano", false, hearsFirst("S", 2)},
	{"syscall", "", "Futimesat", false, hearsFrom("S", 3)},
	{"syscall", "", "Unlink", false, with(`legionFinds("S", _AT_FDCWD, %[1]s); `, params(1))},
	{"syscall", "", "Unlinkat", false, with(`legionFinds("S", %[1]s, %[2]s); `, params(2))},
	{"syscall", "", "unlinkat", false, with(`defer func() { if %[4]s == nil && legionHere(%[1]s, %[2]s) { legionWent(%[2]s) } }(); `, params(3), results(1))},
	// These two work on a directory only where no name is in it.
	{"syscall", "", "Rmdir", false, with(`if !legionFinds("S", _AT_FDCWD, %[1]s) { legionHears("I", %[1]s) }; `, params(1))},
	// What stands below a new name is the process's own doing only where that holds of the old one.
	{"syscall", "", "Renameat", false, with(`legionFrom("S", %[1]s, %[2]s); { here := legionHere(%[1]s, %[2]s) && legionHere(%[3]s, %[4]s); own, gone := here && legionMade(%[2]s), here && legionGone(%[4]s); if !legionFinds("S", %[3]s, %[4]s) && !gone { legionFrom("I", %[3]s, %[4]s) }; defer func() { if here && %[5]s == nil { legionGot(0, %[4]s, false, gone && own); legionWent(%[2]s) } }() }; `, params(4), results(1))},
	{"syscall", "", "Getxattr", false, hearsFirst("S", 3)},
	{"syscall", "", "Listxattr", false, hearsFirst("S", 2)},
	{"syscall", "", "Setxattr", false, hearsFirst("S", 4)},
	{"syscall", "", "Removexattr", false, hearsFirst("S", 2)},
	{"syscall", "", "InotifyAddWatch", false, with(`legionHears("S", %[2]s); `, params(3))},
	// After these a name means another file.
	{"syscall", "", "Chroot", false, with(`legionHears("O", legionNowhere); `)},
	{"syscall", "", "Mount", false, with(`legionHears("O", legionNowhere); `)},
	{"syscall", "", "Link", false, with(`legionHears("O", %[1]s); `+makes("%[2]s", "%[3]s"), params(2), results(1))},
	{"syscall", "", "Symlink", false, with(`defer func() { legionHears("M", %[1]s+"`+`\x01`+`"+%[2]s) }(); `+makes("%[2]s", "%[3]s"), params(2), results(1))},
	{"syscall", "", "Mknodat", false, with(`if legionHere(%[1]s, %[2]s) { `+makes("%[2]s", "%[5]s")+`} else { legionFrom("S", %[1]s, %[2]s) }; `, params(4), results(1))},
	{"syscall", "", "Fchownat", false, hearsFrom("S", 5)},
	{"syscall", "", "Connect", false, with("if at, ok := %[2]s.(*SockaddrUnix); ok { legionFinds(\"S\", _AT_FDCWD, at.Name) }; ", params(2))},
	{"syscall", "", "Bind", false, with("if at, ok := %[2]s.(*SockaddrUnix); ok { "+makes("at.Name", "%[3]s")+"}; ", params(2), results(1))},
	{"syscall", "", "Chdir", false, with(`defer func() { if %[2]s == nil { legionHears("C", %[1]s) } else { legionHears("S", %[1]s) } }(); `, params(1), results(1))},
	{"syscall", "", "Fchdir", false, with(`defer func() { if %[2]s == nil { legionHears("C", legionWhere()) } }(); `, params(1), results(1))},
	{"syscall", "", "forkExec", false, with("%[3]s = legionStarts(%[1]s, %[3]s); ", params(3))},
	{"syscall", "", "Exec", false, with("%[3]s = legionStarts(%[1]s, &ProcAttr{Env: %[3]s}).Env; ", params(3))},
	// A time is asked for where somebody takes it from what package os says of a file, which knows the last part of the file's name. Go's package net
	// does that with /etc/hosts at each name that it looks up, so the times of all other files must not count for that.
	{"os", "fileStat", "ModTime", false, with(`legionHears("T", %[1]s.name); `, receiver)},
	{"os", "fileStat", "Sys", false, with(`legionHears("U", %[1]s.name); `, receiver)},
	{"os", "", "SameFile", false, with(`if legionSame() { for _, one := range [...]FileInfo{%[1]s, %[2]s} { if one, ok := one.(*fileStat); ok { legionHears("U", one.name) } } }; `, params(2))},
	{"os", "File", "Fd", false, with("if legionSame() { legionHolds(%[1]s) }; ", receiver)},
	{"os", "File", "SyscallConn", false, with("if legionSame() { legionHolds(%[1]s) }; ", receiver)},
	// The program itself chooses this name for a file that it opened before, by another name or by none.
	{"os", "", "NewFile", false, with(`if %[1]s > 2 { legionHears("W", "/"+%[2]s) }; `, params(2))},
	// Package protobuf reads a part of its own program at the start, and by that puts more or fewer spaces into its texts, so that nobody relies on
	// them. With it, each edit would run every test of the program. Where it does not learn the name of the program it always puts the same.
	{"os", "", "Executable", false, with(`if legionHidden("google.golang.org/protobuf/internal/detrand.") { return "", ErrNotExist }; `)},
	// An os.Root says what it opens and looks at, but not these.
	// Package os tells of these looks of an os.Root before they come (legionQuiet), and no call of package syscall marks them.
	{"os", "Root", "logOpen", false, with(`legionHears("O", joinPath(%[1]s.Name(), %[2]s)); `, receiver, params(1))},
	{"os", "Root", "logStat", false, with(`legionHears("S", joinPath(%[1]s.Name(), %[2]s)); `, receiver, params(1))},
	{"os", "Root", "Readlink", false, with("%[1]s.logStat(%[2]s); ", receiver, params(1))},
	{"os", "Root", "Mkdir", false, with("%[1]s.logStat(%[2]s); ", receiver, params(2))},
	{"os", "Root", "MkdirAll", false, with("%[1]s.logStat(%[2]s); ", receiver, params(2))},
	{"os", "Root", "Chmod", false, with("%[1]s.logStat(%[2]s); ", receiver, params(2))},
	{"os", "Root", "Chown", false, with("%[1]s.logStat(%[2]s); ", receiver, params(3))},
	{"os", "Root", "Lchown", false, with("%[1]s.logStat(%[2]s); ", receiver, params(3))},
	{"os", "Root", "Chtimes", false, with("%[1]s.logStat(%[2]s); ", receiver, params(3))},
	// These work on a directory only where no name is in it, or remove what is there.
	{"os", "Root", "Remove", false, with(`%[1]s.logOpen(%[2]s); legionHears("I", joinPath(%[1]s.Name(), %[2]s)); `, receiver, params(1))},
	{"os", "Root", "RemoveAll", false, with(`%[1]s.logOpen(%[2]s); legionHears("I", joinPath(%[1]s.Name(), %[2]s)); `, receiver, params(1))},
	{"os", "Root", "Rename", false, with(`%[1]s.logStat(%[2]s); %[1]s.logOpen(%[3]s); legionHears("I", joinPath(%[1]s.Name(), %[3]s)); `, receiver, params(2))},
	{"os", "Root", "Link", false, with("%[1]s.logOpen(%[2]s); %[1]s.logStat(%[3]s); ", receiver, params(2))},
	{"os", "Root", "Symlink", false, with(`legionHears("M", %[2]s+"`+`\x01`+`"+joinPath(%[1]s.Name(), %[3]s)); `, receiver, params(2))},
	{"path/filepath", "", "glob", false, with(`defer func(before int) { legionFits(%[1]s, %[2]s, %[4]s[min(before, len(%[4]s)):]) }(len(%[3]s)); `, params(3), results(2))},
	{"testing", "M", "Run", false, with("legionRuns(); ")},
	{"internal/testlog", "", "Logger", false, func(*ast.FuncDecl) (string, error) { return "if true { return legionLog{} }; ", nil }},
}

// hearsFirst says what the first of so many parameters is.
func hearsFirst(kind string, of int) func(*ast.FuncDecl) (string, error) {
	return with("legionHears(\""+kind+"\", %[1]s); ", params(of))
}

// hearsFrom says what the second of so many parameters is, where the first is a directory that is open.
func hearsFrom(kind string, of int) func(*ast.FuncDecl) (string, error) {
	return with("legionFrom(\""+kind+"\", %[1]s, %[2]s); ", params(of))
}

// with puts names of the function into a text.
func with(text string, of ...func(*ast.FuncDecl) ([]string, error)) func(*ast.FuncDecl) (string, error) {
	return func(fn *ast.FuncDecl) (string, error) {
		said := text
		at := 0
		for _, list := range of {
			names, err := list(fn)
			if err != nil {
				return "", err
			}
			for _, name := range names {
				at++
				said = strings.ReplaceAll(said, fmt.Sprintf("%%[%d]s", at), name)
			}
		}
		return said, nil
	}
}

func params(want int) func(*ast.FuncDecl) ([]string, error) {
	return func(fn *ast.FuncDecl) ([]string, error) { return namesOf(fn.Type.Params, want) }
}

func results(want int) func(*ast.FuncDecl) ([]string, error) {
	return func(fn *ast.FuncDecl) ([]string, error) { return namesOf(fn.Type.Results, want) }
}

func receiver(fn *ast.FuncDecl) ([]string, error) { return namesOf(fn.Recv, 1) }

func namesOf(list *ast.FieldList, want int) ([]string, error) {
	var names []string
	if list != nil {
		for _, field := range list.List {
			for _, name := range field.Names {
				names = append(names, name.Name)
			}
		}
	}
	if len(names) != want {
		return nil, fmt.Errorf("it has the names %v, and %d are known", names, want)
	}
	return names, nil
}

// hears writes the copies of Go's own packages that say what they told and were asked. root is another name for the directory of this Go. The
// go command takes no copy of a file in the module cache, and a Go that it fetched itself lies there, but it goes by the name alone.
func hears(out string, b *analysis.Binary, form string) (made map[string]string, root string, err error) {
	made = map[string]string{}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, "", err
	}
	for path, text := range map[string][]byte{
		"runtime":          toldGo,
		"syscall":          []byte(generated + "package syscall\n" + asksGo + standsGo),
		"internal/testlog": []byte(generated + "package testlog\n" + asksGo + logGo),
		"os":               []byte(generated + "package os\n\nimport \"syscall\"\n" + asksGo + sameGo + hiddenGo),
		"path/filepath":    []byte(generated + "package filepath\n" + asksGo + fitsGo),
		"testing":          []byte(generated + "package testing\n\nimport (\"os\"; \"syscall\")\n" + asksGo + outGo + formTesting(form)),
	} {
		at := slices.IndexFunc(b.Packages, func(p *analysis.Package) bool { return p.Std && p.Path == path })
		if at < 0 && (b.Program && path == "testing" || path == "path/filepath") {
			continue // What the first says is about the output of tests, and a plain program has none. Many a program does without the second.
		}
		if at < 0 {
			return nil, "", fmt.Errorf("the go command lists no %s among the program's packages", path)
		}
		p := b.Packages[at]
		real, ok := strings.CutSuffix(filepath.ToSlash(p.Dir), "/src/"+path)
		if !ok {
			return nil, "", fmt.Errorf("package %s of this Go stands in %s", path, p.Dir)
		}
		if root == "" {
			if root, err = otherName(real, out); err != nil {
				return nil, "", err
			}
		}
		one, err := hearsIn(filepath.Join(out, strings.ReplaceAll(path, "/", "-")), filepath.Join(root, "src", path), p, text, form)
		if err != nil {
			return nil, "", fmt.Errorf("package %s of this Go: %w", path, err)
		}
		maps.Copy(made, one)
	}
	files := runtimeGo(b)
	maps.Copy(files, formRuntime(form))
	for name, text := range files {
		to := filepath.Join(out, "runtime", name+".txt")
		if err := os.WriteFile(to, []byte(generated+text), 0o644); err != nil {
			return nil, "", err
		}
		made[filepath.Join(root, "src", "runtime", name)] = to
	}
	return made, root, nil
}

// runtimeGo are more files for the copy of the runtime, by their names.
func runtimeGo(b *analysis.Binary) map[string]string {
	files := map[string]string{
		"0-legion_race.go": `//go:build race

package runtime

// legionUnwatched takes what stands behind an address out of the data that the race detector looks at. Two goroutines that run one function
// store the same value into the same byte. That is no race of the program, and as an atomic store it could hide one.
func legionUnwatched(from uintptr) { racedataend = from }
`,
		"0-legion_norace.go": `//go:build !race

package runtime

func legionUnwatched(uintptr) {}
`,
	}
	if !slices.ContainsFunc(b.Packages, func(p *analysis.Package) bool { return p.Std && p.Path == "runtime/coverage" }) {
		// In each package main that has counters the compiler adds a call of this function, which writes the files of go test -cover at the end. This
		// program has none to write. One that holds the package itself keeps the function from there, which finds no counters that anybody registered.
		files["0-legion_cover.go"] = `package runtime

import _ "unsafe" // for go:linkname

//go:linkname legionCover runtime/coverage.initHook
func legionCover(bool) {}
`
	}
	return files
}

// otherName makes another name for the directory of this Go. It is the same for all programs of a user, because the compiled packages hold it. The
// go command does not know that: it keeps one such package for all, so with two names a program would be another file each time that
// somebody else built one. out is for a user without a directory for such things.
func otherName(real, out string) (string, error) {
	name := filepath.Join(out, "root")
	if cache, err := os.UserCacheDir(); err == nil {
		name = filepath.Join(cache, "gotests", fmt.Sprintf("go-%.16x", sha256.Sum256([]byte(real))))
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return "", err
	}
	if err := os.Symlink(real, name); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if to, err := os.Readlink(name); err != nil || to != real {
		return "", fmt.Errorf("%s leads to %q, and not to %s: %w", name, to, real, cmp.Or(err, os.ErrExist))
	}
	return name, nil
}

// hearsIn writes the copies of one package's files, which stand in the directory dir, and one more file with this text.
func hearsIn(out, dir string, p *analysis.Package, text []byte, form string) (map[string]string, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	var hooks []hook
	for _, h := range append(slices.Clone(allHooks), formHooks(form)...) {
		if h.pkg == p.Path {
			hooks = append(hooks, h)
		}
	}
	var edits []edit
	for _, e := range allEdits {
		if e.pkg == p.Path && e.form(form) {
			edits = append(edits, e)
		}
	}
	made, placed := map[string]string{}, map[string]bool{}
	write := func(name string, data []byte) error {
		to := filepath.Join(out, name+".txt")
		made[filepath.Join(dir, name)] = to
		return os.WriteFile(to, data, 0o644)
	}
	for _, path := range p.GoFiles {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var marks []mark
		for _, e := range edits {
			if e.file != filepath.Base(path) {
				continue
			}
			if n := strings.Count(string(src), e.after); n != 1 {
				return nil, fmt.Errorf("%s holds %q %d times", path, e.after, n)
			}
			marks = append(marks, mark{strings.Index(string(src), e.after) + len(e.after), e.text})
			placed[e.file+" "+e.after] = true
		}
		if len(marks) == 0 && !mayHold(string(src), hooks) {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		at := fset.File(file.FileStart)
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, h := range hooks {
				if fn.Name.Name != h.name || h.receiver != "" && (fn.Recv == nil || receiverName(fn.Recv) != h.receiver) || h.receiver == "" && fn.Recv != nil {
					continue
				}
				place := fn.Body.Lbrace + 1
				if h.atEnd {
					var back *ast.ReturnStmt
					if n := len(fn.Body.List); n > 0 {
						back, _ = fn.Body.List[n-1].(*ast.ReturnStmt)
					}
					if back == nil {
						return nil, fmt.Errorf("%s does not end with a return", h.name)
					}
					place = back.Pos()
				}
				text, err := h.text(fn)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", h.name, err)
				}
				marks = append(marks, mark{at.Offset(place), text})
				placed[h.receiver+"."+h.name] = true
			}
		}
		if len(marks) > 0 {
			if err := write(filepath.Base(path), insert(src, marks)); err != nil {
				return nil, err
			}
		}
	}
	for _, e := range edits {
		if !placed[e.file+" "+e.after] {
			return nil, fmt.Errorf("there is no %s with %q", e.file, e.after)
		}
	}
	for _, h := range hooks {
		if !placed[h.receiver+"."+h.name] {
			return nil, fmt.Errorf("there is no %s", strings.TrimPrefix(h.receiver+"."+h.name, "."))
		}
	}
	return made, write("0-legion_told.go", text)
}

// mayHold says whether a file can hold one of the functions, so that not every file of a package has to be parsed.
func mayHold(src string, hooks []hook) bool {
	for _, h := range hooks {
		if h.receiver == "" && strings.Contains(src, "\nfunc "+h.name+"(") || h.receiver != "" && strings.Contains(src, h.receiver+") "+h.name+"(") {
			return true
		}
	}
	return false
}

// Ready puts into the directory dir what the processes of a program need there. It comes before the first of them.
func Ready(dir string) error {
	name := filepath.Join(dir, toldFile)
	return errors.Join(os.WriteFile(name, nil, 0o644), os.Truncate(name, toldSize))
}

// heard is what the processes of a program were told and asked for.
type heard struct {
	places  []At
	asked   []Ask
	started string
	// anything says why they can have been told any place, lost why they can have asked for more than is here, and silent why they can have run more
	// than they said.
	anything, lost, silent string
	// child says what is not known of a program that it started.
	child string
}

// Asked gives what the processes asked of the file system and of their variables, in the order in which they did. child says what nobody knows of a
// program that the first one started, and is empty where there is nothing of that kind.
func Asked(dir string) (all []Ask, child string, err error) {
	h, err := hear(dir)
	if err == nil && h.lost != "" {
		err = errors.New(h.lost)
	}
	if err != nil {
		return nil, "", err
	}
	return h.asked, h.child, nil
}

// hear reads what the processes left. Without the line of a process that began there was none.
func hear(dir string) (*heard, error) {
	f, err := os.Open(filepath.Join(dir, toldFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var head [8]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return nil, err
	}
	size := binary.LittleEndian.Uint64(head[:])
	if size == 0 {
		return nil, ErrNothing
	}
	h := &heard{}
	if size > toldSize-8 {
		h.anything = "it was told and asked for more than the file for that holds"
		h.lost = h.anything
		return h, nil
	}
	text := make([]byte, size)
	if _, err := io.ReadFull(f, text); err != nil {
		return nil, err
	}
	first := 0
	// stands says of which children the directory in which they began is known.
	stands := map[int]bool{}
	for line := range strings.Lines(string(text)) {
		// A line's end in a name stands as a byte that no text of UTF-8 has (legionSay).
		kind, rest := line[0], strings.ReplaceAll(strings.TrimSuffix(line[1:], "\n"), "\xff", "\n")
		switch verb := verbs[kind]; {
		case strings.ContainsRune(line, 0) || rest == "" && kind != 'X':
			// It was killed while it wrote, and what stands before the line can belong to another one.
			h.anything = fmt.Sprintf("nobody can read a line of what it was told and asked for: %q", line)
			h.lost = h.anything
		case kind == 'P':
			h.started = rest
		case kind == 'X' || !utf8.ValidString(rest) || kind == 'M' && strings.Count(rest, between) != 1 || kind == 'Q' && !strings.Contains(rest, between):
			// What the engine is asked goes by a text that holds only such names. X is a name that held the byte for a line's end.
			h.lost = fmt.Sprintf("it asked for a name that does not fit into a line: %q", rest)
		case kind == 'F':
			h.silent = "a process could not lay a file under the bytes of its functions, so the record may lack what ran there"
		case kind == 'E':
			h.asked = append(h.asked, Ask{Verb: "getenv", Name: rest})
		case kind == 'T':
			h.asked = append(h.asked, Ask{Verb: "times", Name: rest})
		case kind == 'U':
			h.asked = append(h.asked, Ask{Verb: "numbers", Name: rest})
		case kind == 'W':
			h.asked = append(h.asked, Ask{Verb: "given", Name: strings.TrimPrefix(rest, "/")})
		default:
			colon := strings.LastIndexByte(rest, ':')
			n, err := strconv.Atoi(rest[colon+1:])
			switch {
			case colon < 0 || err != nil:
				h.anything = fmt.Sprintf("nobody can read a line of what it was told and asked for: %q", line)
				if verb != "" || kind == 'B' {
					h.lost = h.anything
				}
			case kind == 'B' && first == 0:
				first = n
			case kind == 'B':
				delete(stands, n)
			case kind == 'L' || kind == 'N':
				h.places = append(h.places, At{File: rest[:colon], Line: n, Name: kind == 'N'})
			case verb == "":
				h.anything = fmt.Sprintf("it was told a place that nobody can read: %q", line)
			case n == first && kind == 'D':
				// The one that started it knows that.
			case n == first:
				h.asked = append(h.asked, Ask{Verb: verb, Name: rest[:colon]})
			default:
				one := Ask{verb, rest[:colon], n}
				stands[n] = stands[n] || kind == 'D' || kind == 'C' && filepath.IsAbs(one.Name)
				name := one.Name
				switch kind {
				case 'M':
					name, _ = one.Linked()
				case 'Q':
					name, _, _ = one.Fitted()
				}
				if !filepath.IsAbs(name) && !stands[n] {
					h.child = fmt.Sprintf("its child asked for a name, and nobody knows in which directory: %q", name)
					continue
				}
				h.asked = append(h.asked, one)
			}
		}
	}
	return h, nil
}
