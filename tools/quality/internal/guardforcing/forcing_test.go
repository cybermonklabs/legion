package guardforcing

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

const hold = 10 * time.Second

func TestMain(m *testing.M) {
	mark("TestMain starts and holds %s before testgit.Main", hold)
	time.Sleep(hold)
	mark("TestMain calls testgit.Main")
	testgit.Main(m)
}

func TestStillRunsPastTheBudget(t *testing.T) {
	for {
		mark("TestStillRunsPastTheBudget runs")
		time.Sleep(500 * time.Millisecond)
	}
}

func mark(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "forcing: at_ms=%d LEGION_DEADLINE_END=%q %s\n",
		time.Now().UnixMilli(), os.Getenv("LEGION_DEADLINE_END"), fmt.Sprintf(format, args...))
}
