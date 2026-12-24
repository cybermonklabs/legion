package filetext

import (
	"bytes"
	"io"
	"unicode/utf8"
)

const TextLimit = 1 << 20

func Text(content []byte) (string, bool) {
	if bytes.IndexByte(content, 0) >= 0 || !utf8.Valid(content) {
		return "", false
	}
	return string(content[:textEnd(content)]), true
}

const textReadBuffer = 32 << 10

func ReadText(r io.Reader, size int64) (string, bool, error) {
	head := make([]byte, 0, min(max(size, 0), TextLimit+1))
	buffer := make([]byte, textReadBuffer)
	carried := 0
	for {
		n, err := r.Read(buffer[carried:])
		read := buffer[carried : carried+n]
		if bytes.IndexByte(read, 0) >= 0 {
			return "", false, nil
		}
		if room := TextLimit + 1 - len(head); room > 0 {
			head = append(head, read[:min(room, n)]...)
		}
		pending := buffer[:carried+n]
		whole := wholeCharacters(pending)
		if !utf8.Valid(pending[:whole]) {
			return "", false, nil
		}
		carried = copy(buffer, pending[whole:])
		if err == io.EOF {
			if carried > 0 {
				return "", false, nil
			}
			return string(head[:textEnd(head)]), true, nil
		}
		if err != nil {
			return "", false, err
		}
	}
}

func wholeCharacters(p []byte) int {
	for i := len(p) - 1; i >= 0 && i > len(p)-utf8.UTFMax; i-- {
		if utf8.RuneStart(p[i]) {
			if utf8.FullRune(p[i:]) {
				return len(p)
			}
			return i
		}
	}
	return len(p)
}

func textEnd(valid []byte) int {
	if len(valid) <= TextLimit {
		return len(valid)
	}
	end := TextLimit
	for !utf8.RuneStart(valid[end]) {
		end--
	}
	return end
}
