//go:build !race && testhooks

package documents_test

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const wallSample = 4 * time.Millisecond

var wallPlace = regexp.MustCompile(`/([^/]+\.go):(\d+)`)

type wallNode struct {
	name     string
	count    int
	children map[string]*wallNode
}

func (n *wallNode) child(name string) *wallNode {
	if n.children == nil {
		n.children = map[string]*wallNode{}
	}
	if n.children[name] == nil {
		n.children[name] = &wallNode{name: name}
	}
	return n.children[name]
}

func (n *wallNode) print(depth, least int) {
	names, at := n.name, n
	for len(at.children) == 1 {
		var only *wallNode
		for _, only = range at.children {
		}
		if only.count != at.count {
			break
		}
		at = only
		names += " > " + at.name
	}
	fmt.Printf("WALL-TREE %5d %s%s\n", at.count, strings.Repeat("| ", depth), names)
	children := make([]*wallNode, 0, len(at.children))
	for _, child := range at.children {
		children = append(children, child)
	}
	slices.SortFunc(children, func(a, b *wallNode) int { return b.count - a.count })
	for _, child := range children {
		if child.count >= least {
			child.print(depth+1, least)
		}
	}
}

type wallProfile struct {
	samples int
	request wallNode
	others  wallNode
}

func newWallProfile() *wallProfile {
	return &wallProfile{request: wallNode{name: "request"}, others: wallNode{name: "others"}}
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
	w.samples++
	for _, goroutine := range strings.Split(stacks, "\n\n") {
		head, frames, _ := strings.Cut(goroutine, "\n")
		state := strings.Trim(head[strings.Index(head, "[")+1:], "]:")
		state, _, _ = strings.Cut(state, ",")
		var path []string
		request := false
		lines := strings.Split(frames, "\n")
		for at := 0; at+1 < len(lines); at += 2 {
			name, place := lines[at], wallPlace.FindStringSubmatch(lines[at+1])
			if strings.HasPrefix(name, "created by ") || place == nil {
				continue
			}
			request = request || strings.HasPrefix(name, "net/http.(*conn).serve")
			if !strings.HasPrefix(name, "github.com/") || strings.Contains(place[1], "_test.go") {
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
		idle := state == "select" || state == "IO wait" || state == "chan receive" || state == "sleep" || state == "sync.WaitGroup.Wait" || state == "sync.Cond.Wait"
		node := &w.request
		if socket := slices.ContainsFunc(path, func(frame string) bool { return strings.HasPrefix(frame, "websocket.") }); !request || socket {
			if idle {
				continue
			}
			node = &w.others
		}
		node.count++
		slices.Reverse(path)
		for _, name := range append(path, "["+state+"]") {
			node = node.child(name)
			node.count++
		}
	}
}

func (w *wallProfile) print(cell editCell) {
	fmt.Printf("WALL %s samples=%d of %s each\n", cell, w.samples, wallSample)
	w.request.print(0, max(5, w.samples/100))
	w.others.print(0, max(5, w.samples/100))
}
