package requiredmembers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type filePart struct {
	filename, contentType string
}

type bodyWire struct {
	media string
	files map[string]filePart
}

func decodeBody(sample Sample, media string) (any, bodyWire, error) {
	wire := bodyWire{media: media, files: map[string]filePart{}}
	if len(sample.Body) == 0 {
		return nil, wire, nil
	}
	kind, parameters, err := mime.ParseMediaType(sample.Type)
	if err != nil && sample.Type != "" {
		return nil, wire, err
	}
	if kind == "" {
		kind = "application/json"
	}
	switch kind {
	case "application/json":
		var value any
		decoder := json.NewDecoder(bytes.NewReader(sample.Body))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return nil, wire, err
		}
		return value, wire, nil
	case "multipart/form-data":
		fields := map[string]any{}
		reader := multipart.NewReader(bytes.NewReader(sample.Body), parameters["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, wire, err
			}
			name := part.FormName()
			if name == "" {
				return nil, wire, fmt.Errorf("multipart fixture has an unnamed part")
			}
			if _, held := fields[name]; held {
				return nil, wire, fmt.Errorf("multipart fixture repeats %s", name)
			}
			content, err := io.ReadAll(part)
			if err != nil {
				return nil, wire, err
			}
			fields[name] = string(content)
			if filename := part.FileName(); filename != "" {
				wire.files[name] = filePart{filename: filename, contentType: part.Header.Get("Content-Type")}
			}
		}
		return fields, wire, nil
	case "application/x-www-form-urlencoded":
		fields, err := url.ParseQuery(string(sample.Body))
		if err != nil {
			return nil, wire, err
		}
		value := map[string]any{}
		for name, values := range fields {
			if len(values) != 1 {
				return nil, wire, fmt.Errorf("form fixture repeats %s", name)
			}
			value[name] = values[0]
		}
		return value, wire, nil
	default:
		return nil, wire, fmt.Errorf("fixture media type %s has no request witness decoder", kind)
	}
}

// populateBinaryFiles ensures multipart schemas with binary properties emit file parts even when
// the operation's admitted fixture used application/json.
func (wire *bodyWire) populateBinaryFiles(document, raw schema) {
	if wire.media != "multipart/form-data" {
		return
	}
	stated, err := resolve(document, raw)
	if err != nil {
		return
	}
	for name, prop := range object(stated["properties"]) {
		if _, held := wire.files[name]; held {
			continue
		}
		resolved, err := resolve(document, prop)
		if err != nil {
			continue
		}
		if text(resolved["format"]) == "binary" || text(resolved["contentEncoding"]) == "binary" || text(resolved["contentMediaType"]) != "" {
			wire.files[name] = filePart{filename: name + ".bin", contentType: "application/octet-stream"}
		}
	}
}

func (wire bodyWire) encode(sample Sample, value any) (Sample, error) {
	sample = cloneSample(sample)
	switch wire.media {
	case "application/json", "":
		sample.Body = marshal(value)
		sample.Type = "application/json"
	case "multipart/form-data":
		fields, ok := value.(map[string]any)
		if !ok {
			return Sample{}, fmt.Errorf("multipart schema witness is not an object")
		}
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary("required-members-boundary"); err != nil {
			return Sample{}, err
		}
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			content := scalarText(fields[name])
			if file, held := wire.files[name]; held {
				header := textproto.MIMEHeader{}
				header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": name, "filename": file.filename}))
				if file.contentType != "" {
					header.Set("Content-Type", file.contentType)
				}
				part, err := writer.CreatePart(header)
				if err != nil {
					return Sample{}, err
				}
				if _, err := io.WriteString(part, content); err != nil {
					return Sample{}, err
				}
			} else if err := writer.WriteField(name, content); err != nil {
				return Sample{}, err
			}
		}
		if err := writer.Close(); err != nil {
			return Sample{}, err
		}
		sample.Body, sample.Type = body.Bytes(), writer.FormDataContentType()
	case "application/x-www-form-urlencoded":
		fields, ok := value.(map[string]any)
		if !ok {
			return Sample{}, fmt.Errorf("form schema witness is not an object")
		}
		values := url.Values{}
		for name, value := range fields {
			values.Set(name, scalarText(value))
		}
		sample.Body, sample.Type = []byte(values.Encode()), wire.media
	default:
		return Sample{}, fmt.Errorf("request media type %s has no wire witness encoder", wire.media)
	}
	return sample, nil
}

func parameterValues(p Parameter, value any) (url.Values, error) {
	style := p.Style
	if style == "" {
		if p.In == "query" || p.In == "cookie" {
			style = "form"
		} else {
			style = "simple"
		}
	}
	values := url.Values{}
	if fields, ok := value.(map[string]any); ok {
		var parts []string
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			word := scalarText(fields[name])
			switch {
			case p.In == "query" && style == "deepObject":
				values.Set(p.Name+"["+name+"]", word)
			case p.In == "query" && style == "form" && p.Explode:
				values.Set(name, word)
			case style == "simple" && p.Explode:
				parts = append(parts, name+"="+word)
			default:
				parts = append(parts, name, word)
			}
		}
		if len(values) == 0 {
			values.Set(p.Name, strings.Join(parts, ","))
		}
		return values, nil
	}
	if items, ok := value.([]any); ok {
		var parts []string
		for _, item := range items {
			parts = append(parts, scalarText(item))
		}
		delimiter := ","
		switch style {
		case "spaceDelimited":
			delimiter = " "
		case "pipeDelimited":
			delimiter = "|"
		case "form", "simple":
		default:
			return nil, fmt.Errorf("parameter %s has unsupported array style %s", p.Name, style)
		}
		if style == "form" && p.Explode {
			values[p.Name] = parts
		} else {
			values.Set(p.Name, strings.Join(parts, delimiter))
		}
		return values, nil
	}
	if style != "form" && style != "simple" {
		return nil, fmt.Errorf("parameter %s has unsupported scalar style %s", p.Name, style)
	}
	values.Set(p.Name, scalarText(value))
	return values, nil
}

func wireParameterSample(p Parameter, values url.Values) any {
	kind := schemaType(p.Schema)
	if kind == "object" {
		fields := map[string]any{}
		for name, raw := range object(p.Schema["properties"]) {
			key := name
			if p.Style == "deepObject" {
				key = p.Name + "[" + name + "]"
			}
			if words := values[key]; len(words) > 0 {
				fields[name] = parameterSample(Parameter{Schema: object(raw)}, words)
			}
		}
		return fields
	}
	if kind == "array" && !p.Explode {
		separator := ","
		if p.Style == "spaceDelimited" {
			separator = " "
		}
		if p.Style == "pipeDelimited" {
			separator = "|"
		}
		if words := values[p.Name]; len(words) > 0 {
			return parameterSample(Parameter{Schema: p.Schema, Explode: true}, strings.Split(words[0], separator))
		}
	}
	if kind == "integer" {
		if _, err := strconv.ParseInt(values.Get(p.Name), 10, 64); err != nil {
			return nil
		}
	}
	return parameterSample(p, values[p.Name])
}
