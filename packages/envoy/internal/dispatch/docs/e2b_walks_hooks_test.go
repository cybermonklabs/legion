//go:build testhooks

package docs

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestE2bWhoWalks(t *testing.T) {
	var markdown strings.Builder
	for section := range 430 {
		fmt.Fprintf(&markdown, "## Section %[1]d\n\nParagraph %[1]d says **what** it says.\n\n- item %[1]d one\n- item %[1]d two\n\n", section)
		if section%10 == 0 {
			fmt.Fprintf(&markdown, ":::ask{#ask-%[1]d urgency=\"med\" multiple=\"false\"}\nQuestion %[1]d?\n\n- one: First.\n- two: Second.\n:::\n\n", section)
		}
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown.String())
	nodes := 0
	pmdoc.Walk(liveTree(t, service, artifactID), func(*pmdoc.Node) bool { nodes++; return true })
	var mutex sync.Mutex
	counts := map[string]int{}
	stop := pmdoc.CountTreeWorkForTest(func(n int) {
		pcs := make([]uintptr, 64)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
		var chain []string
		last := ""
		for {
			frame, more := frames.Next()
			name := frame.Function[strings.LastIndex(frame.Function, "/")+1:]
			if name != last && !strings.Contains(name, "walk") && !strings.Contains(name, "countTreeWork") {
				chain = append(chain, name)
			}
			last = name
			if !more || len(chain) == 60 {
				break
			}
		}
		kept := make([]string, 0, 6)
		for _, name := range chain {
			if len(kept) > 0 && kept[len(kept)-1] == name {
				continue
			}
			if kept = append(kept, name); len(kept) == 6 {
				break
			}
		}
		mutex.Lock()
		counts[strings.Join(kept, " < ")] += n
		mutex.Unlock()
	})
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Paragraph 200 says", With: "Paragraph 200 said"}}, model.Actor{Kind: "session", ID: "writer"}, nil)
	stop()
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return counts[names[i]] > counts[names[j]] })
	for _, name := range names {
		if times := float64(counts[name]) / float64(nodes); times > 0.02 {
			fmt.Printf("WALK %.2f %s\n", times, name)
		}
	}
}
