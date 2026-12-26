package contractstore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"strings"
)

const (
	unpackDepth = 3
	unpackLimit = 256 << 20
)

// packedMarks are the first bytes of the formats that the search does not unpack.
var packedMarks = []string{"PK\x03\x04", "\x28\xb5\x2f\xfd", "\xfd7zXZ\x00", "BZh", "7z\xbc\xaf\x27\x1c"}

// unpack reads the text that the bytes of a file hold, through gzip and tar.
func (f *sourceFile) unpack(data []byte, depth int) {
	for _, mark := range packedMarks {
		if bytes.HasPrefix(data, []byte(mark)) {
			f.sealed = true
			return
		}
	}
	if !bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		f.texts = append(f.texts, sourceText{text: strings.ToValidUTF8(string(data), "\n"), line: 1})
		return
	}
	if depth == unpackDepth {
		f.sealed = true
		return
	}
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		f.sealed = true
		return
	}
	plain, err := io.ReadAll(io.LimitReader(compressed, unpackLimit+1))
	if err != nil || len(plain) > unpackLimit {
		f.sealed = true
		return
	}
	archive := tar.NewReader(bytes.NewReader(plain))
	for entries := 0; ; entries++ {
		header, err := archive.Next()
		if err != nil {
			if entries == 0 {
				f.unpack(plain, depth+1)
			} else if err != io.EOF {
				f.sealed = true
			}
			return
		}
		held, err := io.ReadAll(archive)
		if err != nil {
			f.sealed = true
			return
		}
		f.texts = append(f.texts, sourceText{text: header.Name, line: 1})
		f.unpack(held, depth+1)
	}
}
