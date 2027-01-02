//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type fanoutVectors struct {
	Headers struct {
		Valid   [][][2]string `json:"valid"`
		Refused [][][2]string `json:"refused"`
	} `json:"headers"`
	UnlistedHeaderKinds [][][2]string `json:"unlisted_header_kinds"`
	HeaderValues        struct {
		Refused []fanoutHeaderValue `json:"refused"`
	} `json:"header_values"`
	Bodies struct {
		Valid   []fanoutBodyVector `json:"valid"`
		Refused []fanoutBodyVector `json:"refused"`
	} `json:"bodies"`
	Forms map[string]struct {
		Valid   []string `json:"valid"`
		Refused []string `json:"refused"`
	} `json:"forms"`
	BehindLists struct {
		Valid   []string `json:"valid"`
		Refused []string `json:"refused"`
	} `json:"behind_lists"`
	Keys struct {
		Valid   []fanoutKeyVector `json:"valid"`
		Refused []fanoutKeyVector `json:"refused"`
	} `json:"keys"`
	UnlistedGapReasons []string `json:"unlisted_gap_reasons"`
	UnknownBegan       struct {
		Place string   `json:"place"`
		Read  []string `json:"read"`
	} `json:"unknown_began"`
}

type fanoutHeaderValue struct {
	MailboxID    string `json:"mailbox_id"`
	Before       string `json:"before"`
	LogSeq       string `json:"log_seq"`
	LogID        string `json:"log_id"`
	ListSeq      string `json:"list_seq"`
	MessageID    string `json:"message_id"`
	Kind         string `json:"kind"`
	LogTime      string `json:"log_time"`
	Change       string `json:"change"`
	FirstSubject string `json:"first_subject"`
}

type fanoutBodyVector struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type fanoutKeyVector struct {
	Kind    string `json:"kind"`
	Slice   int    `json:"slice"`
	Session string `json:"session"`
	Store   string `json:"store"`
	Key     string `json:"key"`
}

func fanoutVectorCodec[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) func([]byte) ([]byte, error) {
	return func(raw []byte) ([]byte, error) {
		v, err := decode(raw)
		if err != nil {
			return nil, err
		}
		return encode(v)
	}
}

type fanoutFormCodec struct {
	decode func([]byte) error
	codec  func([]byte) ([]byte, error)
}

func fanoutFormCodecOf[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) fanoutFormCodec {
	return fanoutFormCodec{
		decode: func(raw []byte) error {
			_, err := decode(raw)
			return err
		},
		codec: fanoutVectorCodec(decode, encode),
	}
}

func readFanoutVectors(t *testing.T) fanoutVectors {
	t.Helper()
	var vectors fanoutVectors
	readVectors(t, "fanout", &vectors)
	return vectors
}

func TestFanoutFormVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	codecs := map[string]fanoutFormCodec{
		"FanoutRow":      fanoutFormCodecOf(native.DecodeFanoutRow, native.FanoutRow.Encode),
		"FanoutPlace":    fanoutFormCodecOf(native.DecodeFanoutPlace, native.FanoutPlace.Encode),
		"FanoutOwner":    fanoutFormCodecOf(native.DecodeFanoutOwner, native.FanoutOwner.Encode),
		"FanoutBehind":   fanoutFormCodecOf(native.DecodeFanoutBehind, native.FanoutBehind.Encode),
		"FanoutSign":     fanoutFormCodecOf(native.DecodeFanoutSign, native.FanoutSign.Encode),
		"FanoutLoss":     fanoutFormCodecOf(native.DecodeFanoutLoss, native.FanoutLoss.Encode),
		"FanoutGap":      fanoutFormCodecOf(native.DecodeFanoutGap, native.FanoutGap.Encode),
		"FanoutQuestion": fanoutFormCodecOf(native.DecodeFanoutQuestion, native.FanoutQuestion.Encode),
		"FanoutAnswer":   fanoutFormCodecOf(native.DecodeFanoutAnswer, native.FanoutAnswer.Encode),
	}
	if len(vectors.Forms) != len(codecs) {
		t.Fatalf("the shared vectors hold %d forms, the test reads %d", len(vectors.Forms), len(codecs))
	}
	for name, codec := range codecs {
		t.Run(name, func(t *testing.T) {
			rows, ok := vectors.Forms[name]
			if !ok || len(rows.Valid) == 0 || len(rows.Refused) == 0 {
				t.Fatalf("missing %s vectors", name)
			}
			for _, raw := range rows.Valid {
				if got, err := codec.codec([]byte(raw)); err != nil || string(got) != raw {
					t.Errorf("%s: got %s (%v), want %s", name, got, err, raw)
				}
			}
			for _, raw := range rows.Refused {
				if err := codec.decode([]byte(raw)); err == nil {
					t.Errorf("%s: read %s", name, raw)
				}
			}
		})
	}
	t.Run("a gap reason that fan-out does not list", func(t *testing.T) { readsUnlistedGapReasons(t, vectors) })
	t.Run("a place whose began is not known", func(t *testing.T) { readsPlacesWithoutBegan(t, vectors) })
}

func readsUnlistedGapReasons(t *testing.T, vectors fanoutVectors) {
	longest := 0
	for _, raw := range vectors.UnlistedGapReasons {
		longest = max(longest, len(raw))
		var stored struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			t.Fatalf("vector %s: %v", raw, err)
		}
		gap, err := native.DecodeFanoutGap([]byte(raw))
		if err != nil || gap.Reason != stored.Reason {
			t.Errorf("%s: read reason %q (%v)", raw, gap.Reason, err)
			continue
		}
		if out, err := gap.Encode(); err == nil {
			t.Errorf("%s: wrote %s", raw, out)
		}
	}
	if longest != native.FanoutGapMaxBytes {
		t.Errorf("the longest gap entry holds %d bytes, want %d", longest, native.FanoutGapMaxBytes)
	}
}

func readsPlacesWithoutBegan(t *testing.T, vectors fanoutVectors) {
	want, err := native.DecodeFanoutPlace([]byte(vectors.UnknownBegan.Place))
	if err != nil || want.Began == nil || len(vectors.UnknownBegan.Read) == 0 {
		t.Fatalf("missing unknown began vectors: %+v (%v)", want, err)
	}
	want.Began = nil
	for _, raw := range vectors.UnknownBegan.Read {
		got, err := native.DecodeFanoutPlace([]byte(raw))
		if err != nil || got != want {
			t.Errorf("%s: read %+v (%v), want %+v", raw, got, err, want)
			continue
		}
		if out, err := got.Encode(); err == nil {
			t.Errorf("%s: wrote %s", raw, out)
		}
	}
}

func fanoutBodyCodec(kind string) func([]byte) ([]byte, error) {
	if kind == native.SessionMailCopyKindProjectRemoved {
		return fanoutVectorCodec(native.DecodeRemovalBody, native.RemovalBody.Encode)
	}
	return fanoutVectorCodec(
		func(raw []byte) (native.CopyBody, error) { return native.DecodeCopyBody(kind, raw) },
		func(body native.CopyBody) ([]byte, error) { return body.Encode(kind) },
	)
}

func TestTheRefusalOfARepeatedMemberNamesIt(t *testing.T) {
	for _, raw := range []string{`{"reason":"stood_still","since":1,"since":2}`, `{"reason":"stood_still","since":1,"sinc\u0065":2}`} {
		if _, err := native.DecodeFanoutGap([]byte(raw)); err == nil || !strings.Contains(err.Error(), "repeated member since") {
			t.Errorf("%s: %v does not name the member since", raw, err)
		}
	}
}

func TestFanoutCopyBodyVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	for _, v := range vectors.Bodies.Valid {
		if got, err := fanoutBodyCodec(v.Kind)([]byte(v.Text)); err != nil || string(got) != v.Text {
			t.Errorf("%s: got %s (%v), want %s", v.Kind, got, err, v.Text)
		}
	}
	for _, v := range vectors.Bodies.Refused {
		if got, err := fanoutBodyCodec(v.Kind)([]byte(v.Text)); err == nil {
			t.Errorf("%s: accepted %s as %s", v.Kind, v.Text, got)
		}
	}
}

func TestWhatALoginEntryAsks(t *testing.T) {
	login := []string{"ACME", "CORE"}
	for _, v := range []struct {
		name                   string
		entry                  native.LoginEntry
		want                   native.LoginEntry
		fulfilled, fulfillable bool
	}{
		{"no entry", "", "", true, true},
		{"one key", native.NewLoginEntry([]string{"ACME"}, 0), "login:ACME", true, true},
		{"two keys, one of the login", native.NewLoginEntry([]string{"PRIV", "CORE", "PRIV"}, 0), "login:CORE,PRIV", true, true},
		{"a key of another login", native.NewLoginEntry([]string{"PRIV"}, 0), "login:PRIV", false, true},
		{"no key", native.NewLoginEntry(nil, 0), "login:", false, false},
		{"as many keys as a list holds", native.NewLoginEntry([]string{"ACME"}, native.CopyProtectedProjectsMax-1), "login:ACME", true, true},
		{"one key more than a list holds", native.NewLoginEntry([]string{"ACME"}, native.CopyProtectedProjectsMax), "login:", false, false},
		{"a text that is no entry", "ACME", "ACME", false, false},
	} {
		t.Run(v.name, func(t *testing.T) {
			names := func(project string) bool { return slices.Contains(login, project) }
			if v.entry != v.want || v.entry.FulfilledBy(names) != v.fulfilled || v.entry.Fulfillable() != v.fulfillable {
				t.Errorf("entry %q: fulfilled %v, fulfillable %v; want %q, %v, %v", v.entry, v.entry.FulfilledBy(names), v.entry.Fulfillable(), v.want, v.fulfilled, v.fulfillable)
			}
		})
	}
}

func TestAListOfProtectingProjectsIsReadInAnyOrder(t *testing.T) {
	full := make([]string, native.CopyProtectedProjectsMax+1)
	for i := range full {
		full[i] = fmt.Sprintf("P%04d", i)
	}
	for _, v := range []struct {
		name    string
		entries []string
		want    native.ProtectedProjects
	}{
		{"plain keys", []string{"PRIV", "HIDE"}, native.ProtectedProjects{Projects: []string{"PRIV", "HIDE"}}},
		{"more plain keys than a body holds", full, native.ProtectedProjects{Projects: full}},
		{"the login entry first", []string{"login:ACME,CORE", "PRIV"}, native.ProtectedProjects{Projects: []string{"PRIV"}, Login: "login:ACME,CORE"}},
		{"nobody", []string{"login:"}, native.ProtectedProjects{Projects: []string{}, Login: "login:"}},
	} {
		t.Run(v.name, func(t *testing.T) {
			if got, err := native.ParseProtectedProjects(slices.Clone(v.entries)); err != nil || !reflect.DeepEqual(got, v.want) {
				t.Errorf("read %+v (%v), want %+v", got, err, v.want)
			}
		})
	}
	for name, entries := range map[string][]string{
		"an empty entry":        {""},
		"another word":          {"role:ACME"},
		"two login entries":     {"login:ACME", "login:CORE"},
		"one login entry twice": {"login:ACME", "login:ACME"},
		"unsorted keys":         {"login:CORE,ACME"},
		"a repeated key":        {"login:ACME,ACME"},
		"a key of none":         {"login:ACME,"},
		"white space":           {"login: ACME"},
		"too many keys":         append(slices.Clone(full[1:]), "login:ACME"),
		"too many login keys":   {"login:" + strings.Join(full, ",")},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := native.ParseProtectedProjects(entries); err == nil {
				t.Errorf("read %+v, want a refusal", got)
			}
		})
	}
}

func headerMap(lines [][2]string) map[string][]string {
	headers := make(map[string][]string)
	for _, line := range lines {
		headers[line[0]] = append(headers[line[0]], line[1])
	}
	return headers
}

func TestFanoutCopyHeaderReadsAKindThatFanoutDoesNotList(t *testing.T) {
	vectors := readFanoutVectors(t)
	if len(vectors.UnlistedHeaderKinds) == 0 {
		t.Fatal("missing unlisted header kinds")
	}
	for _, lines := range vectors.UnlistedHeaderKinds {
		headers := headerMap(lines)
		got, err := native.ParseCopyHeader(headers)
		if err != nil || got.Kind != headers[native.HeaderKind][0] || got.LogSeq == 0 {
			t.Errorf("header %v: read %+v (%v)", headers, got, err)
			continue
		}
		if written, err := got.Encode(); err == nil {
			t.Errorf("kind %q: wrote %v", got.Kind, written)
		}
	}
}

func TestFanoutCopyHeaderVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	for _, rows := range []struct {
		lines [][][2]string
		valid bool
	}{{vectors.Headers.Valid, true}, {vectors.Headers.Refused, false}} {
		for _, lines := range rows.lines {
			headers := headerMap(lines)
			got, err := native.ParseCopyHeader(headers)
			if (err == nil) != rows.valid {
				t.Errorf("header %v: %v", headers, err)
				continue
			}
			if !rows.valid {
				continue
			}
			if encoded, err := got.Encode(); err != nil || !reflect.DeepEqual(encoded, headers) {
				t.Errorf("header roundtrip %v (%v), want %v", encoded, err, headers)
			}
		}
	}
}

func TestFanoutCopyHeaderEncodeRefusesTheSharedValues(t *testing.T) {
	vectors := readFanoutVectors(t)
	if len(vectors.HeaderValues.Refused) == 0 {
		t.Fatal("missing header value vectors")
	}
	number := func(text string) uint64 {
		if text == "" {
			return 0
		}
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			t.Fatalf("vector number %q: %v", text, err)
		}
		return n
	}
	for _, v := range vectors.HeaderValues.Refused {
		var logTime int64
		if v.LogTime != "" {
			var err error
			if logTime, err = strconv.ParseInt(v.LogTime, 10, 64); err != nil {
				t.Fatalf("vector time %q: %v", v.LogTime, err)
			}
		}
		header := native.CopyHeader{
			MailboxID: v.MailboxID, MailboxBefore: number(v.Before), LogSeq: number(v.LogSeq), LogID: v.LogID,
			ListSeq: number(v.ListSeq), MessageID: v.MessageID, Kind: v.Kind, LogTime: logTime, Change: number(v.Change),
			FirstSubject: v.FirstSubject,
		}
		if lines, err := header.Encode(); err == nil {
			t.Errorf("%+v encoded as %v", header, lines)
		}
	}
}

type fanoutNumber struct {
	Form         string   `json:"form"`
	Header       string   `json:"header"`
	Path         []string `json:"path"`
	Go           []string `json:"go"`
	Kind         string   `json:"kind"`
	Zero         bool     `json:"zero"`
	Most         string   `json:"most"`
	Past         string   `json:"past"`
	ReadOptional bool     `json:"read_optional"`
}

type numberWalk struct {
	docs  []any
	read  func(doc any) (any, error)
	write func(value any) (any, error)
}

func parseDoc(text []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var doc any
	err := decoder.Decode(&doc)
	return doc, err
}

func jsonDoc(t *testing.T, text string) any {
	t.Helper()
	doc, err := parseDoc([]byte(text))
	if err != nil {
		t.Fatalf("base vector %s: %v", text, err)
	}
	return doc
}

func jsonText(doc any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(doc)
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), err
}

func jsonNumberWalk[T any](t *testing.T, bases []string, decode func([]byte) (T, error), encode func(T) ([]byte, error)) numberWalk {
	walk := numberWalk{
		read: func(doc any) (any, error) {
			raw, err := jsonText(doc)
			if err != nil {
				return nil, err
			}
			return decode(raw)
		},
		write: func(value any) (any, error) {
			raw, err := encode(value.(T))
			if err != nil {
				return nil, err
			}
			return parseDoc(raw)
		},
	}
	for _, base := range bases {
		walk.docs = append(walk.docs, jsonDoc(t, base))
	}
	return walk
}

func docAt(doc any, path []string) (any, bool) {
	for _, step := range path {
		switch node := doc.(type) {
		case map[string]any:
			item, ok := node[step]
			if !ok {
				return nil, false
			}
			doc = item
		case []any:
			i, err := strconv.Atoi(step)
			if err != nil || i >= len(node) {
				return nil, false
			}
			doc = node[i]
		default:
			return nil, false
		}
	}
	return doc, true
}

func docPut(doc any, path []string, item any) any {
	if len(path) == 0 {
		return item
	}
	switch node := doc.(type) {
	case map[string]any:
		copied := make(map[string]any, len(node))
		for key, value := range node {
			copied[key] = value
		}
		copied[path[0]] = docPut(node[path[0]], path[1:], item)
		return copied
	case []any:
		copied := append([]any(nil), node...)
		i, _ := strconv.Atoi(path[0])
		copied[i] = docPut(node[i], path[1:], item)
		return copied
	}
	return doc
}

func goNumber(value any, path []string) (root, target reflect.Value) {
	root = reflect.New(reflect.TypeOf(value)).Elem()
	root.Set(reflect.ValueOf(value))
	target = root
	for _, step := range path {
		if target.Kind() == reflect.Pointer {
			if target.IsNil() {
				return root, reflect.Value{}
			}
			target = target.Elem()
		}
		if target.Kind() == reflect.Struct {
			target = target.FieldByName(step)
			continue
		}
		i, _ := strconv.Atoi(step)
		target = target.Index(i)
	}
	return root, target
}

func setGoNumber(target reflect.Value, text string) bool {
	if target.Kind() == reflect.Int64 {
		n, err := strconv.ParseInt(text, 10, 64)
		target.SetInt(n)
		return err == nil
	}
	n, err := strconv.ParseUint(text, 10, 64)
	target.SetUint(n)
	return err == nil
}

func goHolds(target reflect.Value, text string) bool {
	if target.Kind() == reflect.Int64 {
		n, err := strconv.ParseInt(text, 10, 64)
		return err == nil && target.Int() == n
	}
	n, err := strconv.ParseUint(text, 10, 64)
	return err == nil && target.Uint() == n
}

func writtenText(out any, path []string) (string, bool) {
	value, _ := docAt(out, path)
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	}
	return "", false
}

func TestFanoutNumberFields(t *testing.T) {
	vectors := readFanoutVectors(t)
	var numbers struct {
		Numbers []fanoutNumber `json:"numbers"`
	}
	readVectors(t, "fanout-numbers", &numbers)
	var messages, removals []string
	for _, body := range vectors.Bodies.Valid {
		if body.Kind == native.SessionMailCopyKindProjectRemoved {
			removals = append(removals, body.Text)
		} else {
			messages = append(messages, body.Text)
		}
	}
	header := numberWalk{
		read: func(doc any) (any, error) {
			lines := make(map[string][]string)
			for name, value := range doc.(map[string]any) {
				lines[name] = []string{value.(string)}
			}
			return native.ParseCopyHeader(lines)
		},
		write: func(value any) (any, error) {
			lines, err := value.(native.CopyHeader).Encode()
			doc := make(map[string]any, len(lines))
			for name, values := range lines {
				doc[name] = strings.Join(values, ",")
			}
			return doc, err
		},
	}
	for _, lines := range vectors.Headers.Valid {
		doc := make(map[string]any)
		for _, line := range lines {
			doc[line[0]] = line[1]
		}
		header.docs = append(header.docs, doc)
	}
	walks := map[string]numberWalk{
		"CopyHeader": header,
		"CopyBody": jsonNumberWalk(t, messages,
			func(raw []byte) (native.CopyBody, error) {
				return native.DecodeCopyBody(native.SessionMailCopyKindMessage, raw)
			},
			func(body native.CopyBody) ([]byte, error) { return body.Encode(native.SessionMailCopyKindMessage) }),
		"RemovalBody":    jsonNumberWalk(t, removals, native.DecodeRemovalBody, native.RemovalBody.Encode),
		"FanoutGap":      jsonNumberWalk(t, vectors.Forms["FanoutGap"].Valid, native.DecodeFanoutGap, native.FanoutGap.Encode),
		"FanoutRow":      jsonNumberWalk(t, vectors.Forms["FanoutRow"].Valid, native.DecodeFanoutRow, native.FanoutRow.Encode),
		"FanoutPlace":    jsonNumberWalk(t, vectors.Forms["FanoutPlace"].Valid, native.DecodeFanoutPlace, native.FanoutPlace.Encode),
		"FanoutOwner":    jsonNumberWalk(t, vectors.Forms["FanoutOwner"].Valid, native.DecodeFanoutOwner, native.FanoutOwner.Encode),
		"FanoutBehind":   jsonNumberWalk(t, vectors.Forms["FanoutBehind"].Valid, native.DecodeFanoutBehind, native.FanoutBehind.Encode),
		"FanoutSign":     jsonNumberWalk(t, vectors.Forms["FanoutSign"].Valid, native.DecodeFanoutSign, native.FanoutSign.Encode),
		"FanoutLoss":     jsonNumberWalk(t, vectors.Forms["FanoutLoss"].Valid, native.DecodeFanoutLoss, native.FanoutLoss.Encode),
		"FanoutQuestion": jsonNumberWalk(t, vectors.Forms["FanoutQuestion"].Valid, native.DecodeFanoutQuestion, native.FanoutQuestion.Encode),
		"FanoutAnswer":   jsonNumberWalk(t, vectors.Forms["FanoutAnswer"].Valid, native.DecodeFanoutAnswer, native.FanoutAnswer.Encode),
	}
	if len(numbers.Numbers) == 0 {
		t.Fatal("missing number fields")
	}
	for _, c := range numbers.Numbers {
		path := c.Path
		if c.Header != "" {
			path = []string{c.Header}
		}
		t.Run(c.Form+"."+strings.Join(c.Path, "."), func(t *testing.T) {
			walk, ok := walks[c.Form]
			if !ok {
				t.Fatalf("no codec reads %s", c.Form)
			}
			stored := func(text string) any {
				if c.Kind == "int" {
					return json.Number(text)
				}
				return text
			}
			decode := func(doc any, text string) (reflect.Value, error) {
				value, err := walk.read(docPut(doc, path, stored(text)))
				if err != nil {
					return reflect.Value{}, err
				}
				_, target := goNumber(value, c.Go)
				return target, nil
			}
			encode := func(doc any, text string) (out any, representable bool, err error) {
				value, err := walk.read(doc)
				if err != nil {
					t.Fatalf("base %v: %v", doc, err)
				}
				root, target := goNumber(value, c.Go)
				if !setGoNumber(target, text) {
					return nil, false, nil
				}
				out, err = walk.write(root.Interface())
				return out, true, err
			}
			holds := func(doc any, text string) bool {
				target, err := decode(doc, text)
				if err != nil || !goHolds(target, text) {
					return false
				}
				out, _, err := encode(doc, text)
				written, present := writtenText(out, path)
				return err == nil && present && written == text
			}
			var docs []any
			for _, doc := range walk.docs {
				if _, ok := docAt(doc, path); ok {
					docs = append(docs, doc)
				}
			}
			var base any
			for _, doc := range docs {
				if holds(doc, "1") {
					base = doc
					break
				}
			}
			if base == nil {
				t.Fatal("no valid vector holds the field with 1")
			}
			for _, text := range []string{"1", c.Most} {
				if !holds(base, text) {
					target, err := decode(base, text)
					out, _, writeErr := encode(base, text)
					t.Errorf("%s: read %v (%v), written as %v (%v)", text, target, err, out, writeErr)
				}
			}
			if target, err := decode(base, c.Past); target.IsValid() || (err == nil) != c.ReadOptional {
				t.Errorf("read %s as %v (%v)", c.Past, target, err)
			}
			if out, representable, err := encode(base, c.Past); representable && err == nil {
				t.Errorf("wrote %s as %v with no error", c.Past, out)
			}
			if c.Zero {
				held := false
				for _, doc := range docs {
					held = held || holds(doc, "0")
				}
				if !held {
					t.Error("no valid vector reads and writes 0")
				}
				return
			}
			for _, doc := range docs {
				if _, err := decode(doc, "0"); err == nil {
					t.Errorf("read 0 into %v with no error", doc)
				}
				out, _, err := encode(doc, "0")
				if _, present := writtenText(out, path); err == nil && present {
					t.Errorf("wrote 0 from %v as %v", doc, out)
				}
			}
		})
	}
}

func TestFanoutBehindListVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	mark, err := native.DecodeFanoutBehind([]byte(vectors.Forms["FanoutBehind"].Valid[0]))
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range vectors.BehindLists.Valid {
		mark.List = json.RawMessage(list)
		raw, err := mark.Encode()
		if err != nil {
			t.Errorf("list %q: %v", list, err)
			continue
		}
		if got, err := native.DecodeFanoutBehind(raw); err != nil || string(got.List) != list {
			t.Errorf("list %q came back as %q (%v)", list, got.List, err)
		}
	}
	for _, list := range vectors.BehindLists.Refused {
		mark.List = json.RawMessage(list)
		if raw, err := mark.Encode(); err == nil {
			t.Errorf("list %q encoded as %s", list, raw)
		}
	}
}

func TestFanoutKeyVectors(t *testing.T) {
	vectors := readFanoutVectors(t)
	key := func(v fanoutKeyVector) (string, error) {
		switch v.Kind {
		case "row":
			return native.FanoutRowKey(v.Slice, v.Session)
		case "behind":
			return native.FanoutBehindKey(v.Slice, v.Session)
		case "place":
			return native.FanoutPlaceKey(v.Slice)
		case "owner":
			return native.FanoutOwnerKey(v.Slice)
		case "sign":
			return native.FanoutSignKey(v.Slice)
		case "loss":
			return native.FanoutLossKey(v.Store)
		}
		t.Fatalf("no key of kind %q", v.Kind)
		return "", nil
	}
	for _, v := range vectors.Keys.Valid {
		if got, err := key(v); err != nil || got != v.Key {
			t.Errorf("%+v: %q (%v)", v, got, err)
		}
	}
	for _, v := range vectors.Keys.Refused {
		if got, err := key(v); err == nil {
			t.Errorf("%+v: accepted as %q", v, got)
		}
	}
}

func TestFanoutMaximumValues(t *testing.T) {
	const ns = int64(9223372036854775807)
	const seq = uint64(native.JSONSequenceMax)
	store := strings.Repeat("s", native.SessionStoreIDMaxBytes)
	id := strings.Repeat("f", 32)
	digest := strings.Repeat("f", 64)
	entry := &native.FanoutListEntry{LogSeq: seq, WriteID: id, FirstSeq: seq, WriteBefore: id, StoredAt: ns, LogID: store, RecordsID: store}
	steps := make([]uint64, native.FanoutStepsMax)
	for i := range steps {
		steps[i] = seq
	}
	var counts [native.FanoutNewSessionNames]native.FanoutNameCount
	for i := range counts {
		counts[i] = native.FanoutNameCount{Count: seq, LastSeq: seq}
	}
	protecting := make([]string, native.CopyProtectedProjectsMax)
	for i := range protecting {
		protecting[i] = fmt.Sprintf("A%09d", i)
	}
	body := native.CopyBody{FirstAt: native.JSONSequenceMax, PublicationDigest: digest, Publisher: native.CopyPublisherLegionDaemon, MentionDedupeKeys: map[string]string{"s": strings.Repeat("m", native.CopyMentionKeysMaxBytes-8)}, OriginSubject: strings.Repeat("\"", native.SubjectMaxBytes), OriginProject: "A123456789", ProtectedProjects: native.ProtectedProjects{Projects: protecting, Login: native.CopyLoginProjectsPrefix}, SourceProjects: protecting[:native.CopySourceProjectsMax], Body: strings.Repeat("b", native.CopyTextMaxBytes-2)}
	timeSign := native.FanoutSign{Store: store, Bucket: store, Seq: seq, StoredAt: seq}
	logSign, entrySign, placeSign := timeSign, timeSign, timeSign
	logSign.PublicationDigest, entrySign.WriteID = digest, id
	placeSign.LookSum, placeSign.LookSeq, placeSign.LookAt = strings.Repeat("f", 16), seq, seq
	timeMax := native.FanoutSignMaxBytes - len(`,"look_sum":"","look_seq":"9007199254740991","look_at":"9007199254740991"`) - 16
	for _, v := range []struct {
		name   string
		max    int
		encode func() ([]byte, error)
	}{
		{"row", native.FanoutRowMaxBytes, native.FanoutRow{Copy: seq, Gap: true, StoredAt: ns, MailboxID: store, MessageID: digest, LogID: store, LogSeq: seq, LogTime: ns, Change: seq, FromChange: seq, FromListLogSeq: seq, List: entry, PreviousList: entry, RemovalSeq: seq, Steps: steps, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: seq, StoredAt: ns}, ReadyOwed: &native.FanoutListID{LogSeq: seq, WriteID: id}}.Encode},
		{"place", native.FanoutPlaceMaxBytes, native.FanoutPlace{LogID: store, LogSeq: seq, LogAt: ns, LookSum: strings.Repeat("f", 16), LookSeq: seq, LookAt: ns, Began: &native.FanoutBegan{LogID: store, LogSeq: seq}, MailboxID: store, MailboxSeq: seq, NamedSeq: seq, NamedLogID: store, NamedAt: ns, EmptyAt: ns, Stopped: &native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: ns}}.Encode},
		{"owner", native.FanoutOwnerMaxBytes, native.FanoutOwner{Process: strings.Repeat("\"", native.FanoutProcessMaxBytes)}.Encode},
		{"behind", native.FanoutBehindMaxBytes, native.FanoutBehind{LogID: store, LogSeq: seq, LogAt: ns, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-8) + `"}`), ListLogSeq: seq, ListLogID: store, ListWriteID: id, ListCountFrom: seq, Change: seq, Reason: native.FanoutBehindRightsNotReadable, NewSession: &native.FanoutNewSession{Counts: counts, LogFirst: seq}, OwesSince: native.JSONSequenceMax}.Encode},
		{"place sign", native.FanoutSignMaxBytes, placeSign.Encode},
		{"copy or log sign", timeMax + len(`,"publication_digest":""`) + len(digest), logSign.Encode},
		{"row-entry sign", timeMax + len(`,"write_id":""`) + len(id), entrySign.Encode},
		{"sign of a time alone", timeMax, timeSign.Encode},
		{"loss", native.FanoutLossMaxBytes, native.FanoutLoss{Value: id, Before: id, Through: seq, At: seq, StreamID: strings.Repeat("s", native.StreamIDMaxBytes)}.Encode},
		{"listed gap", native.FanoutGapMaxBytes - (native.SessionWordMaxBytes - len(native.FanoutGapChainNotReadable)), native.FanoutGap{Reason: native.FanoutGapChainNotReadable, LastLostLogSeq: seq, Since: native.JSONSequenceMax}.Encode},
		{"copy body", native.CopyBodyMaxBytes, func() ([]byte, error) { return body.Encode(native.SessionMailCopyKindMessage) }},
		{"removal body", native.RemovalBodyMaxBytes, native.RemovalBody{FirstAt: native.JSONSequenceMax, OriginProject: "A123456789"}.Encode},
	} {
		if raw, err := v.encode(); err != nil || len(raw) != v.max {
			t.Errorf("%s: size %d (%v), want %d", v.name, len(raw), err, v.max)
		}
	}
	for _, sign := range []native.FanoutSign{placeSign, logSign, entrySign, timeSign} {
		raw, err := sign.Encode()
		if got, decodeErr := native.DecodeFanoutSign(raw); err != nil || decodeErr != nil || got != sign {
			t.Errorf("sign %+v read back as %+v (%v, %v)", sign, got, err, decodeErr)
		}
	}
	largest := native.CopyHeader{MailboxID: store, MailboxBefore: seq, LogSeq: seq, LogID: store, ListSeq: seq, MessageID: digest, Kind: native.SessionMailCopyKindProjectRemoved, LogTime: ns, Change: seq, FirstSubject: strings.Repeat("s", native.SubjectMaxBytes)}
	gap := native.CopyHeader{MailboxID: store, MailboxBefore: seq, LogID: store, MessageID: digest, Kind: native.SessionLiveGap, Change: seq}
	for _, h := range []struct {
		value native.CopyHeader
		max   int
	}{{largest, native.CopyHeaderBlockMaxBytes}, {gap, native.FanoutGapHeaderMaxBytes}} {
		encoded, err := h.value.Encode()
		if err != nil {
			t.Fatalf("header %+v: %v", h.value, err)
		}
		var lines native.Headers
		for name, values := range encoded {
			for _, value := range values {
				lines = append(lines, native.HeaderField{Name: name, Value: value})
			}
		}
		raw, err := native.EncodeHeaderBlock(lines)
		if err != nil || len(raw) != h.max {
			t.Errorf("header: size %d (%v), want %d", len(raw), err, h.max)
		}
		if got, err := native.ParseCopyHeader(encoded); err != nil || got != h.value {
			t.Errorf("header %+v read back as %+v (%v)", h.value, got, err)
		}
	}
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	last := native.FanoutSlices - 1
	if row, err := native.FanoutRowKey(last, sid); err != nil || len(row) != native.FanoutKeyMaxBytes {
		t.Errorf("the longest key is %d bytes (%v), want %d", len(row), err, native.FanoutKeyMaxBytes)
	}
	for _, key := range []struct {
		build func() (string, error)
		max   int
	}{
		{func() (string, error) { return native.FanoutRowKey(last, sid) }, native.FanoutRowSubjectMaxBytes},
		{func() (string, error) { return native.FanoutBehindKey(last, sid) }, native.FanoutBehindSubjectMaxBytes},
		{func() (string, error) { return native.FanoutPlaceKey(last) }, native.FanoutPlaceSubjectMaxBytes},
		{func() (string, error) { return native.FanoutOwnerKey(last) }, native.FanoutOwnerSubjectMaxBytes},
		{func() (string, error) { return native.FanoutSignKey(last) }, native.FanoutSignSubjectMaxBytes},
		{func() (string, error) { return native.FanoutLossKey(native.FanoutLossStoreMailboxes) }, native.FanoutLossSubjectMaxBytes},
	} {
		value, err := key.build()
		if subject := "$KV." + native.FanoutBucket + "." + value; err != nil || len(subject) != key.max {
			t.Errorf("key subject: size %d (%v), want %d", len(subject), err, key.max)
		}
	}
}

func TestFanoutEncodeRefusesWhatTheFormDoesNotHold(t *testing.T) {
	store := strings.Repeat("s", 65)
	digest := strings.Repeat("a", 64)
	id := strings.Repeat("f", 32)
	gapRow := func(logSeq uint64, logTime, gapAt int64) native.FanoutRow {
		return native.FanoutRow{Copy: 1, Gap: true, StoredAt: 1, MailboxID: store, MessageID: digest, LogID: store, LogSeq: logSeq, LogTime: logTime, GapAt: gapAt}
	}
	for name, encode := range map[string]func() ([]byte, error){
		"copy fields before the first copy":  native.FanoutRow{LogID: store, StoredAt: 1}.Encode,
		"steps before the first copy":        native.FanoutRow{LogID: store, Steps: []uint64{1}}.Encode,
		"a gap flag before the first copy":   native.FanoutRow{LogID: store, Gap: true}.Encode,
		"a source time with no log number":   gapRow(0, 1, 0).Encode,
		"a gap's time with no log number":    gapRow(0, 0, 1).Encode,
		"a log number with no time":          gapRow(1, 0, 0).Encode,
		"a log number with both times":       gapRow(1, 1, 1).Encode,
		"a move note without its list":       native.FanoutRow{LogID: store, FromChange: 1}.Encode,
		"a missing copy without its number":  native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogTime: 1, Since: 1}.Encode,
		"a missing copy without its time":    native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: 1, Since: 1}.Encode,
		"another gap with a missing copy":    native.FanoutGap{Reason: native.FanoutGapStoodStill, LogSeq: 1, LogTime: 1, Since: 1}.Encode,
		"a log time with no log message":     native.FanoutPlace{LogID: store, LogAt: 1, Began: &native.FanoutBegan{LogID: store}, MailboxID: store}.Encode,
		"a place with a malformed began":     native.FanoutPlace{LogID: store, Began: &native.FanoutBegan{LogID: "bad id"}, MailboxID: store}.Encode,
		"a sign with a digest and a writer":  native.FanoutSign{Store: store, Bucket: store, Seq: 1, StoredAt: 1, PublicationDigest: digest, WriteID: id}.Encode,
		"a sign with a digest and a look":    native.FanoutSign{Store: store, Bucket: store, Seq: 1, StoredAt: 1, PublicationDigest: digest, LookSum: strings.Repeat("a", 16)}.Encode,
		"a sign with a writer and a look":    native.FanoutSign{Store: store, Bucket: store, Seq: 1, StoredAt: 1, WriteID: id, LookSum: strings.Repeat("a", 16)}.Encode,
		"a sign with a start and no look":    native.FanoutSign{Store: store, Bucket: store, Seq: 1, StoredAt: 1, LookSeq: 1}.Encode,
		"a sign with a look above its place": native.FanoutSign{Store: store, Bucket: store, Seq: 1, StoredAt: 1, LookSum: strings.Repeat("a", 16), LookSeq: 2}.Encode,
		"a follower without a topic":         native.FanoutAnswer{V: 1, LogID: store, Followers: []native.FanoutFollower{{Session: "ses_a"}}}.Encode,
		"a refusal with a slice's answer":    native.FanoutAnswer{V: 1, Refusal: &native.FanoutRefusal{Code: native.FanoutRefusedBadRequest, Reason: "x"}, LogID: store}.Encode,
		"a removal as a message body": func() ([]byte, error) {
			return native.CopyBody{FirstAt: 1, OriginProject: "ACME"}.Encode(native.SessionMailCopyKindProjectRemoved)
		},
	} {
		if raw, err := encode(); err == nil {
			t.Errorf("%s: encoded as %s", name, raw)
		}
	}
}
