package dep

import (
	"fmt"
	"os"
	"sync"
)

type Locked struct {
	sync.Mutex
	N int
}

type Pair struct{ A, B int }

type Reader interface{ Get() int }

type Writer interface{ Get() string }

type Int int32

type Count int

var (
	Var     int
	Counter int32
)

func Func() {}

func Logf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func Stop() { os.Exit(1) }
