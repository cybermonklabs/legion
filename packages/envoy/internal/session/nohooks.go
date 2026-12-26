//go:build !testhooks

package session

type storedByWriterSeam struct{}

func (*storedByWriterSeam) lookup(string) (storedByWriterResult, bool) {
	return storedByWriterResult{}, false
}
