package routing

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Call sends op to the server at base, at its /api/v2 path, with input's parameters and body. It leaves
// out a parameter and a pointer at its zero value, but sends an Optional that is set, a pointer to a
// zero value, and a false whose default is true. It sends a file as a multipart form with the members of
// Body that are not null, and a Body alone as JSON. It decodes the answer as Decode does, but passes
// over a member that the output type lacks, at any depth, since a server newer than the client can add
// one. A test calls through apptest.Call, which refuses such a member.
func (op Operation[I, O]) Call(ctx context.Context, client *http.Client, base string, input I) (Answer[O], error) {
	refuse := func(err error) (Answer[O], error) {
		return Answer[O]{}, fmt.Errorf("%s %s: %w", op.Huma.Method, op.Huma.Path, err)
	}
	shape, given := op.input(), reflect.ValueOf(&input).Elem()
	address, err := shape.address(servedPath(op.Policy, op.Huma.Path, 2), given)
	if err != nil {
		return refuse(err)
	}
	encoded, contentType, err := shape.encodeBody(given)
	if err != nil {
		return refuse(fmt.Errorf("encode its body: %w", err))
	}
	request, err := http.NewRequestWithContext(ctx, op.Huma.Method, strings.TrimSuffix(base, "/")+address, encoded)
	if err != nil {
		return refuse(err)
	}
	for _, header := range shape.headers {
		for _, value := range sentValues(header, given.FieldByIndex(header.index)) {
			request.Header.Add(header.name, value)
		}
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := client.Do(request)
	if err != nil {
		return refuse(err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		return refuse(fmt.Errorf("read its answer: %w", err))
	}
	return op.decode(response.StatusCode, response.Header, read, false)
}

func (shape inputShape) address(pattern string, input reflect.Value) (string, error) {
	segments := strings.Split(pattern, "/")
	for index, segment := range segments {
		for _, value := range shape.path {
			if segment != "{"+value.name+"}" && segment != "{"+value.name+"...}" {
				continue
			}
			sent := formatParameter(input.FieldByIndex(value.index))
			if sent == "" {
				return "", fmt.Errorf("the input holds no %s for its path", value.name)
			}
			segments[index] = url.PathEscape(sent)
		}
	}
	values := url.Values{}
	for _, key := range shape.keys {
		if sent := sentValues(key, input.FieldByIndex(key.index)); len(sent) > 0 {
			values[key.name] = sent
		}
	}
	address := strings.Join(segments, "/")
	if asked := values.Encode(); asked != "" {
		address += "?" + asked
	}
	return address, nil
}

func sentValues(parameter inputField, value reflect.Value) []string {
	if optional, ok := value.Addr().Interface().(optionalParameter); ok {
		set, held := optional.optionalParts()
		if !*set {
			return nil
		}
		return []string{formatParameter(held)}
	}
	if filter, ok := value.Addr().Interface().(queryFilterParts); ok {
		set, none, held := filter.FilterParts()
		switch {
		case *none:
			return []string{QueryNone}
		case *set:
			return []string{formatParameter(held)}
		}
		return nil
	}
	if sort, ok := value.Interface().(QuerySort); ok {
		if sort.Field == "" {
			return nil
		}
		return []string{map[bool]string{true: "-"}[sort.Descending] + sort.Field}
	}
	if value.Kind() == reflect.Slice {
		each := make([]string, value.Len())
		for index := range each {
			each[index] = formatParameter(value.Index(index))
		}
		if !parameter.explode && len(each) > 0 {
			each = []string{strings.Join(each, ",")}
		}
		return each
	}
	if value.IsZero() && parameter.field.Tag.Get("default") != "true" {
		return nil
	}
	if value.Kind() == reflect.Pointer {
		value = value.Elem()
	}
	return []string{formatParameter(value)}
}

func (shape inputShape) encodeBody(input reflect.Value) (encoded io.Reader, contentType string, err error) {
	if shape.raw != nil {
		if raw := input.FieldByIndex(shape.raw).Bytes(); len(raw) > 0 {
			return bytes.NewReader(raw), "application/json", nil
		}
	}
	var body reflect.Value
	if shape.body != nil {
		body = input.FieldByIndex(shape.body)
	}
	if shape.file != nil {
		if file := input.FieldByIndex(shape.file).Interface().(UploadFile); file.Name != "" || file.Content != nil {
			var fields any = struct{}{}
			if shape.body != nil {
				fields = body.Interface()
			}
			return uploadForm(fields, file)
		}
	}
	if shape.body == nil {
		return nil, "", nil
	}
	if (body.Kind() == reflect.Pointer || body.Kind() == reflect.Interface) && body.IsNil() {
		return nil, "", nil
	}
	written, err := json.Marshal(body.Interface())
	return bytes.NewReader(written), "application/json", err
}

func uploadForm(stated any, upload UploadFile) (encoded io.Reader, contentType string, err error) {
	members := map[string]json.RawMessage{}
	fields, err := json.Marshal(stated)
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(fields, &members); err != nil {
		return nil, "", fmt.Errorf("its fields are no JSON object: %w", err)
	}
	var written bytes.Buffer
	parts := multipart.NewWriter(&written)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		value := string(members[name])
		if value == "null" {
			continue
		}
		if value[0] == '"' {
			if err := json.Unmarshal(members[name], &value); err != nil {
				return nil, "", err
			}
		}
		if err := parts.WriteField(name, value); err != nil {
			return nil, "", err
		}
	}
	file, err := parts.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {multipart.FileContentDisposition("file", upload.Name)},
		"Content-Type":        {cmp.Or(upload.ContentType, "application/octet-stream")},
	})
	if err != nil {
		return nil, "", err
	}
	if _, err := file.Write(upload.Content); err != nil {
		return nil, "", err
	}
	return &written, parts.FormDataContentType(), parts.Close()
}

func formatParameter(value reflect.Value) string {
	if at, ok := value.Interface().(time.Time); ok {
		return at.Format(time.RFC3339Nano)
	}
	switch value.Kind() {
	case reflect.String:
		return value.String()
	case reflect.Bool:
		return strconv.FormatBool(value.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(value.Int(), 10)
	}
	panic(errors.New("a request sends no " + value.Type().String() + " value"))
}
