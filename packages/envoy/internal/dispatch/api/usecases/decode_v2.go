package usecases

import (
	"bytes"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"slices"

	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type V2Decoder struct {
	requestkit.V2DecoderKey `dispatch:"private"`
	arms                    map[string]reflect.Type
	query                   routing.QuerySchema
	orders                  []keyset.Order
	ownPage                 routing.OwnPage
	tooLarge                *apicode.Refused
	form                    routing.FormFields
}

var (
	v2Decoders = map[requestkit.V2DecoderKey][]*V2Decoder{}
)

func cachedV2Decoder(key requestkit.V2DecoderKey, route core.ApiRoute) (*V2Decoder, error) {
	requestkit.V2DecodersMu.Lock()
	defer requestkit.V2DecodersMu.Unlock()
	for _, decoder := range v2Decoders[key] {
		if maps.Equal(decoder.arms, route.Body.Arms) && decoder.pagesAs(route) {
			return decoder, nil
		}
	}
	decoder, err := buildV2Decoder(key, route)
	if err != nil {
		return nil, err
	}
	v2Decoders[key] = append(v2Decoders[key], decoder)
	return decoder, nil
}

func NewV2Decoder(route core.ApiRoute) (*V2Decoder, error) {
	return cachedV2Decoder(requestkit.V2DecoderKey{
		Pattern: route.Pattern, QueryType: reflect.TypeOf(route.Query),
		BodyType: reflect.TypeOf(route.Body.Type), BodyKind: route.Body.Kind,
		Optional: route.Body.Optional, TextChecked: route.Body.TextChecked,
		List: route.List, BodyLimit: route.BodyLimitForAPI(),
		NoSession: route.NoSession, HumaReads: route.HumaReads, Sensitive: route.Body.Sensitive, Case: route.Ref.Entry && requestkit.RouteWrites(route), SwitchReads: route.SwitchReads,
	}, route)
}

func buildV2Decoder(key requestkit.V2DecoderKey, route core.ApiRoute) (*V2Decoder, error) {
	query, err := route.QuerySchema()
	if err != nil {
		return nil, fmt.Errorf("its Query: %w", err)
	}
	if _, pages := query.Field("limit"); pages && !key.List.Whole && key.List != (routing.ListBounds{}) &&
		(key.List.Default < 1 || key.List.Max < key.List.Default) {
		return nil, fmt.Errorf("its List bounds %+v: a list's default limit is 1 or more, and its largest limit no smaller", key.List)
	}
	if err := query.CheckOrders(route.Orders); err != nil {
		return nil, fmt.Errorf("its Orders: %w", err)
	}
	if err := requestkit.CheckV2Body(route.Body); err != nil {
		return nil, fmt.Errorf("its Body: %w", err)
	}
	decoder := &V2Decoder{
		V2DecoderKey: key, arms: maps.Clone(route.Body.Arms), query: query,
		orders: route.Orders, ownPage: route.OwnPage, tooLarge: core.BodyLimitRefusal(key.BodyLimit),
	}
	if key.BodyKind == routing.BodyUpload {
		decoder.form = routing.FormFieldsOf(key.BodyType)
	}
	return decoder, nil
}

func MustV2Decoder(route core.ApiRoute) *V2Decoder {
	decoder, err := NewV2Decoder(route)
	if err != nil {
		panic(fmt.Sprintf("%s %s: %v", route.Method, route.Pattern, err))
	}
	return decoder
}

func (s *Server) ReadV2Query(decoder *V2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, err := decoder.ReadQuery(r)
		if err != nil {
			requestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
			return
		}
		handler(w, decoded)
	}
}

func (s *Server) ReadV2Body(decoder *V2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	switch decoder.BodyKind {
	case routing.BodyJSON, routing.BodyStateUnion, routing.BodyKindUnion:
	case routing.BodyNone:
		if decoder.Case {
			return s.refuseBodyForTheSwitch(decoder, handler)
		}
		return handler
	default:
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if decoded, ok := core.DecodedV2(r); ok && decoded.BodyRead && decoded.Delegated {
			handler(w, r)
			return
		}
		decoded, err := decoder.ReadBody(r)
		if err != nil {
			requestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
			return
		}
		handler(w, decoded)
	}
}

func (s *Server) refuseBodyForTheSwitch(decoder *V2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		lift := requestkit.Of(s.Server).ReadFor(w)
		data, err := core.ReadBounded(r, decoder.BodyLimit)
		lift()
		if err == nil {
			var names []string
			if members, unread := core.BodyMembers(data); unread == nil {
				for _, member := range members {
					names = append(names, member.Name)
				}
			}
			err = decoder.refuseNamesForTheSwitch(names)
		}
		if err != nil {
			requestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		handler(w, r)
	}
}

func (s *Server) ReadV2Upload(decoder *V2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	if decoder.BodyKind != routing.BodyUpload {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, err := decoder.ReadBody(r)
		if err != nil {
			if decoder.HumaReads {
				core.DropKeyedAnswer(r.Context())
			}
			requestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
			return
		}
		handler(w, decoded)
	}
}

func (d *V2Decoder) ReadQuery(r *http.Request) (*http.Request, error) {
	if d.HumaReads {
		return d.keepQuery(r), nil
	}
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return r, core.Errorf(apicode.InvalidQuery, "the query is no query string the decoder can read: %v", err)
	}
	d.noteListQuery(r, given)
	for _, key := range slices.Sorted(maps.Keys(given)) {
		if _, declared := d.query.Field(key); !declared && (key != "session" || d.NoSession) {
			keys := d.query.Declared()
			if d.NoSession {
				keys = slices.DeleteFunc(keys, func(key string) bool { return key == "session" })
			}
			return r, &requestkit.QueryKeyUnknownError{Key: key, Declared: keys}
		}
	}
	decoded := &core.V2Request{Values: map[string][]string{}}
	if sessions := given["session"]; len(sessions) > 0 {
		if len(sessions) > 1 {
			return r, core.InputErrorf("session", apicode.InvalidQuery, "session is given %d times; it names one session", len(sessions))
		}
		decoded.Values["session"] = sessions
	}
	if d.query.Type != nil {
		value := reflect.New(d.query.Type).Elem()
		for _, field := range d.query.Fields {
			values, present := given[field.Key]
			accepted, refusal := field.Decode(values, present, value.FieldByIndex(field.Index), d.List)
			if refusal != nil {
				return r, core.InputErrorf(field.Key, refusal.Code, "%s", refusal.Message)
			}
			if present {
				decoded.Values[field.Key] = accepted
			}
		}
		if refusal := d.query.HoldIncludedPage(value, decoded.Values, d.List); refusal != nil {
			return r, core.InputErrorf("limit", refusal.Code, "%s", refusal.Message)
		}
		decoded.Query = value.Interface()
	}
	read := requestkit.WithDecodedV2(r, decoded)
	page, err := d.openPage(read, decoded)
	if err != nil {
		return r, err
	}
	decoded.Page = page
	return read, nil
}

// keepQuery keeps the query for the layers that look at it, where Huma reads the request: its refusal
// of the query comes last, so that a caller without the right learns nothing of what the route takes.
func (d *V2Decoder) keepQuery(r *http.Request) *http.Request {
	given := r.URL.Query()
	d.noteListQuery(r, given)
	for _, field := range d.query.Fields {
		if values := given[field.Key]; field.Comma && len(values) > 0 {
			given[field.Key] = strings.Split(strings.Join(values, ","), ",")
		}
	}
	return requestkit.WithDecodedV2(r, &core.V2Request{Values: given})
}

func (d *V2Decoder) DecodeAgain(r *http.Request) (*http.Request, error) {
	read, decoded := core.DecodedV2(r)
	again, err := d.ReadQuery(r)
	if err != nil || !decoded {
		return again, err
	}
	if read.Delegated {
		again = requestkit.MarkedDelegated(again)
	}
	if !read.BodyRead {
		return again, nil
	}
	return d.ReadBody(again)
}

func (d *V2Decoder) ReadBody(r *http.Request) (*http.Request, error) {
	decoded := requestkit.HeldV2Request(r)
	if d.Sensitive {
		if !d.HumaReads {
			return r, nil
		}
		data, err := d.readJSONBytes(r)
		if err != nil {
			return r, err
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		decoded.Raw, decoded.BodyRead = data, true
		return requestkit.WithDecodedV2(r, decoded), nil
	}
	switch d.BodyKind {
	case routing.BodyJSON, routing.BodyStateUnion, routing.BodyKindUnion:
		if err := d.readJSON(r, decoded); err != nil {
			return r, err
		}
	case routing.BodyUpload:
		if err := d.readUpload(r, decoded); err != nil {
			return r, err
		}
	default:
		return r, nil
	}
	decoded.BodyRead = true
	return requestkit.WithDecodedV2(r, decoded), nil
}

func (d *V2Decoder) readJSON(r *http.Request, decoded *core.V2Request) error {
	data, err := d.readJSONBytes(r)
	if err != nil {
		return err
	}
	read, err := d.decodeBody(r, data)
	if err != nil {
		return err
	}
	requestkit.KeepJSONBody(r, decoded, read, data)
	return nil
}

func (d *V2Decoder) readJSONBytes(r *http.Request) ([]byte, error) {
	if d.Optional && r.ContentLength == 0 {
		return nil, nil
	}
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		if requestkit.HeldV2Request(r).Delegated {
			return nil, core.DelegationRefusal("this operation accepts JSON text, not an upload or form")
		}
		return nil, refusal
	}
	return core.ReadBounded(r, d.BodyLimit)
}

func (d *V2Decoder) decodeBody(path core.PathValues, data []byte) (*core.V2Request, error) {
	decoded := &core.V2Request{BodyRead: true}
	if d.Optional && len(data) == 0 {
		decoded.Body = reflect.Zero(d.BodyType).Interface()
		return decoded, nil
	}
	if int64(len(data)) > d.BodyLimit.Bytes {
		return nil, d.tooLarge
	}
	if d.HumaReads {
		return d.keepBody(data)
	}
	typ, err := d.armOf(path, data)
	if err != nil {
		return nil, err
	}
	if typ == reflect.TypeFor[apiissues.PatchIssueV2Input]() {
		if json.Unmarshal(data, &decoded.Members) == nil {
			if err := apiissues.RefuseIssuePartSiblings(decoded.Members); err != nil {
				return nil, err
			}
		}
	}
	value := reflect.New(typ)
	read, err := core.DecodeJSONValue(bytes.NewReader(data), value.Interface(), d.tooLarge)
	if err == nil && !d.TextChecked {
		if refusal := core.UnstorableJSON("", read); refusal != nil {
			err = refusal
		}
	}
	if err != nil {
		var mistyped *json.UnmarshalTypeError
		if errors.As(json.Unmarshal(data, reflect.New(typ).Interface()), &mistyped) && mistyped.Field != "" {
			member, _, _ := strings.Cut(mistyped.Field, ".")
			return nil, &requestkit.BodyInputRefusal{Input: member, Refusal: err}
		}
		return nil, err
	}
	if decoded.Members == nil {
		if err := json.Unmarshal(data, &decoded.Members); err != nil {
			return nil, core.InvalidJSONBody(err)
		}
	}
	decoded.Raw = data
	decoded.Body = value.Elem().Interface()
	return decoded, nil
}

// keepBody reads data as Huma will read it, for the layers that look at the body.
func (d *V2Decoder) keepBody(data []byte) (*core.V2Request, error) {
	value := reflect.New(d.BodyType)
	if len(data) == 0 {
		return nil, core.Errorf(apicode.InvalidInput, "body: the request has none, and this operation takes one")
	}
	if err := routing.ReadJSON(data, value.Interface()); err != nil {
		return nil, routing.RefuseBody(err)
	}
	decoded := &core.V2Request{BodyRead: true, Raw: data, Body: value.Elem().Interface()}
	if err := json.Unmarshal(data, &decoded.Members); err != nil {
		return nil, routing.RefuseBody(err)
	}
	return decoded, nil
}

func (d *V2Decoder) armOf(path core.PathValues, data []byte) (reflect.Type, error) {
	if d.BodyKind != routing.BodyStateUnion && d.BodyKind != routing.BodyKindUnion {
		return d.BodyType, nil
	}
	if !json.Valid(data) {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	arms := slices.Sorted(maps.Keys(d.arms))
	if d.BodyKind == routing.BodyStateUnion {
		var head struct {
			State *string `json:"state"`
		}
		if json.Unmarshal(data, &head) != nil || head.State == nil || d.arms[*head.State] == nil {
			return nil, &requestkit.BodyInputRefusal{Input: "state", Refusal: core.InputErrorf("state", apicode.StateInvalid, "state must be one of %s", strings.Join(arms, ", "))}
		}
		return d.arms[*head.State], nil
	}
	kind, named := path.PathValue("kind"), routing.PatternNames(d.Pattern, "kind")
	if !named {
		var head struct {
			Kind *string `json:"kind"`
		}
		if json.Unmarshal(data, &head) == nil && head.Kind != nil {
			kind = *head.Kind
		}
	}
	if d.arms[kind] == nil {
		return nil, &requestkit.BodyInputRefusal{Input: "kind", Refusal: core.InputErrorf("kind", apicode.InvalidKind, "kind must be one of %s", strings.Join(arms, ", "))}
	}
	return d.arms[kind], nil
}

const malformedUpload = "invalid multipart body: the Content-Type names a boundary, each part starts with it and has its own headers, and the body ends with it"

// formFault is the refusal of a form for its shape, in the code that the address has for a fault of its input.
// input is the part that it refuses, and empty where it is the whole form.
func (d *V2Decoder) formFault(input, format string, args ...any) error {
	if d.HumaReads {
		return core.InputErrorf(input, apicode.InvalidInput, format, args...)
	}
	return core.InputErrorf(input, apicode.InvalidBody, format, args...)
}

type uploadBody struct {
	io.ReadCloser
	failed error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.failed = err
	}
	return n, err
}

// NamesDryRun reports whether name is dry_run in any spelling. At an address with cases, a request
// that writes it where nothing reads it would write in place of the try that it asks for.
func NamesDryRun(name string) bool {
	return strings.EqualFold(strings.NewReplacer("_", "", "-", "").Replace(name), "dryrun")
}

// DryRunOutsideTheQuery refuses such a request.
func DryRunOutsideTheQuery(name string) error {
	return core.InputErrorf(name, apicode.InvalidBody, "dry_run is a parameter of the query, and nothing was written")
}

func (d *V2Decoder) refuseNamesForTheSwitch(names []string) error {
	if !d.Case {
		return nil
	}
	for _, name := range names {
		if d.BodyType != nil && core.DeclaresMember(core.MembersDeclaredBy(d.BodyType), name) {
			continue
		}
		if NamesDryRun(name) {
			return DryRunOutsideTheQuery(name)
		}
		for _, read := range strings.Fields(d.SwitchReads) {
			if field, place, _ := strings.Cut(read, "="); strings.EqualFold(field, name) {
				return core.StandsInTheBody(field, place)
			}
		}
	}
	return nil
}

// UploadActor is the actor that an upload names, read as ReadBody reads it, and nil where it names none. It
// opens no file of a form.
func (d *V2Decoder) UploadActor(r *http.Request) (*model.Actor, error) {
	decoded := &core.V2Request{}
	if !sendsForm(r) {
		if err := d.readJSON(r, decoded); err != nil {
			return nil, err
		}
	} else {
		form, err := d.readForm(r)
		if err != nil {
			return nil, err
		}
		defer removeSpooled(form)
		if err := d.readFields(form.Value, decoded); err != nil {
			return nil, err
		}
	}
	var actor *model.Actor
	if sent, named := decoded.Members["actor"]; named {
		if err := routing.ReadJSON(sent, &actor); err != nil {
			return nil, routing.RefuseBody(err)
		}
	}
	return actor, nil
}

func sendsForm(r *http.Request) bool {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return contentType == "multipart/form-data"
}

func (d *V2Decoder) readUpload(r *http.Request, decoded *core.V2Request) error {
	if !sendsForm(r) {
		if err := d.readJSON(r, decoded); err != nil {
			return err
		}
		return d.refuseNamesForTheSwitch(slices.Sorted(maps.Keys(decoded.Members)))
	}
	form, err := d.readForm(r)
	if err != nil {
		return err
	}
	defer removeSpooled(form)
	if err := d.readFields(form.Value, decoded); err != nil {
		return err
	}
	declared := core.MembersDeclaredBy(d.BodyType)
	var ignored []string
	for name := range form.Value {
		if _, ok := declared[name]; !ok && name != contracts.DispatchUploadSourceField {
			ignored = append(ignored, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(form.File)) {
		if name == requestkit.UploadFilePart {
			continue
		}
		if d.HumaReads {
			return d.formFault(name, "%s is given with a file name, and an upload has one file, in the part %s: give %s as a field with none", name, requestkit.UploadFilePart, name)
		}
		ignored = append(ignored, name)
	}
	if len(ignored) > 0 {
		slices.Sort(ignored)
		if err := d.refuseNamesForTheSwitch(ignored); err != nil {
			return err
		}
		if !d.HumaReads {
			slog.DebugContext(r.Context(), "dispatch: upload fields the route does not declare were ignored", "route", r.Pattern, "fields", ignored)
		}
	}
	files := form.File[requestkit.UploadFilePart]
	switch len(files) {
	case 0:
		return nil
	case 1:
	default:
		return d.formFault(requestkit.UploadFilePart, "an upload holds one %s part; this one holds %d", requestkit.UploadFilePart, len(files))
	}
	file, err := files[0].Open()
	if err != nil {
		return fmt.Errorf("open an upload's spooled file: %w", err)
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		return fmt.Errorf("read an upload's spooled file: %w", err)
	}
	decoded.File = &routing.UploadFile{
		Name: files[0].Filename, ContentType: files[0].Header.Get("Content-Type"), Content: content,
		FilePicker: core.MarksFilePicker(form),
	}
	return nil
}

func (d *V2Decoder) readForm(r *http.Request) (*multipart.Form, error) {
	limit := d.BodyLimit
	upload := &uploadBody{ReadCloser: http.MaxBytesReader(core.MaxBytesDiscarder{}, r.Body, limit.Bytes)}
	r.Body = upload
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, d.formFault("", malformedUpload)
	}
	form, err := reader.ReadForm(1 << 20)
	if err == nil {
		if err = core.ReadPastForm(r.Body); err == nil {
			return form, nil
		}
		removeSpooled(form)
	}
	err = errors.Join(err, upload.failed)
	var tooLarge *http.MaxBytesError
	var spool *fs.PathError
	var unread core.BodyReadFailure
	switch {
	case errors.As(err, &tooLarge):
		return nil, core.BodyLimitRefusal(limit)
	case errors.Is(err, multipart.ErrMessageTooLarge):
		return nil, core.Errorf(apicode.CapExceededTooLarge, "the upload's form fields are too large to read")
	case errors.As(err, &spool):
		return nil, fmt.Errorf("spool a multipart upload: %w", err)
	case errors.As(err, &unread):
		return nil, core.UnreadableBody(r, err)
	}
	return nil, d.formFault("", malformedUpload)
}

func removeSpooled(form *multipart.Form) {
	if err := form.RemoveAll(); err != nil {
		slog.Error("dispatch: remove a multipart upload's spooled files", apirefusal.LogFields(err)...)
	}
}

func (d *V2Decoder) readFields(values map[string][]string, decoded *core.V2Request) error {
	if !d.HumaReads {
		body, err := requestkit.DecodeUploadForm(d.BodyType, d.form, values)
		decoded.Body = body
		return err
	}
	fields, err := requestkit.FormAsJSON(d.form, values)
	if err != nil {
		return err
	}
	read, err := d.keepBody(fields)
	if err != nil {
		return err
	}
	decoded.Body, decoded.Members, decoded.Raw = read.Body, read.Members, read.Raw
	return nil
}

func UndecodableRoutes(routes []core.ApiRoute) []string {
	var faults []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if (!route.Decoded() || route.Body.Sensitive ||
			(route.Body.Kind != routing.BodyJSON && route.Body.Kind != routing.BodyStateUnion && route.Body.Kind != routing.BodyKindUnion)) &&
			access.AddressesSessions(route.Body) {
			faults = append(faults, name+": its Body implements routing.SessionAddressing, which requires a non-sensitive JSON body decoded before the authority gate")
		}
		switch {
		case route.Decoded():
			decoder, err := NewV2Decoder(route)
			if err != nil {
				faults = append(faults, name+": "+err.Error())
				continue
			}
			for _, fault := range decoder.authorityFaults(route) {
				faults = append(faults, name+": "+fault)
			}
			if read := delegatedBodyType(route.Delegation); read != nil && (decoder.BodyKind != routing.BodyJSON || decoder.BodyType != read) {
				given := "not JSON of one type"
				if decoder.BodyKind == routing.BodyJSON {
					given = fmt.Sprintf("of type %v", decoder.BodyType)
				}
				faults = append(faults, fmt.Sprintf("%s: the gate of its delegated write %s reads a body of type %v, and its body is %s", name, route.Delegation, read, given))
			}
		case len(route.Authorities) > 0:
			faults = append(faults, name+": declares Authorities, which the authority gate holds only on a route the decoder reads, and it reads no row of the INFRA-979 tree, route of the v1 table or test hook")
		}
	}
	slices.Sort(faults)
	return faults
}
