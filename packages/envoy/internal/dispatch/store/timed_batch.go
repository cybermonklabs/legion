package store

import "time"

func NextTimedBatch(size, most int, held, target time.Duration, newKind bool) int {
	switch {
	case newKind:
		return 1
	case held > target:
		return max(int(time.Duration(size)*target/held), 1)
	case held < target/2:
		return min(size*2, most)
	}
	return size
}
