// Package storesites is the register of the store call sites of the processes that may run with
// ENVOY_STREAMS_OPERATOR_MADE: each call that sends a $JS.API.STREAM. request in a package that
// cmd/listener or cmd/dispatch imports, each process with its production settings, each store a
// process needs with its one maker, each durable and intake a process binds, and the events that
// reach a site. sites.json holds it; release-r.json holds its bytes at the release that first
// obeyed the variable, R, and no later change edits it.
//
// The code rule internal/lint/storesites holds the sites to the code, the register's test holds
// its makers, its reads and its start marks, and the audit target internal/storeaudit runs the
// processes and holds them to it. The package imports the standard library alone, so each of
// them, and a reader at a release (git show), reads it with nothing else of the module.
//
// A site is keyed by its package, its enclosing function (a method as "Type.Name" or
// "(*Type).Name", a call inside a function literal by the declared function that holds it), its
// callee's full name (types.Func.FullName: a nats.go method by the interface that declares it, a
// module function or method by its own), its store and its ordinal: the index, in source order,
// among the calls of that function with the same callee and store. A call whose store folds to
// no constant counts among the function's calls of that callee whose store folds to none, and has
// one entry for each store it can take. Concrete-store matching reserves distinct assignments
// before giving a colliding unknown target the lowest unused ordinal in source order, so a
// same-bucket object link cannot consume its receiver's key. A call that names no store
// (STREAM.NAMES, STREAM.LIST) has the store "".
package storesites

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

//go:embed sites.json release-r.json
var files embed.FS

// The processes of the register. The first three are the processes that may run with
// ENVOY_STREAMS_OPERATOR_MADE; the session listener is in the register as a maker only.
const (
	WebhookListener  = "webhook-listener"
	DispatchListener = "dispatch-listener"
	Dispatch         = "dispatch"
	SessionListener  = "session-listener"
)

// Settings is a set of settings by name. As a process's settings it is production's value of each
// setting that changes which stores the process opens, makes, probes or binds; as a reach's or a
// need's it is a condition on a run's settings (Satisfied). The value "" is unset, and Set is a
// value this public repository does not hold, such as a key.
type Settings map[string]string

// Set is the value of a setting production sets to a value the register does not hold: the run
// sets one of its own.
const Set = "<set>"

// Satisfied is whether a run under run meets the condition s: each setting of s that is "" is
// unset in run, each that is Set is set in run, and each other has its value in run.
func (s Settings) Satisfied(run Settings) bool {
	for key, want := range s {
		got := run[key]
		switch want {
		case "":
			if got != "" {
				return false
			}
		case Set:
			if got == "" {
				return false
			}
		default:
			if got != want {
				return false
			}
		}
	}
	return true
}

// With is s with each setting of over put in its place.
func (s Settings) With(over Settings) Settings {
	with := maps.Clone(s)
	if with == nil {
		with = Settings{}
	}
	maps.Copy(with, over)
	return with
}

// String is s as compact JSON with its keys sorted: "{}", or `{"ENVOY_WEBHOOKS":"github"}`.
func (s Settings) String() string {
	if len(s) == 0 {
		return "{}"
	}
	data, err := marshal(s, "")
	if err != nil {
		return fmt.Sprint(map[string]string(s))
	}
	return strings.TrimSpace(string(data))
}

// Verb is the request a call sends after $JS.API.STREAM.
type Verb string

// The verbs of $JS.API.STREAM. requests. A write is a CREATE, an UPDATE, a DELETE or a RESTORE;
// PURGE and MSG.DELETE are calls on a store already open.
const (
	VerbInfo      Verb = "INFO"
	VerbCreate    Verb = "CREATE"
	VerbUpdate    Verb = "UPDATE"
	VerbDelete    Verb = "DELETE"
	VerbRestore   Verb = "RESTORE"
	VerbPurge     Verb = "PURGE"
	VerbMsgGet    Verb = "MSG.GET"
	VerbMsgDelete Verb = "MSG.DELETE"
	VerbNames     Verb = "NAMES"
	VerbList      Verb = "LIST"
)

// Verbs is every verb, in the order the register's lists hold them (sorted).
var Verbs = []Verb{VerbCreate, VerbDelete, VerbInfo, VerbList, VerbMsgDelete, VerbMsgGet, VerbNames, VerbPurge, VerbRestore, VerbUpdate}

// Write is whether v makes, changes or deletes a store.
func (v Verb) Write() bool {
	return v == VerbCreate || v == VerbUpdate || v == VerbDelete || v == VerbRestore
}

// Use is what a call's INFO or MSG.GET means to a process under a reach's settings.
type Use string

const (
	// UseOpen: the process needs the store.
	UseOpen Use = "open"
	// UseProbe: the process takes an absent or a refused store as a state.
	UseProbe Use = "probe"
	// UseRead: a call on a store already open.
	UseRead Use = "read"
	// UseNone: the call reads nothing.
	UseNone Use = "none"
)

// When an open or a probe is reached.
const (
	WhenStart          = "start"
	WhenAfterReadiness = "after-readiness"
)

// ByStart, and the prefixes of a periodic task's and an event's name, are what a reach's By names.
const (
	ByStart = "start"
	ByLoop  = "loop:"
	ByEvent = "event:"
)

// Modes of a site that no process that may run with ENVOY_STREAMS_OPERATOR_MADE reaches in its
// modes.
const (
	ModeEdge       = "edge"
	ModeHost       = "host"
	ModeNotReached = "not-reached"
)

// The kinds of a store's maker.
const (
	MakerSessionListener = "session-listener"
	MakerRow             = "row"
	MakerBucketsCreate   = "buckets-create"
	MakerOperatorStep    = "operator-step"
)

// The kinds of a bind.
const (
	BindDurable = "durable"
	BindIntake  = "intake"
	BindOutbox  = "outbox"
)

// List is the register, as sites.json holds it.
type List struct {
	Processes []Process `json:"processes"`
	Sites     []Site    `json:"sites"`
	Helpers   []Helper  `json:"helpers"`
	Stores    []Store   `json:"stores"`
	Binds     []Bind    `json:"binds"`
	Events    []Event   `json:"events"`
}

// Process is one process as production runs it.
type Process struct {
	Name string `json:"name"`
	// Command is the argv production runs.
	Command []string `json:"command"`
	// Identity is the auth callout's service kind the process connects as.
	Identity string `json:"identity"`
	// Machine is the workload production runs the process in, namespace/name.
	Machine string `json:"machine"`
	// ServingPoint is the path whose answer marks the process serving.
	ServingPoint string     `json:"serving_point"`
	Readiness    *Readiness `json:"readiness,omitempty"`
	MakerOnly    bool       `json:"maker_only,omitempty"`
	Settings     Settings   `json:"settings"`
	// Requires is, for a setting's value, the settings that value needs to start.
	Requires []Requirement `json:"requires"`
	// Added is each setting production does not set and the audit sets, with its reason.
	Added []Added `json:"added"`
	// Excluded is each setting value left out of the audit's runs, with its reason.
	Excluded []Excluded `json:"excluded"`
}

// Readiness is production's readiness probe of a process.
type Readiness struct {
	Path string `json:"path"`
	Port int    `json:"port"`
	// Pass is "any" where any HTTP answer passes, "2xx" where only a 2xx does.
	Pass             string `json:"pass"`
	Timeout          string `json:"timeout"`
	Period           string `json:"period"`
	FailureThreshold int    `json:"failure_threshold"`
}

// Requirement is the settings a setting's value needs to start.
type Requirement struct {
	Setting string   `json:"setting"`
	Value   string   `json:"value"`
	Needs   Settings `json:"needs"`
}

// Added is a setting the audit sets and production does not, with the value it sets where the
// register holds one, and its reason.
type Added struct {
	Setting string `json:"setting"`
	Value   string `json:"value,omitempty"`
	Reason  string `json:"reason"`
}

// Excluded is a setting's value left out of the audit's runs, and why.
type Excluded struct {
	Setting string `json:"setting"`
	Value   string `json:"value"`
	Reason  string `json:"reason"`
}

// SiteKey names a site (the package doc).
type SiteKey struct {
	Package  string `json:"package"`
	Function string `json:"function"`
	Call     string `json:"call"`
	Store    string `json:"store"`
	Ordinal  int    `json:"ordinal"`
}

// String is the key as one line.
func (k SiteKey) String() string {
	return fmt.Sprintf("%s %s %s %s #%d", k.Package, k.Function, k.Call, k.Store, k.Ordinal)
}

func compareKeys(a, b SiteKey) int {
	return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Function, b.Function), cmp.Compare(a.Call, b.Call), cmp.Compare(a.Store, b.Store), cmp.Compare(a.Ordinal, b.Ordinal))
}

// Site is one call that sends a $JS.API.STREAM. request.
type Site struct {
	SiteKey
	// Verbs is each verb the call can send, which the code rule computes.
	Verbs   []Verb  `json:"verbs"`
	Reached []Reach `json:"reached"`
	// Gate is what stops the write while the variable is on, for a write site that a process that
	// may run with ENVOY_STREAMS_OPERATOR_MADE reaches.
	Gate string `json:"gate,omitempty"`
	// Mode is a mode none of those processes runs (ModeEdge, ModeHost), or ModeNotReached, for a
	// site that none of them reaches in its modes.
	Mode string `json:"mode,omitempty"`
}

// Reach is one process that reaches a site, under Settings, and what the call means to it.
type Reach struct {
	Process  string   `json:"process"`
	Settings Settings `json:"settings"`
	Use      Use      `json:"use"`
	// When and By, for an open or a probe: WhenStart or WhenAfterReadiness, and ByStart, a
	// periodic task (ByLoop) or an event (ByEvent).
	When  string `json:"when,omitempty"`
	By    string `json:"by,omitempty"`
	Probe *Probe `json:"probe,omitempty"`
}

// Probe is, for a probe, the state each answer stands for, and whether production holds the store.
type Probe struct {
	Absent     string `json:"absent"`
	Refused    string `json:"refused"`
	Production bool   `json:"production"`
}

// Helper is a module function, by its full name, whose store parameter the code rule cannot
// follow through facts, such as an interface method: a call of it is a site whose store is its
// argument Param, which names its store as Names says (FormStream, FormBucket, FormObject,
// FormStreamConfig, FormBucketConfig, FormObjectConfig), with Verbs.
type Helper struct {
	Call  string `json:"call"`
	Param int    `json:"param"`
	Names Form   `json:"names"`
	Verbs []Verb `json:"verbs"`
}

// Store is one store a process needs, with its one maker.
type Store struct {
	// Name is the stream's name, KV_<bucket> for a bucket.
	Name     string `json:"name"`
	NeededBy []Need `json:"needed_by"`
	Maker    Maker  `json:"maker"`
}

// Need is a process that needs a store under Settings.
type Need struct {
	Process  string   `json:"process"`
	Settings Settings `json:"settings"`
}

// Maker is a store's maker: a site of the session listener's start (Site, under Settings), a row
// of the topology table, envoy-infra buckets create, or an operator step that runs Command, only
// under Settings that production does not set.
type Maker struct {
	Kind     string   `json:"kind"`
	Site     *SiteKey `json:"site,omitempty"`
	Settings Settings `json:"settings,omitempty"`
	Command  string   `json:"command,omitempty"`
}

// Bind is a durable a process binds, an intake, or Dispatch's outbox, with the settings it starts
// under.
type Bind struct {
	Process  string   `json:"process"`
	Kind     string   `json:"kind"`
	Stream   string   `json:"stream"`
	Name     string   `json:"name"`
	Settings Settings `json:"settings"`
}

// Event is an event a site names (ByEvent), of the process it drives.
type Event struct {
	Name    string `json:"name"`
	Process string `json:"process"`
}

// Load is the register sites.json holds.
func Load() (List, error) {
	data, err := files.ReadFile("sites.json")
	if err != nil {
		return List{}, err
	}
	return Parse(data)
}

// Parse reads a register. It refuses a field it does not know and an entry whose fields do not
// fit: a reach with When or By that neither opens nor probes, or an open or a probe without
// them; a reach with Probe that does not probe, or a probe without it; an unreached site with no
// mode; and a verb, a use, a mode or a kind it does not know.
func Parse(data []byte) (List, error) {
	var list List
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return List{}, fmt.Errorf("storesites: %w", err)
	}
	if decoder.More() {
		return List{}, errors.New("storesites: more than one JSON value")
	}
	if err := list.check(); err != nil {
		return List{}, fmt.Errorf("storesites: %w", err)
	}
	return list, nil
}

// check joins an error for each entry whose fields do not fit.
func (l List) check() error {
	var errs []error
	for _, p := range l.Processes {
		if r := p.Readiness; r != nil {
			if r.Pass != "any" && r.Pass != "2xx" {
				errs = append(errs, fmt.Errorf("process %s: readiness pass %q is neither any nor 2xx", p.Name, r.Pass))
			}
			for _, d := range []string{r.Timeout, r.Period} {
				if _, err := time.ParseDuration(d); err != nil {
					errs = append(errs, fmt.Errorf("process %s: readiness: %w", p.Name, err))
				}
			}
		}
	}
	for _, site := range l.Sites {
		for _, verb := range site.Verbs {
			if !slices.Contains(Verbs, verb) {
				errs = append(errs, fmt.Errorf("site %s: verb %q is no $JS.API.STREAM. verb", site.SiteKey, verb))
			}
		}
		if !slices.Contains([]string{"", ModeEdge, ModeHost, ModeNotReached}, site.Mode) {
			errs = append(errs, fmt.Errorf("site %s: mode %q is none of edge, host and not-reached", site.SiteKey, site.Mode))
		}
		if len(site.Reached) == 0 && site.Mode == "" {
			errs = append(errs, fmt.Errorf("site %s: no process reaches it, and it names no mode: name edge, host or not-reached", site.SiteKey))
		}
		for _, reach := range site.Reached {
			if err := reach.check(); err != nil {
				errs = append(errs, fmt.Errorf("site %s, reach of %s: %w", site.SiteKey, reach.Process, err))
			}
		}
	}
	for _, helper := range l.Helpers {
		if !slices.Contains([]Form{FormStream, FormBucket, FormObject, FormStreamConfig, FormBucketConfig, FormObjectConfig}, helper.Names) {
			errs = append(errs, fmt.Errorf("helper %s: names %q is none of stream, bucket, object, stream-config, bucket-config and object-config", helper.Call, helper.Names))
		}
		for _, verb := range helper.Verbs {
			if !slices.Contains(Verbs, verb) {
				errs = append(errs, fmt.Errorf("helper %s: verb %q is no $JS.API.STREAM. verb", helper.Call, verb))
			}
		}
	}
	for _, store := range l.Stores {
		if !slices.Contains([]string{"", MakerSessionListener, MakerRow, MakerBucketsCreate, MakerOperatorStep}, store.Maker.Kind) {
			errs = append(errs, fmt.Errorf("store %s: maker kind %q is none of session-listener, row, buckets-create and operator-step", store.Name, store.Maker.Kind))
		}
	}
	for _, bind := range l.Binds {
		if !slices.Contains([]string{BindDurable, BindIntake, BindOutbox}, bind.Kind) {
			errs = append(errs, fmt.Errorf("bind %s of %s: kind %q is none of durable, intake and outbox", bind.Name, bind.Process, bind.Kind))
		}
	}
	return errors.Join(errs...)
}

// check is whether a reach's fields fit its use: When and By on an open or a probe alone, and on
// each of them; Probe on a probe alone, and on each probe.
func (r Reach) check() error {
	switch r.Use {
	case UseOpen, UseProbe:
		if r.When != WhenStart && r.When != WhenAfterReadiness {
			return fmt.Errorf("an %s is reached at start or after readiness, not at %q", r.Use, r.When)
		}
		if r.By != ByStart && !strings.HasPrefix(r.By, ByLoop) && !strings.HasPrefix(r.By, ByEvent) {
			return fmt.Errorf("an %s is reached by the start, a loop: or an event:, not by %q", r.Use, r.By)
		}
	case UseRead, UseNone:
		if r.When != "" || r.By != "" {
			return fmt.Errorf("a %s needs no run, so it has no when or by", r.Use)
		}
	default:
		return fmt.Errorf("use %q is none of open, probe, read and none", r.Use)
	}
	if (r.Use == UseProbe) != (r.Probe != nil) {
		return errors.New("a probe, and only a probe, names the state each answer stands for")
	}
	return nil
}

// Canonical is the register as sites.json holds it: JSON with a two-space indent, each array
// sorted by its key (a process's command, an argv, keeps its order), each array present.
func (l List) Canonical() ([]byte, error) {
	c := List{
		Processes: slices.Clone(l.Processes),
		Sites:     slices.Clone(l.Sites),
		Helpers:   slices.Clone(l.Helpers),
		Stores:    slices.Clone(l.Stores),
		Binds:     slices.Clone(l.Binds),
		Events:    slices.Clone(l.Events),
	}
	for index := range c.Processes {
		p := &c.Processes[index]
		p.Command = nonNil(p.Command)
		p.Settings = nonNilSettings(p.Settings)
		p.Requires = nonNil(slices.Clone(p.Requires))
		for r := range p.Requires {
			p.Requires[r].Needs = nonNilSettings(p.Requires[r].Needs)
		}
		slices.SortFunc(p.Requires, func(a, b Requirement) int {
			return cmp.Or(cmp.Compare(a.Setting, b.Setting), cmp.Compare(a.Value, b.Value))
		})
		p.Added = nonNil(slices.Clone(p.Added))
		slices.SortFunc(p.Added, func(a, b Added) int { return cmp.Compare(a.Setting, b.Setting) })
		p.Excluded = nonNil(slices.Clone(p.Excluded))
		slices.SortFunc(p.Excluded, func(a, b Excluded) int {
			return cmp.Or(cmp.Compare(a.Setting, b.Setting), cmp.Compare(a.Value, b.Value))
		})
	}
	slices.SortFunc(c.Processes, func(a, b Process) int { return cmp.Compare(a.Name, b.Name) })
	for index := range c.Sites {
		site := &c.Sites[index]
		site.Verbs = nonNil(slices.Clone(site.Verbs))
		slices.Sort(site.Verbs)
		site.Reached = nonNil(slices.Clone(site.Reached))
		for r := range site.Reached {
			site.Reached[r].Settings = nonNilSettings(site.Reached[r].Settings)
		}
		slices.SortFunc(site.Reached, compareReaches)
	}
	slices.SortFunc(c.Sites, func(a, b Site) int { return compareKeys(a.SiteKey, b.SiteKey) })
	for index := range c.Helpers {
		c.Helpers[index].Verbs = nonNil(slices.Clone(c.Helpers[index].Verbs))
		slices.Sort(c.Helpers[index].Verbs)
	}
	slices.SortFunc(c.Helpers, func(a, b Helper) int { return cmp.Or(cmp.Compare(a.Call, b.Call), cmp.Compare(a.Param, b.Param)) })
	for index := range c.Stores {
		store := &c.Stores[index]
		store.NeededBy = nonNil(slices.Clone(store.NeededBy))
		for n := range store.NeededBy {
			store.NeededBy[n].Settings = nonNilSettings(store.NeededBy[n].Settings)
		}
		slices.SortFunc(store.NeededBy, func(a, b Need) int {
			return cmp.Or(cmp.Compare(a.Process, b.Process), cmp.Compare(a.Settings.String(), b.Settings.String()))
		})
	}
	slices.SortFunc(c.Stores, func(a, b Store) int { return cmp.Compare(a.Name, b.Name) })
	for index := range c.Binds {
		c.Binds[index].Settings = nonNilSettings(c.Binds[index].Settings)
	}
	slices.SortFunc(c.Binds, func(a, b Bind) int {
		return cmp.Or(cmp.Compare(a.Process, b.Process), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Settings.String(), b.Settings.String()))
	})
	slices.SortFunc(c.Events, func(a, b Event) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Process, b.Process)) })
	c.Processes, c.Sites, c.Helpers = nonNil(c.Processes), nonNil(c.Sites), nonNil(c.Helpers)
	c.Stores, c.Binds, c.Events = nonNil(c.Stores), nonNil(c.Binds), nonNil(c.Events)
	return marshal(c, "  ")
}

func compareReaches(a, b Reach) int {
	return cmp.Or(cmp.Compare(a.Process, b.Process), cmp.Compare(a.Settings.String(), b.Settings.String()), cmp.Compare(a.Use, b.Use), cmp.Compare(a.When, b.When), cmp.Compare(a.By, b.By))
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func nonNilSettings(s Settings) Settings {
	if s == nil {
		return Settings{}
	}
	return s
}

func marshal(value any, indent string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", indent)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Release is R's register, release-r.json, read for StartSet and Needed alone.
type Release struct {
	processes []releaseProcess
	sites     []releaseSite
	stores    []releaseStore
}

type releaseProcess struct {
	Name      string   `json:"name"`
	MakerOnly bool     `json:"maker_only"`
	Settings  Settings `json:"settings"`
}

type releaseSite struct {
	SiteKey
	Reached []releaseReach `json:"reached"`
}

type releaseReach struct {
	Process  string   `json:"process"`
	Settings Settings `json:"settings"`
	Use      Use      `json:"use"`
	When     string   `json:"when"`
}

type releaseStore struct {
	Name     string `json:"name"`
	NeededBy []Need `json:"needed_by"`
}

// R is R's register, release-r.json, read leniently: a field Release does not hold is skipped,
// so no later schema of List breaks the read of a file no change edits.
func R() (Release, error) {
	data, err := files.ReadFile("release-r.json")
	if err != nil {
		return Release{}, err
	}
	return parseRelease(data)
}

func parseRelease(data []byte) (Release, error) {
	var read struct {
		Processes []releaseProcess `json:"processes"`
		Sites     []releaseSite    `json:"sites"`
		Stores    []releaseStore   `json:"stores"`
	}
	if err := json.Unmarshal(data, &read); err != nil {
		return Release{}, fmt.Errorf("storesites: release-r.json: %w", err)
	}
	return Release{processes: read.Processes, sites: read.Sites, stores: read.Stores}, nil
}

// StartSet is R's start set for a run of process under run: for that process under run, and for
// each other process that may run with ENVOY_STREAMS_OPERATOR_MADE under its production settings,
// each store it needs whose site a reach of use open reaches at start under those settings. A
// probed store is never in it.
func (r Release) StartSet(process string, run Settings) []string {
	set := map[string]bool{}
	for _, p := range r.processes {
		if p.MakerOnly {
			continue
		}
		settings := p.Settings
		if p.Name == process {
			settings = run
		}
		for _, store := range r.stores {
			if r.needs(p.Name, store, settings) && r.opensAtStart(p.Name, store.Name, settings) {
				set[store.Name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// Needed is each store R's register lists as needed by process under run, sorted.
func (r Release) Needed(process string, run Settings) []string {
	var needed []string
	for _, store := range r.stores {
		if r.needs(process, store, run) {
			needed = append(needed, store.Name)
		}
	}
	slices.Sort(needed)
	return needed
}

func (r Release) needs(process string, store releaseStore, settings Settings) bool {
	return slices.ContainsFunc(store.NeededBy, func(need Need) bool {
		return need.Process == process && need.Settings.Satisfied(settings)
	})
}

// opensAtStart is whether a reach of use open of process reaches a site of store at start under
// settings.
func (r Release) opensAtStart(process, store string, settings Settings) bool {
	for _, site := range r.sites {
		if site.Store != store {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Process == process && reach.Use == UseOpen && reach.When == WhenStart && reach.Settings.Satisfied(settings) {
				return true
			}
		}
	}
	return false
}

// Form is how a call names its store.
type Form string

const (
	// FormStream: the argument is the stream's name.
	FormStream Form = "stream"
	// FormBucket: the argument is the bucket's name, its stream KV_<bucket>.
	FormBucket Form = "bucket"
	// FormObject: the argument is the object store's bucket, its stream OBJ_<bucket>.
	FormObject Form = "object"
	// FormStreamConfig: the argument is a stream's configuration, its Name the stream's.
	FormStreamConfig Form = "stream-config"
	// FormBucketConfig: the argument is a bucket's configuration, its Bucket the bucket's.
	FormBucketConfig Form = "bucket-config"
	// FormObjectConfig: the argument is an object store's configuration, its Bucket the bucket's.
	FormObjectConfig Form = "object-config"
	// FormHandle: the store is the receiver's own, a key-value, object-store or stream handle.
	FormHandle Form = "handle"
	// FormObjectGet: MSG.GET reads the receiver's object store; linked stores come from server
	// metadata, so their INFO and MSG.GET requests name no constant.
	FormObjectGet Form = "object-get"
	// FormNone: the call names no store (STREAM.NAMES, STREAM.LIST).
	FormNone Form = "none"
	// FormSubscribe: a subscribe that looks its stream up by subject (STREAM.NAMES) unless it is
	// passed nats.Bind or nats.BindStream.
	FormSubscribe Form = "subscribe"
)

// Method is one nats.go method that sends a $JS.API.STREAM. request.
type Method struct {
	// Package is the method's import path.
	Package string
	// Type is the interface that declares the method, as go/types resolves a call of it: an
	// interface that embeds it (nats.JetStreamContext) is not named.
	Type string
	Name string
	// Verbs is each verb the method can send, sorted.
	Verbs []Verb
	// Arg is the index of the argument that names the store, -1 for FormHandle, FormObjectGet,
	// FormNone and FormSubscribe.
	Arg  int
	Form Form
}

// NATSGoVersion is go.mod's version of nats.go that Methods was read at.
const NATSGoVersion = "v1.56.1-0.20261214110948-3817e088bf1f"

const (
	natsGo    = "github.com/nats-io/nats.go"
	jetStream = "github.com/nats-io/nats.go/jetstream"
)

// Methods is each nats.go method that can send a $JS.API.STREAM. request, read at NATSGoVersion.
// A key-value handle's reads and writes (Get, Put, Create, Update, Delete, Purge of a key) go to
// $JS.API.DIRECT.GET and $KV., and a consumer's calls to $JS.API.CONSUMER., so none is here.
// Object-store metadata reads can use STREAM.MSG.GET even when a modern handle permits DIRECT.GET.
var Methods = []Method{
	{natsGo, "JetStreamManager", "AddStream", []Verb{VerbCreate}, 0, FormStreamConfig},
	{natsGo, "JetStreamManager", "UpdateStream", []Verb{VerbUpdate}, 0, FormStreamConfig},
	{natsGo, "JetStreamManager", "DeleteStream", []Verb{VerbDelete}, 0, FormStream},
	{natsGo, "JetStreamManager", "StreamInfo", []Verb{VerbInfo}, 0, FormStream},
	{natsGo, "JetStreamManager", "PurgeStream", []Verb{VerbPurge}, 0, FormStream},
	{natsGo, "JetStreamManager", "StreamsInfo", []Verb{VerbList}, -1, FormNone},
	{natsGo, "JetStreamManager", "Streams", []Verb{VerbList}, -1, FormNone},
	{natsGo, "JetStreamManager", "StreamNames", []Verb{VerbNames}, -1, FormNone},
	// GetMsg and GetLastMsg send $JS.API.DIRECT.GET under nats.DirectGet, and STREAM.MSG.GET
	// without it.
	{natsGo, "JetStreamManager", "GetMsg", []Verb{VerbMsgGet}, 0, FormStream},
	{natsGo, "JetStreamManager", "GetLastMsg", []Verb{VerbMsgGet}, 0, FormStream},
	{natsGo, "JetStreamManager", "DeleteMsg", []Verb{VerbMsgDelete}, 0, FormStream},
	{natsGo, "JetStreamManager", "SecureDeleteMsg", []Verb{VerbMsgDelete}, 0, FormStream},
	{natsGo, "JetStreamManager", "StreamNameBySubject", []Verb{VerbNames}, -1, FormNone},
	{natsGo, "KeyValueManager", "KeyValue", []Verb{VerbInfo}, 0, FormBucket},
	// CreateKeyValue reads the stream and updates it where its create finds the name in use.
	{natsGo, "KeyValueManager", "CreateKeyValue", []Verb{VerbCreate, VerbInfo, VerbUpdate}, 0, FormBucketConfig},
	{natsGo, "KeyValueManager", "DeleteKeyValue", []Verb{VerbDelete}, 0, FormBucket},
	{natsGo, "KeyValueManager", "KeyValueStoreNames", []Verb{VerbNames}, -1, FormNone},
	{natsGo, "KeyValueManager", "KeyValueStores", []Verb{VerbList}, -1, FormNone},
	{natsGo, "KeyValue", "Status", []Verb{VerbInfo}, -1, FormHandle},
	{natsGo, "KeyValue", "PurgeDeletes", []Verb{VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStoreManager", "ObjectStore", []Verb{VerbInfo}, 0, FormObject},
	{natsGo, "ObjectStoreManager", "CreateObjectStore", []Verb{VerbCreate}, 0, FormObjectConfig},
	{natsGo, "ObjectStoreManager", "DeleteObjectStore", []Verb{VerbDelete}, 0, FormObject},
	{natsGo, "ObjectStoreManager", "ObjectStoreNames", []Verb{VerbList}, -1, FormNone},
	{natsGo, "ObjectStoreManager", "ObjectStores", []Verb{VerbList}, -1, FormNone},
	{natsGo, "ObjectStore", "Put", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStore", "PutBytes", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStore", "PutString", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStore", "PutFile", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStore", "Get", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{natsGo, "ObjectStore", "GetBytes", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{natsGo, "ObjectStore", "GetString", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{natsGo, "ObjectStore", "GetFile", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{natsGo, "ObjectStore", "GetInfo", []Verb{VerbMsgGet}, -1, FormHandle},
	{natsGo, "ObjectStore", "UpdateMeta", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStore", "Delete", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{natsGo, "ObjectStore", "AddLink", []Verb{VerbMsgGet}, -1, FormHandle},
	{natsGo, "ObjectStore", "AddBucketLink", []Verb{VerbMsgGet}, -1, FormHandle},
	{natsGo, "ObjectStore", "Seal", []Verb{VerbInfo, VerbUpdate}, -1, FormHandle},
	{natsGo, "ObjectStore", "Watch", []Verb{VerbMsgGet}, -1, FormHandle},
	{natsGo, "ObjectStore", "List", []Verb{VerbMsgGet}, -1, FormHandle},
	{natsGo, "ObjectStore", "Status", []Verb{VerbInfo}, -1, FormHandle},
	{natsGo, "JetStream", "Subscribe", []Verb{VerbNames}, -1, FormSubscribe},
	{natsGo, "JetStream", "SubscribeSync", []Verb{VerbNames}, -1, FormSubscribe},
	{natsGo, "JetStream", "ChanSubscribe", []Verb{VerbNames}, -1, FormSubscribe},
	{natsGo, "JetStream", "ChanQueueSubscribe", []Verb{VerbNames}, -1, FormSubscribe},
	{natsGo, "JetStream", "QueueSubscribe", []Verb{VerbNames}, -1, FormSubscribe},
	{natsGo, "JetStream", "QueueSubscribeSync", []Verb{VerbNames}, -1, FormSubscribe},
	{natsGo, "JetStream", "PullSubscribe", []Verb{VerbNames}, -1, FormSubscribe},
	{jetStream, "StreamManager", "CreateStream", []Verb{VerbCreate}, 1, FormStreamConfig},
	{jetStream, "StreamManager", "UpdateStream", []Verb{VerbUpdate}, 1, FormStreamConfig},
	{jetStream, "StreamManager", "CreateOrUpdateStream", []Verb{VerbCreate, VerbUpdate}, 1, FormStreamConfig},
	{jetStream, "StreamManager", "Stream", []Verb{VerbInfo}, 1, FormStream},
	{jetStream, "StreamManager", "StreamNameBySubject", []Verb{VerbNames}, -1, FormNone},
	{jetStream, "StreamManager", "DeleteStream", []Verb{VerbDelete}, 1, FormStream},
	{jetStream, "StreamManager", "ListStreams", []Verb{VerbList}, -1, FormNone},
	{jetStream, "StreamManager", "StreamNames", []Verb{VerbNames}, -1, FormNone},
	{jetStream, "KeyValueManager", "KeyValue", []Verb{VerbInfo}, 1, FormBucket},
	{jetStream, "KeyValueManager", "CreateKeyValue", []Verb{VerbCreate, VerbInfo, VerbUpdate}, 1, FormBucketConfig},
	{jetStream, "KeyValueManager", "UpdateKeyValue", []Verb{VerbUpdate}, 1, FormBucketConfig},
	{jetStream, "KeyValueManager", "CreateOrUpdateKeyValue", []Verb{VerbCreate, VerbUpdate}, 1, FormBucketConfig},
	{jetStream, "KeyValueManager", "DeleteKeyValue", []Verb{VerbDelete}, 1, FormBucket},
	{jetStream, "KeyValueManager", "KeyValueStoreNames", []Verb{VerbNames}, -1, FormNone},
	{jetStream, "KeyValueManager", "KeyValueStores", []Verb{VerbList}, -1, FormNone},
	{jetStream, "ObjectStoreManager", "ObjectStore", []Verb{VerbInfo}, 1, FormObject},
	{jetStream, "ObjectStoreManager", "CreateObjectStore", []Verb{VerbCreate}, 1, FormObjectConfig},
	{jetStream, "ObjectStoreManager", "UpdateObjectStore", []Verb{VerbUpdate}, 1, FormObjectConfig},
	{jetStream, "ObjectStoreManager", "CreateOrUpdateObjectStore", []Verb{VerbCreate, VerbUpdate}, 1, FormObjectConfig},
	{jetStream, "ObjectStoreManager", "DeleteObjectStore", []Verb{VerbDelete}, 1, FormObject},
	{jetStream, "ObjectStoreManager", "ObjectStoreNames", []Verb{VerbNames}, -1, FormNone},
	{jetStream, "ObjectStoreManager", "ObjectStores", []Verb{VerbList}, -1, FormNone},
	{jetStream, "ObjectStore", "Put", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{jetStream, "ObjectStore", "PutBytes", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{jetStream, "ObjectStore", "PutString", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{jetStream, "ObjectStore", "PutFile", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{jetStream, "ObjectStore", "Get", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{jetStream, "ObjectStore", "GetBytes", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{jetStream, "ObjectStore", "GetString", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{jetStream, "ObjectStore", "GetFile", []Verb{VerbInfo, VerbMsgGet}, -1, FormObjectGet},
	{jetStream, "ObjectStore", "GetInfo", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "ObjectStore", "UpdateMeta", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{jetStream, "ObjectStore", "Delete", []Verb{VerbMsgGet, VerbPurge}, -1, FormHandle},
	{jetStream, "ObjectStore", "AddLink", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "ObjectStore", "AddBucketLink", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "ObjectStore", "Seal", []Verb{VerbInfo, VerbUpdate}, -1, FormHandle},
	{jetStream, "ObjectStore", "Watch", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "ObjectStore", "List", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "ObjectStore", "Status", []Verb{VerbInfo}, -1, FormHandle},
	{jetStream, "Stream", "Info", []Verb{VerbInfo}, -1, FormHandle},
	{jetStream, "Stream", "Purge", []Verb{VerbPurge}, -1, FormHandle},
	{jetStream, "Stream", "GetMsg", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "Stream", "GetLastMsgForSubject", []Verb{VerbMsgGet}, -1, FormHandle},
	{jetStream, "Stream", "DeleteMsg", []Verb{VerbMsgDelete}, -1, FormHandle},
	{jetStream, "Stream", "SecureDeleteMsg", []Verb{VerbMsgDelete}, -1, FormHandle},
	{jetStream, "KeyValue", "Status", []Verb{VerbInfo}, -1, FormHandle},
	{jetStream, "KeyValue", "PurgeDeletes", []Verb{VerbPurge}, -1, FormHandle},
}

// Call is the method's full name as a site's call names it: "(<Package>.<Type>).<Name>".
func (m Method) Call() string {
	return "(" + m.Package + "." + m.Type + ")." + m.Name
}
