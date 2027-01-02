// Command cleanmemory removes what killed tests left in memory, once for a whole run whose tests have testnats.KeepAbandoned set.
package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/testnats"
)

func main() {
	testnats.RemoveAbandoned(func(format string, args ...any) { fmt.Printf(format+"\n", args...) })
}
