//go:build testhooks

package legion_test

import (
	"os"
	"strconv"
)

func lanesFromEnvironment() int {
	lanes, err := strconv.Atoi(os.Getenv("LANES"))
	if err != nil {
		panic(err)
	}
	return lanes
}
