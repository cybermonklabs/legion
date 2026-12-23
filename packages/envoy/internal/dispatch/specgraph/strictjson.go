package specgraph

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"
)

func decodeJSON(data []byte, v any, form string) error {
	if !utf8.Valid(data) {
		return errors.New("it is not UTF-8")
	}
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	err := json.UnmarshalDecode(dec, v, json.RejectUnknownMembers(true))
	var semantic *json.SemanticError
	var syntactic *jsontext.SyntacticError
	switch {
	case errors.Is(err, io.EOF):
		return errors.New("it holds no JSON value")
	case errors.As(err, &semantic) && errors.Is(err, json.ErrUnknownName):
		return fmt.Errorf("member %s is not in the format", quoted(string(semantic.JSONPointer)))
	case errors.As(err, &semantic) && semantic.JSONPointer == "":
		return fmt.Errorf("it is not in the form %s", form)
	case errors.As(err, &semantic):
		return fmt.Errorf("it is not in the form %s: the value at %s is of another type", form, quoted(string(semantic.JSONPointer)))
	case errors.As(err, &syntactic) && errors.Is(err, jsontext.ErrDuplicateName):
		return fmt.Errorf("member %s is in one object two times", quoted(string(syntactic.JSONPointer)))
	case err != nil:
		return err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return errors.New("text after the JSON value")
	}
	switch place, null, err := nullPlace(data); {
	case err != nil:
		return err
	case null && place == "":
		return fmt.Errorf("it is not in the form %s: it is null", form)
	case null:
		return fmt.Errorf("it is not in the form %s: the value at %s is null", form, quoted(place))
	}
	return nil
}

func nullPlace(data []byte) (place string, null bool, err error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.ReadToken()
		switch {
		case errors.Is(err, io.EOF):
			return "", false, nil
		case err != nil:
			return "", false, err
		case token.Kind() == 'n':
			return string(dec.StackPointer()), true, nil
		}
	}
}

func decodeJSONFrom(r io.Reader, v any, form string) error {
	data, err := readBounded(r, fileBound)
	if err != nil {
		return err
	}
	return decodeJSON(data, v, form)
}

const fileBound = 16 << 20

func readBounded(r io.Reader, bound int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(bound)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > bound {
		return nil, fmt.Errorf("it holds more than %d bytes, the most that the reader reads of such a file", bound)
	}
	return data, nil
}

const quotedBound = 100

// Cut is s, a value of the input that a line prints, such as a JSON pointer, a node id or a line
// of a file: whole when it holds at most quotedBound bytes, else its first and its last
// quotedBound/2 bytes, each cut at a whole UTF-8 character, with … in place of the rest. So the
// start of the value and its last part stay, and a line grows with no value of the input. Each
// line of the package and of spec-check that names such a value prints it through Cut, bare or
// quoted; a key, such as Problem.Node, stays whole where it is kept.
func Cut(s string) string {
	if len(s) <= quotedBound {
		return s
	}
	start, end := quotedBound/2, len(s)-quotedBound/2
	for start > 0 && !utf8.RuneStart(s[start]) {
		start--
	}
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end++
	}
	return s[:start] + "…" + s[end:]
}

func quoted(s string) string {
	return strconv.Quote(Cut(s))
}
