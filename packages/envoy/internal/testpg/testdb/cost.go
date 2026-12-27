package testdb

import (
	"fmt"
	"os"
	"time"
)

func Cost(what, name string, began time.Time, note string) {
	fmt.Fprintf(os.Stderr, "dbcost\t%s\t%s\t%.3f\t%.3f\t%s\n", what, name, float64(began.UnixMicro())/1e6, time.Since(began).Seconds(), note)
}
