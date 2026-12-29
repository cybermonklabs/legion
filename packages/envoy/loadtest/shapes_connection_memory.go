package main

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// shapeConnectionMemory is what one of Dispatch's database sessions took of a run's instance. It gates nothing.
// SplitGivesMiB sets the two figures of the run that split them against this run's own sessions, and SplitOfDrop
// that against the drop this run measured: 1 where both hold.
type shapeConnectionMemory struct {
	connectionMemory
	Unread        string   `json:"unread,omitempty"`
	SplitGivesMiB *float64 `json:"split_gives_mib,omitempty"`
	SplitOfDrop   *float64 `json:"split_of_drop,omitempty"`
}

func readShapeConnectionMemory(dir string) *shapeConnectionMemory {
	f, found, err := readWrittenFile[connectionMemory](filepath.Join(dir, connectionMemoryFile), "a connection-memory output")
	m := &shapeConnectionMemory{connectionMemory: f}
	switch {
	case err != nil:
		m = &shapeConnectionMemory{Unread: err.Error()}
	case !found:
		m.Unread = "the run holds no " + connectionMemoryFile
	}
	if m.HugePages != nil {
		return m
	}
	states, _, err := readStepFile[connectionMemoryStates](filepath.Join(dir, connectionMemoryStatesFile), "states", "the states of the sessions' memory", true)
	switch {
	case err != nil:
		m.HugePages = &hugePages{Error: err.Error()}
	case states.HugePages == nil:
		m.HugePages = &hugePages{Error: "the run recorded none"}
	default:
		m.HugePages = states.HugePages
	}
	return m
}

type namedShapeRun struct {
	name string
	run  *shapeRun
}

func (s *shapesSummary) everyRun() []namedShapeRun {
	var out []namedShapeRun
	for i := range s.Shapes {
		for k := range s.Shapes[i].Runs {
			out = append(out, namedShapeRun{s.Shapes[i].Name, &s.Shapes[i].Runs[k]})
		}
	}
	for i := range s.Controls {
		out = append(out, namedShapeRun{s.Controls[i].Name, &s.Controls[i].shapeRun})
	}
	return out
}

func (s *shapesSummary) checkConnectionMemory() {
	runs := s.everyRun()
	i := slices.IndexFunc(runs, func(r namedShapeRun) bool {
		m := r.run.ConnectionMemory
		return m != nil && m.Split != nil && m.Split.SharedMiB != nil && m.Split.OtherMiB != nil
	})
	if i < 0 {
		return
	}
	split := runs[i].run.ConnectionMemory.Split
	for _, r := range runs {
		m := r.run.ConnectionMemory
		if m == nil || m.Hour == nil || m.Hour.Group != split.Group {
			continue
		}
		shared := m.Hour.Pools[split.Group]
		m.SplitGivesMiB = new(float64(shared)**split.SharedMiB + float64(m.Hour.Sessions-shared)**split.OtherMiB)
		if m.Hour.DropMiB != nil {
			m.SplitOfDrop = new(*m.SplitGivesMiB / *m.Hour.DropMiB)
		}
	}
}

func writeShapeConnectionMemory(b *strings.Builder, sum shapesSummary) {
	number := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.0f", *v)
	}
	whys := func(whys ...string) string {
		return cmp.Or(strings.Join(slices.Compact(slices.DeleteFunc(whys, func(w string) bool { return w == "" })), "; "), "-")
	}
	b.WriteString("\n## Memory of Dispatch's database sessions at the end of each measured hour\n\n" +
		"What the instance's memory in use fell by once Dispatch's servers had stopped, over their sessions as the hour ended, and the operating system's file cache at the hour's last sample. " +
		"Huge pages is the instance's huge_pages_status: without them the page tables of each session are part of what one session takes. " +
		"The last figure sets what the split below gives for the run's own sessions over the drop it measured. It changes no verdict.\n\n" +
		"| Shape | Run | Sessions | By pool | MiB for one | Huge pages | File cache, GiB (share) | The split gives, of the drop, MiB | Why |\n| --- | --- | ---: | --- | ---: | --- | ---: | --- | --- |\n")
	runs := sum.everyRun()
	for _, r := range runs {
		m := r.run.ConnectionMemory
		if m == nil {
			continue
		}
		sessions, pools, each, cache, check, why := "-", "-", "-", "-", "-", []string{m.Unread}
		switch h := m.Hour; {
		case h != nil:
			var byPool []string
			for _, pool := range slices.Sorted(maps.Keys(h.Pools)) {
				byPool = append(byPool, fmt.Sprintf("%s %d", pool, h.Pools[pool]))
			}
			sessions, pools, each = strconv.Itoa(h.Sessions), strings.Join(byPool, ", "), number(h.MiB)
			if c := h.FileCache; c != nil {
				cache = fmt.Sprintf("%.1f (%.2f)", c.GiB, c.Share)
			}
			if m.SplitOfDrop != nil {
				check = fmt.Sprintf("%.0f of %.0f (%.2f)", *m.SplitGivesMiB, *h.DropMiB, *m.SplitOfDrop)
			}
			why = append(why, h.Why, h.FileCacheWhy)
		case m.Unread == "":
			why = append(why, "the run holds no count of its sessions")
		}
		status := cmp.Or(m.HugePages.Status, "-")
		if m.HugePages.Status == "" {
			why = append(why, "huge_pages_status unread: "+m.HugePages.Error)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", r.name, r.run.Dir, sessions, pools, each, status, cache, check, whys(why...))
	}
	b.WriteString("\n### A session of the shared pool and one of the others\n\n" +
		"From the run with --connection-memory-split, which ended the shared pool's sessions in a step of its own. Fresh shared sessions hide some of that drop, so the figure for one is a little low: at most takes each fresh one for a session of the others. " +
		"An unnamed group holds the shared pool and each other pool the server gives no name.\n\n" +
		"| Shape | Run | Ended | MiB for one | At most | Fresh | Others | MiB for one other | MiB for one of all | Why |\n| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for _, r := range runs {
		if m := r.run.ConnectionMemory; m != nil && m.Split != nil {
			p := m.Split
			fmt.Fprintf(b, "| %s | %s | %s %d | %s | %s | %d | %d | %s | %s | %s |\n", r.name, r.run.Dir, p.Group, p.SharedEnded, number(p.SharedMiB), number(p.SharedMiBAtMost),
				p.SharedFresh, p.OtherSessions, number(p.OtherMiB), number(p.MiB), whys(p.SharedWhy, p.OtherWhy, p.Why))
		}
	}
}
