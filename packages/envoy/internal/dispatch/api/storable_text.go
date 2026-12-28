package api

import (
	"bufio"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

func unstorableText(field, value string) *apiError {
	if text.Storable(value) {
		return nil
	}
	refusal, _ := unstorableTextReader(field, strings.NewReader(value))
	return refusal
}

func unstorableTextReader(field string, value interface {
	io.RuneScanner
	io.ByteReader
}) (*apiError, error) {
	units := 0
	buffered, _ := value.(*bufio.Reader)
	for {
		if buffered != nil {
			if err := unstorableBufferedRunes(buffered, &units); err != nil {
				return nil, err
			}
		}
		char, width, err := value.ReadRune()
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		switch {
		case char == 0:
			return errorf(apicode.NULCharacter,
				"%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store", field, units+1), nil
		case char == utf8.RuneError && width == 1:
			if err := value.UnreadRune(); err != nil {
				return nil, err
			}
			invalid, err := value.ReadByte()
			if err != nil {
				return nil, err
			}
			return errorf(apicode.InvalidUTF8,
				"%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store", field, invalid, units+1), nil
		}
		units += text.RuneUnits16(char)
	}
}

// unstorableBufferedRunes reads in place the runes value already holds, as ReadRune reads them one
// call per rune, and adds their UTF-16 units to units. It leaves to the caller's ReadRune the last
// rune value holds, a NUL, a byte that is not UTF-8 and a rune not yet whole. So ReadRune reads
// value's source exactly when it would have after the same runes read one by one, each refusal
// comes from the ReadRune it came from before, and the calls on value that end the scan are the
// ones that ended it before, so value answers UnreadRune and UnreadByte as it did.
func unstorableBufferedRunes(value *bufio.Reader, units *int) error {
	if value.Buffered() == 0 {
		return nil // Peek would forget the last byte read, which UnreadByte gives back
	}
	held, err := value.Peek(value.Buffered())
	if err != nil {
		return err
	}
	read := 0
	for {
		char, width := rune(held[read]), 1
		if char >= utf8.RuneSelf {
			char, width = utf8.DecodeRune(held[read:])
		}
		if char == 0 || char == utf8.RuneError && width == 1 || read+width == len(held) {
			break
		}
		*units += text.RuneUnits16(char)
		read += width
	}
	_, err = value.Discard(read)
	return err
}

func unstorableJSON(prefix string, data []byte) *apiError {
	place, value, found := nuljson.NulInJSON(prefix, data)
	if !found {
		return nil
	}
	return unstorableText(place, value)
}

func unstorableForm(values map[string][]string) *apiError {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		for _, value := range values[name] {
			if refusal := unstorableText(nuljson.NulEscaped(name), value); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}

// refuseUnstorableParameters serves handler only when none of the request's path or query
func (s *server) refuseUnstorableParameters(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := patternWildcards(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if refusal := unstorableParameter(r, wildcards); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

func unstorableParameter(r *http.Request, wildcards []string) *apiError {
	for _, wildcard := range wildcards {
		if refusal := unstorableText("path parameter "+wildcard, r.PathValue(wildcard)); refusal != nil {
			return refusal
		}
	}
	return unstorableQuery(r.URL.RawQuery)
}

func unstorableQuery(raw string) *apiError {
	if strings.IndexByte(raw, '%') < 0 && text.Storable(raw) {
		return nil
	}
	query, _ := url.ParseQuery(raw)
	for _, name := range slices.Sorted(maps.Keys(query)) {
		field := "query parameter " + nuljson.NulEscaped(name)
		if refusal := unstorableText(field, name); refusal != nil {
			return refusal
		}
		for _, value := range query[name] {
			if refusal := unstorableText(field, value); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}
