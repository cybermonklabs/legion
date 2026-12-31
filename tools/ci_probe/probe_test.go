package ciprobe

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

func TestProbe(t *testing.T) {
	fmt.Printf("probe: go NumCPU %d, GOMAXPROCS %d, GOMAXPROCS variable %q, GODEBUG %q\n",
		runtime.NumCPU(), runtime.GOMAXPROCS(0), os.Getenv("GOMAXPROCS"), os.Getenv("GODEBUG"))
}
