package testwait

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const stackBound = 64 << 10

var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

type Wait struct {
	What           string
	Began, End     time.Time
	EndDescription string
	GaveUp         time.Time
}

func DeadlineLess(spare time.Duration) string {
	return "the test binary's deadline less " + spare.String()
}

type waited struct {
	test, what string
	duration   time.Duration
}

var binary struct {
	sync.Mutex
	longest       *waited
	stacksPrinted bool
}

var processStart = time.Now()

func inBubble(began time.Time) bool { return began.Before(processStart) }

func longer(a, b *waited) *waited {
	if a == nil || (b != nil && b.duration > a.duration) {
		return b
	}
	return a
}

func record(c *waited) {
	binary.Lock()
	binary.longest = longer(binary.longest, c)
	binary.Unlock()
}

func diagnostics(t testing.TB, wait Wait, when string) (string, bool) {
	gaveUp := wait.GaveUp
	if gaveUp.IsZero() {
		gaveUp = time.Now()
	}
	duration := gaveUp.Sub(wait.Began)
	if when == "" {
		when = "as the wait gave up"
	}
	spent := !wait.Began.Before(wait.End) && !inBubble(wait.Began)
	if !spent {
		binary.Lock()
		candidate := waited{duration: duration}
		if !inBubble(wait.Began) && longer(binary.longest, &candidate) == &candidate {
			binary.longest = &waited{test: t.Name(), what: oneLine.Replace(wait.What), duration: duration}
		}
		binary.stacksPrinted = true
		binary.Unlock()
		return dumpStacks(t.Name(), when), true
	}

	late := wait.Began.Sub(wait.End)
	ended := endedBounds()
	binary.Lock()
	binary.longest = longer(binary.longest, ended)
	cause := binary.longest
	first := !binary.stacksPrinted
	binary.stacksPrinted = true
	binary.Unlock()
	line := fmt.Sprintf("testwait: %s: this give-up is collateral: it began %s after %s and waited %s; ",
		t.Name(), late.Round(time.Millisecond), wait.EndDescription, duration.Round(time.Millisecond))
	if cause == nil {
		line += "no completed testwait give-up is recorded yet\n"
	} else {
		line += fmt.Sprintf("the longest completed testwait give-up recorded so far waited %s: %s, waiting for %s\n",
			cause.duration.Round(time.Millisecond), cause.test, cause.what)
	}
	if !first {
		return line, false
	}
	return line + dumpStacks(t.Name(), when), true
}

func traces() []string {
	dump := make([]byte, 1<<20)
	for {
		n := runtime.Stack(dump, true)
		if n < len(dump) {
			return strings.Split(strings.TrimRight(string(dump[:n]), "\n"), "\n\n")
		}
		dump = make([]byte, 2*len(dump))
	}
}

func printStacks(t testing.TB, stacks string) {
	_, _ = io.WriteString(t.Output(), stacks)
}

// Diagnose prints a wait's bounded goroutine diagnostics without failing or ending the test.
func Diagnose(t testing.TB, wait Wait) {
	t.Helper()
	markExplicit(t)
	stacks, _ := diagnostics(t, wait, "")
	printStacks(t, stacks)
}

func Fail(t testing.TB, text string, wait Wait) {
	t.Helper()
	defer func() {
		if t.Failed() {
			Diagnose(t, wait)
		}
	}()
	t.Fatalf("%s", text)
}

type owner int

const (
	ownedByWait owner = iota
	ownedByTest
	ownedByNone
	ownedByBinary
	ownedByOtherTest
)

type goroutine struct {
	id      int
	creator int
	trace   string
	test    bool
	runner  bool
	owner   owner
}

var (
	traceHeader  = regexp.MustCompile(`^goroutine (\d+) \[([^\]]*)\](?: \{.*\})?:$`)
	traceCreator = regexp.MustCompile(`^created by (.*) in goroutine (\d+)$`)
	waitedFor    = regexp.MustCompile(`, \d+ minutes?`)
	frameArgs    = regexp.MustCompile(`\([^()]*\)$`)
	frameOffset  = regexp.MustCompile(` \+0x[0-9a-f]+$`)
)

func readTrace(trace string) *goroutine {
	g := &goroutine{trace: strings.TrimRight(trace, "\n")}
	lines := strings.Split(g.trace, "\n")
	if header := traceHeader.FindStringSubmatch(lines[0]); header != nil {
		g.id, _ = strconv.Atoi(header[1])
		lines = lines[1:]
	}
	creatorRead := false
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "testing.tRunner("):
			g.test = true
		case strings.HasPrefix(line, "testing.runTests("):
			g.runner = true
		}
		if !creatorRead && strings.HasPrefix(line, "created by ") {
			if created := traceCreator.FindStringSubmatch(line); created != nil {
				g.creator, _ = strconv.Atoi(created[2])
				creatorRead = true
			}
		}
	}
	g.test = g.test && !g.runner
	return g
}

func (g *goroutine) stackKey() string {
	lines := strings.Split(g.trace, "\n")
	key := make([]string, 0, len(lines))
	if header := traceHeader.FindStringSubmatch(lines[0]); header != nil {
		key = append(key, waitedFor.ReplaceAllString(header[2], ""))
		lines = lines[1:]
	}
	for _, line := range lines {
		if created := traceCreator.FindStringSubmatch(line); created != nil {
			line = "created by " + created[1]
		}
		key = append(key, frameOffset.ReplaceAllString(frameArgs.ReplaceAllString(line, "()"), ""))
	}
	return strings.Join(key, "\n")
}

func (g *goroutine) differingFrames(shared []string) string {
	lines := strings.Split(g.trace, "\n")
	var out strings.Builder
	out.WriteString(lines[0])
	out.WriteByte('\n')
	for i, line := range lines[1:] {
		if frameArgs.MatchString(line) && (i+1 >= len(shared) || line != shared[i+1]) {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func ownTraces(traces []string) []*goroutine {
	goroutines := make([]*goroutine, 0, len(traces))
	byID := make(map[int]*goroutine, len(traces))
	for _, trace := range traces {
		g := readTrace(trace)
		goroutines = append(goroutines, g)
		if g.id != 0 {
			byID[g.id] = g
		}
	}
	test := goroutines[0]
	for range len(goroutines) {
		parent, running := byID[test.creator]
		if !running || parent.runner || (test.test && !parent.test) {
			break
		}
		test = parent
	}
	for _, g := range goroutines[1:] {
		g.owner = ownerOf(g, test, byID)
	}
	return goroutines
}

func ownerOf(g, test *goroutine, byID map[int]*goroutine) owner {
	other, at := false, g
	for range len(byID) + 1 {
		if at == test {
			return ownedByTest
		}
		other = other || at.test
		parent, running := byID[at.creator]
		if !running {
			break
		}
		at = parent
	}
	switch {
	case other:
		return ownedByOtherTest
	case at.creator == 0 && at.id != 0:
		return ownedByBinary
	default:
		return ownedByNone
	}
}

type stackGroup struct {
	owner      owner
	goroutines []*goroutine
}

type groupKey struct {
	owner owner
	stack string
}

const groupIDs = 20

func dumpStacks(name, when string) string {
	return dumpTraces(name, when, traces())
}

func dumpTraces(name, when string, trace []string) string {
	goroutines := ownTraces(trace)
	counts := map[owner]int{}
	var groups []*stackGroup
	index := map[groupKey]*stackGroup{}
	for _, g := range goroutines[1:] {
		counts[g.owner]++
		if g.owner == ownedByOtherTest {
			continue
		}
		key := groupKey{owner: g.owner, stack: g.stackKey()}
		group, ok := index[key]
		if !ok {
			group = &stackGroup{owner: g.owner}
			index[key] = group
			groups = append(groups, group)
		}
		group.goroutines = append(group.goroutines, g)
	}
	slices.SortStableFunc(groups, func(a, b *stackGroup) int { return cmp.Compare(a.owner, b.owner) })

	var out strings.Builder
	fmt.Fprintf(&out, "testwait: %s: the goroutine stacks %s: %d goroutines: the waiting one, %d this test started, %d whose creator is no longer running, %d of the test binary, and %d other running tests started, which are not printed\n",
		name, when, len(goroutines), counts[ownedByTest], counts[ownedByNone], counts[ownedByBinary], counts[ownedByOtherTest])
	out.WriteString(goroutines[0].trace)
	out.WriteString("\n\n")
	printed, printedGoroutines, size := 1, 1, 0
	cutGroups, cutGoroutines := 0, 0
	for i, group := range groups {
		header := ""
		if n := len(group.goroutines); n > 1 {
			ids := make([]string, 0, min(n, groupIDs))
			for _, g := range group.goroutines[:min(n, groupIDs)] {
				ids = append(ids, strconv.Itoa(g.id))
			}
			more := ""
			if n > groupIDs {
				more = fmt.Sprintf(" and %d more", n-groupIDs)
			}
			header = fmt.Sprintf("testwait: the stack below is that of %d goroutines: %s%s\n", n, strings.Join(ids, " "), more)
			var identities strings.Builder
			identities.WriteString("testwait: additional goroutine headers and differing frame arguments, as reported by the runtime:\n")
			shared := strings.Split(group.goroutines[0].trace, "\n")
			for _, g := range group.goroutines[1:] {
				identities.WriteString(g.differingFrames(shared))
			}
			header += identities.String()
		}
		stack := group.goroutines[0].trace
		length := len(header) + len(stack) + len("\n\n")
		if size+length > stackBound {
			cutGroups = len(groups) - i
			for _, cut := range groups[i:] {
				cutGoroutines += len(cut.goroutines)
			}
			break
		}
		out.WriteString(header)
		out.WriteString(stack)
		out.WriteString("\n\n")
		size += length
		printed++
		printedGoroutines += len(group.goroutines)
	}
	fmt.Fprintf(&out, "testwait: %s: end of the goroutine stacks: %d stacks of %d goroutines printed, %d bytes after the waiting one's; %d stacks of %d goroutines not printed, past the %d KiB bound\n",
		name, printed, printedGoroutines, size, cutGroups, cutGoroutines, stackBound>>10)
	return out.String()
}
