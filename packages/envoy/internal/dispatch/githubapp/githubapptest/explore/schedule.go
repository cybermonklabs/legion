package explore

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Role is the process role a schedule's shared cache is built for.
type Role uint8

const (
	// RoleWorker is a process without the API role: main's cache.
	RoleWorker Role = iota + 1
	// RoleAPI is a process that serves the API: repository answers kept apart.
	RoleAPI
	// RoleAll is a mixed-role process (all, api,worker): as RoleAPI, with worker clients beside.
	RoleAll
)

func (r Role) String() string {
	switch r {
	case RoleWorker:
		return "worker"
	case RoleAPI:
		return "api"
	case RoleAll:
		return "all"
	}
	return "role(" + strconv.Itoa(int(r)) + ")"
}

// KeepsRepositories reports whether the role's cache keeps repository answers apart.
func (r Role) KeepsRepositories() bool { return r == RoleAPI || r == RoleAll }

// Config is what a schedule runs on: the cache's role and bound, the clients that share it and the
// tokens each registers, and the fake GitHub's repositories and fillers.
type Config struct {
	Role    Role
	Limit   int64
	Clients []ClientConfig
	Repos   []RepoConfig
	Fillers []FillerConfig
}

// ClientConfig is one client of the shared cache: the tokens it registers with their installation
// (Client.RegisterInstallationToken) and the aliases it scopes as a registered token
// (Client.ScopeTokenAs(alias, registered)). Any other token has no scope.
type ClientConfig struct {
	Tokens  map[string]int64
	Aliases map[string]string
}

// UserToken is the user access token of user 42 that OpUser reads with.
const UserToken = "ghu_42"

// UserID is UserToken's user.
const UserID = 42

// ScopeOf is main's scope of a request the client makes with token (githubapp
// installation_tokens.go:398-403, 409-425; call_limits.go:180-185): its installation's where the
// client registered it or an alias of a registered token, else none.
func (c Config) ScopeOf(client int, token string) string {
	if token == UserToken {
		return "user:" + strconv.Itoa(UserID)
	}
	if client < 0 || client >= len(c.Clients) {
		return ""
	}
	cc := c.Clients[client]
	if installation, found := cc.Tokens[token]; found {
		return "installation:" + strconv.FormatInt(installation, 10)
	}
	if newer, found := cc.Aliases[token]; found && newer != token {
		if installation, found := cc.Tokens[newer]; found {
			return "installation:" + strconv.FormatInt(installation, 10)
		}
	}
	return ""
}

// OpKind is what an actor asks of its client.
type OpKind uint8

const (
	// OpRepository is Client.Repository(owner, name).
	OpRepository OpKind = iota + 1
	// OpRead is Client.Read(path).
	OpRead
	// OpReadAccept is a read of path with Accept AcceptRaw.
	OpReadAccept
	// OpOwnValidator is Client.ReadConditionalWithin(path, ETag): the caller's own validator.
	OpOwnValidator
	// OpUnconditional is Client.Read(githubapp.Unconditional(ctx), path).
	OpUnconditional
	// OpUser is Client.RepositoryAuthorityREST with UserToken's credential.
	OpUser
)

func (k OpKind) String() string {
	switch k {
	case OpRepository:
		return "repository"
	case OpRead:
		return "read"
	case OpReadAccept:
		return "read-raw"
	case OpOwnValidator:
		return "own-validator"
	case OpUnconditional:
		return "unconditional"
	case OpUser:
		return "user-repository"
	}
	return "op(" + strconv.Itoa(int(k)) + ")"
}

// Op is one actor's call.
type Op struct {
	Kind        OpKind
	Client      int
	Token       string
	Owner, Name string // OpRepository, OpUser
	Path        string // the reads: an API path with its query
	ETag        string // OpOwnValidator
}

func (op Op) String() string {
	switch op.Kind {
	case OpRepository, OpUser:
		return fmt.Sprintf("%s %s/%s client %d token %s", op.Kind, op.Owner, op.Name, op.Client, op.Token)
	}
	return fmt.Sprintf("%s %s client %d token %s", op.Kind, op.Path, op.Client, op.Token)
}

// APIPath is the path the op's first request asks for.
func (op Op) APIPath() string {
	if op.Kind == OpRepository || op.Kind == OpUser {
		return "/repos/" + op.Owner + "/" + op.Name
	}
	return op.Path
}

// Accept is the Accept the op's requests carry.
func (op Op) Accept() string {
	if op.Kind == OpReadAccept {
		return AcceptRaw
	}
	return AcceptJSON
}

// EventKind is what one step of a schedule does.
type EventKind uint8

const (
	// Start starts actor Actor's Op; the step ends when its request reaches GitHub or it returns.
	Start EventKind = iota + 1
	// Release has GitHub answer actor Actor's request now; the step ends when the actor sends
	// its next request (a redirect's) or returns.
	Release
	// Advance moves the virtual clock by D.
	Advance
	// Bump gives repository Repo a new ETag with the same facts, as a push does.
	Bump
	// Header changes a header of repository Repo's answer and nothing else.
	Header
	// FlipWeak turns repository Repo's ETag weak, or strong again.
	FlipWeak
	// SetDefault makes Name repository Repo's default branch.
	SetDefault
	// Fork flips whether repository Repo is a fork.
	Fork
	// Rename renames repository Repo to Name (owner/name); the old name redirects.
	Rename
	// Untagged turns GitHub's ETags off, or on again.
	Untagged
	// Oversize turns GitHub's bodies past ResponseLimit, or back.
	Oversize
	// Outage makes GitHub's next K answers 502.
	Outage
	// FillerBump gives filler Repo a new ETag.
	FillerBump
)

// Event is one step of a schedule.
type Event struct {
	Kind  EventKind
	Actor int
	Op    Op
	Repo  int
	Name  string
	K     int
	D     time.Duration
}

// Schedule is a configuration and its steps. Seed and Index name a generated one.
type Schedule struct {
	Name        string
	Seed, Index uint64
	Config      Config
	Events      []Event
}

// Builder writes a schedule step by step and tracks which actors hold a request at GitHub, from
// the fake's answers: whether a release redirects decides nothing of the cache.
type Builder struct {
	s       Schedule
	gh      *GitHub
	next    int
	pending map[int]string
	accept  map[int]string
}

// NewBuilder starts a schedule of cfg.
func NewBuilder(cfg Config) *Builder {
	return &Builder{s: Schedule{Config: cfg}, gh: NewGitHub(cfg), pending: map[int]string{}, accept: map[int]string{}}
}

// Start starts op as a new actor and returns its number.
func (b *Builder) Start(op Op) int {
	actor := b.next
	b.next++
	b.s.Events = append(b.s.Events, Event{Kind: Start, Actor: actor, Op: op})
	b.pending[actor] = Base + op.APIPath()
	b.accept[actor] = op.Accept()
	return actor
}

// Release has GitHub answer actor's request.
func (b *Builder) Release(actor int) {
	b.s.Events = append(b.s.Events, Event{Kind: Release, Actor: actor})
	target, found := b.pending[actor]
	if !found {
		return
	}
	answer := b.gh.Answer(target, b.accept[actor], "")
	if location := answer.Header.Get("Location"); redirects(answer.Status) && location != "" {
		b.pending[actor] = location
		return
	}
	delete(b.pending, actor)
}

// Apply adds a GitHub event or a clock advance.
func (b *Builder) Apply(e Event) {
	b.s.Events = append(b.s.Events, e)
	b.gh.Apply(e)
}

// Pending is the actors that hold a request at GitHub, in order.
func (b *Builder) Pending() []int {
	actors := make([]int, 0, len(b.pending))
	for actor := range b.pending {
		actors = append(actors, actor)
	}
	slices.Sort(actors)
	return actors
}

// GitHub is the builder's copy of the fake, as the steps so far left it.
func (b *Builder) GitHub() *GitHub { return b.gh }

// Schedule is the schedule so far.
func (b *Builder) Schedule() Schedule {
	s := b.s
	s.Events = slices.Clone(b.s.Events)
	return s
}

func redirects(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// Repos and fillers every generated schedule may use.
var (
	widgets = RepoConfig{ID: 7, Owner: "acme", Name: "widgets", DefaultBranch: "main"}
	gadgets = RepoConfig{ID: 8, Owner: "acme", Name: "gadgets", DefaultBranch: "trunk"}
	// Fillers of installation 7 (acme) and of installation 9 (beta).
	generatedFillers = []FillerConfig{
		{"acme", "f0"}, {"acme", "f1"}, {"acme", "f2"}, {"acme", "f3"}, {"acme", "f4"},
		{"beta", "g0"}, {"beta", "g1"}, {"beta", "g2"},
	}
)

// Token is client's token of installation with suffix: `ghs_<installation>_<client><suffix>`.
func Token(installation int64, client int, suffix string) string {
	return fmt.Sprintf("ghs_%d_%d%s", installation, client, suffix)
}

// UnscopedToken is a token of installation 7 that no client registers.
const UnscopedToken = "ghs_7_u"

// StandardClient is a client that registers installation 7's and 9's tokens with suffix "a".
func StandardClient(client int) ClientConfig {
	return ClientConfig{Tokens: map[string]int64{Token(7, client, "a"): 7, Token(9, client, "a"): 9}}
}

// UnitLimit is a bound that holds units answers of cfg and no more: every answer the fake sends
// has a body of BodyLength, so each entry's size is within a few bytes of every other's.
func UnitLimit(cfg Config, units int) int64 {
	largest, smallest := int64(0), int64(1<<62)
	measure := func(target, accept, scope string, answer Answer) {
		size := EntrySize(scope+"\x00"+accept+"\x00"+target, answer.Header.Get("Etag"), answer.Header, answer.Body)
		largest, smallest = max(largest, size), min(smallest, size)
	}
	g := NewGitHub(cfg)
	for _, f := range cfg.Fillers {
		target := Base + f.Path()
		measure(target, AcceptJSON, "installation:7", g.Answer(target, AcceptJSON, ""))
	}
	for _, r := range cfg.Repos {
		target := Base + "/repos/" + r.Owner + "/" + r.Name
		measure(target, AcceptJSON, "installation:7", g.Answer(target, AcceptJSON, ""))
	}
	// Room for units of the largest, and short by a margin of units+1 of the smallest. Header
	// digits and ETags grow over a schedule by a few bytes.
	limit := int64(units)*largest + (smallest-int64(units)*(largest-smallest))/2
	return limit
}

// Generate is the schedule of seed and index: a swarm configuration, half the time a motif that
// sets up a known hard case, then random starts, releases, GitHub events and clock advances.
func Generate(seed, index uint64) Schedule {
	r := rand.New(rand.NewPCG(seed, index))
	cfg := randomConfig(r)
	g := &generator{r: r, b: NewBuilder(cfg), cap: 1 + r.IntN(4), release: r.IntN(3)}
	if r.IntN(2) == 0 {
		g.motif(r.IntN(6))
	}
	steps := 8 + r.IntN(33)
	for len(g.b.s.Events) < steps {
		g.step()
	}
	s := g.b.Schedule()
	s.Seed, s.Index = seed, index
	s.Name = fmt.Sprintf("seed-%d-index-%d", seed, index)
	return s
}

func randomConfig(r *rand.Rand) Config {
	cfg := Config{Role: []Role{RoleWorker, RoleAPI, RoleAPI, RoleAll}[r.IntN(4)]}
	clients := 1
	if r.IntN(10) < 3 {
		clients = 2
	}
	for client := range clients {
		cc := StandardClient(client)
		if r.IntN(2) == 0 {
			cc.Tokens[Token(7, client, "b")] = 7
		}
		if r.IntN(10) < 3 {
			cc.Aliases = map[string]string{Token(7, client, "x"): Token(7, client, "a")}
		}
		cfg.Clients = append(cfg.Clients, cc)
	}
	cfg.Repos = []RepoConfig{widgets}
	if r.IntN(2) == 0 {
		cfg.Repos = append(cfg.Repos, gadgets)
	}
	cfg.Fillers = slices.Clone(generatedFillers)
	units := []int{1, 1, 2, 2, 3, 4 + r.IntN(5)}[r.IntN(6)]
	cfg.Limit = UnitLimit(cfg, units)
	return cfg
}

type generator struct {
	r       *rand.Rand
	b       *Builder
	cap     int
	release int // 0 oldest first, 1 newest first, 2 random
}

func (g *generator) step() {
	pending := g.b.Pending()
	switch n := g.r.IntN(100); {
	case n < 35 && len(pending) < g.cap:
		g.b.Start(g.randomOp())
	case n < 70 && len(pending) > 0:
		switch g.release {
		case 0:
			g.b.Release(pending[0])
		case 1:
			g.b.Release(pending[len(pending)-1])
		default:
			g.b.Release(pending[g.r.IntN(len(pending))])
		}
	case n < 90:
		g.b.Apply(g.randomGitHubEvent())
	default:
		d := time.Duration(g.r.IntN(600)) * time.Second
		if g.r.IntN(10) == 0 {
			d = time.Duration(30+g.r.IntN(41)) * time.Minute
		}
		g.b.Apply(Event{Kind: Advance, D: d})
	}
}

func (g *generator) token(client int) string {
	cc := g.b.s.Config.Clients[client]
	switch n := g.r.IntN(100); {
	case n < 12:
		if _, found := cc.Tokens[Token(7, client, "b")]; found {
			return Token(7, client, "b")
		}
	case n < 20:
		if _, found := cc.Aliases[Token(7, client, "x")]; found {
			return Token(7, client, "x")
		}
	case n < 25:
		return UnscopedToken
	}
	return Token(7, client, "a")
}

// repoName is a name that reaches repository i: its name, a former name that redirects, or its
// name in other letters.
func (g *generator) repoName(i int) (string, string) {
	full := g.b.gh.FullName(i)
	switch n := g.r.IntN(10); {
	case n < 2:
		if former := g.b.gh.FormerName(i); former != "" {
			full = former
		}
	case n < 3:
		full = strings.ToUpper(full[:1]) + full[1:]
	}
	owner, name, _ := strings.Cut(full, "/")
	return owner, name
}

func (g *generator) randomOp() Op {
	cfg := g.b.s.Config
	client := g.r.IntN(len(cfg.Clients))
	repoIndex := g.r.IntN(len(cfg.Repos))
	owner, name := g.repoName(repoIndex)
	switch n := g.r.IntN(100); {
	case n < 32:
		return Op{Kind: OpRepository, Client: client, Token: g.token(client), Owner: owner, Name: name}
	case n < 42:
		return Op{Kind: OpRead, Client: client, Token: g.token(client), Path: "/repos/" + owner + "/" + name}
	case n < 47:
		return Op{Kind: OpRead, Client: client, Token: g.token(client), Path: "/repositories/" + strconv.FormatInt(cfg.Repos[repoIndex].ID, 10)}
	case n < 52:
		return Op{Kind: OpReadAccept, Client: client, Token: g.token(client), Path: "/repos/" + owner + "/" + name}
	case n < 56:
		etag := g.b.gh.ETag(repoIndex)
		if g.r.IntN(2) == 0 {
			etag = `"v0"`
		}
		return Op{Kind: OpOwnValidator, Client: client, Token: g.token(client), Path: "/repos/" + owner + "/" + name, ETag: etag}
	case n < 60:
		return Op{Kind: OpUnconditional, Client: client, Token: g.token(client), Path: "/repos/" + owner + "/" + name}
	case n < 65:
		return Op{Kind: OpUser, Client: client, Token: UserToken, Owner: owner, Name: name}
	}
	f := cfg.Fillers[g.r.IntN(len(cfg.Fillers))]
	token := g.token(client)
	if f.Owner == "beta" {
		token = Token(9, client, "a")
	}
	return Op{Kind: OpRead, Client: client, Token: token, Path: f.Path()}
}

func (g *generator) randomGitHubEvent() Event {
	repoIndex := g.r.IntN(len(g.b.s.Config.Repos))
	switch n := g.r.IntN(100); {
	case n < 25:
		return Event{Kind: Bump, Repo: repoIndex}
	case n < 40:
		return Event{Kind: Header, Repo: repoIndex}
	case n < 50:
		return Event{Kind: FlipWeak, Repo: repoIndex}
	case n < 55:
		return Event{Kind: SetDefault, Repo: repoIndex, Name: fmt.Sprintf("b%d", g.r.IntN(100))}
	case n < 58:
		return Event{Kind: Fork, Repo: repoIndex}
	case n < 63:
		owner, name, _ := strings.Cut(g.b.gh.FullName(repoIndex), "/")
		return Event{Kind: Rename, Repo: repoIndex, Name: fmt.Sprintf("%s/%s%d", owner, name, g.r.IntN(10))}
	case n < 71:
		return Event{Kind: Untagged}
	case n < 74:
		return Event{Kind: Oversize}
	case n < 80:
		return Event{Kind: Outage, K: 1 + g.r.IntN(2)}
	}
	return Event{Kind: FillerBump, Repo: g.r.IntN(len(g.b.s.Config.Fillers))}
}

// motif writes one of the known hard cases as the schedule's first steps; random steps follow.
func (g *generator) motif(which int) {
	cfg := g.b.s.Config
	repoOp := func(client int) Op {
		return Op{Kind: OpRepository, Client: client, Token: Token(7, client, "a"), Owner: cfg.Repos[0].Owner, Name: cfg.Repos[0].Name}
	}
	fill := func(i int) Op {
		f := cfg.Fillers[i%len(cfg.Fillers)]
		token := Token(7, 0, "a")
		if f.Owner == "beta" {
			token = Token(9, 0, "a")
		}
		return Op{Kind: OpRead, Token: token, Path: f.Path()}
	}
	b := g.b
	switch which {
	case 0: // S2: a 304 lands after its entry was evicted, then two reads of it at once.
		x := b.Start(fill(0))
		b.Release(x)
		r := b.Start(repoOp(0))
		b.Release(r)
		held := b.Start(fill(0))
		y := b.Start(fill(1))
		b.Release(y)
		b.Release(held)
		first, second := b.Start(fill(0)), b.Start(fill(0))
		b.Release(first)
		b.Release(second)
	case 1: // A late 304 with changed headers or ETag form after a newer answer landed.
		b.Release(b.Start(repoOp(0)))
		late := b.Start(repoOp(0))
		b.Apply(Event{Kind: []EventKind{Header, FlipWeak, Bump}[g.r.IntN(3)], Repo: 0})
		b.Release(b.Start(repoOp(0)))
		b.Release(late)
		b.Release(b.Start(repoOp(0)))
	case 2: // S2m: a repository's untagged answer drops its entry while a 304 is held.
		untagged := b.Start(repoOp(0))
		b.Release(b.Start(repoOp(0)))
		b.Release(b.Start(fill(0)))
		held := b.Start(repoOp(0))
		b.Apply(Event{Kind: Untagged})
		b.Release(untagged)
		b.Apply(Event{Kind: Untagged})
		b.Release(held)
		first, second := b.Start(repoOp(0)), b.Start(repoOp(0))
		b.Release(first)
		b.Release(second)
	case 3: // Two clients of one cache read one repository (one key, one store).
		b.Release(b.Start(repoOp(0)))
		b.Release(b.Start(repoOp(len(cfg.Clients) - 1)))
		b.Release(b.Start(repoOp(0)))
	case 4: // A rename between a read's send and its landing: the old name redirects.
		r := b.Start(repoOp(0))
		b.Apply(Event{Kind: Rename, Repo: 0, Name: "acme/widgets2"})
		b.Release(r)
		if len(b.Pending()) > 0 {
			b.Release(b.Pending()[0])
		}
		b.Release(b.Start(Op{Kind: OpRepository, Token: Token(7, 0, "a"), Owner: "acme", Name: "widgets2"}))
	case 5: // Two reads of one repository at once, released in reverse order.
		b.Release(b.Start(repoOp(0)))
		first, second := b.Start(repoOp(0)), b.Start(repoOp(0))
		b.Apply(Event{Kind: Bump, Repo: 0})
		b.Release(second)
		b.Release(first)
	}
}

// Shrink deletes steps from a failing schedule while fails still holds of it, at most budget runs
// of fails, and returns the smallest schedule it found.
func Shrink(s Schedule, fails func(Schedule) bool, budget int) Schedule {
	runs := 0
	for changed := true; changed && runs < budget; {
		changed = false
		for i := len(s.Events) - 1; i >= 0 && runs < budget; i-- {
			candidate := s
			candidate.Events = slices.Delete(slices.Clone(s.Events), i, i+1)
			runs++
			if fails(candidate) {
				s, changed = candidate, true
			}
		}
	}
	return s
}
