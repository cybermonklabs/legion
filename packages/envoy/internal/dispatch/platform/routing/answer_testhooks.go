//go:build testhooks

package routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

// Answer is one decoded answer of an operation: its status and headers, and its output, whose
// body is the JSON answer decoded into the output type's Body, or a raw answer's bytes; for a
// stream, its frames. A JSONOrEvents is one of the two: its Value, or the frames. WriteRecipients is
// the write_recipients member that the server adds to a write's answer, as its JSON, which no output
// type states; it is nil where the answer holds none.
type Answer[O any] struct {
	Status          int
	Header          http.Header
	Output          *O
	Frames          [][]byte
	WriteRecipients json.RawMessage
}

// Decode decodes one answer of op: a refusal (status 400 and above) as a *Problem error; a JSON
// answer into O's Body, refusing a member that Body's type lacks, but for the recipients of a
// write; a raw answer's bytes into a Body of []byte with its content type; a Body of either by its
// content type; a stream into its frames, each ending at a blank line. An answer 204 or 304 has no
// body, and the output's stays empty.
func (op Operation[I, O]) Decode(status int, header http.Header, body []byte) (Answer[O], error) {
	return op.decode(status, header, body, true)
}

func (op Operation[I, O]) decode(status int, header http.Header, body []byte, strict bool) (Answer[O], error) {
	answer := Answer[O]{Status: status, Header: header}
	if status >= http.StatusBadRequest {
		var refusal refusalform.ErrorBody
		if err := json.Unmarshal(body, &refusal); err != nil {
			return answer, fmt.Errorf("%s %s answered %d with no refusal body: %w", op.Huma.Method, op.Huma.Path, status, err)
		}
		return answer, NewProblem(status, refusal.Code, refusal.Error, json.RawMessage(body), header)
	}
	output := new(O)
	value := reflect.ValueOf(output).Elem()
	if field := value.FieldByName("Status"); field.IsValid() && field.Kind() == reflect.Int {
		field.SetInt(int64(status))
	}
	if field := value.FieldByName("ContentType"); field.IsValid() && field.Kind() == reflect.String {
		field.SetString(header.Get("Content-Type"))
	}
	bodyField := value.FieldByName("Body")
	decodeInto := func(into any) error {
		stated := body
		if op.Huma.Method != http.MethodGet {
			stated, answer.WriteRecipients = splitRecipients(body)
		}
		decoder := json.NewDecoder(bytes.NewReader(stated))
		if strict {
			decoder.DisallowUnknownFields()
		}
		if err := decoder.Decode(into); err != nil {
			return fmt.Errorf("%s %s: decode its %d answer into %T: %w", op.Huma.Method, op.Huma.Path, status, into, err)
		}
		return nil
	}
	media, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	either, both := any(output).(jsonOrEvents)
	switch {
	case !bodyField.IsValid(), status == http.StatusNoContent, status == http.StatusNotModified:
	case both && media != EventStreamType:
		if err := decodeInto(either.json()); err != nil {
			return answer, err
		}
	case bodyField.Kind() == reflect.Func:
		answer.Frames = splitFrames(body)
	case bodyField.Type() == reflect.TypeFor[[]byte]():
		bodyField.SetBytes(body)
	case bodyField.Kind() == reflect.Interface:
		typ, err := answerType(value.Type())
		if err != nil {
			return answer, err
		}
		if media != "application/json" {
			bodyField.Set(reflect.ValueOf(body))
			break
		}
		decoded := reflect.New(typ)
		if err := decodeInto(decoded.Interface()); err != nil {
			return answer, err
		}
		bodyField.Set(decoded.Elem())
	default:
		if err := decodeInto(bodyField.Addr().Interface()); err != nil {
			return answer, err
		}
	}
	answer.Output = output
	return answer, nil
}

func splitRecipients(body []byte) (stated, recipients []byte) {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members[RecipientsMember] == nil {
		return body, nil
	}
	recipients = members[RecipientsMember]
	delete(members, RecipientsMember)
	stated, err := json.Marshal(members)
	if err != nil {
		return body, nil
	}
	return stated, recipients
}

func splitFrames(body []byte) [][]byte {
	var frames [][]byte
	for len(body) > 0 {
		end := bytes.Index(body, []byte("\n\n"))
		if end < 0 {
			frames = append(frames, body)
			break
		}
		frames = append(frames, body[:end+2])
		body = body[end+2:]
	}
	return frames
}
