package store

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

var usedRules struct {
	sync.Mutex
	seen map[string]map[string]bool
}

var databases sync.Map

func databaseOf(q any) string {
	switch q := q.(type) {
	case *Pool:
		if name, ok := databases.Load(q); ok {
			return name.(string)
		}
		name := q.Config().ConnConfig.Database
		databases.Store(q, name)
		return name
	case pgx.Tx:
		if conn := unwrapped(q).Conn(); conn != nil {
			return conn.Config().Database
		}
	case ownerReads:
		return databaseOf(q.tx)
	case ownerStatements:
		return databaseOf(q.pool)
	}
	return fmt.Sprintf("%T", q)
}

func ownerFrames() string {
	var counters [40]uintptr
	frames := runtime.CallersFrames(counters[:runtime.Callers(3, counters[:])])
	var names []string
	for {
		frame, more := frames.Next()
		name, ours := strings.CutPrefix(frame.Function, "github.com/sjawhar/envoy/internal/dispatch/")
		if ours && !strings.HasPrefix(name, "store.") {
			for {
				i := strings.LastIndex(name, ".func")
				if i < 0 {
					break
				}
				name = name[:i]
			}
			if len(names) == 0 || names[len(names)-1] != name {
				names = append(names, name)
			}
		}
		if !more || len(names) == 12 {
			break
		}
	}
	return strings.Join(names, " < ")
}

func usedRule(ctx context.Context, q any, rule OwnerRule, frames string) {
	declared, _ := ctx.Value(ownerRulesKey{}).(*declaredRules)
	if declared == nil {
		return
	}
	line := declared.route + "\t" + string(rule) + "\t" + frames
	usedRules.Lock()
	defer usedRules.Unlock()
	if usedRules.seen == nil {
		usedRules.seen = map[string]map[string]bool{}
	}
	if usedRules.seen[line] == nil {
		usedRules.seen[line] = map[string]bool{}
	}
	if len(usedRules.seen[line]) < 3 {
		usedRules.seen[line][databaseOf(q)] = true
	}
}

// PrintUsedRules writes each owner operation of this run, for a measurement alone.
func PrintUsedRules() {
	usedRules.Lock()
	defer usedRules.Unlock()
	var lines []string
	for line, names := range usedRules.seen {
		for name := range names {
			lines = append(lines, "OWNERUSE\t"+line+"\t"+name)
		}
	}
	sort.Strings(lines)
	for _, line := range lines {
		fmt.Fprintln(os.Stdout, line)
	}
}
