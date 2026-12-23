package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func bearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	if err := loneCRActorIDRefusal(supplied); err != nil {
		return model.Actor{}, err
	}
	return authenticated, nil
}

func (s *server) actingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	return model.Actor{}, loneCRActSessionRefusal(r.URL.Query().Get("session")) == nil
}

func actSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	return actor, loneCRActSessionRefusal(supplied.ID) == nil
}

func (s *server) requestWriter(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func loneCRActorIDRefusal(supplied *model.Actor) error { return nil }

func loneCRActSessionRefusal(value string) error { return nil }

func loneCRInterruptTurnIDRefusal(turnID string) error { return nil }

func loneCRLabelsRefusal(field string, values []string) error { return nil }

type baseInput struct {
	Actor  *model.Actor `json:"actor"`
	TurnID string       `json:"turn_id"`
}

// postBase reaches each boundary, the label filter and a refusal helper, so the walk is not blind.
func (s *server) postBase(w http.ResponseWriter, r *http.Request) {
	var in baseInput
	bearerSessionActor(r, model.Actor{}, in.Actor)
	s.actingPerson(w, r)
	actSessionFromBody(w, r, model.Actor{}, in.Actor)
	query := r.URL.Query()
	_ = query["label"]
	_ = loneCRInterruptTurnIDRefusal(in.TurnID)
}

type projectResolver func(ctx context.Context, r *http.Request) string

// resolverOf is the project check's resolver of the object a row's path names.
func (s *server) resolverOf(of projectPath) (projectResolver, bool) {
	switch of {
	case projectPathProject:
		return s.projectOfProject, true
	case projectPathItem:
		return s.projectOfItem, true
	}
	return nil, false
}

func (s *server) projectOfProject(ctx context.Context, r *http.Request) string {
	return r.PathValue("key")
}

func (s *server) projectOfItem(ctx context.Context, r *http.Request) string {
	return "project of item " + r.PathValue("id")
}

// callerIsProjectDaemon answers whether the caller's credential names project key.
func (s *server) callerIsProjectDaemon(r *http.Request, key string) bool { return key != "" }

// recordInput is a record's body: its title, its labels and its actor.
type recordInput struct {
	Title  string
	Labels []string
	Actor  *model.Actor
}

const daemonPrefix = "daemon:"

// createRecord writes the record input names, whose actor and labels it hands the body-actor
// entry point and the labels' refusal helper, after it writes a member of its own.
func (s *server) createRecord(w http.ResponseWriter, r *http.Request, input recordInput) {
	s.requestWriter(r, input.Actor)
	input.Title = "Record " + input.Title
	if input.Title == "" {
		return
	}
	_ = loneCRLabelsRefusal("labels", input.Labels)
}

// joinOutage writes the record of project's daemon, which names no label.
func (s *server) joinOutage(w http.ResponseWriter, r *http.Request, project string) {
	actor := model.Actor{Kind: "session", ID: daemonPrefix + project}
	record := recordInput{Title: "Outage", Actor: &actor}
	s.createRecord(w, r, record)
}

// postOutage writes, for the daemon of the path's project alone, the record of that daemon.
func (s *server) postOutage(w http.ResponseWriter, r *http.Request) {
	s.requestWriter(r, nil)
	if !s.callerIsProjectDaemon(r, r.PathValue("key")) {
		return
	}
	s.joinOutage(w, r, r.PathValue("key"))
}

// postMemberOutage builds the actor from {name}, a path parameter the project check reads no
// project from.
func (s *server) postMemberOutage(w http.ResponseWriter, r *http.Request) {
	if !s.callerIsProjectDaemon(r, r.PathValue("key")) {
		return
	}
	s.joinOutage(w, r, r.PathValue("name"))
}

// postItemOutage builds the actor from {key}, while the project check reads the project of {id}.
func (s *server) postItemOutage(w http.ResponseWriter, r *http.Request) {
	if !s.callerIsProjectDaemon(r, r.PathValue("key")) {
		return
	}
	s.joinOutage(w, r, r.PathValue("key"))
}

// getOutage is a read, which the project check does not wrap.
func (s *server) getOutage(w http.ResponseWriter, r *http.Request) {
	if !s.callerIsProjectDaemon(r, r.PathValue("key")) {
		return
	}
	s.joinOutage(w, r, r.PathValue("key"))
}

// postUnguardedOutage writes the record for any caller.
func (s *server) postUnguardedOutage(w http.ResponseWriter, r *http.Request) {
	s.joinOutage(w, r, r.PathValue("key"))
}

// postIgnoredOutage asks whether the caller is the project's daemon and writes whatever the
// answer.
func (s *server) postIgnoredOutage(w http.ResponseWriter, r *http.Request) {
	_ = s.callerIsProjectDaemon(r, r.PathValue("key"))
	s.joinOutage(w, r, r.PathValue("key"))
}

// postDecodedRecord writes the record its body decodes.
func (s *server) postDecodedRecord(w http.ResponseWriter, r *http.Request) {
	var in recordInput
	decodeRecord(r, &in)
	s.createRecord(w, r, in)
}

// postCopiedRecord writes a record of its own literal, whose actor and labels it copies from the
// body it decodes.
func (s *server) postCopiedRecord(w http.ResponseWriter, r *http.Request) {
	var in recordInput
	decodeRecord(r, &in)
	actor := model.Actor{Kind: "session", ID: in.Actor.ID}
	s.createRecord(w, r, recordInput{Title: "Copied", Labels: in.Labels, Actor: &actor})
}

func decodeRecord(r *http.Request, into *recordInput) {}

// postSystem hands the entry point a nil actor.
func (s *server) postSystem(w http.ResponseWriter, r *http.Request) {
	s.requestWriter(r, nil)
}

// postQuiet reads no identifier.
func (s *server) postQuiet(w http.ResponseWriter, r *http.Request) {}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/base", Handler: (*server).postBase})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/outages", Handler: s.postOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/members/{name}/outages", Handler: s.postMemberOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/items/{id}/outages/{key}", Handler: s.postItemOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathItem}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/projects/{key}/outage", Handler: s.getOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/unguarded-outages", Handler: s.postUnguardedOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/ignored-outages", Handler: s.postIgnoredOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/records/decoded", Handler: (*server).postDecodedRecord})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/records/copied", Handler: (*server).postCopiedRecord})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/system", Handler: (*server).postSystem})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/quiet", Handler: (*server).postQuiet})

// issueWriter is the request's caller as the server resolves it once.
type issueWriter struct{ project string }

func (s *server) writerOf(r *http.Request) issueWriter {
	return issueWriter{project: r.Header.Get("Project")}
}

// provesProjectDaemon answers whether the writer's credential names project key.
func (writer issueWriter) provesProjectDaemon(key string) bool {
	return key != "" && key == writer.project
}

// postWriterOutage writes, for the daemon of the path's project alone, as its writer proves it,
// the record of that daemon.
func (s *server) postWriterOutage(w http.ResponseWriter, r *http.Request) {
	writer := s.writerOf(r)
	if !writer.provesProjectDaemon(r.PathValue("key")) {
		return
	}
	s.joinOutage(w, r, r.PathValue("key"))
}

// postIgnoredWriterOutage asks whether its writer is the project's daemon and writes whatever the
// answer.
func (s *server) postIgnoredWriterOutage(w http.ResponseWriter, r *http.Request) {
	_ = s.writerOf(r).provesProjectDaemon(r.PathValue("key"))
	s.joinOutage(w, r, r.PathValue("key"))
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/writer-outages", Handler: s.postWriterOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/ignored-writer-outages", Handler: s.postIgnoredWriterOutage, Versions: onlyV2, Scope: scopeProject, ProjectOf: projectPathProject}
})
