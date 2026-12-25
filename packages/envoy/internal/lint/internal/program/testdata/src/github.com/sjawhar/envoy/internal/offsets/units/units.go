// Package units answers an offset's plain error for a caller of another package, as package
// offsets' own offset answers it for a caller of that package.
package units

import "fmt"

func Offset(body string, at int) (int, error) {
	if at < 0 || at > len(body) {
		return 0, fmt.Errorf("offset %d is outside the body", at)
	}
	return at, nil
}
