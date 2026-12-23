package api

// route_callers_requests_test.go is the valid request of every mount
// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit sends (callerRequests): each GET row as its
// read drive sends it (readRowDrives, getWriteDrives), on the reads' world's seeded store; each
// write the route tour walks as its tour step makes it (tourSteps), on the writes' world, at
// /api/v2 and, for a row both versions serve, at its /api/v1 path too; every other write as
// callerWrites makes it; and the two sockets' upgrades.

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// callerRequest is one mount's valid request on a world: a build that makes it, a fresh target
// of its own on each call for a write.
type callerRequest func(t *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt

// callerRequests is the valid request of each of mounts, by its name. It fails t for a mount it
// holds no request for, and for a request it holds for no mount.
func callerRequests(t *testing.T, mounts []callerMount) map[string]callerRequest {
	t.Helper()
	requests := map[string]callerRequest{}
	add := func(name string, request callerRequest) {
		if _, twice := requests[name]; twice {
			t.Fatalf("callerRequests holds two requests for %s", name)
		}
		requests[name] = request
	}
	for name, drive := range readRowDrives {
		add(name, callerGET(drive))
	}
	for name, drive := range getWriteDrives {
		add(name, callerGET(drive))
	}
	written := callerWrites()
	for name, request := range written {
		add(name, request)
	}
	for name, step := range callerTourWrites() {
		if _, ok := written[name]; !ok {
			add(name, callerTourWrite(step, name))
		}
	}
	// An issue's create records a bearer that proves no session as the session its body names, and
	// refuses one whose body names none 400 ACTOR_KIND before the scope check (requestWriter), so
	// such a bearer is sent the body naming one (callerSend.bearerActor).
	for _, name := range callerIssueCreateMounts {
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) callerBuilt {
					built := made(t)
					built.send.bearerActor = true
					return built
				}
			}
		}
	}
	// The two upgrades a browser's page opens: the live socket naming its page's build, and the
	// document socket of the seed's notes at the schema version this build writes
	// (TestARestrictedMemberIsRefusedEitherSocket).
	add(http.MethodGet+" "+liveSocketPattern, func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: liveSocketPattern + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	})
	add(http.MethodGet+" "+documentSocketPath.Pattern(), func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: strings.Replace(documentSocketPath.Pattern(), "{room}", w.drive.values["notes"], 1) +
				"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())}
		})
	})
	add(http.MethodGet+" /api/v2/projects/{key}/labels", callerGET(rowDrive{target: "/api/v2/projects/$project/labels"}))
	mounted := map[string]bool{}
	var missing []string
	for _, mount := range mounts {
		mounted[mount.name()] = true
		if _, ok := requests[mount.name()]; !ok {
			missing = append(missing, mount.name())
		}
	}
	var stray []string
	for name := range requests {
		if !mounted[name] {
			stray = append(stray, name)
		}
	}
	if len(missing)+len(stray) > 0 {
		slices.Sort(missing)
		slices.Sort(stray)
		t.Fatalf("callerRequests holds no request for %d mounts:\n\t%s\nand requests for %d names no server mounts:\n\t%s",
			len(missing), strings.Join(missing, "\n\t"), len(stray), strings.Join(stray, "\n\t"))
	}
	return requests
}

// readsBuild is the build of a request of the reads' world on mount: every row it names is in one
// of the seed's projects, which a caller that lists projects lists.
func (w *callerWorld) readsBuild(mount callerMount, make func(t *testing.T) callerSend) func(t *testing.T) callerBuilt {
	projects, person := []string(nil), mount.needsPerson()
	return func(t *testing.T) callerBuilt {
		t.Helper()
		if projects == nil {
			projects = w.projectsOf(t)
		}
		send := make(t)
		return callerBuilt{send: send, target: callerTarget{
			project: cmp.Or(callerPathProject(send.target), driveProject), projects: projects, session: callerPathSession(send.target), person: person,
		}}
	}
}

// writesBuild is the build of a request of the writes' world on mount: make makes it and its rows,
// each in a project of its own the tour makes, which the build then makes private and alice's but
// in a world whose projects are public (privatize); a caller that lists projects lists those, and
// the project the request's path names.
func (w *callerWorld) writesBuild(mount callerMount, make func(t *testing.T) callerSend) func(t *testing.T) callerBuilt {
	person := mount.needsPerson()
	return func(t *testing.T) callerBuilt {
		t.Helper()
		send := make(t)
		if keyedMethod(mount.route) && send.header.Get(contracts.IdempotencyKeyHeader) == "" {
			send.header = send.header.Clone()
			if send.header == nil {
				send.header = http.Header{}
			}
			send.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		made := w.privatize(t)
		project := callerPathProject(send.target)
		if project == "" && len(made) > 0 {
			project = made[len(made)-1]
		}
		if project == "" {
			project = w.latestProject(t)
		}
		projects := made
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
		slices.Sort(projects)
		return callerBuilt{send: send, target: callerTarget{
			project: project, projects: projects, session: cmp.Or(mount.sessionOf(send.target), callerBodySession(send.body)), person: person,
		}}
	}
}

// callerBodySession is the session a JSON body names as its writer, in its actor member, and ""
// for a body that names none: the session a delivery's reply, its acceptance or a handoff is
// written as.
func callerBodySession(body any) string {
	fields, _ := body.(map[string]any)
	actor, _ := fields["actor"].(map[string]any)
	if kind, _ := actor["kind"].(string); kind != "session" {
		return ""
	}
	session, _ := actor["id"].(string)
	return session
}

// callerPathProject is the project target's path names: a project's {key}, or the project of an
// issue's {key}; "" for a path that names neither.
func callerPathProject(target string) string {
	path, _, _ := strings.Cut(target, "?")
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) < 4 || segments[0] != "api" {
		return ""
	}
	switch segments[2] {
	case "projects":
		return segments[3]
	case "issues":
		if strings.Contains(segments[3], "-") {
			return legionProjectOf(segments[3])
		}
	}
	return ""
}

// callerPathSession is the session a target's path names after /agents/, the read drive's paths'
// one wildcard of a session; "" for a path that names none.
func callerPathSession(target string) string {
	path, _, _ := strings.Cut(target, "?")
	_, rest, named := strings.Cut(path, "/agents/")
	if !named {
		return ""
	}
	session, _, _ := strings.Cut(rest, "/")
	return session
}

// callerGET is the request of a GET row as its read drive sends it, each $name of its target
// filled from the reads' world's seed (driveWorld.fill). A GET that writes counts what it wrote by
// the $names of its stored count, and each call makes a row of its own for each (freshGETValue),
// so no caller reads what a caller before it wrote.
func callerGET(drive rowDrive) callerRequest {
	return func(_ *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(mount, func(t *testing.T) callerSend {
			t.Helper()
			values := w.drive.values
			if drive.stored != "" {
				values = maps.Clone(values)
				for _, name := range callerNamesOf(drive.stored) {
					values[name] = w.freshGETValue(t, name, values)
				}
			}
			return callerSend{method: http.MethodGet, target: os.Expand(drive.target, func(name string) string {
				value, ok := values[name]
				if !ok {
					t.Fatalf("the target %s names $%s, which the seeded store holds no value of", drive.target, name)
				}
				return value
			})}
		})
	}
}

// callerNamesOf is every $name text names, in order.
func callerNamesOf(text string) []string {
	var names []string
	os.Expand(text, func(name string) string {
		names = append(names, name)
		return ""
	})
	return names
}

// freshGETValue makes, for one call of a GET that writes, the row its write is for, which name, a
// $name of its drive's stored count, names, and answers it: a deploy run of the seed's
// repository started where the seed's run of that name started, successful, with a job and no
// production job, so the delivery read that sees it warns of it (driveWorld.seedWrites); or a
// going run past its deadline with no ending stored, asked by alice at a browser, the one caller a
// run's stream answers (goingAsker).
func (w *callerWorld) freshGETValue(t *testing.T, name string, values map[string]string) string {
	t.Helper()
	ctx := context.Background()
	if name == "going" {
		alice, _, err := w.served.optionalActor(callerCookie("alice")(t, w, callerSend{method: http.MethodGet, target: "/api/v1/whoami"}, callerTarget{}))
		if err != nil {
			t.Fatalf("resolve alice's browser: %v", err)
		}
		author, err := json.Marshal(alice)
		if err != nil {
			t.Fatalf("encode alice's actor: %v", err)
		}
		var going string
		if err := w.database.Pool.QueryRow(ctx, `
			insert into going_requests (author, project, words, created_at, ends_at)
			values ($1::jsonb, '', 'what happened to the pod?', now() - interval '2 minutes', now() - interval '90 seconds')
			returning id::text
		`, author).Scan(&going); err != nil {
			t.Fatalf("write a going run past its deadline: %v", err)
		}
		return going
	}
	seeded, err := strconv.ParseInt(values[name], 10, 64)
	if err != nil {
		t.Fatalf("a GET that writes counts what it writes by $%s, which names %q, no run the seed stored", name, values[name])
	}
	var started time.Time
	if err := w.database.Pool.QueryRow(ctx, `select started_at from delivery_runs where run_id = $1`, seeded).Scan(&started); err != nil {
		t.Fatalf("read when run %d started: %v", seeded, err)
	}
	var id int64
	if err := w.database.Pool.QueryRow(ctx, `select max(run_id) + 1 from delivery_runs`).Scan(&id); err != nil {
		t.Fatalf("number a fresh run: %v", err)
	}
	seedPipelineRun(t, w.database.Pool, delivery.DeliveryRun{
		RunID: id, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started,
		CompletedAt: new(started.Add(10 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
		HeadBranch: new("main"), Event: new("push"),
	}, []pipelineFixtureJob{{name: "build / unit", conclusion: "success", start: started, end: started.Add(5 * time.Minute)}})
	return strconv.FormatInt(id, 10)
}

// callerTourWrites is the tour step of every write the route tour walks (tourSteps), by mount: at
// /api/v2; at the /api/v1 path of a row both versions serve, which is one row with one request
// (mountRow); and at the path of a /api/v1 route file whose successor the tour walks, whose
// pattern names the successor's wildcards and whose request is the successor's body, so the
// successor's request is its own too. A route with several steps is sent its first, but an
// issue's mark, which is sent the issue's step, and an issue's create, which is sent its own and
// not a variant's. callerWrites makes every other write's request.
func callerTourWrites() map[string]tourStep {
	chosen := map[string]tourStep{}
	for _, step := range tourSteps() {
		if step.Method == http.MethodGet {
			continue
		}
		mount := step.route()
		switch mount {
		case "PATCH /api/v2/me/marks/{kind}/{id}":
			if step.Name == "issue" {
				chosen[mount] = step
			}
		case "POST /api/v2/issues":
			if step.Name == "" {
				chosen[mount] = step
			}
		default:
			if _, ok := chosen[mount]; !ok {
				chosen[mount] = step
			}
		}
	}
	steps := maps.Clone(chosen)
	for _, route := range readOnlyTable() {
		if route.Version != apiV1 || route.Method == http.MethodGet {
			continue
		}
		if route.columns {
			if step, ok := chosen[route.Method+" /api/v2"+strings.TrimPrefix(route.Pattern, "/api/v1")]; ok {
				steps[route.Method+" "+route.Pattern] = step
			}
			continue
		}
		successor := route.Successor.Method + " /api/v2" + route.Successor.Pattern
		step, ok := chosen[successor]
		if !ok || route.Successor.Deleted || !slices.Equal(patternWildcards(route.Pattern), patternWildcards(route.Successor.Pattern)) {
			continue
		}
		for _, row := range readOnlyTable() {
			if row.Method+" "+row.Pattern == successor && reflect.TypeOf(row.Body.Type) == reflect.TypeOf(route.Shape.Request) {
				steps[route.Method+" "+route.Pattern] = step
			}
		}
	}
	return steps
}

// callerTourWrite is the request of mount, step's route at the version mount names, as step's
// setup makes it on the writes' world's tour, and its credential left to each caller.
func callerTourWrite(step tourStep, mount string) callerRequest {
	method, pattern, _ := strings.Cut(mount, " ")
	return func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.writesBuild(m, func(t *testing.T) callerSend {
			t.Helper()
			request := step.Setup(t, w.tour)
			send := callerSend{method: method, target: callerFilled(t, pattern, request.Path, request.Query), header: request.Header.Clone()}
			if request.Key != "" {
				if send.header == nil {
					send.header = http.Header{}
				}
				send.header.Set(contracts.IdempotencyKeyHeader, request.Key)
			}
			callerBody(t, &send, request.Body)
			return send
		})
	}
}

// callerFilled is pattern with each wildcard filled from path, and query after it where it holds
// any.
func callerFilled(t *testing.T, pattern string, path map[string]string, query url.Values) string {
	t.Helper()
	target := pattern
	for _, name := range patternWildcards(pattern) {
		value, named := path[name]
		if !named {
			t.Fatalf("the request names no {%s} of %s", name, pattern)
		}
		target = strings.Replace(target, "{"+name+"}", url.PathEscape(value), 1)
		target = strings.Replace(target, "{"+name+"...}", value, 1)
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return target
}

// callerBody puts body on send: a JSON body, or a multipart upload of a tourUpload, as the tour
// sends each (routeTour.request).
func callerBody(t *testing.T, send *callerSend, body any) {
	t.Helper()
	upload, isUpload := body.(tourUpload)
	if !isUpload {
		send.body = body
		return
	}
	encoded, contentType, err := apitest.MultipartUpload(upload.Fields, upload.Filename, upload.ContentType, upload.Content)
	if err != nil {
		t.Fatalf("encode the upload %s: %v", upload.Filename, err)
	}
	send.raw, send.contentType = encoded.Bytes(), contentType
}
