//go:build unix

package testnats

import "strings"

func LegacyKeys(bucket string, letter string) (readable, unreadable string) {
	return strings.Repeat(letter, 3997-2*len(bucket)), strings.Repeat(letter, 4015-2*len(bucket))
}
