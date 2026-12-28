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
			refusal, err := unstorableBufferedRunes(field, buffered, &units)
			if refusal != nil || err != nil {
				return refusal, err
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
			return unstorableNUL(field, units), nil
		case char == utf8.RuneError && width == 1:
			if err := value.UnreadRune(); err != nil {
				return nil, err
			}
			invalid, err := value.ReadByte()
			if err != nil {
				return nil, err
			}
			return unstorableByte(field, invalid, units), nil
		}
		units += text.RuneUnits16(char)
	}
}

// unstorableBufferedRunes reads the runes value already holds, in place, as ReadRune would answer
// them one call per rune, and stops where ReadRune would read value's source first: where fewer
// than utf8.UTFMax bytes are left and they do not make a whole rune. The caller's next ReadRune
// then reads the source as it would have after the same runes read one by one, so the reads of
// the source and where a refusal stops in it are unchanged. It adds the UTF-16 units it reads
// before any refusal to units.
func unstorableBufferedRunes(field string, value *bufio.Reader, units *int) (*apiError, error) {
	held, err := value.Peek(value.Buffered())
	if err != nil {
		return nil, err
	}
	read, counted := 0, *units
	for read < len(held) && (len(held)-read >= utf8.UTFMax || utf8.FullRune(held[read:])) {
		char, width := rune(held[read]), 1
		if char >= utf8.RuneSelf {
			char, width = utf8.DecodeRune(held[read:])
		}
		switch {
		case char == 0:
			_, err := value.Discard(read + width)
			return unstorableNUL(field, counted), err
		case char == utf8.RuneError && width == 1:
			invalid := held[read]
			_, err := value.Discard(read + width)
			return unstorableByte(field, invalid, counted), err
		}
		counted += text.RuneUnits16(char)
		read += width
	}
	*units = counted
	_, err = value.Discard(read)
	return nil, err
}

func unstorableNUL(field string, units int) *apiError {
	return errorf(apicode.NULCharacter,
		"%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store", field, units+1)
}

func unstorableByte(field string, invalid byte, units int) *apiError {
	return errorf(apicode.InvalidUTF8,
		"%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store", field, invalid, units+1)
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
