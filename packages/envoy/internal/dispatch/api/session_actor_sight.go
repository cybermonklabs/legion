package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A reader reads a session it does not see (access.SessionClause) as a session id that does not
// exist, in every answer: each stored actor of such a session that an answer
// carries reads as its kind and its id alone, and each act that names one as its session alone
// (deliverymask.ReduceActor, deliverymask.ReduceAct). The object, the event or the claim stays
// readable. A reader who sees the session reads every field, and a viewer that sees every project
// reads every answer as before and costs no statement.
//
// The rule is applied to what a reader is answered and to nothing else, at these boundaries:
//   - every typed answer a route writes through WriteJSON, which reads the request's sight off the
//     writer the route's chain hands its layers (sightedAnswers, answerSightOf) and reduces a copy of
//     the answer, every model.Actor and model.ActorAct its exported fields reach, whatever answer
//     family holds them (maskAnswerActors), and the words of a refusal that names a claim's holder,
//     which the refusal carries worded for each reader (holderWords, actorWalk.worded);
//   - an answer a route encodes itself to hash or keep its bytes, reduced before it is encoded
//     (maskedRead): a restricted reader's lists (writeSightBoundListAnswer), an issue's references
//     and the reference targets;
//   - the comments and messages every read and write answer hydrates, beside their deliveries
//     (maskCommentDeliveryReads, maskMessageDeliveryReads and their answers' forms);
//   - the events of every feed and live frame, the header actor and each site of the payload the
//     event contracts place (maskDeliveryEvents, deliverymask.MaskPayloadActors), and a frame
//     Dispatch sends a session itself (frameEvent);
//   - a keyed write's answer, which the key keeps whole and sends reduced from the typed value
//     (WriteJSON, writeRecipientWriter.writeKept, keyedAnswer.writeReduced); each replay reduces
//     the kept bytes along the Go types its route declares for that status (maskStoredAnswer), and
//     words a kept claim refusal again from the typed claim it holds (unseenKeptRefusal), never by
//     reading its kept words.
// No stored row, event, kept answer or published value is written: each reduction makes a copy.
//
// The sight is the delivery mask's (hiddenDeliverySessions): one statement for the sessions an
// answer names, through the request store under the request's viewer, or through the transaction
// the route holds while it writes the answer (answerOn). A read that cannot read it is refused; the
// answer of a write that has committed is reduced for every session it names instead, and logged
// (hiddenDeliverySessionsOfAnswer).

// answerSight is the request a route's answer is written for, which WriteJSON reads its viewer
// and store from, and held, the transaction the route holds while it writes that answer, where it
// writes it on one (answerOn).
type answerSight struct {
	server  *server
	request *http.Request
	held    pgx.Tx
}

// sightWriter is the writer sightedAnswers hands the layers inside it, which carries the sight of
// the request's answers to WriteJSON.
type sightWriter struct {
	http.ResponseWriter
	sight answerSight
}

// Unwrap gives http.ResponseController the writer this one wraps.
func (w *sightWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *sightWriter) answerSight() *answerSight { return &w.sight }

// sightCarrier is a writer that answers the sight of its request's answers: sightWriter. The
// keyed layer's writer (keyedAnswer) carries none, so the key keeps what the handler wrote.
type sightCarrier interface {
	answerSight() *answerSight
}

// answerSightOf is the sight of the answers w writes: the sight the writer or a writer it wraps
// carries, nil for a writer that carries none (a websocket's, a test's own).
func answerSightOf(w http.ResponseWriter) *answerSight {
	for w != nil {
		if carrier, ok := w.(sightCarrier); ok {
			return carrier.answerSight()
		}
		inner, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = inner.Unwrap()
	}
	return nil
}

// sightedAnswers serves handler with a writer that carries the request's sight (sightWriter), so
// every answer the layers inside write through WriteJSON reads as the request's viewer reads it.
// routeHandler mounts it just inside withViewer, so the sight holds the viewer.
func (s *server) sightedAnswers(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(&sightWriter{ResponseWriter: w, sight: answerSight{server: s, request: r}}, r)
	}
}

// mask is body as the sight's viewer reads it (maskAnswerActors), read on a copy of the request's
// context its cancel does not end, so an answer a keyed write finishes for a client that left
// reads the same sight. The answer of a GET is refused where the sight cannot be read; any other
// is the answer of a write, which its failure no longer refuses. The sight is read through the
// transaction the route holds (answerOn) while the request holds a connection of the pool, and
// through the pool once it holds none.
func (a answerSight) mask(body any) (any, bool, error) {
	ctx := context.WithoutCancel(a.request.Context())
	var q queryer = a.server.maskPool()
	if a.held != nil && store.HoldsPooledConnection(ctx) {
		q = a.held
	}
	if a.request.Method == http.MethodGet {
		return maskAnswerActors(ctx, q, body)
	}
	masked, changed := maskAnswerActorsOfAnswer(ctx, q, body)
	return masked, changed, nil
}

// answerOn has every answer w writes while the request still holds tx, the transaction the route
// opened, read its sight through tx, until the release it answers runs: the pool refuses a second
// connection to a request that holds one (store.ErrNestedAcquire), and tx reads under the
// request's viewer with what the write itself has done. A route defers the release as it opens
// tx, so each refusal it answers before its commit, and an answer it writes without one, reads
// on tx, and an answer after its commit or its rollback, which release the request's connection,
// reads on the pool. A tx that can no longer read, aborted, fails the read as any failed sight
// read fails (mask): a write's answer is reduced for every session it names, and a GET's is
// refused. The keyed layer reads the same sight (keyedAnswer.keyedSight), so a keyed write's
// answer is read through tx too.
func answerOn(w http.ResponseWriter, tx pgx.Tx) (release func()) {
	sight := answerSightOf(w)
	if keyed := keyedAnswerOf(w); keyed != nil && keyed.keyedSight() != nil {
		sight = keyed.keyedSight()
	}
	if sight == nil {
		return func() {}
	}
	held := sight.held
	sight.held = tx
	return func() { sight.held = held }
}

// maskAnswerActors is body as the request's viewer reads it: a copy with each actor and act its
// exported fields reach reduced for every session the viewer does not see (deliverymask.ReduceActor),
// in one read of the sessions that decide it (hiddenDeliverySessions), and body itself where none
// does. It reads nothing for a context with no viewer or a viewer that sees every project, and
// nothing for an answer that names no session whose reading its sight could change.
func maskAnswerActors(ctx context.Context, q queryer, body any) (any, bool, error) {
	sessions, ok := answerActorSessions(ctx, body)
	if !ok {
		return body, false, nil
	}
	hidden, err := hiddenDeliverySessions(ctx, q, sessions)
	if err != nil {
		return nil, false, err
	}
	masked, changed := reduceAnswerActors(body, hidden)
	return masked, changed, nil
}

// maskAnswerActorsOfAnswer is maskAnswerActors for the answer of a write that has committed, which
// a failed read can no longer refuse (hiddenDeliverySessionsOfAnswer).
func maskAnswerActorsOfAnswer(ctx context.Context, q queryer, body any) (any, bool) {
	sessions, ok := answerActorSessions(ctx, body)
	if !ok {
		return body, false
	}
	return reduceAnswerActors(body, hiddenDeliverySessionsOfAnswer(ctx, q, sessions))
}

// maskedRead is value as maskAnswerActors reads it, of its own type, for a route that encodes its
// answer itself: to hash its bytes, or to keep them.
func maskedRead[T any](ctx context.Context, q queryer, value T) (T, error) {
	masked, _, err := maskAnswerActors(ctx, q, value)
	if err != nil {
		return value, err
	}
	return masked.(T), nil
}

// answerActorSessions is each session whose sight decides how body reads, and false where there
// is none to read: no viewer, a viewer that sees every project, or an answer that names no session
// whose reading its sight could change (deliverymask.AppendActorSessions).
func answerActorSessions(ctx context.Context, body any) ([]string, bool) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() || body == nil {
		return nil, false
	}
	walk := actorWalk{collect: true}
	walk.value(reflect.ValueOf(body))
	return walk.sessions, len(walk.sessions) > 0
}

// reduceAnswerActors is body with each actor and act reduced for hidden, a copy where anything
// changed and body itself where nothing did.
func reduceAnswerActors(body any, hidden map[string]bool) (any, bool) {
	if len(hidden) == 0 {
		return body, false
	}
	walk := actorWalk{hidden: hidden}
	reduced, changed := walk.value(reflect.ValueOf(body))
	if !changed {
		return body, false
	}
	return reduced.Interface(), true
}

var (
	actorType             = reflect.TypeFor[model.Actor]()
	actType               = reflect.TypeFor[model.ActorAct]()
	advisedType           = reflect.TypeFor[advisedResponse]()
	recipientJSONType     = reflect.TypeFor[recipientJSON]()
	rawJSONType           = reflect.TypeFor[json.RawMessage]()
	claimRefusalType      = reflect.TypeFor[issueClaimedError]()
	holderUnavailableType = reflect.TypeFor[holderUnavailableError]()
	actorHolders          sync.Map // reflect.Type -> bool
)

// actorWalk walks a typed answer: with collect set it gathers each session whose sight decides how
// an actor or act reads, and else it reduces each for hidden. The fields it reads are those the
// JSON encoder writes: every exported field, and the exported fields of an embedded struct, its
// type exported or not, and advisedResponse's payload and advice, which its MarshalJSON writes,
// and the words for each reader a refusal that names a claim's holder carries (issueClaimedError,
// holderUnavailableError).
type actorWalk struct {
	collect  bool
	sessions []string
	hidden   map[string]bool
}

// value is v as the walk leaves it, and whether it changed: a new value, never written through
// v, wherever anything below v changed.
func (w *actorWalk) value(v reflect.Value) (reflect.Value, bool) {
	if !v.IsValid() {
		return v, false
	}
	switch t := v.Type(); {
	case t == actorType:
		actor := v.Interface().(model.Actor)
		if w.collect {
			w.sessions = deliverymask.AppendActorSessions(w.sessions, actor)
			return v, false
		}
		reduced, changed := deliverymask.ReduceActor(w.hidden, actor)
		return reflect.ValueOf(reduced), changed
	case t == actType:
		act := v.Interface().(model.ActorAct)
		if w.collect {
			w.sessions = deliverymask.AppendActSession(w.sessions, &act)
			return v, false
		}
		reduced, changed := deliverymask.ReduceAct(w.hidden, &act)
		if !changed {
			return v, false
		}
		return reflect.ValueOf(*reduced), true
	case t == claimRefusalType:
		answer := v.Interface().(issueClaimedError)
		claim, claimChanged := w.held(answer.Claim)
		words, worded := w.worded(answer.words)
		if !claimChanged && !worded {
			return v, false
		}
		answer.Claim = claim.(*model.IssueClaim)
		if worded {
			answer.Error = words
		}
		return reflect.ValueOf(answer), true
	case t == holderUnavailableType:
		answer := v.Interface().(holderUnavailableError)
		words, worded := w.worded(answer.words)
		if !worded {
			return v, false
		}
		answer.Error = words
		return reflect.ValueOf(answer), true
	case t == advisedType:
		answer := v.Interface().(advisedResponse)
		payload, payloadChanged := w.held(answer.payload)
		advice, adviceChanged := w.held(answer.advice)
		if !payloadChanged && !adviceChanged {
			return v, false
		}
		answer.payload, answer.advice = payload, advice
		return reflect.ValueOf(answer), true
	case t == recipientJSONType:
		answer := v.Interface().(recipientJSON)
		source, changed := w.held(answer.source)
		if !changed {
			return v, false
		}
		answer.source, answer.body = source, nil
		return reflect.ValueOf(answer), true
	case !holdsActors(t):
		return v, false
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v, false
		}
		inner, changed := w.value(v.Elem())
		if !changed {
			return v, false
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(inner)
		return out, true
	case reflect.Pointer:
		if v.IsNil() {
			return v, false
		}
		inner, changed := w.value(v.Elem())
		if !changed {
			return v, false
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(inner)
		return out, true
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return v, false
		}
		var out reflect.Value
		for index := range v.Len() {
			item, changed := w.value(v.Index(index))
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = copyOf(v)
			}
			out.Index(index).Set(item)
		}
		if !out.IsValid() {
			return v, false
		}
		return out, true
	case reflect.Map:
		if v.IsNil() {
			return v, false
		}
		changes := map[int]reflect.Value{}
		keys := v.MapKeys()
		for index, key := range keys {
			if item, changed := w.value(v.MapIndex(key)); changed {
				changes[index] = item
			}
		}
		if len(changes) == 0 {
			return v, false
		}
		out := reflect.MakeMapWithSize(v.Type(), len(keys))
		for index, key := range keys {
			item, changed := changes[index]
			if !changed {
				item = v.MapIndex(key)
			}
			out.SetMapIndex(key, item)
		}
		return out, true
	case reflect.Struct:
		var out reflect.Value
		for _, path := range encodedFieldPaths(v.Type()) {
			item, changed := w.value(v.FieldByIndex(path))
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.New(v.Type()).Elem()
				out.Set(v)
			}
			out.FieldByIndex(path).Set(item)
		}
		if !out.IsValid() {
			return v, false
		}
		return out, true
	}
	return v, false
}

// held is value, an answer an unexported field holds (advisedResponse's), as the walk leaves it.
func (w *actorWalk) held(value any) (any, bool) {
	if value == nil {
		return nil, false
	}
	walked, changed := w.value(reflect.ValueOf(value))
	if !changed {
		return value, false
	}
	return walked.Interface(), true
}

// worded is the words of a refusal that names a claim's holder (holderWords) that a reader in
// hidden reads, and whether they differ from the words the answer carries. With collect set it
// gathers the holder's session, whatever the claim's actor carries, since the words can say more of
// it than its actor does: the title and the liveness the listener answered. Otherwise a reader who
// does not see that session reads the words worded for it, never the answer's with something cut
// out of them.
func (w *actorWalk) worded(words holderWords) (string, bool) {
	if words.holder.Kind != "session" {
		return "", false
	}
	if w.collect {
		w.sessions = append(w.sessions, words.holder.ID)
		return "", false
	}
	if !w.hidden[words.holder.ID] {
		return "", false
	}
	return words.unseen, true
}

// copyOf is a copy of v, a slice or an array, whose elements can be set.
func copyOf(v reflect.Value) reflect.Value {
	if v.Kind() == reflect.Array {
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		return out
	}
	out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
	reflect.Copy(out, v)
	return out
}

var encodedFieldPathsOf sync.Map // reflect.Type -> [][]int

// encodedFieldPaths is the index path of every field of t, a struct, that the JSON encoder writes
// or reads into, in field order: each exported field not tagged "-", and the fields of each
// embedded struct whose type is unexported, which the encoder promotes. The path read on a value
// of t (reflect.Value.FieldByIndex) is that field whole, and the same path on a settable copy of
// the value can be set. A type's paths are read once and kept.
func encodedFieldPaths(t reflect.Type) [][]int {
	if known, ok := encodedFieldPathsOf.Load(t); ok {
		return known.([][]int)
	}
	paths := appendEncodedFieldPaths(nil, t, nil)
	encodedFieldPathsOf.Store(t, paths)
	return paths
}

// appendEncodedFieldPaths is paths with the path of each field of t that encodedFieldPaths names
// appended, each under prefix, the path of t itself in the struct whose paths are read.
func appendEncodedFieldPaths(paths [][]int, t reflect.Type, prefix []int) [][]int {
	for index := range t.NumField() {
		field := t.Field(index)
		if field.Tag.Get("json") == "-" {
			continue
		}
		path := append(append(make([]int, 0, len(prefix)+1), prefix...), index)
		switch {
		case field.IsExported():
			paths = append(paths, path)
		case field.Anonymous && field.Type.Kind() == reflect.Struct:
			paths = appendEncodedFieldPaths(paths, field.Type, path)
		}
	}
	return paths
}

// holdsActors reports whether a value of t can hold a model.Actor or a model.ActorAct that the
// walk reads (actorWalk): an interface can hold anything, and bytes, a json.RawMessage among them,
// hold nothing typed.
func holdsActors(t reflect.Type) bool {
	if known, ok := actorHolders.Load(t); ok {
		return known.(bool)
	}
	holds := typeHoldsActors(t, map[reflect.Type]bool{})
	actorHolders.Store(t, holds)
	return holds
}

// typeHoldsActors is holdsActors with the types the reading is inside of, which a type that holds
// itself reads as holding nothing more.
func typeHoldsActors(t reflect.Type, inside map[reflect.Type]bool) bool {
	if t == actorType || t == actType || t == advisedType || t == recipientJSONType || t == claimRefusalType || t == holderUnavailableType {
		return true
	}
	if inside[t] || t == rawJSONType {
		return false
	}
	inside[t] = true
	defer delete(inside, t)
	switch t.Kind() {
	case reflect.Interface:
		return true
	case reflect.Slice:
		return t.Elem().Kind() != reflect.Uint8 && typeHoldsActors(t.Elem(), inside)
	case reflect.Pointer, reflect.Array, reflect.Map:
		return typeHoldsActors(t.Elem(), inside)
	case reflect.Struct:
		for index := range t.NumField() {
			field := t.Field(index)
			if field.Tag.Get("json") == "-" {
				continue
			}
			if (field.IsExported() || (field.Anonymous && field.Type.Kind() == reflect.Struct)) && typeHoldsActors(field.Type, inside) {
				return true
			}
		}
	}
	return false
}

// maskStoredAnswer is stored, the answer a key kept for its route at status, as the request's
// viewer reads it: each actor and act it holds where the Go types the route declares for that
// status place one (answerTypesAt), reduced as maskAnswerActors reduces a typed answer, the words
// of a kept claim refusal whose holder the viewer does not see worded again for that viewer from
// the typed claim the refusal keeps (unseenKeptRefusal), and every other byte kept. The kept
// answer is a write's that committed, so a failed read reduces every session it names
// (hiddenDeliverySessionsOfAnswer). It reads nothing for a viewer that sees every project, a route
// it cannot name, or an answer that names no session whose reading its sight could change, and
// the key's row is never written.
func (s *server) maskStoredAnswer(r *http.Request, status int, stored []byte) []byte {
	ctx := r.Context()
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() || len(stored) == 0 {
		return stored
	}
	route, ok := mountedRoute(ctx)
	if !ok {
		return stored
	}
	types := answerTypesAt(route.Shape, status)
	refusal, holderNamed := keptClaimRefusal(types, stored)
	collect := actorWalk{collect: true}
	if holderNamed {
		collect.sessions = append(collect.sessions, refusal.Claim.Actor.ID)
	}
	for _, t := range types {
		collect.json(stored, t)
	}
	if len(collect.sessions) == 0 {
		return stored
	}
	hidden := hiddenDeliverySessionsOfAnswer(ctx, s.maskPool(), collect.sessions)
	if len(hidden) == 0 {
		return stored
	}
	reduce := actorWalk{hidden: hidden}
	masked := stored
	if holderNamed && hidden[refusal.Claim.Actor.ID] {
		masked = withRefusalWords(stored, refusal, unseenKeptRefusal(r, refusal))
	}
	for _, t := range types {
		if next, changed := reduce.json(masked, t); changed {
			masked = next
		}
	}
	return masked
}

// keptClaimRefusal is stored, a kept answer, as the claim refusal its route declares at its status
// (issueClaimedError), and whether it is one whose claim is a session's: that session's sight
// decides how the refusal's words read, whatever its claim's actor carries, since the words can
// say more of it than its actor does. Any other answer is none, and is read no further.
func keptClaimRefusal(types []reflect.Type, stored []byte) (issueClaimedError, bool) {
	var refusal issueClaimedError
	if !slices.Contains(types, claimRefusalType) || json.Unmarshal(stored, &refusal) != nil ||
		refusal.Claim == nil || refusal.Claim.Actor.Kind != "session" {
		return issueClaimedError{}, false
	}
	return refusal, true
}

// withRefusalWords is stored, the kept answer refusal was read from, with its words replaced by
// words and every other byte kept. Where its member cannot be replaced, it is the refusal encoded
// anew with those words, so the kept words never reach a reader they were not worded for.
func withRefusalWords(stored []byte, refusal issueClaimedError, words string) []byte {
	encoded, err := json.Marshal(words)
	if err == nil {
		var replaced []byte
		if replaced, err = deliverymask.ReplaceMember(stored, "error", encoded); err == nil {
			return replaced
		}
	}
	slog.Warn("dispatch: a kept claim refusal's words could not be replaced", "error", err)
	refusal.Error = words
	reworded, _ := encodedOr(stored, refusal)
	return reworded
}

// answerTypesAt is each Go type shape declares an answer at status with that can hold an actor:
// the success's body at the success's status, and each other answer's and each refusal's body at
// its own, with each advice shape any of them carries as the type of the object's advice member,
// which withAdvice merges into the payload's object (advisedResponse).
func answerTypesAt(shape routeShape, status int) []reflect.Type {
	var bodies []any
	var advices []any
	if status == shape.Status {
		bodies = append(bodies, shape.Response)
		advices = append(append(advices, shape.Advice), shape.OtherAdvice...)
	}
	for _, answers := range [][]routeAnswer{shape.Also, shape.Refusals} {
		for _, answer := range answers {
			if answer.Status == status {
				bodies = append(bodies, answer.Body)
				advices = append(append(advices, answer.Advice), answer.OtherAdvice...)
			}
		}
	}
	var types []reflect.Type
	add := func(t reflect.Type) {
		if holdsActors(t) {
			types = append(types, t)
		}
	}
	for _, body := range bodies {
		if body != nil {
			add(reflect.TypeOf(body))
		}
	}
	for _, advice := range advices {
		if advice != nil {
			add(reflect.StructOf([]reflect.StructField{{Name: "Advice", Type: reflect.TypeOf(advice), Tag: `json:"advice"`}}))
		}
	}
	return types
}

// json is raw, an answer's JSON the Go type t describes, as the walk leaves it, and whether it
// changed: each actor and act t places read as the walk reads a typed one, and every other byte
// kept. An actor reduced to its kind and id is written as the encoder writes one, and a reduced
// act as one of its session alone. A value t does not describe, an interface's included, is left
// as it is.
func (w *actorWalk) json(raw []byte, t reflect.Type) ([]byte, bool) {
	value := bytes.TrimSpace(raw)
	if len(value) == 0 || bytes.Equal(value, []byte("null")) {
		return raw, false
	}
	switch {
	case t == actorType:
		var actor model.Actor
		if value[0] != '{' || json.Unmarshal(value, &actor) != nil {
			return raw, false
		}
		if w.collect {
			w.sessions = deliverymask.AppendActorSessions(w.sessions, actor)
			return raw, false
		}
		reduced, changed := deliverymask.ReduceActor(w.hidden, actor)
		if !changed {
			return raw, false
		}
		if actor.Kind == "session" && w.hidden[actor.ID] {
			return encodedOr(raw, reduced)
		}
		act, err := json.Marshal(reduced.Act)
		if err != nil {
			return raw, false
		}
		replaced, err := deliverymask.ReplaceMember(value, "act", act)
		if err != nil {
			return raw, false
		}
		return replaced, true
	case t == actType:
		var act model.ActorAct
		if value[0] != '{' || json.Unmarshal(value, &act) != nil {
			return raw, false
		}
		if w.collect {
			w.sessions = deliverymask.AppendActSession(w.sessions, &act)
			return raw, false
		}
		reduced, changed := deliverymask.ReduceAct(w.hidden, &act)
		if !changed {
			return raw, false
		}
		return encodedOr(raw, reduced)
	case !holdsActors(t):
		return raw, false
	}
	switch t.Kind() {
	case reflect.Pointer:
		return w.json(raw, t.Elem())
	case reflect.Slice, reflect.Array:
		var items []json.RawMessage
		if value[0] != '[' || json.Unmarshal(value, &items) != nil {
			return raw, false
		}
		changed := false
		for index, item := range items {
			if next, itemChanged := w.json(item, t.Elem()); itemChanged {
				items[index], changed = next, true
			}
		}
		if !changed {
			return raw, false
		}
		return deliverymask.JoinArray(items), true
	case reflect.Map, reflect.Struct:
		var members map[string]json.RawMessage
		if value[0] != '{' || json.Unmarshal(value, &members) != nil {
			return raw, false
		}
		fields := encodedFields(t)
		out, changed := value, false
		for name, member := range members {
			var field reflect.Type
			if t.Kind() == reflect.Map {
				field = t.Elem()
			} else if field = fields[name]; field == nil {
				continue
			}
			next, memberChanged := w.json(member, field)
			if !memberChanged {
				continue
			}
			replaced, err := deliverymask.ReplaceMember(out, name, next)
			if err != nil {
				slog.Warn("dispatch: a kept answer's member could not be reduced", "member", name, "error", err)
				continue
			}
			out, changed = replaced, true
		}
		return out, changed
	}
	return raw, false
}

// encodedOr is value as the encoder writes it, and raw where it cannot be.
func encodedOr(raw []byte, value any) ([]byte, bool) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return raw, false
	}
	return encoded, true
}

var encodedFieldTypes sync.Map // reflect.Type -> map[string]reflect.Type

// encodedFields is the type of each member a value of t, a struct, is encoded with, by its name:
// each field encodedFieldPaths names, under its tag's name or its own, a field of t itself before
// one an embedded struct promotes. Any other type has none.
func encodedFields(t reflect.Type) map[string]reflect.Type {
	if t.Kind() != reflect.Struct {
		return nil
	}
	if known, ok := encodedFieldTypes.Load(t); ok {
		return known.(map[string]reflect.Type)
	}
	fields := map[string]reflect.Type{}
	var promoted []reflect.Type
	for index := range t.NumField() {
		field := t.Field(index)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		embedded := field.Anonymous && name == ""
		switch {
		case embedded && field.Type.Kind() == reflect.Struct:
			promoted = append(promoted, field.Type)
		case embedded && field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct && field.IsExported():
			promoted = append(promoted, field.Type.Elem())
		case field.IsExported():
			if name == "" {
				name = field.Name
			}
			fields[name] = field.Type
		}
	}
	for _, inner := range promoted {
		for name, field := range encodedFields(inner) {
			if _, own := fields[name]; !own {
				fields[name] = field
			}
		}
	}
	encodedFieldTypes.Store(t, fields)
	return fields
}
