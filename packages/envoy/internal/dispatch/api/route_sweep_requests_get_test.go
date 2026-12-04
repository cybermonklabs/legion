package api

// route_sweep_requests_get_test.go is the GET family of the sweep's request builders
// (sweepRequests): every GET row of both versions and every GET test hook, each sent as its read
// drive sends it (readRowDrives, getWriteDrives), with each $name of the drive's target filled
// from the sweep world's TGT items.

import (
	"cmp"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The ids of their kind no row of the sweep world holds, which a missing twin names in its hidden
// item's place: a session nobody runs, a repository no project names, a word no text holds, a
// document slug no owner holds, a deploy run of TGT's repository nobody stored, a person nobody
// registered and a group nobody made. An issue's twin is rlsMissingIssue, a project's
// rlsMissingProject and a uuid's missingUUID, as the row-security tests name theirs.
const (
	sweepMissingSession = "ses_absent0001"
	sweepMissingRepo    = "acme/absent"
	sweepMissingWord    = "okapi"
	sweepMissingSlug    = "absent"
	sweepMissingRun     = "7099"
	sweepMissingPerson  = "sweep-absent@example.com"
	sweepMissingGroup   = "sweep-absent"
)

// sweepFreshRuns is the id the deploy runs a GET that writes is made fresh for are numbered from,
// above it: past the run seedSweepHidden stores (7001) and its twin (sweepMissingRun).
const sweepFreshRuns = 8000

// sweepDriveWords puts a $name in place of each literal of a read drive's target that names the
// drive's own world rather than one of its items: the drive project's repository, which the sweep
// fills with TGT's, and the words the drive's search and related reads send, which no text of
// TGT's holds, so the sweep sends words TGT's items hold.
var sweepDriveWords = strings.NewReplacer(
	driveRepo, "$repo",
	"q=drive", "q=$word",
	"title=Drive+every+row&text=The+issue+page+lists+every+open+ask", "title=$relatedTitle&text=$relatedText",
	"from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", "from=$searchFrom&to=$searchTo",
)

// sweepDeliveryRuns is, for each delivery read that writes, the $name its drive's stored count
// gives the run it writes for, and how long before the world's clock that run starts and the
// window the read is sent stands: the timeline's ten hours, the measures' twenty and the
// pipeline's thirty, within the seven days the pipeline reads back from the clock, as the drive's
// are (driveWorld.seedWrites).
var sweepDeliveryRuns = map[string]time.Duration{"timelineRun": 10 * time.Hour, "measuresRun": 20 * time.Hour, "pipelineRun": 30 * time.Hour}

// sweepBrokerGETMounts are the seven credential GET mounts whose read drive expects 404
// FEATURE_OFF because the read-drive rig configures no secrets broker; the sweep world wires
// newSweepSecretsBroker, so each answers 200 OK here.
var sweepBrokerGETMounts = map[string]bool{
	"GET /api/v1/credential-grants":   true,
	"GET /api/v1/machine-logins":      true,
	"GET /api/v1/signins":             true,
	"GET /api/v2/credential-grants":   true,
	"GET /api/v2/credential-requests": true,
	"GET /api/v2/machine-logins":      true,
	"GET /api/v2/me/signins":          true,
}

// The read drive's credential pairs cannot manage members, own the project or answer as the
// access service. The sweep gives each of these routes a control that can read its answer: each
// mount's value is the $name that takes the place of its target's $person where the control is the
// access service, and empty where it is rlsOwner's browser (sweepGET).
var sweepAccessGETMounts = map[string]string{
	"GET /api/v1/access/projects/{key}":        "$accessProjectPerson",
	"GET /api/v2/access-answers/{key}":         "$accessProjectPerson",
	"GET /api/v1/access/person":                "$accessPerson",
	"GET /api/v2/access/person":                "$accessPerson",
	"GET /api/v1/members":                      "",
	"GET /api/v2/members":                      "",
	"GET /api/v1/projects/{key}/access/tokens": "",
	"GET /api/v2/projects/{key}/access/tokens": "",
}

// sweepGETRequests is the request builder of every GET row of the table with its test hooks on,
// read off the read drive's two registries, which TestEveryGETRowHasADrive holds to every such
// row: a read (readRowDrives), and a GET that writes (getWriteDrives), which is judged as a write.
func sweepGETRequests() map[string]sweepRequest {
	requests := map[string]sweepRequest{}
	for mount, drive := range readRowDrives {
		person, access := sweepAccessGETMounts[mount]
		if sweepBrokerGETMounts[mount] || access {
			drive.status = http.StatusOK
		}
		service := person != ""
		if service {
			drive.target = strings.ReplaceAll(drive.target, "$person", person)
		}
		requests[mount] = sweepGET(drive, nil, service)
	}
	for mount, drive := range getWriteDrives {
		requests[mount] = sweepGET(drive, sweepNamesOf(drive.stored), false)
	}
	return requests
}

// sweepGET is the request builder of one GET row, sent as its drive sends it, its target's drive
// words replaced (sweepDriveWords) and each $name filled (getValues), as the access service or
// rlsOwner's browser, to answer the drive's status. fresh is the $names of the rows a GET that
// writes writes for, each made fresh for each call of its hidden request (freshGETValue), so each
// reader and the control read a row of their own that no read before them wrote for.
func sweepGET(drive rowDrive, fresh []string, service bool) sweepRequest {
	target := sweepDriveWords.Replace(drive.target)
	status := cmp.Or(drive.status, http.StatusOK)
	return func(_ *testing.T, w *sweepWorld) sweepCall {
		values := w.getValues()
		control := w.alice
		if service {
			control = w.accessService
		}
		return sweepCall{
			hidden: func(t *testing.T) sweepSend {
				t.Helper()
				made := maps.Clone(values)
				for _, name := range fresh {
					made[name] = w.freshGETValue(t, name, values[name])
				}
				return sweepFill(t, target, made, false)
			},
			control: control,
			missing: func(t *testing.T) sweepSend {
				t.Helper()
				return sweepFill(t, target, values, true)
			},
			status: status,
		}
	}
}

// sweepValue is what one $name of a drive's target stands for in the sweep world: value, as the
// target carries it, and id, the id an answer names the item by where the target carries it
// otherwise (an issue key, which the target carries as an escaped dispatch:// address); and, for an
// item a reader may not read, missing and missingID, the same of an id of its kind that no row
// holds, which the missing twin carries in its place. A value with no missing names no such item:
// a person, a phase, the priority every open reader reads, a moment, a word of a related read.
type sweepValue struct{ value, id, missing, missingID string }

// getValues is the value of every $name a GET drive's target names (driveWorld.seed's and
// sweepDriveWords'), on the world: each TGT item of its kind, and for the names of a GET that
// writes, the windows of the delivery reads and the twin of a going request, whose row each call
// makes fresh (freshGETValue). A world of sweep-visible holds no TGT item, and fills each item's
// name with nothing.
func (w *sweepWorld) getValues() map[string]sweepValue {
	rows, first := w.hidden, ""
	if len(rows.issues) > 0 {
		first = rows.issues[0]
	}
	item := func(id string) sweepValue { return sweepValue{value: id, missing: missingUUID()} }
	address := func(path string) sweepValue {
		return sweepValue{
			value: url.QueryEscape("dispatch://" + first + path), id: first,
			missing: url.QueryEscape("dispatch://" + rlsMissingIssue + path), missingID: rlsMissingIssue,
		}
	}
	at := sweepClockAt()
	moment := func(at time.Time) sweepValue { return sweepValue{value: url.QueryEscape(at.Format(time.RFC3339))} }
	window := func(run string) (sweepValue, sweepValue) {
		started := at.Add(-sweepDeliveryRuns[run])
		return moment(started.Add(-time.Minute)), moment(started.Add(time.Minute))
	}
	title := "The " + sweepWord + "issue " + rlsCommonWord + " issue"
	values := map[string]sweepValue{
		"session":             {value: sweepTargetSession, missing: sweepMissingSession},
		"person":              {value: rlsOwner},
		"accessPerson":        {value: url.QueryEscape(w.hidden.accessPerson), id: w.hidden.accessPerson, missing: url.QueryEscape(sweepMissingPerson), missingID: sweepMissingPerson},
		"accessProjectPerson": {value: url.QueryEscape(w.hidden.accessPerson)},
		"project":             {value: sweepTarget, missing: rlsMissingProject},
		"relatedProject":      {value: sweepTarget, missing: rlsMissingProject},
		"repo":                {value: sweepTargetRepo, missing: sweepMissingRepo},
		// The window of the search records the world was cloned with (searchedFrom and
		// searchedThrough): TGT's among them, and none of the records the sweep's own searches
		// store, each its own caller's (searchRecordSeenSQL).
		"searchFrom":       {value: url.QueryEscape(w.searchedFrom.UTC().Format(time.RFC3339Nano))},
		"searchTo":         {value: url.QueryEscape(w.searchedThrough.Add(time.Microsecond).UTC().Format(time.RFC3339Nano))},
		"word":             {value: sweepWord, missing: sweepMissingWord},
		"relatedTitle":     {value: url.QueryEscape(title)},
		"relatedText":      {value: url.QueryEscape(title + ".")},
		"issue":            {value: first, missing: rlsMissingIssue},
		"issueRef":         address(""),
		"specRef":          address("/spec"),
		"decisionsRef":     address("/artifact/" + rows.notesSlug),
		"spec":             item(rows.spec),
		"block":            item(rows.block),
		"notes":            item(rows.notes),
		"notesSlug":        {value: rows.notesSlug, missing: sweepMissingSlug},
		"guide":            item(rows.guide),
		"guideSlug":        {value: rows.guideSlug, missing: sweepMissingSlug},
		"fileSlug":         {value: rows.fileSlug, missing: sweepMissingSlug},
		"comment":          item(rows.comment),
		"correctedComment": item(rows.comment),
		"message":          item(rows.message),
		"correctedMessage": item(rows.message),
		"ask":              item(rows.ask),
		"followedAsk":      item(rows.ask),
		"broadcast":        item(rows.broadcast),
		"handoff":          item(rows.handoff),
		"nearCopy":         item(rows.nearCopy),
		"priority":         {value: w.visible.priority},
		"phase":            {value: "planning"},
		"pipelineRun":      {value: strconv.FormatInt(rows.run, 10), missing: sweepMissingRun},
		"answersSince":     moment(at.Add(-24 * time.Hour)),
		"pipelineAt":       moment(at),
		"going":            {missing: missingUUID()},
	}
	values["timelineFrom"], values["timelineTo"] = window("timelineRun")
	values["measuresFrom"], values["measuresTo"] = window("measuresRun")
	return values
}

// freshGETValue makes, for one call of a GET that writes, the row its write is for, which name,
// a $name of its drive's stored count, names, and answers name's value with the twin of its kind
// value holds: a deploy run of TGT's repository started where its delivery read's window stands
// (sweepDeliveryRuns), successful, with a job and no production job, so a read that sees it warns
// of it (firstToWarn); or rlsOwner's going request about TGT past its deadline with no ending
// stored, whose stream writes its end frame.
func (w *sweepWorld) freshGETValue(t *testing.T, name string, value sweepValue) sweepValue {
	t.Helper()
	if ago, ok := sweepDeliveryRuns[name]; ok {
		id := sweepDeployRun(t, w.database.Pool, sweepTargetRepo, w.runs.Add(1), sweepClockAt().Add(-ago), "build / unit")
		return sweepValue{value: strconv.FormatInt(id, 10), missing: value.missing}
	}
	if name == "going" {
		going := sweepGoingRequest(t, w.rlsServer, sweepTarget, "What does the "+sweepWord+"going "+rlsCommonWord+" hold?", w.clock.Now())
		return sweepValue{value: going, missing: value.missing}
	}
	t.Fatalf("a GET that writes counts what it writes by $%s, which the sweep makes nothing fresh for", name)
	return sweepValue{}
}

// sweepFill is the GET of target with each $name filled from values: the hidden item's request,
// or, where twin is set, its missing twin, which carries in place of the target's last item (the
// last $name whose value has a missing) the id of its kind no row holds. The request's id is the
// id an answer names that item by, and empty where the target names no item.
func sweepFill(t *testing.T, target string, values map[string]sweepValue, twin bool) sweepSend {
	t.Helper()
	item := ""
	for _, name := range sweepNamesOf(target) {
		value, ok := values[name]
		if !ok {
			t.Fatalf("the target %s names $%s, which the sweep world holds no value of", target, name)
		}
		if value.missing != "" {
			item = name
		}
	}
	send := sweepSend{method: http.MethodGet, target: os.Expand(target, func(name string) string {
		if twin && name == item {
			return values[name].missing
		}
		return values[name].value
	})}
	if value := values[item]; item != "" {
		send.id = cmp.Or(value.id, value.value)
		if twin {
			send.id = cmp.Or(value.missingID, value.missing)
		}
	}
	return send
}

// sweepNamesOf is every $name text names, in order.
func sweepNamesOf(text string) []string {
	var names []string
	os.Expand(text, func(name string) string {
		names = append(names, name)
		return ""
	})
	return names
}
