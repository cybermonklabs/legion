package record

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

var scratchVars = []string{
	"TEST_TMPDIR", "TEST_UNDECLARED_OUTPUTS_DIR", "TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR",
	"XML_OUTPUT_FILE", "TEST_PREMATURE_EXIT_FILE", "TEST_WARNINGS_OUTPUT_FILE", "TEST_INFRASTRUCTURE_FAILURE_FILE",
	"TEST_SHARD_STATUS_FILE", "TEST_UNUSED_RUNFILES_LOG_FILE", "TEST_LOGSPLITTER_OUTPUT_FILE",
	"TEST_UNDECLARED_OUTPUTS_MANIFEST", "TEST_UNDECLARED_OUTPUTS_ANNOTATIONS", "GOCOVERDIR",
}

var kernelDirs = []string{"/proc", "/sys", "/dev"}

// RunVars are the variables Bazel or the test's runner sets anew for each run that carry no
// input of the test, each with why; a record holds every other variable of the test process.
// A variable whose change stops reuse and that belongs here joins this list with its reason.
var RunVars = map[string]string{
	"TEST_TIMEOUT":                            "the seconds left of the run's budget, which wrapper.sh sets at each run",
	"LEGION_DEADLINE_END":                     "the clock time deadline.sh's budget ends at",
	"TEST_TMPDIR":                             "the path of the action's own scratch directory, which starts empty",
	"TEST_UNDECLARED_OUTPUTS_DIR":             "the path of the action's own output directory, which starts empty",
	"TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR": "the path of the action's own output directory, which starts empty",
	"TEST_UNDECLARED_OUTPUTS_MANIFEST":        "the path of a file the action writes",
	"TEST_UNDECLARED_OUTPUTS_ANNOTATIONS":     "the path of a file the action writes",
	"XML_OUTPUT_FILE":                         "the path of the report the action writes",
	"TEST_PREMATURE_EXIT_FILE":                "the path of a file the action writes",
	"TEST_WARNINGS_OUTPUT_FILE":               "the path of a file the action writes",
	"TEST_INFRASTRUCTURE_FAILURE_FILE":        "the path of a file the action writes",
	"TEST_UNUSED_RUNFILES_LOG_FILE":           "the path of a file the action writes",
	"TEST_LOGSPLITTER_OUTPUT_FILE":            "the path of a file the action writes",
	"TEST_SHARD_STATUS_FILE":                  "the path of a file the action writes",
	"GO_TEST_SHARD_TESTS":                     "the path of the list wrapper.sh writes of the shard's tests",
	"GO_TEST_DECLARED_TESTS":                  "the path of the list wrapper.sh writes of the binary's tests",
	"TEST_SRCDIR":                             "the machine's path of the runfiles, each file of which a record names by its path in them",
	"RUNFILES_DIR":                            "the machine's path of the runfiles, each file of which a record names by its path in them",
	"JAVA_RUNFILES":                           "the machine's path of the runfiles, each file of which a record names by its path in them",
	"PYTHON_RUNFILES":                         "the machine's path of the runfiles, each file of which a record names by its path in them",
	"PWD":                                     "the machine's path of the working directory, the runfiles root of the main repository",
	ServicesVar:                               "the declaration of the services, whose images the record holds",
	"TESTKEYS_STRACE":                         "the strace that records the run",
	"TESTKEYS_INNER":                          "the path of the binary the recorder runs, whose code the static key covers",
	"TESTKEYS_MARKS":                          "the recorder's request for test markers",
}

// ServicesVar names the variable through which a test's harness declares the servers it starts
// outside the run: a space-separated list of NAME=IMAGE, where the variable NAME holds the
// server's address and IMAGE names the server by its content.
const ServicesVar = "TESTKEYS_SERVICES"

type proc struct {
	tgid    int
	parent  *proc
	cwd     string
	env     []string
	envCut  bool
	exe     string
	owners  []*node
	inTest  bool
	started bool
}

type node struct {
	name     string
	parent   *node
	running  bool
	ended    bool
	children []*node
	reads    map[string]look
	writes   map[string]bool
	addrs    map[string]bool
}

func newNode(name string, parent *node) *node {
	return &node{name: name, parent: parent, reads: map[string]look{}, writes: map[string]bool{}, addrs: map[string]bool{}}
}

// Reduced is what a trace shows of one run of a test binary: the record of each test function and
// subtest it ran, by name, and of the run as a whole outside any test.
type Reduced struct {
	Tests      map[string]*Inputs
	Base       *Inputs
	calls      map[string]int
	traceBytes int64
}

// Layout says how to name what a trace shows: Root and Runfiles are the directories of the main
// repository and of the runfiles, as Tree's, and Dir is the working directory the traced binary
// started in.
type Layout struct {
	Root     string
	Runfiles string
	Dir      string
}

type reducer struct {
	layout   Layout
	t        *trace
	procs    map[int]*proc
	byTgid   map[int]*proc
	testProc *proc
	framed   bool
	marks    bool
	nodes    map[string]*node
	order    []*node
	base     *node
	scratch  []string
	listens  map[string]bool
	connects []connect
	lost     string
	first    map[string]firstLook
	written  map[string]bool
	entries  map[string]bool
	probes   map[string]string
	binaries map[string]bool
	names    map[string]string
	rootDirs []string
	runDirs  []string
}

type connect struct {
	owners []*node
	addr   string
}

func reduce(t *trace, layout Layout) *Reduced {
	r := &reducer{layout: layout, t: t, procs: map[int]*proc{}, byTgid: map[int]*proc{}, nodes: map[string]*node{},
		base: newNode("", nil), listens: map[string]bool{}, first: map[string]firstLook{}, written: map[string]bool{},
		entries: map[string]bool{}, probes: map[string]string{}, names: map[string]string{}}
	r.lost = t.lost
	r.threads()
	r.programs()
	r.findTestProcess()
	if r.testProc == nil && r.lost == "" {
		r.lost = "the run printed no start of a test"
	}
	for i := range t.calls {
		r.step(&t.calls[i])
	}
	return r.records()
}

func (r *reducer) programs() {
	r.binaries = map[string]bool{}
	for i := range r.t.calls {
		c := &r.t.calls[i]
		if (c.name != "execve" && c.name != "execveat") || c.ret != "0" {
			continue
		}
		p := r.procs[c.pid]
		dirIdx, pathIdx := -1, 0
		if c.name == "execveat" {
			dirIdx, pathIdx = 0, 1
		}
		if path, ok := r.pathArg(c, p, dirIdx, pathIdx); ok {
			p.exe = path
		}
	}
	if len(r.t.calls) > 0 {
		r.binary(r.procs[r.t.calls[0].pid].exe)
	}
}

func (r *reducer) binary(path string) {
	if path == "" {
		return
	}
	r.binaries[path] = true
	if real, err := filepath.EvalSymlinks(path); err == nil {
		r.binaries[real] = true
	}
}

func (r *reducer) threads() {
	type birth struct {
		parent int
		thread bool
	}
	born := map[int]birth{}
	for _, c := range r.t.calls {
		switch c.name {
		case "clone", "clone3", "fork", "vfork":
			child, err := strconv.Atoi(c.ret)
			if err != nil || child <= 0 {
				continue
			}
			born[child] = birth{c.pid, strings.Contains(strings.Join(c.args, ","), "CLONE_THREAD")}
		}
	}
	var procOf func(pid int) *proc
	procOf = func(pid int) *proc {
		if p, ok := r.procs[pid]; ok {
			return p
		}
		b, ok := born[pid]
		var p *proc
		switch {
		case !ok:
			p = &proc{tgid: pid, cwd: r.layout.Dir}
			r.byTgid[pid] = p
		case b.thread:
			p = procOf(b.parent)
		default:
			parent := procOf(b.parent)
			p = &proc{tgid: pid, parent: parent, cwd: parent.cwd, env: parent.env}
			r.byTgid[pid] = p
		}
		r.procs[pid] = p
		return p
	}
	for _, c := range r.t.calls {
		procOf(c.pid)
	}
}

var markerLine = regexp.MustCompile(`^(=== RUN   |=== PAUSE |=== CONT  |--- PASS: |--- FAIL: |--- SKIP: )(.+?)(?: \([0-9.]+s\))?$`)

func markers(c *call) []string {
	if c.name != "write" || len(c.args) < 2 || !strings.HasPrefix(c.args[0], "1<") && c.args[0] != "1" {
		return nil
	}
	data, _ := c.str(1)
	return strings.Split(data, "\n")
}

func parseMarker(line string, framed bool) (kind, name string, ok bool) {
	if framed {
		var had bool
		if line, had = strings.CutPrefix(line, "\x16"); !had {
			return "", "", false
		}
	}
	line = strings.TrimLeft(line, " ")
	m := markerLine.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return strings.TrimSpace(m[1]), m[2], true
}

// MarkDir is where a test binary built with Legion's rules_go patch stats marker paths when
// TESTKEYS_MARKS=1: run/<test> as a top-level test starts and end/<test> after its subtests and
// cleanups end.
const MarkDir = "/.testkeys-mark/"

func statMark(c *call) (kind, name string, ok bool) {
	switch c.name {
	case "newfstatat", "fstatat64", "statx", "stat", "lstat":
	default:
		return "", "", false
	}
	_, pathIdx, _, _, _ := shape(c)
	path, ok := c.str(pathIdx)
	if !ok {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(path, MarkDir)
	if !ok {
		return "", "", false
	}
	kind, name, _ = strings.Cut(rest, "/")
	return kind, name, true
}

func (r *reducer) findTestProcess() {
	for i := range r.t.calls {
		c := &r.t.calls[i]
		if kind, _, ok := statMark(c); ok && kind == "run" {
			r.testProc, r.marks, r.framed = r.procs[c.pid], true, true
			break
		}
		for _, line := range markers(c) {
			framed := strings.HasPrefix(line, "\x16")
			if kind, _, ok := parseMarker(line, framed); ok && kind == "=== RUN" {
				r.testProc = r.procs[c.pid]
				r.framed = framed
				break
			}
		}
		if r.testProc != nil {
			break
		}
	}
	if r.testProc == nil {
		return
	}
	r.binary(r.testProc.exe)
	for _, p := range r.byTgid {
		for q := p; q != nil; q = q.parent {
			if q == r.testProc {
				p.inTest = true
				break
			}
		}
	}
}

func (r *reducer) leaves() []*node {
	var out []*node
	for _, n := range r.order {
		if !n.running {
			continue
		}
		leaf := true
		for _, c := range n.children {
			if c.running {
				leaf = false
				break
			}
		}
		if leaf {
			out = append(out, n)
		}
	}
	return out
}

func (r *reducer) step(c *call) {
	p := r.procs[c.pid]
	if p == r.testProc && r.marks {
		if kind, name, ok := statMark(c); ok {
			switch kind {
			case "run":
				r.mark("=== RUN", name)
			case "end":
				r.mark("--- PASS:", name)
			}
			return
		}
	} else if p == r.testProc {
		for _, line := range markers(c) {
			if kind, name, ok := parseMarker(line, r.framed); ok {
				r.mark(kind, name)
			}
		}
	}
	switch c.name {
	case "clone", "clone3", "fork", "vfork":
		if child, err := strconv.Atoi(c.ret); err == nil && child > 0 {
			if q := r.byTgid[child]; q != nil && q != p && q.owners == nil && !q.started {
				q.started = true
				if p == r.testProc {
					q.owners = r.leaves()
				} else {
					q.owners = p.owners
				}
			}
		}
		return
	}
	if !p.inTest {
		r.access(c, p, nil)
		return
	}
	owners := p.owners
	if p == r.testProc {
		owners = r.leaves()
	}
	r.access(c, p, owners)
}

func (r *reducer) mark(kind, name string) {
	n := r.nodes[name]
	switch kind {
	case "=== RUN":
		if n != nil {
			r.lose(fmt.Sprintf("the test %s started twice", name))
			return
		}
		var parent *node
		if i := strings.LastIndexByte(name, '/'); i > 0 {
			parent = r.nodes[name[:i]]
		}
		n = newNode(name, parent)
		if parent != nil {
			parent.children = append(parent.children, n)
		}
		r.nodes[name] = n
		r.order = append(r.order, n)
		if !r.framed {
			for _, m := range r.order {
				if m != n && m.parent == parent && m.running && !m.ended {
					r.end(m)
				}
			}
		}
		n.running = true
	case "=== PAUSE":
		if n != nil {
			n.running = false
		}
	case "=== CONT":
		if n != nil {
			n.running = true
		}
	default:
		if n != nil {
			r.end(n)
		}
	}
}

func (r *reducer) end(n *node) {
	n.running = false
	n.ended = true
	for _, c := range n.children {
		if !c.ended {
			r.end(c)
		}
	}
}

func (r *reducer) lose(why string) {
	if r.lost == "" {
		r.lost = why
	}
}

func (r *reducer) access(c *call, p *proc, owners []*node) {
	targets := owners
	if len(targets) == 0 {
		targets = []*node{r.base}
	}
	switch c.name {
	case "execve", "execveat":
		if c.ret == "0" {
			idx := 2
			if c.name == "execveat" {
				idx = 3
			}
			env, ok := c.strings(idx)
			p.env, p.envCut = env, !ok
		}
	case "chdir":
		if path, ok := r.pathArg(c, p, -1, 0); ok && !c.failed() {
			p.cwd = path
		}
		return
	case "fchdir":
		if path, ok := fdPath(c.args[0]); ok && !c.failed() {
			p.cwd = path
		}
		return
	case "write":
		return
	case "connect", "bind", "getsockname":
		r.network(c, owners)
		return
	case "getdents64", "getdents":
		if len(c.args) > 0 {
			if path, ok := fdPath(c.args[0]); ok {
				r.note(targets, path, lookList, false, false)
			}
		}
		return
	}
	dirIdx, pathIdx, how, write, ok := shape(c)
	if !ok {
		return
	}
	path, ok := r.pathArg(c, p, dirIdx, pathIdx)
	if !ok {
		return
	}
	absent := c.errno == "ENOENT" || c.errno == "ENOTDIR"
	if c.failed() {
		r.note(targets, path, lookStat, false, absent)
		return
	}
	if write && (c.name == "open" || c.name == "openat" || c.name == "openat2") && !creates(c) {
		r.note(targets, path, lookRead, false, false)
	}
	r.note(targets, path, how, write, false)
	if write && changesEntries(c) {
		r.entries[filepath.Dir(path)] = true
	}
	if c.name == "rename" || c.name == "renameat" || c.name == "renameat2" || c.name == "link" || c.name == "linkat" {
		to := 1
		toDir := -1
		if c.name != "rename" && c.name != "link" {
			to, toDir = 3, 2
		}
		if dst, ok := r.pathArg(c, p, toDir, to); ok {
			r.note(targets, dst, lookStat, true, false)
			r.entries[filepath.Dir(dst)] = true
		}
	}
}

func creates(c *call) bool {
	flags := strings.Join(c.args, ",")
	return c.name == "creat" || strings.Contains(flags, "O_CREAT") || strings.Contains(flags, "O_TRUNC")
}

func changesEntries(c *call) bool {
	switch c.name {
	case "open", "openat", "openat2", "creat":
		return creates(c)
	case "mkdir", "mkdirat", "rmdir", "unlink", "unlinkat", "rename", "renameat", "renameat2", "link", "linkat",
		"symlink", "symlinkat", "mknod", "mknodat":
		return true
	}
	return false
}

func shape(c *call) (dirIdx, pathIdx int, how look, write, ok bool) {
	switch c.name {
	case "open", "creat":
		return -1, 0, openLook(c, 1), openWrites(c, 1), true
	case "openat":
		return 0, 1, openLook(c, 2), openWrites(c, 2), true
	case "openat2":
		return 0, 1, openLook(c, 2), openWrites(c, 2), true
	case "execve":
		return -1, 0, lookRead, false, true
	case "execveat":
		return 0, 1, lookRead, false, true
	case "lstat", "lstat64", "readlink", "lgetxattr", "llistxattr":
		return -1, 0, lookLstat, false, true
	case "readlinkat":
		return 0, 1, lookLstat, false, true
	case "newfstatat", "fstatat64", "statx", "faccessat2", "name_to_handle_at":
		how := lookStat
		if strings.Contains(strings.Join(c.args[2:], ","), "AT_SYMLINK_NOFOLLOW") {
			how = lookLstat
		}
		return 0, 1, how, false, true
	case "mkdir", "rmdir", "unlink", "truncate", "chmod", "chown", "lchown", "utime", "utimes",
		"mknod", "setxattr", "lsetxattr", "removexattr", "lremovexattr", "rename", "link":
		return -1, 0, lookStat, true, true
	case "symlink":
		return -1, 1, lookStat, true, true
	case "mkdirat", "unlinkat", "fchmodat", "fchmodat2", "fchownat", "utimensat", "futimesat", "mknodat",
		"renameat", "renameat2", "linkat":
		return 0, 1, lookStat, true, true
	case "symlinkat":
		return 1, 2, lookStat, true, true
	}
	if len(c.args) > 0 && strings.HasPrefix(c.args[0], `"`) {
		return -1, 0, lookStat, false, true
	}
	if len(c.args) > 1 && strings.HasPrefix(c.args[1], `"`) && (strings.HasPrefix(c.args[0], "AT_FDCWD") || len(c.args[0]) > 0 && isDigit(c.args[0][0])) {
		return 0, 1, lookStat, false, true
	}
	return 0, 0, 0, false, false
}

func openFlags(c *call, i int) string {
	if i >= len(c.args) {
		return ""
	}
	return c.args[i]
}

func openWrites(c *call, i int) bool {
	if c.name == "creat" {
		return true
	}
	flags := openFlags(c, i)
	return strings.Contains(flags, "O_WRONLY") || strings.Contains(flags, "O_RDWR") || strings.Contains(flags, "O_CREAT") ||
		strings.Contains(flags, "O_TRUNC") || strings.Contains(flags, "O_APPEND")
}

func openLook(c *call, i int) look {
	if strings.Contains(openFlags(c, i), "O_DIRECTORY") || strings.Contains(openFlags(c, i), "O_PATH") {
		return lookStat
	}
	return lookRead
}

func (r *reducer) pathArg(c *call, p *proc, dirIdx, pathIdx int) (string, bool) {
	path, ok := c.str(pathIdx)
	if !ok {
		if pathIdx < len(c.args) && strings.HasPrefix(c.args[pathIdx], `"`) {
			r.lose(fmt.Sprintf("strace cut a path of %s: raise its -s", c.name))
		}
		return "", false
	}
	if path == "" {
		return "", false
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path), true
	}
	dir := p.cwd
	if dirIdx >= 0 && dirIdx < len(c.args) {
		if d, ok := fdPath(c.args[dirIdx]); ok {
			dir = d
		} else if !strings.HasPrefix(c.args[dirIdx], "AT_FDCWD") {
			r.lose(fmt.Sprintf("%s named a path from a directory strace printed no path for: %s", c.name, c.args[dirIdx]))
			return "", false
		}
	}
	if dir == "" {
		r.lose(fmt.Sprintf("%s named %q from an unknown working directory", c.name, path))
		return "", false
	}
	return filepath.Join(dir, path), true
}

type firstLook struct {
	write  bool
	absent bool
}

func (r *reducer) note(targets []*node, path string, how look, write, absent bool) {
	if under(path, kernelDirs...) || strings.HasPrefix(path, MarkDir) {
		return
	}
	if _, seen := r.first[path]; !seen {
		r.first[path] = firstLook{write: write, absent: absent}
	}
	if write {
		r.written[path] = true
	}
	for _, n := range targets {
		if write {
			n.writes[path] = true
			continue
		}
		if prev, ok := n.reads[path]; !ok || how > prev {
			n.reads[path] = how
		}
	}
}

func under(path string, dirs ...string) bool {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if path == d || strings.HasPrefix(path, strings.TrimSuffix(d, "/")+"/") {
			return true
		}
	}
	return false
}

var (
	inetAddr  = regexp.MustCompile(`sin_port=htons\((\d+)\), sin_addr=inet_addr\("([^"]+)"\)`)
	inet6Addr = regexp.MustCompile(`sin6_port=htons\((\d+)\).*inet_pton\(AF_INET6, "([^"]+)"`)
	unixAddr  = regexp.MustCompile(`sun_path=(@?"[^"]*")`)
)

func address(arg string) string {
	switch {
	case strings.Contains(arg, "AF_INET6"):
		if m := inet6Addr.FindStringSubmatch(arg); m != nil {
			return normAddr("[" + m[2] + "]:" + m[1])
		}
	case strings.Contains(arg, "AF_INET"):
		if m := inetAddr.FindStringSubmatch(arg); m != nil {
			return m[2] + ":" + m[1]
		}
	case strings.Contains(arg, "AF_UNIX"):
		if m := unixAddr.FindStringSubmatch(arg); m != nil {
			s, _ := unquote(strings.TrimPrefix(m[1], "@"))
			if strings.HasPrefix(m[1], "@") {
				return "unix:@" + s
			}
			return "unix:" + s
		}
	}
	return ""
}

func normAddr(addr string) string {
	if rest, ok := strings.CutPrefix(addr, "[::ffff:"); ok {
		if host, port, ok := strings.Cut(rest, "]:"); ok && strings.Count(host, ".") == 3 {
			return host + ":" + port
		}
	}
	return addr
}

func (r *reducer) network(c *call, owners []*node) {
	if len(c.args) < 2 {
		return
	}
	addr := address(c.args[1])
	switch {
	case addr == "":
	case c.name == "connect":
		r.connects = append(r.connects, connect{owners: owners, addr: addr})
	case !c.failed():
		r.listens[addr] = true
	}
}

func (r *reducer) records() *Reduced {
	if r.testProc != nil && r.testProc.envCut {
		r.lose("strace did not print the test process's environment in full, so the record cannot hold it")
	}
	env := r.environment()
	r.scratch = nil
	for _, name := range scratchVars {
		if v := env[name]; v != "" && filepath.IsAbs(v) {
			r.scratch = append(r.scratch, filepath.Clean(v))
		}
	}
	envRecord, services := r.envRecord(env)
	temp := env["TMPDIR"]
	if temp == "" {
		temp = "/tmp"
	}
	r.dependence(append([]string{filepath.Clean(temp)}, r.scratch...))
	for _, c := range r.connects {
		targets := c.owners
		if len(targets) == 0 {
			targets = []*node{r.base}
		}
		for _, n := range targets {
			n.addrs[c.addr] = true
		}
	}
	out := &Reduced{Tests: map[string]*Inputs{}}
	out.Base = r.inputs([]*node{r.base}, envRecord, services)
	for _, n := range r.order {
		set := []*node{r.base}
		var walk func(*node)
		walk = func(m *node) {
			set = append(set, m)
			for _, c := range m.children {
				walk(c)
			}
		}
		walk(n)
		for a := n.parent; a != nil; a = a.parent {
			set = append(set, a)
		}
		if !r.framed && n.parent != nil {
			top := n
			for top.parent != nil {
				top = top.parent
			}
			set = []*node{r.base}
			walk(top)
		}
		in := r.inputs(set, envRecord, services)
		if in.Complete && !n.ended {
			in.Complete, in.Reason = false, fmt.Sprintf("the test %s did not finish", n.name)
		}
		out.Tests[n.name] = in
	}
	return out
}

func (r *reducer) environment() map[string]string {
	out := map[string]string{}
	if r.testProc == nil {
		return out
	}
	for _, kv := range r.testProc.env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

var hostPort = regexp.MustCompile(`(\[[0-9a-fA-F:]+\]|[0-9]{1,3}(?:\.[0-9]{1,3}){3}|localhost):([0-9]+)`)

func (r *reducer) envRecord(env map[string]string) ([]Env, map[string]Service) {
	byAddr := map[string]Service{}
	byVar := map[string]string{}
	for _, decl := range strings.Fields(env[ServicesVar]) {
		name, image, ok := strings.Cut(decl, "=")
		if !ok || name == "" || image == "" {
			r.lose(fmt.Sprintf("%s holds %q, which is no NAME=IMAGE", ServicesVar, decl))
			continue
		}
		if path, ok := strings.CutPrefix(image, "file:"); ok {
			if !filepath.IsAbs(path) && r.layout.Runfiles != "" {
				path = filepath.Join(r.layout.Runfiles, filepath.FromSlash(path))
			}
			image = "file:" + strings.TrimPrefix(image, "file:") + "@" + probe(path, lookRead)
		}
		byVar[name] = image
		service := Service{Var: name, Image: image}
		value := env[name]
		for _, m := range hostPort.FindAllStringSubmatch(value, -1) {
			host := m[1]
			if host == "localhost" {
				host = "127.0.0.1"
			}
			byAddr[normAddr(host+":"+m[2])] = service
		}
		for _, field := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '=' || r == '?' }) {
			if filepath.IsAbs(field) {
				byAddr["unix:"+filepath.Clean(field)] = service
			}
		}
	}
	scratch := map[string]string{}
	for _, name := range scratchVars {
		if v := env[name]; v != "" && filepath.IsAbs(v) {
			scratch[filepath.Clean(v)] = name
		}
	}
	var out []Env
	for name, value := range env {
		if _, ok := RunVars[name]; ok {
			continue
		}
		if image, ok := byVar[name]; ok {
			value = "service " + image
		}
		out = append(out, Env{Name: name, Hash: hashString(r.stable(value, scratch))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, byAddr
}

func (r *reducer) stable(value string, scratch map[string]string) string {
	parts := strings.Split(value, string(filepath.ListSeparator))
	for i, part := range parts {
		if !filepath.IsAbs(part) {
			continue
		}
		part = filepath.Clean(part)
		dir := ""
		for d := range scratch {
			if under(part, d) && len(d) > len(dir) {
				dir = d
			}
		}
		if dir != "" {
			parts[i] = "$" + scratch[dir]
		} else {
			parts[i] = r.name(part)
		}
	}
	return strings.Join(parts, string(filepath.ListSeparator))
}

func (r *reducer) dependence(own []string) {
	writers := map[string][]*node{}
	for _, n := range r.order {
		for path := range n.writes {
			if !under(path, own...) {
				writers[path] = append(writers[path], n)
			}
		}
	}
	for _, n := range r.order {
		paths := make([]string, 0, len(n.reads)+len(n.writes))
		for path := range n.reads {
			paths = append(paths, path)
		}
		for path := range n.writes {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			for _, w := range writers[path] {
				if w != n && !related(w, n) {
					r.lose(fmt.Sprintf("the tests of this binary depend on each other: %s looked at %s, which %s wrote", n.name, path, w.name))
					return
				}
			}
		}
	}
}

func related(a, b *node) bool {
	for x := a; x != nil; x = x.parent {
		if x == b {
			return true
		}
	}
	for x := b; x != nil; x = x.parent {
		if x == a {
			return true
		}
	}
	return false
}

func (r *reducer) inputs(set []*node, env []Env, services map[string]Service) *Inputs {
	in := &Inputs{Format: Format, Complete: true, Env: env}
	reads := map[string]look{}
	writes := map[string]bool{}
	addrs := map[string]bool{}
	for _, n := range set {
		for path, how := range n.reads {
			if prev, ok := reads[path]; !ok || how > prev {
				reads[path] = how
			}
		}
		for path := range n.writes {
			writes[path] = true
		}
		for addr := range n.addrs {
			addrs[addr] = true
		}
	}
	for _, path := range sortedKeys(reads) {
		first := r.first[path]
		how := reads[path]
		state := ""
		switch {
		case under(path, r.scratch...) || first.write || r.binaries[path]:
			continue
		case first.absent:
			state = "absent"
		case r.written[path] || how == lookList && r.entries[path]:
			in.fail(fmt.Sprintf("the run changed %s after a test looked at it, so what the test found is unknown", path))
			continue
		default:
			state = r.probe(path, how)
		}
		in.Files = append(in.Files, File{Path: r.name(path), State: state})
	}
	for _, path := range sortedKeys(writes) {
		if !under(path, r.scratch...) {
			in.Effects = append(in.Effects, r.name(path))
		}
	}
	for _, addr := range sortedKeys(addrs) {
		if r.listens[addr] || r.listensAny(addr) {
			continue
		}
		s, ok := services[addr]
		if !ok {
			in.fail(fmt.Sprintf("a test connected to %s, which no process of the run listens on and no declared service names", addr))
			continue
		}
		in.Services = append(in.Services, s)
	}
	if r.lost != "" {
		in.fail(r.lost)
	}
	in.sort()
	return in
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (r *reducer) probe(path string, how look) string {
	key := fmt.Sprintf("%d %s", how, path)
	if state, ok := r.probes[key]; ok {
		return state
	}
	state := probe(path, how)
	r.probes[key] = state
	return state
}

func (r *reducer) listensAny(addr string) bool {
	i := strings.LastIndexByte(addr, ':')
	if i < 0 || strings.HasPrefix(addr, "unix:") {
		return false
	}
	port := addr[i:]
	return r.listens["0.0.0.0"+port] || r.listens["[::]"+port]
}

func (in *Inputs) fail(why string) {
	if in.Complete {
		in.Complete = false
		in.Reason = why
	}
}

func (r *reducer) name(path string) string {
	if name, ok := r.names[path]; ok {
		return name
	}
	name := path
	if r.rootDirs == nil {
		r.rootDirs, r.runDirs = roots(r.layout.Root), roots(r.layout.Runfiles)
	}
	for _, root := range r.rootDirs {
		if rel, ok := relative(root, path); ok {
			name = rel
			break
		}
	}
	if name == path {
		for _, rf := range r.runDirs {
			if rel, ok := relative(rf, path); ok && rel != "." {
				name = "@" + rel
				break
			}
		}
	}
	r.names[path] = name
	return name
}

func roots(dir string) []string {
	if dir == "" {
		return nil
	}
	out := []string{filepath.Clean(dir)}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != out[0] {
		out = append(out, real)
	}
	return out
}

func relative(root, path string) (string, bool) {
	if path == root {
		return ".", true
	}
	rest, ok := strings.CutPrefix(path, root+"/")
	if !ok {
		return "", false
	}
	return rest, true
}

func hashString(s string) string {
	return store.Key("env", s)
}
