package docs

// Scratch for INFRA-7437: a settlement's trace for the convergence check. Never merged.

import (
	"fmt"
	"os"
	"sort"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func zzTrace(format string, args ...any) {
	if os.Getenv("ZZ_SETTLE_TRACE") != "" {
		fmt.Printf("  "+format+"\n", args...)
	}
}

// zzTraceSpelling prints a spelling's loss count and its losses by writer, shape and cause.
func zzTraceSpelling(spelling pmdoc.DocumentSpelling, err error) {
	if os.Getenv("ZZ_SETTLE_TRACE") == "" {
		return
	}
	kinds := map[string]int{}
	for _, loss := range spelling.Losses {
		kinds[fmt.Sprintf("%s/%s/%s", loss.Writer, loss.Shape, loss.Cause)]++
	}
	names := make([]string, 0, len(kinds))
	for name := range kinds {
		names = append(names, name)
	}
	sort.Strings(names)
	summary := ""
	for _, name := range names {
		summary += fmt.Sprintf(" %s=%d", name, kinds[name])
	}
	fmt.Printf("  ZZSPELL losses=%d err=%v bytes=%d fits=%v fitted=%v%s\n", len(spelling.Losses), err != nil, len(spelling.Markdown), spelling.Fits, spelling.Fitted, summary)
}
