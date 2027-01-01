//go:build !race && testhooks

package documents_test

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const wallSample = 4 * time.Millisecond

var wallPlace = regexp.MustCompile(`/([^/]+\.go):(\d+)`)

type wallProfile struct {
	samples int
	edit    map[string]int
	others  map[string]int
}

func newWallProfile() *wallProfile {
	return &wallProfile{edit: map[string]int{}, others: map[string]int{}}
}

func (w *wallProfile) sample() (stop func()) {
	ended, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(wallSample)
		defer tick.Stop()
		buffer := make([]byte, 8<<20)
		for {
			select {
			case <-ended:
				return
			case <-tick.C:
				w.add(string(buffer[:runtime.Stack(buffer, true)]))
			}
		}
	}()
	return func() { close(ended); <-done }
}

func (w *wallProfile) add(stacks string) {
	seen := false
	for _, goroutine := range strings.Split(stacks, "\n\n") {
		head, frames, _ := strings.Cut(goroutine, "\n")
		state := strings.Trim(head[strings.Index(head, "[")+1:], "]:")
		state, _, _ = strings.Cut(state, ",")
		var path []string
		lines := strings.Split(frames, "\n")
		for at := 0; at+1 < len(lines); at += 2 {
			name, place := lines[at], wallPlace.FindStringSubmatch(lines[at+1])
			own := strings.HasPrefix(name, "github.com/sjawhar/envoy/internal/dispatch/") || strings.HasPrefix(name, "github.com/reearth/ygo/") || strings.HasPrefix(name, "github.com/cybermonklabs/ygo/")
			if !own || place == nil || strings.Contains(place[1], "_test.go") {
				continue
			}
			name = name[strings.LastIndex(name, "/")+1:]
			if call := strings.LastIndex(name, "("); call > 0 {
				name = name[:call]
			}
			path = append(path, name+":"+place[2])
		}
		if len(path) == 0 {
			continue
		}
		if strings.Contains(frames, "docs.(*Service).ApplyOps") {
			seen = true
			through := slices.IndexFunc(path, func(frame string) bool { return strings.Contains(frame, "ApplyOps") })
			w.edit[state+" "+strings.Join(path[:min(through, 9)], " < ")]++
			continue
		}
		w.others[state+" "+strings.Join(path[:min(len(path), 4)], " < ")]++
	}
	if seen {
		w.samples++
	}
}

func (w *wallProfile) print(cell editCell) {
	fmt.Printf("WALL %s samples=%d of %s each\n", cell, w.samples, wallSample)
	for _, part := range []struct {
		name   string
		counts map[string]int
		most   int
	}{{"EDIT", w.edit, 45}, {"OTHER", w.others, 25}} {
		keys := slices.SortedFunc(maps.Keys(part.counts), func(a, b string) int { return cmp.Compare(part.counts[b], part.counts[a]) })
		for _, key := range keys[:min(len(keys), part.most)] {
			fmt.Printf("WALL-%s %d %s\n", part.name, part.counts[key], key)
		}
	}
}
