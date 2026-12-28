package text

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

func Storable(value string) bool {
	return strings.IndexByte(value, 0) < 0 && utf8.ValidString(value)
}

func StorableReplacement(value string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(value, "\uFFFD"), "\x00", "\uFFFD")
}

func StorableBytes(value []byte) bool {
	return bytes.IndexByte(value, 0) < 0 && utf8.Valid(value)
}
