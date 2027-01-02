//go:build testhooks

package docs

import (
	"runtime"
	"strings"
	"weak"
)

func init() { newServiceHook = recordBuiltService }

func recordBuiltService(service *Service) {
	service.checkKeptTree = checkKeptTree
	around := checkStep
	service.commitHooks.aroundStep.Store(&around)
	entry := builtService{service: weak.Make(service), test: buildingTest()}
	builtServicesMu.Lock()
	defer builtServicesMu.Unlock()
	builtServices = append(builtServices, entry)
}

func buildingTest() string {
	var pcs [64]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if name := frame.Function; strings.Contains(name, "docs.Test") {
			if cut := strings.LastIndex(name, "/"); cut >= 0 {
				name = name[cut+1:]
			}
			return name
		}
		if !more {
			return "an unnamed caller"
		}
	}
}
