package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// mixUnservedShare is the most of a route's planned requests, by one kind of caller, that may find no item.
// The judge calls an entry sent under 0.95 of its offer unmeasured.
const mixUnservedShare = 0.05

const mixTargetCheckTimeout = 2 * time.Hour

// mixTargetNeed is what the planned load asks of the copy for one entry under one kind of caller: its requests,
// those that found no item to write or read, the items of its pool and those that this caller may write.
type mixTargetNeed struct {
	Entry      string `json:"entry"`
	Caller     string `json:"caller"`
	Credential string `json:"credential,omitempty"`
	Planned    int    `json:"planned"`
	Unserved   int    `json:"unserved"`
	OwnWrites  int    `json:"served_by_own_writes"`
	Held       int    `json:"held"`
	Usable     int    `json:"usable"`
	Once       bool   `json:"once,omitempty"`
}

func (n mixTargetNeed) short() bool {
	return float64(n.Unserved) > mixUnservedShare*float64(n.Planned)
}

func (n mixTargetNeed) String() string {
	as := n.Caller
	if n.Credential != "" && n.Credential != n.Caller {
		as += " under " + n.Credential
	}
	each := ""
	if n.Once {
		each = ", each for one request"
	}
	return fmt.Sprintf("%s by %s: %d of %d planned requests find no item; its pool holds %d, and this caller may write %d of them%s",
		n.Entry, as, n.Unserved, n.Planned, n.Held, n.Usable, each)
}

// mixMadeBy names the write of the load that makes an item of a target route's kind. The replay reads such
// items into the pool while it runs.
var mixMadeBy = map[string]string{
	"PATCH /api/v1/comments/{id}":       "POST /api/v1/issues/{key}/comments",
	"POST /api/v1/results/{id}/retract": "POST /api/v1/issues/{key}/results",
	"POST /api/v1/issues/{key}/claim":   "POST /api/v1/issues",
	"PATCH /api/v1/asks/{id}":           "POST /api/v1/issues/{key}/asks",
	"POST /api/v1/asks/{id}/resolve":    "POST /api/v1/issues/{key}/asks",
	mixAnswerRoute:                      "POST /api/v1/issues/{key}/asks",
}

// mixMade counts the items that the planned load itself has made so far, by the creating route and the writer.
type mixMade map[string]map[mixTargetIdentity]int

func (m mixMade) add(req mixRequest) {
	mount := req.entry.Method + " " + req.entry.Route
	if m[mount] == nil {
		m[mount] = map[mixTargetIdentity]int{}
	}
	m[mount][mixTargetIdentity{id: req.namedSender(req.body), person: req.who.person}]++
}

// take tells whether an item made so far serves a request of mount, and uses it up where each serves one.
func (m mixMade) take(mount string, spec mixTargetSpec, person bool) bool {
	made := m[mixMadeBy[mount]]
	for by, n := range made {
		t := mixTarget{}
		if spec.authored {
			t.session, t.person = by.id, by.person
		}
		if n == 0 || (spec.byKind && (t.person != "") != person) || !writable(t, spec) {
			continue
		}
		if spec.once {
			made[by]--
		}
		return true
	}
	return false
}

func (p *mixTargetPool) heldFor(spec mixTargetSpec, person bool) (held, usable int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	spec.once = false
	for _, t := range p.held {
		if p.usable(t, spec, person) {
			usable++
		}
	}
	return len(p.held), usable
}

// targetNeeds walks the load that the replay plans, over the pools read from the copy and with the replay's
// own draw, and counts by entry and caller the requests that find no item. Every held write lands. more reads
// a pool's further rows, as the replay does where a pool runs dry, and tells how many are new.
func (s *mixSetup) targetNeeds(warmup, window time.Duration, more func(*mixTargetPool) (int, error)) ([]mixTargetNeed, error) {
	type caller struct{ entry, kind, credential string }
	needs := map[caller]*mixTargetNeed{}
	made, dry := mixMade{}, map[*mixTargetPool]bool{}
	ids := s.sessionIDs()
	start := time.Unix(0, 0).UTC()
	opens := start.Add(warmup)
	var failed error
	walk := func(d *mixDrawer, stream uint64) {
		openLoopPlan(s.opt.rngSeed, stream, s.mixRatePlan(d.total, start, opens), opens, opens.Add(window), func(r *rand.Rand, _ time.Time, _ bool) bool {
			req, held := d.draw(r)
			e := req.entry
			if e.closes {
				return true // The run holds an issue for each close before it sends anything, and ends there where the copy has too few.
			}
			mount := e.Method + " " + e.Route
			pool := s.pools.targets[mount]
			spec, person := s.callerSpec(mixTargetSpecs[mount], req.caller, req.credential)
			key := caller{e.Name, req.caller, req.credential}
			n := needs[key]
			if n == nil {
				n = &mixTargetNeed{Entry: e.Name, Caller: req.caller, Credential: req.credential, Once: spec.once}
				if pool != nil {
					n.Held, n.Usable = pool.heldFor(spec, person)
				}
				needs[key] = n
			}
			n.Planned++
			switch {
			case held:
				if req.landed != nil {
					req.landed()
				}
				if e.Kind == kindWrite {
					made.add(req)
				}
			case made.take(mount, spec, person):
				n.OwnWrites++
			default:
				n.Unserved++
			}
			if pool != nil && !dry[pool] && pool.wanted() {
				added, err := more(pool)
				if err != nil {
					failed = fmt.Errorf("read more rows for %s: %w", mount, err)
					return false
				}
				dry[pool] = added == 0
			}
			return true
		})
	}
	var marker int64
	walk(newMixDrawer(s, ids, 0, func() int64 { marker++; return marker }), requestStream)
	if one := newOneProjectDrawer(s, ids, 0); failed == nil && one.total > 0 {
		walk(one, mixOneProjectStream)
	}
	if failed != nil {
		return nil, failed
	}
	out := make([]mixTargetNeed, 0, len(needs))
	for _, n := range needs {
		out = append(out, *n)
	}
	slices.SortFunc(out, func(a, b mixTargetNeed) int {
		return strings.Compare(a.Entry+" "+a.Caller+" "+a.Credential, b.Entry+" "+b.Caller+" "+b.Credential)
	})
	return out, nil
}

type mixTargetCheck struct {
	MixSHA256    string           `json:"mix_sha256"`
	CopySHA256   string           `json:"copy_sha256"`
	WarmupS      float64          `json:"warmup_s"`
	DurationS    float64          `json:"duration_s"`
	Limit        float64          `json:"unserved_share_limit"`
	Needs        []mixTargetNeed  `json:"needs"`
	LeftOut      []mixLeftOut     `json:"left_out,omitempty"`
	PersonClaims *mixPersonClaims `json:"person_claims,omitempty"`
	ItemDraws    []routeItemDraw  `json:"item_draws,omitempty"`
	ItemPolls    *mixItemPolls    `json:"item_polls,omitempty"`

	EditDocuments *editDocumentsRecord `json:"edit_documents,omitempty"`
}

func (c mixTargetCheck) refusal() error {
	var short []string
	for _, n := range c.Needs {
		if n.short() {
			short = append(short, n.String())
		}
	}
	if len(short) == 0 {
		return nil
	}
	return fmt.Errorf("the copy and the load's own writes give %d callers of a route too few items, so the run would leave more than %g of their requests unsent and those routes unmeasured:\n  %s",
		len(short), mixUnservedShare, strings.Join(short, "\n  "))
}

func checkMixTargets(ctx context.Context, dsn string, s *mixSetup, warmup, window time.Duration) (mixTargetCheck, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return mixTargetCheck{}, fmt.Errorf("connect to the copy: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	s.opt.loadSeconds = warmup.Seconds() + s.plannedLoadSeconds(window)
	if len(s.opt.rosterIDs) == 0 && s.registered < s.sessions {
		// The run makes this list later (loadgen roster-sessions), and its author-bound pools hold the listed authors' items alone.
		authors, err := loadRosterAuthors(ctx, conn, s)
		if err != nil {
			return mixTargetCheck{}, err
		}
		rec := newRosterSessions(authors.RegisteredIDs, s.sessions-s.registered, nil)
		s.opt.rosterIDs = slices.Concat(rec.RegisteredIDs, rec.IDs)
	}
	pools, err := loadMixPools(ctx, dsn, s)
	if err != nil {
		return mixTargetCheck{}, err
	}
	// The run mints its personal token later, for this person.
	if err := conn.QueryRow(ctx, mixCredentialOwnerSQL).Scan(&pools.personalOwner); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return mixTargetCheck{}, fmt.Errorf("read the personal token's owner: %w", err)
	}
	claims, err := s.choosePersonClaims(ctx, conn, &pools)
	if err != nil {
		return mixTargetCheck{}, fmt.Errorf("choose the issues that the run claims as a person: %w", err)
	}
	pools.assumePersonClaims(claims)
	planned, err := planMixSetup(s.opt, s.doc, s.mixSHA, s.copy, s.copySHA, pools)
	if err != nil {
		return mixTargetCheck{}, err
	}
	planned.edits = newMixEditWalks(dsn)
	defer planned.edits.close()
	needs, err := planned.targetNeeds(warmup, window, func(p *mixTargetPool) (int, error) {
		rows, err := p.read(ctx, conn)
		if err != nil {
			return 0, err
		}
		return p.refill(rows), nil
	})
	return mixTargetCheck{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, WarmupS: warmup.Seconds(), DurationS: window.Seconds(),
		Limit: mixUnservedShare, Needs: needs, LeftOut: planned.leftOut, PersonClaims: pools.personClaims, EditDocuments: planned.editDocuments(), ItemDraws: planned.itemDraws,
		ItemPolls: planned.itemPolls(planned.sessionIDs())}, err
}

func runMixTargets(args []string) error { return mixTargetsCommand(args, os.Stdout) }

func mixTargetsCommand(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("mix-targets", "-pg-file <file> -mix <file> -copy <file> [flags]",
		"Walks a saved-mix run's planned load over the copy, with the run's own draw, and counts by route and caller the requests that find no item.\n"+
			"It needs no server and changes nothing. It counts the items that the load's own earlier writes make.\n"+
			"It ends with exit 1 where more than 5% of a route's requests by one kind of caller find none, and names each with its counts.")
	mf := registerMixFlags(fs)
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL (required)")
	rngSeed := fs.Uint64("rng-seed", 1, "the run's -rng-seed")
	warmup := fs.Duration("warmup", 0, "the run's longest warm-up, whose requests use up items too")
	duration := fs.Duration("duration", 180*time.Second, "the run's measured window")
	schedule := fs.String("schedule", "", "the run's -schedule")
	out := fs.String("out", "", "file for the counts as JSON; empty prints them")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *pgFile == "":
		return errors.New("-pg-file is required")
	case *warmup < 0 || *duration <= 0:
		return errors.New("-warmup must not be negative and -duration must be more than 0")
	}
	o, err := mf.options(*rngSeed)
	if err != nil {
		return err
	}
	if o, err = mf.scheduleOptions(o, *schedule, *duration); err != nil {
		return err
	}
	s, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		return err
	}
	dsn, err := os.ReadFile(*pgFile)
	if err != nil {
		return err
	}
	lg := newLogger("mix-targets")
	s.listed = func(name string, rows int, took time.Duration) {
		lg.Printf("read the list of %s: %d rows in %.1f s", name, rows, took.Seconds())
	}
	ctx, cancel := context.WithTimeout(context.Background(), mixTargetCheckTimeout)
	defer cancel()
	check, err := checkMixTargets(ctx, strings.TrimSpace(string(dsn)), s, *warmup, *duration)
	if err != nil {
		return err
	}
	if *out == "" {
		err = json.NewEncoder(stdout).Encode(check)
	} else {
		err = writeIndentedJSON(*out, check)
	}
	if err != nil {
		return err
	}
	return check.refusal()
}
