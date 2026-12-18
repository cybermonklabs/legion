//go:build linux

package storetest

import (
	"errors"
	"fmt"
	"io/fs"
	"math/bits"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// xidDropParkedOnAClocksLock reports whether a goroutine is parked on a sync.Mutex inside
// xidDropThreadClock, read off a dump of every goroutine's stack: a goroutine parked on a mutex is
// headed [sync.Mutex.Lock] there.
func xidDropParkedOnAClocksLock() bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	for _, goroutine := range strings.Split(string(buf), "\n\n") {
		header, _, _ := strings.Cut(goroutine, "\n")
		if strings.Contains(header, "[sync.Mutex.Lock") && strings.Contains(goroutine, "storetest.xidDropThreadClock(") {
			return true
		}
	}
	return false
}

// Where /sys/devices/system/node/has_memory lists the nodes with memory, the restore subtest
// prefers the lowest node the thread may use that has memory, since set_mempolicy answers EINVAL
// to a preferred node outside the thread's cpuset or without memory (mpol_set_nodemask). A file
// that is not a list of nodes fails the test.
func TestTheRestoreSubtestPrefersTheLowestNodeTheThreadMayUseThatHasMemory(t *testing.T) {
	for _, c := range []struct {
		name      string
		allowed   [16]uint64
		hasMemory string
		node      int
		found     bool
	}{
		{"the thread may use node 1 alone", xidNodes(1), "0-1\n", 1, true},
		{"node 1 alone has memory", xidNodes(0, 1), "1\n", 1, true},
		{"the lowest of the nodes in both", xidNodes(0, 1), "0-1\n", 0, true},
		{"the node in both, the lowest of neither", xidNodes(1, 2), "0,2\n", 2, true},
		{"no node the thread may use has memory", xidNodes(0), "1\n", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hasMemory, absent, err := xidNodesWithMemory([]byte(c.hasMemory), nil)
			if err != nil || absent {
				t.Fatalf("read %q as nodes %s, absent %v: %v", c.hasMemory, xidNodesText(hasMemory), absent, err)
			}
			if node, found := xidPreferredNode(c.allowed, hasMemory); node != c.node || found != c.found {
				t.Errorf("the choice is node %d (found %v), want node %d (found %v)", node, found, c.node, c.found)
			}
		})
	}
	for _, text := range []string{"0-x\n", "x\n", "2-1\n", "1024\n"} {
		if hasMemory, _, err := xidNodesWithMemory([]byte(text), nil); err == nil {
			t.Errorf("a has_memory file reading %q, which is not a list of nodes this test reads, was read as nodes %s", text, xidNodesText(hasMemory))
		}
	}
}

// Where /sys/devices/system/node/has_memory does not exist, as under gVisor, which has no
// /sys/devices/system/node, nothing names the nodes with memory, so the restore subtest asks the
// kernel: it tries each node the thread may use, lowest first, and takes the first the kernel
// accepts. EINVAL, the kernel's answer to a node without memory, passes a node over; any other
// answer ends the search.
func TestWithoutHasMemoryTheRestoreSubtestTakesTheFirstNodeTheKernelAccepts(t *testing.T) {
	if _, absent, err := xidNodesWithMemory(nil, &fs.PathError{Op: "open", Path: xidHasMemoryPath, Err: unix.ENOENT}); !absent || err != nil {
		t.Fatalf("a has_memory file that does not exist reads as absent %v, %v; want absent", absent, err)
	}
	for _, c := range []struct {
		name    string
		allowed [16]uint64
		kernel  map[int]unix.Errno
		tried   []int
		node    int
		found   bool
		errno   unix.Errno
		answers int
	}{
		{"the kernel takes the lowest node", xidNodes(0, 1), map[int]unix.Errno{}, []int{0}, 0, true, 0, 0},
		{"node 0 has no memory", xidNodes(0, 1, 2), map[int]unix.Errno{0: unix.EINVAL}, []int{0, 1}, 1, true, 0, 1},
		{"no node has memory", xidNodes(0, 1), map[int]unix.Errno{0: unix.EINVAL, 1: unix.EINVAL}, []int{0, 1}, 0, false, 0, 2},
		{"the kernel refuses the call", xidNodes(0, 1), map[int]unix.Errno{0: unix.EPERM}, []int{0}, 0, false, unix.EPERM, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var tried []int
			node, found, answers, errno := xidFirstAcceptedNode(c.allowed, func(node int) unix.Errno {
				tried = append(tried, node)
				return c.kernel[node]
			})
			if node != c.node || found != c.found || errno != c.errno || !slices.Equal(tried, c.tried) {
				stopped := func(errno unix.Errno) string {
					if errno == 0 {
						return "no error"
					}
					return errno.Error()
				}
				t.Errorf("node %d (found %v, %s) after trying %v, want node %d (found %v, %s) after trying %v", node, found, stopped(errno), tried, c.node, c.found, stopped(c.errno), c.tried)
			}
			if len(answers) != c.answers {
				t.Errorf("the answers named are %q, want %d, one for each node passed over", answers, c.answers)
			}
		})
	}
}

// xidNodes is the node mask of the nodes listed.
func xidNodes(list ...int) (mask [16]uint64) {
	for _, node := range list {
		mask[node/64] |= 1 << (node % 64)
	}
	return mask
}

// The memory policy modes and the flag the NUMA tests use (include/uapi/linux/mempolicy.h).
// xidTestMempolicyLocal is MPOL_LOCAL, 4 in the kernel's header, the test's own beside the rig's
// xidMempolicyLocal: the test's own calls use it, so a wrong constant in the holds cannot agree
// with itself.
const (
	xidMempolicyPreferred   = 1
	xidTestMempolicyLocal   = 4
	xidMempolicyMemsAllowed = 1 << 2
)

// xidHasMemoryPath lists the NUMA nodes with memory.
const xidHasMemoryPath = "/sys/devices/system/node/has_memory"

// xidPolicy is a memory policy as get_mempolicy reports it: its mode and its nodes.
type xidPolicy struct {
	mode  int
	nodes [16]uint64
}

func (p xidPolicy) String() string {
	return fmt.Sprintf("mode %d with nodes %s", p.mode, xidNodesText(p.nodes))
}

// xidGetPolicy is the memory policy get_mempolicy reports with flags: the calling thread's, the
// mapping address lies in with MPOL_F_ADDR, or the nodes the thread may use, in nodes, with
// MPOL_F_MEMS_ALLOWED.
func xidGetPolicy(address unsafe.Pointer, flags uintptr) (p xidPolicy, errno unix.Errno) {
	_, _, errno = unix.Syscall6(unix.SYS_GET_MEMPOLICY, uintptr(unsafe.Pointer(&p.mode)),
		uintptr(unsafe.Pointer(&p.nodes[0])), uintptr(len(p.nodes)*64), uintptr(address), flags, 0)
	return p, errno
}

// xidPreferredNode is the lowest node both in allowed, the nodes the thread may use, and in
// hasMemory, the nodes with memory: set_mempolicy takes a preferred node only from both. found is
// false where no node is in both.
func xidPreferredNode(allowed, hasMemory [16]uint64) (node int, found bool) {
	for word := range allowed {
		if both := allowed[word] & hasMemory[word]; both != 0 {
			return word*64 + bits.TrailingZeros64(both), true
		}
	}
	return 0, false
}

// xidFirstAcceptedNode is the lowest node of allowed that try accepts (answers 0), trying them in
// order. A node try answers EINVAL for, the kernel's answer to a preferred node without memory, is
// passed over, and answers names it with that answer. Any other answer ends the search: errno is
// that answer, and node the node it was for.
func xidFirstAcceptedNode(allowed [16]uint64, try func(node int) unix.Errno) (node int, found bool, answers []string, errno unix.Errno) {
	for node = range len(allowed) * 64 {
		if allowed[node/64]&(1<<(node%64)) == 0 {
			continue
		}
		switch errno = try(node); errno {
		case 0:
			return node, true, answers, 0
		case unix.EINVAL:
			answers = append(answers, fmt.Sprintf("node %d: %v", node, errno))
		default:
			return node, false, answers, errno
		}
	}
	return 0, false, answers, 0
}

// xidNodesWithMemory is the set of nodes with memory, from what reading xidHasMemoryPath gave: its
// text and its error. absent says the file does not exist (gVisor has no
// /sys/devices/system/node). A file that is there but cannot be read, or is not a list of nodes,
// is an error.
func xidNodesWithMemory(text []byte, readErr error) (hasMemory [16]uint64, absent bool, err error) {
	if errors.Is(readErr, fs.ErrNotExist) {
		return hasMemory, true, nil
	}
	if readErr != nil {
		return hasMemory, false, readErr
	}
	for _, part := range strings.Split(strings.TrimSpace(string(text)), ",") {
		if part == "" {
			continue
		}
		first, last, isRange := strings.Cut(part, "-")
		from, err := strconv.Atoi(first)
		to := from
		if err == nil && isRange {
			to, err = strconv.Atoi(last)
		}
		if err != nil || from < 0 || to < from || to >= len(hasMemory)*64 {
			return hasMemory, false, fmt.Errorf("read %s, %q, as a list of nodes", xidHasMemoryPath, text)
		}
		for node := from; node <= to; node++ {
			hasMemory[node/64] |= 1 << (node % 64)
		}
	}
	return hasMemory, false, nil
}

// xidNodesText names the nodes of a mask, as "{0,2}".
func xidNodesText(mask [16]uint64) string {
	var named []string
	for node := range len(mask) * 64 {
		if mask[node/64]&(1<<(node%64)) != 0 {
			named = append(named, strconv.Itoa(node))
		}
	}
	return "{" + strings.Join(named, ",") + "}"
}

// xidNUMABalancingFromFiles reads whether the kernel balances memory across NUMA nodes apart from
// the rig's detector (xidNUMABalancing): kernel.numa_balancing set to anything but 0, and more than
// one node directory under /sys/devices/system/node, counted rather than read off the online list
// as the detector reads it. It is a variable so that a scratch forcing can read balancing as on, as
// this change's controls did on their own branches; no code in this tree replaces it.
var xidNUMABalancingFromFiles = func() bool {
	setting, err := os.ReadFile("/proc/sys/kernel/numa_balancing")
	if err != nil || strings.TrimSpace(string(setting)) == "0" {
		return false
	}
	entries, err := os.ReadDir("/sys/devices/system/node")
	if err != nil {
		return false
	}
	nodes := 0
	for _, entry := range entries {
		if number, ok := strings.CutPrefix(entry.Name(), "node"); ok {
			if _, err := strconv.Atoi(number); err == nil {
				nodes++
			}
		}
	}
	return nodes > 1
}

// xidMempolicyRefusal asks the kernel whether it refuses the thread hold's memory-policy calls,
// get_mempolicy then set_mempolicy, the latter putting back the mode the former read, so the
// calling thread's policy is left as it was. A refusal is EPERM, as a seccomp profile answers
// without CAP_SYS_NICE, or ENOSYS, as a kernel built without NUMA answers; any other answer is
// not one. answer names what the kernel answered. The same test of a refusal is written out at
// each of this file's other reads of one: the restore subtest's two calls, xidLocalPolicy,
// threadMempolicy, the memory test's own mbind and mappingMempolicy, as the memory hold writes it
// at its mbind; a change of what counts as a refusal changes every one of them.
func xidMempolicyRefusal() (refused bool, answer string) {
	isRefusal := func(errno unix.Errno) bool { return errno == unix.EPERM || errno == unix.ENOSYS }
	policy, errno := xidGetPolicy(nil, 0)
	if errno != 0 {
		return isRefusal(errno), fmt.Sprintf("get_mempolicy answered %v", errno)
	}
	if errno = policy.set(); errno != 0 {
		return isRefusal(errno), fmt.Sprintf("get_mempolicy succeeded, and set_mempolicy of the mode it read answered %v", errno)
	}
	return false, "get_mempolicy and set_mempolicy both succeeded"
}
