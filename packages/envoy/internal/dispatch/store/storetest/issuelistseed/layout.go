package issuelistseed

import (
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type layout struct {
	corpus     Corpus
	projects   []project
	issues     []issue
	priorities []priority
	pins       []int
	events     []event
	access     *access
	blockedBy  map[int][]int
	board      bool

	derivedInBatches bool
}

type event struct {
	issue   int
	seq     int
	kind    string
	at      time.Time
	status  string
	closed  time.Time
	changed []string
	child   int
}

type project struct {
	key         string
	issues      int
	defaultRepo string
}

type access struct {
	project  string
	owner    string
	member   string
	outsider string
}

type priority struct {
	id     string
	title  string
	roots  []int
	issues int
	open   int
}

type issue struct {
	key         string
	project     int
	number      int
	parent      int
	depth       int
	hash        uint64
	open        bool
	status      string
	title       string
	labels      []string
	priority    any
	rank        string
	repo        any
	assignee    any
	route       any
	createdBy   string
	claimedBy   any
	created     time.Time
	updated     time.Time
	claimed     time.Time
	closed      time.Time
	eventless   bool
	components  []string
	lastSeq     int
	lastEventAt time.Time
	updatedAt   time.Time
}

// Epoch is the moment each profile's first issue was made. Its last issue is made creationSpan
// later; an issue's own events come at most 17 days and an hour after it was made (fill), and a
// child.added a minute after the later of the parent and the child was made (planEvents), so the
// whole corpus lies before 2026-11-29.
var Epoch = time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC)

const creationSpan = 180 * 24 * time.Hour

const people = 10

// Login is the n'th person's login.
func Login(n int) string { return "person-" + strconv.Itoa(n) }

// LargestProjectReader is Tenfold's walk reader (Corpus.LargestProjectReader): a restricted member
// whom Seed lists on the largest project's access list alone, so a request in its identity header
// sees that project and no other. Its number is past the people, whom Seed writes as full members,
// and past person-10, the restricted reader loadgen seed-issue-lists writes after the seed on
// another project.
const LargestProjectReader = "person-11"

const sessions = 200

const pinsPerProfile = 40

var productionSizes = []int{7558, 2816, 2397, 2243, 1094, 1050, 108, 49, 39, 25, 22, 22, 17, 12, 12, 9, 8, 6, 5, 4, 2, 2, 1, 1, 0}

type group struct {
	priority bool
	size     int
	open     int
	specials []special
}

type special struct {
	role      string
	size      int
	branching int
}

const (
	roleSubtree869 = "subtree-869"
	roleSubtree525 = "subtree-525"
	roleParentOf20 = "parent-of-20"
	roleDeep       = "deep"
)

var productionGroups = []group{
	{priority: true, size: 3865, open: 1086, specials: []special{{roleSubtree869, 870, 4}}},
	{priority: true, size: 2964, open: 1284, specials: []special{{roleSubtree525, 526, 4}}},
	{priority: true, size: 1588, open: 677, specials: []special{{roleParentOf20, 21, 20}}},
	{priority: true, size: 650, open: 426},
	{priority: true, size: 400, open: 73},
	{priority: true, size: 350, open: 64},
	{priority: true, size: 300, open: 55},
	{priority: true, size: 280, open: 51},
	{priority: true, size: 250, open: 46},
	{priority: true, size: 200, open: 36},
	{priority: true, size: 159, open: 29},
	{priority: true, size: 100, open: 18},
	{size: 6396, open: 1167, specials: []special{{roleDeep, 100, 2}}},
}

const (
	productionIssues = 17502
	productionOpen   = 5012
)

const (
	tenfoldIssues  = 163710
	tenfoldLargest = 75580
)

const (
	roleSubtree8690 = "subtree-8690"
	roleSubtree5250 = "subtree-5250"
)

var tenfoldTrees = map[string]special{
	roleSubtree869: {roleSubtree8690, 8691, 6},
	roleSubtree525: {roleSubtree5250, 5251, 6},
}

const (
	tenthIssues  = 1750
	tenthLargest = 756
)

const (
	roleSubtree87 = "subtree-87"
	roleSubtree53 = "subtree-53"
)

var tenthTrees = map[string]special{
	roleSubtree869: {roleSubtree87, 88, 4},
	roleSubtree525: {roleSubtree53, 54, 4},
}

const (
	productionSwapEvery = 32
	tenfoldSwapEvery    = 27
)

var regularTreeSizes = []int{1, 4, 2, 1, 6, 3, 1, 5, 2, 10, 1, 3, 5, 1, 2, 8, 4, 1, 3, 11}

var openStatusShares = []struct {
	status   string
	perMille int
}{
	{"backlog", 247}, {"in_progress", 245}, {"todo", 232}, {"triage", 107},
	{"icebox", 67}, {"needs_review", 55}, {"testing", 30}, {"retro", 18},
}

var labelWords = []string{"bug", "perf", "docs", "api", "web", "ci", "store", "ux", "flaky", "security"}

var (
	titleVerbs = strings.Fields(`Keep Make Read Hold Refuse Answer Count Move Split Bound Name Record Mark Measure Write Stream Cache Order Check Ship`)
	titleWords = strings.Fields(`the stream listing cursor of project subtree reader page filter and index trigger event priority
		label component repository snapshot to access token server client answer request budget bound timeout block
		fetch body byte plan statement census migration column walk chain parent child claim route session holder
		roster listener webhook delivery outbox notice thread comment document version search vector queue worker
		lease lock retry backoff in on for each when its`)
	nonASCIIWords = []string{"γ", "∗", "…", "’", "§"}
)

const nonASCIIEvery = 25

const (
	drawTitle uint64 = iota + 1
	drawLabels
	drawPriority
	drawRepo
	drawAssignee
	drawRoute
	drawCreator
	drawClaim
	drawMoments
	drawComponents
	drawLinks
	drawNonASCII
)

func (i *issue) draw(field uint64) uint64 { return mix(i.hash + field*0x9e3779b97f4a7c15) }

func mix(n uint64) uint64 {
	n = (n ^ (n >> 30)) * 0xbf58476d1ce4e5b9
	n = (n ^ (n >> 27)) * 0x94d049bb133111eb
	return n ^ (n >> 31)
}

func keyHash(key string) uint64 {
	sum := md5.Sum([]byte("issuelistseed/issue/" + key))
	return mix(binary.LittleEndian.Uint64(sum[:8]))
}

// ID is the id the seed gives row n of kind: md5("issuelistseed/<kind>/<n>") read as a uuid.
func ID(kind string, n int) string {
	sum := md5.Sum([]byte("issuelistseed/" + kind + "/" + strconv.Itoa(n)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func interleave(sizes []int) []int {
	total := 0
	for _, size := range sizes {
		total += size
	}
	dealt := make([]int, len(sizes))
	slots := make([]int, total)
	for slot := range total {
		best, lag := 0, int64(0)
		for part, size := range sizes {
			behind := int64(slot+1)*int64(size) - int64(dealt[part])*int64(total)
			if part == 0 || behind > lag {
				best, lag = part, behind
			}
		}
		slots[slot] = best
		dealt[best]++
	}
	return slots
}

func spread(k, m, n int) bool { return (k+1)*m/n > k*m/n }

func apportion(total int, weights []int) []int {
	sum := 0
	for _, weight := range weights {
		sum += weight
	}
	counts := make([]int, len(weights))
	remainders := make([]int, len(weights))
	given := 0
	for index, weight := range weights {
		counts[index] = total * weight / sum
		remainders[index] = total * weight % sum
		given += counts[index]
	}
	for ; given < total; given++ {
		best := 0
		for index := range weights {
			if remainders[index] > remainders[best] {
				best = index
			}
		}
		counts[best]++
		remainders[best] = -1
	}
	return counts
}

type builder struct {
	projects []project
	issues   []issue
	order    []int
}

func newBuilder(projects []project) *builder {
	b := &builder{projects: projects}
	for index, p := range projects {
		for number := 1; number <= p.issues; number++ {
			b.add(index, number, -1)
		}
	}
	return b
}

func (b *builder) add(projectIndex, number, parent int) int {
	key := b.projects[projectIndex].key + "-" + strconv.Itoa(number)
	depth := 0
	if parent >= 0 {
		depth = b.issues[parent].depth + 1
	}
	b.issues = append(b.issues, issue{key: key, project: projectIndex, number: number, parent: parent, depth: depth, hash: keyHash(key)})
	return len(b.issues) - 1
}

func (b *builder) plant(nodes []int, branching int) {
	for position, place := range nodes {
		node := &b.issues[place]
		if position == 0 {
			node.parent, node.depth = -1, 0
			continue
		}
		parent := nodes[(position-1)/branching]
		node.parent, node.depth = parent, b.issues[parent].depth+1
	}
}

func swapHalves(list []int, every int) {
	half := len(list) / 2
	for k := 7; k < half; k += every {
		list[k], list[k+half] = list[k+half], list[k]
	}
}

func groupedLayout(profile string, projects []project, groups []group, prefix string, swapEvery int) (*layout, map[string][]int, []int) {
	b := newBuilder(projects)
	sizes := make([]int, len(groups))
	for index, g := range groups {
		sizes[index] = g.size
	}
	lists := make([][]int, len(groups))
	for place, part := range interleave(sizes) {
		lists[part] = append(lists[part], place)
	}
	roles := map[string][]int{}
	var largest []int
	var priorities []priority
	for index, g := range groups {
		list := lists[index]
		swapHalves(list, swapEvery)
		var stated *priority
		if g.priority {
			priorities = append(priorities, priority{
				id:    fmt.Sprintf("%s%02d", prefix, len(priorities)+1),
				title: fmt.Sprintf("Priority %02d of the %s corpus", len(priorities)+1, profile),
			})
			stated = &priorities[len(priorities)-1]
		}
		next := 0
		cut := func(size, branching int) []int {
			nodes := list[next : next+size]
			next += size
			b.plant(nodes, branching)
			if stated != nil {
				stated.roots = append(stated.roots, nodes[0])
			}
			if len(nodes) > len(largest) {
				largest = nodes
			}
			return nodes
		}
		for _, s := range g.specials {
			if s.size <= len(list)-next {
				roles[s.role] = cut(s.size, s.branching)
			}
		}
		for tree := 0; next < len(list); tree++ {
			cut(min(regularTreeSizes[tree%len(regularTreeSizes)], len(list)-next), 2)
		}
		for k, place := range list {
			b.issues[place].open = spread(k, g.open, len(list))
		}
	}
	projectSizes := make([]int, len(projects))
	starts := make([]int, len(projects))
	for index, p := range projects {
		projectSizes[index] = p.issues
		if index > 0 {
			starts[index] = starts[index-1] + projects[index-1].issues
		}
	}
	made := make([]int, len(projects))
	for _, part := range interleave(projectSizes) {
		b.order = append(b.order, starts[part]+made[part])
		made[part]++
	}
	l, index := b.finish(priorities)
	remap := func(places []int) []int {
		mapped := make([]int, len(places))
		for k, place := range places {
			mapped[k] = index[place]
		}
		return mapped
	}
	for role, nodes := range roles {
		roles[role] = remap(nodes)
	}
	return l, roles, remap(largest)
}

func (b *builder) finish(priorities []priority) (*layout, []int) {
	index := make([]int, len(b.issues))
	for made, place := range b.order {
		index[place] = made
	}
	l := &layout{projects: b.projects, issues: make([]issue, len(b.issues)), priorities: priorities}
	open := 0
	for made, place := range b.order {
		node := b.issues[place]
		if node.parent >= 0 {
			node.parent = index[node.parent]
		}
		if node.open {
			open++
		}
		l.issues[made] = node
	}
	weights := make([]int, len(openStatusShares))
	for k, share := range openStatusShares {
		weights[k] = share.perMille
	}
	statuses := interleave(apportion(open, weights))
	step := creationSpan / time.Duration(len(l.issues))
	opened := 0
	for made := range l.issues {
		node := &l.issues[made]
		node.status = "done"
		if node.open {
			node.status = openStatusShares[statuses[opened]].status
			opened++
		}
		node.created = Epoch.Add(time.Duration(made)*step + time.Duration(node.draw(drawMoments)%1e6)*time.Microsecond)
		l.fill(node)
	}
	for k := range l.priorities {
		for root, at := range l.priorities[k].roots {
			l.priorities[k].roots[root] = index[at]
		}
	}
	return l, index
}

func (l *layout) fill(node *issue) {
	projectKey := l.projects[node.project].key
	node.title = title(node, false)
	node.rank = rank(node.number)
	if pick := node.draw(drawLabels) % 100; pick < 34 {
		count := 1
		switch {
		case pick < 1:
			count = 3
		case pick < 7:
			count = 2
		}
		first := int(node.draw(drawLabels) >> 8 % uint64(len(labelWords)))
		for k := range count {
			node.labels = append(node.labels, labelWords[(first+3*k)%len(labelWords)])
		}
	}
	if node.labels == nil {
		node.labels = []string{}
	}
	pick := node.draw(drawPriority)
	if node.parent < 0 && pick%10 != 9 || node.parent >= 0 && pick%8 == 0 {
		node.priority = int16(pick >> 8 % 4)
	}
	if pick := node.draw(drawRepo); node.parent < 0 && pick%3 != 0 || node.parent >= 0 && pick%2 == 0 {
		node.repo = "example-org/" + strings.ToLower(projectKey) + []string{"-api", "-web", "-store"}[pick>>8%3]
	}
	if pick := node.draw(drawAssignee); pick%40 != 0 {
		node.assignee = Login(int(pick >> 8 % people))
	}
	if pick := node.draw(drawRoute); pick%100 == 0 {
		node.route = "role:implementer"
		if pick>>8%2 == 0 {
			node.route = "session:" + ID("session", int(pick>>16%sessions))
		}
	}
	if creator := node.draw(drawCreator); creator%10 < 7 {
		node.createdBy = sessionActors[creator>>16%sessions]
	} else {
		node.createdBy = userActors[creator>>8%people]
	}
	if node.parent < 0 && node.draw(drawComponents)%3 == 0 {
		pick := node.draw(drawComponents) >> 8
		node.components = []string{componentID(int(pick % componentsPerProject))}
		if pick>>8%2 == 0 {
			node.components = append(node.components, componentID(int((pick+3)%componentsPerProject)))
			slices.Sort(node.components)
		}
	}
	moments := node.draw(drawMoments) >> 20
	node.updated = node.created.Add(5*time.Minute + time.Duration(moments%(72*60))*time.Minute)
	if !node.open {
		node.closed = node.updated.Add(30*time.Minute + time.Duration(moments>>12%(14*24*60))*time.Minute)
	}
	inFlight := slices.Contains(inFlightStatuses, node.status)
	if claim := node.draw(drawClaim); node.open && (inFlight || node.status == "todo" && claim%5 < 3) {
		node.claimed = node.updated.Add(time.Minute + time.Duration(claim>>8%(6*60))*time.Minute)
		node.claimedBy = sessionActors[claim>>16%sessions]
	}
}

func (i *issue) blockers() []int {
	pick := i.draw(drawLinks)
	if pick%100 >= 31 {
		return nil
	}
	count := 1
	switch share := pick >> 8 % 20; {
	case share < 1:
		count = 4
	case share < 5:
		count = 3
	case share < 10:
		count = 2
	}
	var numbers []int
	for _, back := range []int{1, 3, 7, 12}[:count] {
		if i.number-back >= 1 {
			numbers = append(numbers, i.number-back)
		}
	}
	return numbers
}

const componentsPerProject = 6

func componentID(n int) string { return "component-" + strconv.Itoa(n+1) }

func title(node *issue, nonASCII bool) string {
	pick := node.draw(drawTitle)
	limit := 112 + int(pick%29)
	var text strings.Builder
	text.WriteString(titleVerbs[pick>>8%uint64(len(titleVerbs))])
	if nonASCII {
		text.WriteString(" " + nonASCIIWords[pick>>16%uint64(len(nonASCIIWords))])
	}
	for k := uint64(0); ; k++ {
		word := titleWords[mix(pick+k)%uint64(len(titleWords))]
		if text.Len()+1+len(word) > limit {
			return text.String()
		}
		text.WriteString(" " + word)
	}
}

func rank(number int) string {
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	key := []byte("0000")
	for k, value := 3, number*100; k >= 0 && value > 0; k, value = k-1, value/62 {
		key[k] = digits[value%62]
	}
	return string(key)
}

const maxRankedNumber = (62*62*62*62 - 1) / 100

var inFlightStatuses = []string{"in_progress", "testing", "needs_review", "retro"}

type seedActor struct {
	Kind   string           `json:"kind"`
	ID     string           `json:"id"`
	Origin *seedActorOrigin `json:"origin,omitempty"`
	Owner  *string          `json:"owner,omitempty"`
	Act    *seedActorAct    `json:"act,omitempty"`
	Proven bool             `json:"proven,omitempty"`
}

type seedActorOrigin struct {
	Host         string `json:"host,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Tmux         string `json:"tmux,omitempty"`
	Pane         string `json:"pane,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

type seedActorAct struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
}

var (
	userActors    = encodedActors(people, userActor)
	sessionActors = encodedActors(sessions, sessionActor)
)

func encodedActors(n int, actor func(int) seedActor) []string {
	encoded := make([]string, n)
	for k := range encoded {
		encoded[k] = encodeActor(actor(k))
	}
	return encoded
}

func userActor(n int) seedActor { return seedActor{Kind: "user", ID: Login(n), Proven: true} }

func sessionActor(n int) seedActor {
	id := ID("session", n)
	owner := Login(n % people)
	roles := []string{"architect", "planner", "implementer", "tester", "reviewer"}
	return seedActor{
		Kind: "session",
		ID:   id,
		Origin: &seedActorOrigin{
			Host:         fmt.Sprintf("box-%d.example-tailnet.ts.net", n%12),
			Machine:      fmt.Sprintf("machine-%02d", n%12),
			Cwd:          fmt.Sprintf("/work/session-%03d", n),
			Tmux:         fmt.Sprintf("legion:%d", n%9),
			Pane:         fmt.Sprintf("%%%d", n),
			SessionTitle: fmt.Sprintf("%s %d", roles[n%len(roles)], n),
		},
		Owner:  &owner,
		Act:    &seedActorAct{Session: id, SessionProven: true, Scopes: []string{"person"}},
		Proven: true,
	}
}

func encodeActor(actor seedActor) string {
	encoded, err := json.Marshal(actor)
	if err != nil {
		panic(fmt.Sprintf("issuelistseed: encode an actor: %v", err))
	}
	return string(encoded)
}

func (l *layout) count() {
	children := l.planEvents()
	for k := range l.priorities {
		p := &l.priorities[k]
		walk := slices.Clone(p.roots)
		counted := make(map[int]bool, len(walk))
		for len(walk) > 0 {
			at := walk[len(walk)-1]
			walk = walk[:len(walk)-1]
			if counted[at] {
				continue
			}
			counted[at] = true
			walk = append(walk, children[at]...)
			p.issues++
			if l.issues[at].open {
				p.open++
			}
		}
	}
	l.corpus.Projects = make([]ProjectSize, len(l.projects))
	for index, p := range l.projects {
		l.corpus.Projects[index] = ProjectSize{Key: p.key, Issues: p.issues}
	}
	var open []int
	var closed []time.Time
	updated := make([]time.Time, 0, len(l.issues))
	for index, node := range l.issues {
		l.corpus.Issues++
		if node.open {
			l.corpus.Open++
			l.corpus.Projects[node.project].Open++
			open = append(open, index)
		}
		updated = append(updated, node.updatedAt)
		if !node.closed.IsZero() {
			closed = append(closed, node.closed)
		}
	}
	l.corpus.Events = len(l.events)
	l.corpus.UpdatedWindow, l.corpus.ClosedWindow = newestTenth(updated), newestTenth(closed)
	l.corpus.AfterEveryUpdate = l.corpus.UpdatedWindow.To
	for k, index := range open {
		if spread(k, min(pinsPerProfile, len(open)), len(open)) {
			l.pins = append(l.pins, index)
		}
	}
	l.corpus.PinnedBy, l.corpus.Pinned = Login(0), len(l.pins)
	for k := range min(100, len(l.issues)) {
		l.corpus.Keys = append(l.corpus.Keys, l.issues[k*len(l.issues)/min(100, len(l.issues))].key)
	}
	for _, p := range l.priorities {
		l.corpus.Priorities = append(l.corpus.Priorities, PriorityList{ID: p.id, Issues: p.issues, Open: p.open})
	}
	slices.SortStableFunc(l.corpus.Priorities, func(a, b PriorityList) int { return b.Issues - a.Issues })
	for _, p := range l.corpus.Priorities {
		if p.Open >= 100 && p.Open <= 600 {
			l.corpus.OpenListPriority = p.ID
			break
		}
	}
}

func newestTenth(moments []time.Time) Window {
	if len(moments) == 0 {
		return Window{}
	}
	slices.SortFunc(moments, time.Time.Compare)
	return Window{
		From: moments[len(moments)*9/10].Truncate(time.Second),
		To:   moments[len(moments)-1].Add(time.Second).Truncate(time.Second),
	}
}

func (l *layout) planEvents() [][]int {
	children := make([][]int, len(l.issues))
	owned := make([][]event, len(l.issues))
	for index := range l.issues {
		node := &l.issues[index]
		if node.parent >= 0 {
			children[node.parent] = append(children[node.parent], index)
		}
		if node.eventless {
			continue
		}
		updated, changed := node.status, []string{"status"}
		switch {
		case !node.open:
			updated = "in_progress"
		case node.status == "triage":
			changed = []string{"priority"}
		}
		owned[index] = append(owned[index],
			event{issue: index, kind: "issue.created", at: node.created, status: "triage", child: -1},
			event{issue: index, kind: "issue.updated", at: node.updated, status: updated, changed: changed, child: -1})
		if !node.claimed.IsZero() {
			owned[index] = append(owned[index], event{issue: index, kind: "issue.claimed", at: node.claimed, child: -1})
		}
		if !node.closed.IsZero() {
			owned[index] = append(owned[index], event{
				issue: index, kind: "issue.closed", at: node.closed, status: "done", closed: node.closed,
				changed: []string{"status"}, child: -1,
			})
		}
		if node.parent >= 0 && !l.issues[node.parent].eventless {
			at := maxTime(node.created, l.issues[node.parent].created).Add(time.Minute)
			owned[node.parent] = append(owned[node.parent], event{issue: node.parent, kind: "child.added", at: at, child: index})
		}
	}
	for index := range l.issues {
		node := &l.issues[index]
		node.updatedAt = node.created
		slices.SortStableFunc(owned[index], func(a, b event) int { return a.at.Compare(b.at) })
		for k := range owned[index] {
			owned[index][k].seq = k + 1
			node.lastSeq, node.lastEventAt, node.updatedAt = k+1, owned[index][k].at, owned[index][k].at
		}
		l.events = append(l.events, owned[index]...)
	}
	slices.SortStableFunc(l.events, func(a, b event) int { return a.at.Compare(b.at) })
	return children
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func groupedProjects(sizes []int) []project {
	projects := make([]project, len(sizes))
	for index, size := range sizes {
		projects[index] = project{key: fmt.Sprintf("P%02d", index+1), issues: size}
		if index < 6 {
			projects[index].defaultRepo = "example-org/" + strings.ToLower(projects[index].key)
		}
	}
	return projects
}

func productionLayout() *layout {
	projects := groupedProjects(productionSizes)
	l, roles, largest := groupedLayout("production", projects, productionGroups, "priority-", productionSwapEvery)
	l.corpus.Profile = Production.String()
	for _, p := range projects {
		switch {
		case p.issues == 2243 && l.corpus.ProjectOf2243 == "":
			l.corpus.ProjectOf2243 = p.key
		case p.issues == 108 && l.corpus.ProjectOf108 == "":
			l.corpus.ProjectOf108 = p.key
		case p.issues >= 12 && p.issues <= 49 && l.corpus.ProjectOf12To49 == "":
			l.corpus.ProjectOf12To49 = p.key
		case p.issues == 1 && l.corpus.OneIssueProject == "":
			l.corpus.OneIssueProject = p.key
		}
	}
	l.nameTrees(roles, largest)
	return l
}

func tenfoldLayout() *layout {
	sizes := append([]int{tenfoldLargest}, apportion(tenfoldIssues-tenfoldLargest, productionSizes[1:])...)
	l, roles, largest := groupedLayout("tenfold", groupedProjects(sizes), scaleGroups(tenfoldIssues, tenfoldTrees), "priority-", tenfoldSwapEvery)
	l.corpus.Profile = Tenfold.String()
	l.corpus.LargestProjectReader = LargestProjectReader
	l.board = true
	for k := range l.issues {
		if node := &l.issues[k]; node.draw(drawNonASCII)%nonASCIIEvery == 0 {
			node.title = title(node, true)
		}
	}
	l.nameTrees(roles, largest)
	return l
}

func tenthLayout() *layout {
	sizes := append([]int{tenthLargest}, apportion(tenthIssues-tenthLargest, productionSizes[1:])...)
	l, roles, largest := groupedLayout("tenth", groupedProjects(sizes), scaleGroups(tenthIssues, tenthTrees), "priority-", productionSwapEvery)
	l.corpus.Profile = Tenth.String()
	l.nameTrees(roles, largest)
	return l
}

func scaleLayout(n int) *layout {
	projects := []project{{key: "PS", issues: n, defaultRepo: "example-org/ps"}}
	l, roles, largest := groupedLayout("scale", projects, scaleGroups(n, nil), "scale-", productionSwapEvery)
	l.corpus.Profile = Scale(n).String()
	l.derivedInBatches = true
	l.nameTrees(roles, largest)
	return l
}

func sizedLayout(profile Profile) *layout {
	largest := productionSizes[0] * profile.issues / productionIssues
	sizes := append([]int{largest}, apportion(profile.issues-largest, productionSizes[1:])...)
	l, roles, tree := groupedLayout("sized", groupedProjects(sizes), scaleGroups(profile.issues, nil), "priority-", productionSwapEvery)
	l.corpus.Profile = profile.String()
	l.derivedInBatches, l.board = true, true
	l.nameTrees(roles, tree)
	return l
}

func scaleGroups(n int, trees map[string]special) []group {
	groups := make([]group, len(productionGroups))
	sized, opened := 0, 0
	for index, g := range productionGroups {
		groups[index] = group{priority: g.priority, specials: make([]special, len(g.specials))}
		for k, s := range g.specials {
			if tree, ok := trees[s.role]; ok {
				s = tree
			}
			groups[index].specials[k] = s
		}
		if g.priority {
			groups[index].size = n * g.size / productionIssues
			groups[index].open = n * g.open / productionIssues
			sized += groups[index].size
			opened += groups[index].open
		}
	}
	for index := range groups {
		if !groups[index].priority {
			groups[index].size = n - sized
			groups[index].open = min(max(n*productionOpen/productionIssues-opened, 0), n-sized)
		}
	}
	return groups
}

func productionAtSizes(n int) []int { return apportion(n, productionSizes) }

func productionAtLayout(n int) *layout {
	var trees map[string]special
	if n >= tenfoldIssues {
		trees = tenfoldTrees
	}
	l, roles, largest := groupedLayout("production", groupedProjects(productionAtSizes(n)), scaleGroups(n, trees), "priority-", productionSwapEvery)
	l.corpus.Profile = ProductionAt(n).String()
	l.board = n >= tenfoldIssues
	l.nameTrees(roles, largest)
	return l
}

func (l *layout) nameTrees(roles map[string][]int, largest []int) {
	root := func(role string) string {
		if nodes := roles[role]; len(nodes) > 0 {
			return l.issues[nodes[0]].key
		}
		return ""
	}
	l.corpus.LargestProject = l.projects[0].key
	l.corpus.LargestSubtree, l.corpus.LargestSubtreeIssues = l.issues[largest[0]].key, len(largest)-1
	l.corpus.Subtree869, l.corpus.Subtree525 = root(roleSubtree869), root(roleSubtree525)
	l.corpus.DeepTree, l.corpus.ParentOf20 = root(roleDeep), root(roleParentOf20)
	for _, index := range largest {
		if l.issues[index].depth == 3 {
			l.corpus.ThreeBelowRoot = l.issues[index].key
			break
		}
	}
	l.corpus.Leaf = l.issues[largest[len(largest)-1]].key
}

const (
	accessTreeIssues = 900
	accessChainDepth = 32
)

const (
	accessAboveHidden          = 1
	accessPriorityTop          = 2
	accessHiddenMiddle         = 6
	accessBesideHiddenLink     = 7
	accessHiddenLink           = 9
	accessVisibleChild         = 19
	accessBelowHiddenLink      = 28
	accessVisibleGrandchild    = 58
	accessUnderBelowHiddenLink = 85
)

const (
	accessHiddenMiddlePriority = int16(2)
	accessPriorityTopPriority  = int16(3)
	accessStatingChildPriority = int16(1)
)

const (
	accessHiddenMiddleRepo = "hidden-org/hidden-repo"
	accessPriorityTopRepo  = "visible-org/visible-repo"
)

func accessTreeLayout() *layout {
	projects := []project{{key: "PA", defaultRepo: "example-org/pa"}, {key: "PB"}}
	b := &builder{projects: projects}
	numbers := make([]int, len(projects))
	for position := 0; position <= accessTreeIssues; position++ {
		parent, depth := -1, 0
		if position > 0 {
			parent = (position - 1) / 3
			depth = b.issues[parent].depth + 1
		}
		in := 0
		if depth > 0 && depth%2 == 0 && (position-1)%3 == 2 {
			in = 1
		}
		numbers[in]++
		b.add(in, numbers[in], parent)
	}
	chainTop := len(b.issues)
	for link := 0; link <= accessChainDepth; link++ {
		parent := -1
		if link > 0 {
			parent = len(b.issues) - 1
		}
		numbers[0]++
		b.add(0, numbers[0], parent)
	}
	blockedRoots := make([]int, 2)
	for k := range blockedRoots {
		numbers[0]++
		blockedRoots[k] = b.add(0, numbers[0], -1)
	}
	numbers[0]++
	statingChild := b.add(0, numbers[0], accessHiddenMiddle)
	numbers[0]++
	belowStatingChild := b.add(0, numbers[0], statingChild)
	numbers[0]++
	restatingChild := b.add(0, numbers[0], accessHiddenLink)
	for index := range projects {
		projects[index].issues = numbers[index]
	}
	b.projects = projects
	open := len(b.issues) * productionOpen / productionIssues
	for index := range b.issues {
		b.order = append(b.order, index)
		b.issues[index].open = spread(index, open, len(b.issues))
	}
	const eventless = 899
	b.issues[eventless].eventless = true
	l, _ := b.finish([]priority{
		{id: "access-01", title: "Priority 01 of the access-tree corpus", roots: []int{accessAboveHidden, accessPriorityTop, restatingChild}},
		{id: "access-02", title: "Priority 02 of the access-tree corpus", roots: []int{statingChild}},
		{id: "access-03", title: "Priority 03 of the access-tree corpus", roots: []int{accessHiddenLink}},
	})
	l.derivedInBatches = true
	node := &l.issues[eventless]
	node.claimed, node.claimedBy = time.Time{}, nil
	l.issues[accessHiddenMiddle].priority = accessHiddenMiddlePriority
	l.issues[accessPriorityTop].priority = accessPriorityTopPriority
	l.issues[statingChild].priority = accessStatingChildPriority
	for _, inherits := range []int{accessVisibleChild, accessVisibleGrandchild, accessHiddenLink, accessBelowHiddenLink, accessUnderBelowHiddenLink, belowStatingChild, restatingChild} {
		l.issues[inherits].priority = nil
	}
	for _, states := range []struct {
		issue     int
		repo      string
		component int
	}{{accessHiddenMiddle, accessHiddenMiddleRepo, 0}, {accessPriorityTop, accessPriorityTopRepo, 1}} {
		l.issues[states.issue].repo, l.issues[states.issue].components = states.repo, []string{componentID(states.component)}
	}
	for _, inherits := range []int{accessVisibleChild, accessHiddenLink, accessBelowHiddenLink, accessBesideHiddenLink} {
		l.issues[inherits].repo, l.issues[inherits].components = nil, nil
	}
	l.blockedBy = map[int][]int{
		blockedRoots[0]: {accessHiddenMiddle},
		blockedRoots[1]: {accessHiddenMiddle, accessAboveHidden, accessPriorityTop},
	}
	l.access = &access{project: "PB", owner: Login(0), member: Login(1), outsider: Login(2)}
	l.corpus = Corpus{
		Profile:              AccessTree.String(),
		LargestProject:       "PA",
		Root:                 l.issues[0].key,
		DeepTree:             l.issues[0].key,
		ThreeBelowRoot:       l.issues[13].key,
		AboveHidden:          l.issues[accessAboveHidden].key,
		HiddenMiddle:         l.issues[accessHiddenMiddle].key,
		VisibleChild:         l.issues[accessVisibleChild].key,
		VisibleGrandchild:    l.issues[accessVisibleGrandchild].key,
		PriorityTop:          l.issues[accessPriorityTop].key,
		HiddenLink:           l.issues[accessHiddenLink].key,
		BelowHiddenLink:      l.issues[accessBelowHiddenLink].key,
		UnderBelowHiddenLink: l.issues[accessUnderBelowHiddenLink].key,
		BlockedByHidden:      l.issues[blockedRoots[0]].key,
		BlockedThrice:        l.issues[blockedRoots[1]].key,
		StatingChild:         l.issues[statingChild].key,
		BelowStatingChild:    l.issues[belowStatingChild].key,
		RestatingChild:       l.issues[restatingChild].key,
		Leaf:                 l.issues[364].key,
		ChainTop:             l.issues[chainTop].key,
		ChainEnd:             l.issues[chainTop+accessChainDepth].key,
		Eventless:            l.issues[eventless].key,
		PublicProject:        "PA",
		PrivateProject:       l.access.project,
		Owner:                l.access.owner,
		Member:               l.access.member,
		Outsider:             l.access.outsider,
	}
	return l
}
