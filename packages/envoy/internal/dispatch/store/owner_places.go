package store

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var ownerPlaces = struct {
	sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func notePlace(rule OwnerRule) {
	path := os.Getenv("OWNER_PLACES")
	if path == "" {
		return
	}
	pcs := make([]uintptr, 24)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var places []string
	for len(places) < 3 {
		frame, more := frames.Next()
		inStore := strings.Contains(frame.File, "/dispatch/store/") && !strings.HasSuffix(frame.File, "policy_switch.go")
		if frame.File != "" && !inStore {
			places = append(places, fmt.Sprintf("%s/%s:%d %s", filepath.Base(filepath.Dir(frame.File)), filepath.Base(frame.File), frame.Line, filepath.Base(frame.Function)))
		}
		if !more {
			break
		}
	}
	line := string(rule) + " | " + strings.Join(places, " | ")
	ownerPlaces.Lock()
	defer ownerPlaces.Unlock()
	if ownerPlaces.seen[line] {
		return
	}
	ownerPlaces.seen[line] = true
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	if _, err := file.WriteString(line + "\n"); err != nil {
		panic(err)
	}
}
