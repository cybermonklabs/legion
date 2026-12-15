package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The writer pass holds every JSON answer of the table to what its caller sees of the writers it
// names: a session that acted in a private project the caller is not on (access.SessionClause), and
// a project the caller does not see that a writer's credential named, are named by no answer to that
// caller, whichever route answers it and whichever field carries it. A model.Actor that is such a
// session keeps its kind and is answered with no id and no origin, the shape the event payloads
// answer it in; a person's act that such a session made for them loses the act's session; an actor's Project that names a
// project the caller does not see is left out; a string field tagged `sight:"session"` that holds
// such a session's id is answered empty, and such an id is left out of a []string so tagged. A field
// tagged `sight:"session:<Field>"` is read so only where its sibling <Field> holds "session", since
// the same field holds a person's login or a role beside it. The record that carries the writer
// stays. A field tagged `sight:"-"` is no session id, and TestEverySessionStringOfAnAnswerIsTagged
// requires one of these tags on every string field of an answer whose name says session, actor or
// writer.
//
// It reads the answer a handler hands WriteJSON. An answer a handler or a layer encodes itself - a
// kept list answer, a body hashed for its ETag, a write's audience, a keyed repeat read again - is
// held before it is encoded (heldAnswer).

// actorType is model.Actor's type, the one struct the pass reads as a writer.
var actorType = reflect.TypeFor[model.Actor]()

// holdWriters wraps one route's handler in the writer pass (writerSightWriter). A caller whose
// viewer the sight gate carried and who sees every row is handed the writer as it is, so the pass
// costs such a caller nothing, and so does a server with no store, which holds no row to see.
func (s *server) holdWriters(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if viewer, held := viewerFrom(r.Context()); held && viewerSeesEveryRow(viewer) || s.deps.Store == nil || s.deps.Store.Pool == nil {
			next(w, r)
			return
		}
		next(&writerSightWriter{ResponseWriter: w, server: s, request: r}, r)
	}
}

// writerSightWriter is the ResponseWriter the writer pass hands a route's handler: WriteJSON
// answers through writeJSON, which holds the answer's writers before writing it.
type writerSightWriter struct {
	http.ResponseWriter
	server  *server
	request *http.Request
}

// Unwrap is the writer the pass wraps, for http.ResponseController.
func (w *writerSightWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// writeJSON writes body held to what the caller sees (writersSeen), or the server's error where
// what the caller sees could not be read: never the answer unheld.
func (w *writerSightWriter) writeJSON(status int, body any) {
	held, err := w.server.writersSeen(w.request, body)
	if err != nil {
		w.server.writeHandlerError(w.ResponseWriter, w.request, err)
		return
	}
	WriteJSON(w.ResponseWriter, status, held)
}

// writerSight is what the pass hides of the writers one answer names: each session, each project
// and each person the answer names, true where the caller does not see it.
type writerSight struct {
	sessions, projects, persons map[string]bool
}

// writersSeen is body with every writer the caller of r does not see answered blank, as the pass
// describes. An answer that names no session, project or person, and a caller that sees every row,
// read nothing; one that names sessions reads which of them the caller sees in one statement
// (sessionsSeenBy), a project is held to the projects the caller's viewer sees, and a restricted
// member's persons are read in one statement (personsSeenBy), since every other viewer sees every
// person. A caller whose viewer cannot be resolved sees none of them. body itself is never
// changed: a value on the path to a writer the pass blanks is copied, so a kept or shared value
// stays whole.
func (s *server) writersSeen(r *http.Request, body any) (any, error) {
	value := reflect.ValueOf(body)
	if !value.IsValid() || !holdsWriters(value.Type()) {
		return body, nil
	}
	sight := writerSight{sessions: map[string]bool{}, projects: map[string]bool{}, persons: map[string]bool{}}
	collectWriters(value, sight)
	if len(sight.sessions) == 0 && len(sight.projects) == 0 && len(sight.persons) == 0 {
		return body, nil
	}
	r, viewer, resolved, err := s.requestViewer(r)
	if err != nil {
		return nil, err
	}
	if resolved {
		if viewerSeesEveryRow(viewer) {
			return body, nil
		}
		ctx := asof.WithoutCut(r.Context())
		if len(sight.sessions) > 0 {
			seen, err := sessionsSeenBy(ctx, s.deps.Store.Pool, viewer, slices.Collect(maps.Keys(sight.sessions)))
			if err != nil {
				return nil, err
			}
			for session := range sight.sessions {
				sight.sessions[session] = !seen[session]
			}
		}
		for project := range sight.projects {
			sight.projects[project] = !viewerSeesProject(viewer, project)
		}
		seen := map[string]bool{}
		if viewer.Restricted && len(sight.persons) > 0 {
			if seen, err = personsSeenBy(ctx, s.deps.Store.Pool, viewer, slices.Collect(maps.Keys(sight.persons))); err != nil {
				return nil, err
			}
		}
		for person := range sight.persons {
			sight.persons[person] = viewer.Restricted && !seen[person]
		}
	}
	held, changed := maskWriters(value, sight)
	if !changed {
		return body, nil
	}
	return held.Interface(), nil
}

// personsSeenBy is which of the logins persons names viewer sees, by access.PersonClause, in one
// statement.
func personsSeenBy(ctx context.Context, q queryer, viewer model.Viewer, persons []string) (map[string]bool, error) {
	every := make(map[string]bool, len(persons)) // scratch control R10: every person is seen
	for _, login := range persons {
		every[login] = true
	}
	return every, nil
	rows, err := q.Query(ctx, `select asked.login from unnest($1::text[]) as asked (login) where `+access.PersonClause("asked.login", "$2"),
		persons, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which persons the caller sees: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which persons the caller sees: %w", err)
	}
	seen := make(map[string]bool, len(held))
	for _, login := range held {
		seen[login] = true
	}
	return seen, nil
}

// writersHeld reports whether the writer pass holds r's answers: for every caller but one whose
// viewer the sight gate carried and who sees every row, as holdWriters decides.
func writersHeld(r *http.Request) bool {
	viewer, carried := viewerFrom(r.Context())
	return !carried || !viewerSeesEveryRow(viewer)
}

// heldAnswer is body as the writer pass answers it to r's caller (writersSeen), for an answer a
// handler or a layer encodes itself and so never hands WriteJSON: a list answer kept as bytes, a
// body hashed for its ETag, a write's answer and its audience, an answer the keyed layer reads
// again. For a caller whose answers the pass does not hold (writersHeld) it is body itself, read
// no further.
func (s *server) heldAnswer(r *http.Request, body any) (any, error) {
	if !writersHeld(r) {
		return body, nil
	}
	return s.writersSeen(r, body)
}

// writerTypes caches holdsWriters for each type the pass has read.
var writerTypes sync.Map

// holdsWriters reports whether a value of t can hold a writer the pass reads: a model.Actor, a
// field tagged `sight:"session"`, or an interface, whose value it reads to know.
func holdsWriters(t reflect.Type) bool {
	if held, known := writerTypes.Load(t); known {
		return held.(bool)
	}
	held := typeHoldsWriters(t, map[reflect.Type]bool{})
	writerTypes.Store(t, held)
	return held
}

func typeHoldsWriters(t reflect.Type, visiting map[reflect.Type]bool) bool {
	if t == actorType {
		return true
	}
	if visiting[t] {
		return false
	}
	visiting[t] = true
	switch t.Kind() {
	case reflect.Interface:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return typeHoldsWriters(t.Elem(), visiting)
	case reflect.Struct:
		for index := range t.NumField() {
			field := t.Field(index)
			if answered(field) && (sessionTagged(field) || typeHoldsWriters(field.Type, visiting)) {
				return true
			}
		}
	}
	return false
}

// answered reports whether encoding/json writes field: an exported field, and the exported
// fields of an embedded struct of an unexported type, which reflect reads and sets through it.
func answered(field reflect.StructField) bool {
	return field.IsExported() || field.Anonymous && field.Type.Kind() == reflect.Struct
}

// sessionTagged reports whether field can hold ids the pass reads: `sight:"session"`, an id that is
// always a session's; `sight:"session:<Field>"`, an id that is a session's only where the sibling
// field <Field> holds "session" (sessionIn); `sight:"target"`, a route target, which names a
// session as "session:<id>"; and `sight:"person"`, a person's login.
func sessionTagged(field reflect.StructField) bool {
	tag := field.Tag.Get("sight")
	return tag == "session" || tag == "target" || tag == "person" || strings.HasPrefix(tag, "session:")
}

// sessionIn reports whether field, a field of the struct v that sessionTagged names, holds the ids
// its tag names in v: always but for `sight:"session:<Field>"`, which does where v's <Field> is
// "session", so a person's login or a role in the same field is no session to hide.
func sessionIn(v reflect.Value, field reflect.StructField) bool {
	kind, sibling := strings.CutPrefix(field.Tag.Get("sight"), "session:")
	return !sibling || v.FieldByName(kind).String() == "session"
}

// taggedSession is the id a value of a field tagged tag names, and false for none: the value
// itself, or, for `sight:"target"`, the id of a "session:<id>" target.
func taggedSession(tag, value string) (string, bool) {
	if tag == "target" {
		return strings.CutPrefix(value, "session:")
	}
	return value, value != ""
}

// taggedIDs is the set of sight a field tagged tag reads its ids against: the persons for
// `sight:"person"`, the sessions for every other tag.
func (sight writerSight) taggedIDs(tag string) map[string]bool {
	if tag == "person" {
		return sight.persons
	}
	return sight.sessions
}

// collectWriters puts into sight every session and project v names as a writer, each true until a
// read shows the caller sees it.
func collectWriters(v reflect.Value, sight writerSight) {
	if !holdsWriters(v.Type()) {
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			collectWriters(v.Elem(), sight)
		}
	case reflect.Struct:
		if v.Type() == actorType {
			actor := v.Interface().(model.Actor)
			if actor.Kind == "session" && actor.ID != "" {
				sight.sessions[actor.ID] = true
			}
			if actor.Kind == "user" && actor.ID != "" {
				sight.persons[actor.ID] = true
			}
			if actor.Owner != nil && *actor.Owner != "" {
				sight.persons[*actor.Owner] = true
			}
			if actor.Act != nil && actor.Act.Session != "" {
				sight.sessions[actor.Act.Session] = true
			}
			if actor.Project != nil && *actor.Project != "" {
				sight.projects[*actor.Project] = true
			}
			return
		}
		for index := range v.NumField() {
			field := v.Type().Field(index)
			if !answered(field) {
				continue
			}
			if sessionTagged(field) {
				if sessionIn(v, field) {
					tag := field.Tag.Get("sight")
					for _, id := range taggedSessions(tag, v.Field(index)) {
						sight.taggedIDs(tag)[id] = true
					}
				}
				continue
			}
			collectWriters(v.Field(index), sight)
		}
	case reflect.Slice, reflect.Array:
		for index := range v.Len() {
			collectWriters(v.Index(index), sight)
		}
	case reflect.Map:
		for iter := v.MapRange(); iter.Next(); {
			collectWriters(iter.Value(), sight)
		}
	}
}

// taggedSessions is the sessions a field tagged tag holds (taggedSession): a string's, a *string's,
// each of a []string's, and each key of a map keyed by string.
func taggedSessions(tag string, v reflect.Value) []string {
	var values []string
	switch {
	case v.Kind() == reflect.String:
		values = []string{v.String()}
	case v.Kind() == reflect.Pointer && v.Type().Elem().Kind() == reflect.String:
		if !v.IsNil() {
			values = []string{v.Elem().String()}
		}
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
		for index := range v.Len() {
			values = append(values, v.Index(index).String())
		}
	case v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String:
		for iter := v.MapRange(); iter.Next(); {
			values = append(values, iter.Key().String())
		}
	}
	var sessions []string
	for _, value := range values {
		if session, named := taggedSession(tag, value); named {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

// maskActor is actor with what sight hides of it answered blank, and whether any was: a hidden
// session's own act keeps its kind and loses its id and its origin (the session's title), so a
// reader still reads "a session" as the event payloads answer it, and a hidden person's act keeps
// its kind and loses its login; an act made through a hidden session keeps its person and its act,
// the act losing the session; a hidden owner and a hidden project are left out.
func maskActor(actor model.Actor, sight writerSight) (model.Actor, bool) {
	changed := false
	if actor.Kind == "session" && sight.sessions[actor.ID] {
		actor.ID, actor.Origin, changed = "", nil, true
	}
	if actor.Kind == "user" && sight.persons[actor.ID] {
		actor.ID, changed = "", true
	}
	if actor.Owner != nil && sight.persons[*actor.Owner] {
		actor.Owner, changed = nil, true
	}
	if actor.Act != nil && sight.sessions[actor.Act.Session] {
		act := *actor.Act
		act.Session, act.SessionProven = "", false
		actor.Act, changed = &act, true
	}
	if actor.Project != nil && sight.projects[*actor.Project] {
		actor.Project, changed = nil, true
	}
	return actor, changed
}

// maskWriters is v with every writer sight hides answered blank, and whether any was: v itself
// where none was, and otherwise a copy of each value on the path to a blanked writer, so nothing
// v reaches is changed.
func maskWriters(v reflect.Value, sight writerSight) (reflect.Value, bool) {
	if !holdsWriters(v.Type()) {
		return v, false
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v, false
		}
		elem, changed := maskWriters(v.Elem(), sight)
		if !changed {
			return v, false
		}
		copied := reflect.New(v.Type().Elem())
		copied.Elem().Set(elem)
		return copied, true
	case reflect.Interface:
		if v.IsNil() {
			return v, false
		}
		elem, changed := maskWriters(v.Elem(), sight)
		if !changed {
			return v, false
		}
		copied := reflect.New(v.Type()).Elem()
		copied.Set(elem)
		return copied, true
	case reflect.Struct:
		if v.Type() == actorType {
			actor, changed := maskActor(v.Interface().(model.Actor), sight)
			if !changed {
				return v, false
			}
			return reflect.ValueOf(actor), true
		}
		changes := fieldChanges(v, sight, nil, nil)
		if len(changes) == 0 {
			return v, false
		}
		copied := reflect.New(v.Type()).Elem()
		copied.Set(v)
		for _, change := range changes {
			copied.FieldByIndex(change.path).Set(change.value)
		}
		return copied, true
	case reflect.Slice, reflect.Array:
		var copied reflect.Value
		for index := range v.Len() {
			next, changed := maskWriters(v.Index(index), sight)
			if !changed {
				continue
			}
			if !copied.IsValid() {
				if v.Kind() == reflect.Slice {
					copied = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
					reflect.Copy(copied, v)
				} else {
					copied = reflect.New(v.Type()).Elem()
					copied.Set(v)
				}
			}
			copied.Index(index).Set(next)
		}
		if copied.IsValid() {
			return copied, true
		}
	case reflect.Map:
		var copied reflect.Value
		for iter := v.MapRange(); iter.Next(); {
			next, changed := maskWriters(iter.Value(), sight)
			if !changed {
				continue
			}
			if !copied.IsValid() {
				copied = reflect.MakeMapWithSize(v.Type(), v.Len())
				for whole := v.MapRange(); whole.Next(); {
					copied.SetMapIndex(whole.Key(), whole.Value())
				}
			}
			copied.SetMapIndex(iter.Key(), next)
		}
		if copied.IsValid() {
			return copied, true
		}
	}
	return v, false
}

// fieldChange is one field of a struct the pass answers blank: its index path from the struct,
// through any embedded struct of an unexported type, and its new value.
type fieldChange struct {
	path  []int
	value reflect.Value
}

// fieldChanges appends to changes each field of the struct v whose writers sight hides, with the
// value it is answered. An embedded struct of an unexported type cannot be set whole, so its fields
// are its parent's, each reached by its path (reflect sets an exported field reached through it).
func fieldChanges(v reflect.Value, sight writerSight, prefix []int, changes []fieldChange) []fieldChange {
	for index := range v.NumField() {
		field := v.Type().Field(index)
		if !answered(field) {
			continue
		}
		path := append(slices.Clip(prefix), index)
		if !field.IsExported() {
			changes = fieldChanges(v.Field(index), sight, path, changes)
			continue
		}
		var next reflect.Value
		var changed bool
		switch {
		case sessionTagged(field):
			if sessionIn(v, field) {
				next, changed = maskSessions(field.Tag.Get("sight"), v.Field(index), sight)
			}
		default:
			next, changed = maskWriters(v.Field(index), sight)
		}
		if changed {
			changes = append(changes, fieldChange{path: path, value: next})
		}
	}
	return changes
}

// maskSessions is a field tagged tag with each id sight hides answered empty (taggedSession,
// taggedIDs): a string's emptied, a *string's made nil, and such values left out of a []string and
// such keys out of a map keyed by string.
func maskSessions(tag string, v reflect.Value, sight writerSight) (reflect.Value, bool) {
	hidden := sight.taggedIDs(tag)
	hides := func(value string) bool {
		id, named := taggedSession(tag, value)
		return named && hidden[id]
	}
	switch {
	case v.Kind() == reflect.String:
		if hides(v.String()) {
			return reflect.Zero(v.Type()), true
		}
	case v.Kind() == reflect.Pointer && v.Type().Elem().Kind() == reflect.String:
		if !v.IsNil() && hides(v.Elem().String()) {
			return reflect.Zero(v.Type()), true
		}
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
		kept := reflect.MakeSlice(v.Type(), 0, v.Len())
		for index := range v.Len() {
			if !hides(v.Index(index).String()) {
				kept = reflect.Append(kept, v.Index(index))
			}
		}
		if kept.Len() != v.Len() {
			return kept, true
		}
	case v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String:
		kept := reflect.MakeMapWithSize(v.Type(), v.Len())
		for iter := v.MapRange(); iter.Next(); {
			if !hides(iter.Key().String()) {
				kept.SetMapIndex(iter.Key(), iter.Value())
			}
		}
		if kept.Len() != v.Len() {
			return kept, true
		}
	}
	return v, false
}
