package logging

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"io"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
)

type maskingWriter struct {
	w    io.Writer
	mask func(line string) (masked string, held bool)
}

func (m maskingWriter) Write(line []byte) (int, error) {
	masked, held := m.mask(string(line))
	if !held {
		return m.w.Write(line)
	}
	if _, err := io.WriteString(m.w, masked); err != nil {
		return 0, err
	}
	return len(line), nil
}

// MaskText is a writer for lines of plain text, such as those of the standard library's log, each
// written by one Write. credentialform.Mark stands in the place of each credential in a line, and
// every other byte stays as it was, the newline behind a key that its text cuts included. A line
// longer than 16 KiB is cut there, with its length behind it.
func MaskText(w io.Writer) io.Writer { return maskingWriter{w, maskTextLine} }

func maskTextLine(line string) (masked string, held bool) {
	text, ended := strings.CutSuffix(line, "\n")
	if len(text) > listBytes {
		masked, held = credentialform.MaskBound(text, listBytes), true
	} else {
		masked, held = credentialform.Mask(text)
	}
	if ended {
		masked += "\n"
	}
	return masked, held
}

func maskJSON(w io.Writer) io.Writer { return maskingWriter{w, maskJSONLine} }

func maskJSONLine(line string) (masked string, held bool) {
	mayHold := credentialform.MayHold(line) || strings.Contains(line, `\u`)
	var out strings.Builder
	kept := 0
	for at := 0; ; {
		opening := strings.IndexByte(line[at:], '"')
		if opening < 0 {
			break
		}
		start := at + opening
		at = stringEnd(line, start)
		isKey := line[at] == ':'
		if text, ok := maskString(line[start:at], isKey, mayHold); ok {
			out.WriteString(line[kept:start])
			quoted, _ := jsontext.AppendQuote(nil, text)
			out.Write(quoted)
			kept = at
		}
	}
	if kept == 0 {
		return line, false
	}
	out.WriteString(line[kept:])
	return out.String(), true
}

func stringEnd(line string, start int) int {
	for end := start + 1; ; end++ {
		end += strings.IndexByte(line[end:], '"')
		escapes := end
		for line[escapes-1] == '\\' {
			escapes--
		}
		if (end-escapes)%2 == 0 {
			return end + 1
		}
	}
}

func maskString(quoted string, isKey, mayHold bool) (masked string, held bool) {
	text := unquote(quoted)
	if !isKey {
		masked, held = maskBytes(text)
	}
	if !mayHold {
		return masked, held
	}
	if !held {
		masked = text
	}
	masked, heldInText := credentialform.Mask(masked)
	return masked, held || heldInText
}

func unquote(quoted string) string {
	text := quoted[1 : len(quoted)-1]
	if strings.IndexByte(text, '\\') < 0 {
		return text
	}
	unquoted, _ := jsontext.AppendUnquote(nil, quoted)
	return string(unquoted)
}

func maskBytes(encoded string) (masked string, held bool) {
	if !isBase64(encoded) {
		return "", false
	}
	text, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	if masked, held = credentialform.Mask(string(text)); !held {
		return "", false
	}
	breaks := encoded[len(strings.TrimRight(encoded, "\r\n")):]
	return base64.StdEncoding.EncodeToString([]byte(masked)) + breaks, true
}

func isBase64(text string) bool {
	sextets := 0
	for i := range len(text) {
		b := text[i]
		if b == '\r' || b == '\n' {
			continue
		}
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '+' && b != '/' && b != '=' {
			return false
		}
		sextets++
	}
	return sextets >= 8 && sextets%4 == 0
}
