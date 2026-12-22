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

// layout is one profile's corpus as Go decides it before any row is written: every issue with its
// project, number, parent, status, fields and moments, the priorities with the issues that state
// them, and the pins. Seed's statements write it; nothing here reads or writes the database, so
// the same profile lays out the same corpus on every run.
type layout struct {
	corpus     Corpus
	projects   []project
	issues     []issue // in the order they were made, which is the order they are copied in
	priorities []priority
	pins       []int
	// events are every issue's events, in the order they were appended, which is the order of
	// their ids.
	events []event
	// access is AccessTree's private project and its people; nil in every other profile.
	access *access
	// blockedBy are AccessTree's blocked_by links that cross into its private project: for each
	// issue it names, the issues that block it, indexes of issues, in place of the ones it draws
	// (issue.blockers), which are always of its own project.
	blockedBy map[int][]int
}

// event is one event of an issue: its owner, its seq under that owner, its type and moment, and
// for a whole-issue event the status and closed_at the issue stood in after it and the fields it
// changed. A child.added names the child, an index of the layout's issues; every other event
// names none (-1).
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

// project is one project the seed writes: its key, how many issues it holds, the repository an
// issue of it with none of its own resolves to (empty for none), and its six components.
type project struct {
	key         string
	issues      int
	defaultRepo string
}

// access is what makes AccessTree's second project private: its key, its owner, the person its
// access list names and a full member it does not.
type access struct {
	project  string
	owner    string
	member   string
	outsider string
}

// priority is one priority the seed writes, the issues that state its `advances` relation (each
// a tree's root, so every issue below it inherits it), and the issues and open issues its list
// holds, counted down those trees.
type priority struct {
	id     string
	title  string
	roots  []int
	issues int
	open   int
}

// issue is one issue of the layout. parent indexes the layout's issues, -1 for a root. Every
// field the issues table holds is decided here; the moments of its events are updated (its
// issue.updated), claimed and closed, zero where it has no such event.
type issue struct {
	key       string
	project   int
	number    int
	parent    int
	depth     int
	hash      uint64
	open      bool
	status    string
	title     string
	labels    []string
	priority  any
	rank      string
	repo      any
	assignee  any
	route     any
	createdBy string
	claimedBy any
	created   time.Time
	updated   time.Time
	claimed   time.Time
	closed    time.Time
	eventless bool
	// components are the ids of its own explicit attachment, none where it inherits.
	components []string
	// lastSeq, lastEventAt and updatedAt are what its events leave on its row, as the broker's
	// append keeps them: the seq and moment of its newest event, and that moment as updated_at
	// (the moment it was made, for an issue with no event).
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

// The people every profile names: person-0 to person-9, each a full member who has signed in.
// person-0 owns every project, is every project's default assignee and pins issues
// (pinsPerProfile); person-1 and person-2 are AccessTree's member and outsider.
const people = 10

// Login is the n'th person's login.
func Login(n int) string { return "person-" + strconv.Itoa(n) }

// LargestProjectReader is Tenfold's walk reader (Corpus.LargestProjectReader): a restricted member
// whom Seed lists on the largest project's access list alone, so a request in its identity header
// sees that project and no other. Its number is past the people, whom Seed writes as full members,
// and past person-10, the restricted reader loadgen seed-issue-lists writes after the seed on
// another project.
const LargestProjectReader = "person-11"

// sessions is how many sessions write the issues and hold the claims: the n'th session's actor is
// sessionActors[n] (sessionActor(n)), whose owner is person n mod 10.
const sessions = 200

// pinsPerProfile is how many open issues person-0 pins in each profile, an even spread of them:
// `?pinned=true` as person-0 answers them, about 50 KB at the listing's size.
const pinsPerProfile = 40

// productionSizes are the issues of production's 25 projects on 2026-12-03, largest first.
var productionSizes = []int{7558, 2816, 2397, 2243, 1094, 1050, 108, 49, 39, 25, 22, 22, 17, 12, 12, 9, 8, 6, 5, 4, 2, 2, 1, 1, 0}

// group is a part of a grouped profile's issues: the issues one priority's list holds (priority
// true), or those that advance none. Its trees are cut from its issues; open of them are open.
type group struct {
	priority bool
	size     int
	open     int
	specials []special
}

// special is a tree of a size and shape of its own, cut first from its group's issues where the
// group holds that many: a heap of size issues in which each issue has up to branching children.
type special struct {
	role      string
	size      int
	branching int
}

// The roles of the special trees, by which the corpus names their roots.
const (
	roleSubtree869 = "subtree-869"
	roleSubtree525 = "subtree-525"
	roleParentOf20 = "parent-of-20"
	roleDeep       = "deep"
)

// productionGroups are production's priority lists on 2026-12-03, largest first, with the issues
// and open issues each holds, eight smaller priorities that hold the rest of the 11,106 issues that
// advance one, and the 6,396 issues that advance none. The smaller lists and the issues advancing
// none share the 1,539 open issues the four largest lists leave of 5,012, in proportion to their
// sizes. The 869-issue subtree is under the largest priority, the 525-issue one under the second,
// the parent of 20 under the third, and the tree 6 levels deep advances none.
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

// productionIssues and productionOpen are production's issue counts, which Scale and ProductionAt
// scale by.
const (
	productionIssues = 17502
	productionOpen   = 5012
)

// tenfoldIssues and tenfoldLargest are Tenfold's issues and its largest project's: ten times the
// 16,371 issues of the baseline that R7 of dispatch://INFRA-7548 names, and ten times P01's 7,558.
const (
	tenfoldIssues  = 163710
	tenfoldLargest = 75580
)

// The roles of Tenfold's two subtrees, ten times production's 869 and 525 issues below their roots.
const (
	roleSubtree8690 = "subtree-8690"
	roleSubtree5250 = "subtree-5250"
)

// tenfoldTrees are Tenfold's special trees in the place of production's, by production's role:
// the subtrees of 869 and 525 issues below their roots at ten times their issues, 8,690 and 5,250,
// with 6 children an issue, the fewest that keep each 5 levels deep below its root as production's
// trees of 4 children an issue are; so no tree of Tenfold is deeper than production's deepest. The
// parent of 20 and the tree 6 levels deep stand for their shape, 20 children and 6 levels, which
// ten times their issues would change, so Tenfold keeps them as production has them.
var tenfoldTrees = map[string]special{
	roleSubtree869: {roleSubtree8690, 8691, 6},
	roleSubtree525: {roleSubtree5250, 5251, 6},
}

// productionSwapEvery and tenfoldSwapEvery are how far apart swapHalves swaps a group's issues:
// every 32nd of the first half in Production (and Scale), about 8% of the parents in another
// project; and every 27th in Tenfold, whose trees cut from consecutive issues of a group cross from
// one project into the next less often, its projects being ten times larger, so it swaps more of
// them to hold the same share (77‰ of the parents in both).
const (
	productionSwapEvery = 32
	tenfoldSwapEvery    = 27
)

// regularTreeSizes are the sizes of the trees cut from a group after its special ones, repeated in
// order, each a binary heap, so the largest reaches 3 levels below its root: 74 issues over 20
// trees, which with the special trees gives about 75% of the issues a parent, as production has.
var regularTreeSizes = []int{1, 4, 2, 1, 6, 3, 1, 5, 2, 10, 1, 3, 5, 1, 2, 8, 4, 1, 3, 11}

// openStatusShares are production's shares of the open statuses on 2026-12-03, in thousandths.
// Every issue that is not open is done.
var openStatusShares = []struct {
	status   string
	perMille int
}{
	{"backlog", 247}, {"in_progress", 245}, {"todo", 232}, {"triage", 107},
	{"icebox", 67}, {"needs_review", 55}, {"testing", 30}, {"retro", 18},
}

// labelWords are the labels the seed draws from; none is `legion` or a `repo:` label, which mean
// more to the server than a label does.
var labelWords = []string{"bug", "perf", "docs", "api", "web", "ci", "store", "ux", "flaky", "security"}

// titleVerbs and titleWords make the titles: a verb, then words, to between 101 and 140
// characters.
var (
	titleVerbs = strings.Fields(`Keep Make Read Hold Refuse Answer Count Move Split Bound Name Record Mark Measure Write Stream Cache Order Check Ship`)
	titleWords = strings.Fields(`the stream listing cursor of project subtree reader page filter and index trigger event priority
		label component repository snapshot to access token server client answer request budget bound timeout block
		fetch body byte plan statement census migration column walk chain parent child claim route session holder
		roster listener webhook delivery outbox notice thread comment document version search vector queue worker
		lease lock retry backoff in on for each when its`)
)

// The fields an issue draws from its hash, one stream each, so a change to one rule moves no
// other.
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
)

// draw is the issue's value of one field's stream.
func (i *issue) draw(field uint64) uint64 { return mix(i.hash + field*0x9e3779b97f4a7c15) }

// mix is SplitMix64's finalizer: a well spread 64-bit value from any 64-bit value.
func mix(n uint64) uint64 {
	n = (n ^ (n >> 30)) * 0xbf58476d1ce4e5b9
	n = (n ^ (n >> 27)) * 0x94d049bb133111eb
	return n ^ (n >> 31)
}

// keyHash is the hash every field of the issue key draws from: the first eight bytes of
// md5("issuelistseed/issue/<key>").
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

// interleave deals sum(sizes) slots to the parts sizes names, each slot to the part furthest behind
// its share of the slots dealt so far, the first such part on a tie: part k takes exactly sizes[k]
// slots, spread evenly over the whole.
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

// spread reports whether item k of n is one of the m that an even spread over the n picks.
func spread(k, m, n int) bool { return (k+1)*m/n > k*m/n }

// apportion splits total over weights by their shares, the largest remainders taking what the
// floors leave, the first on a tie.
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

// builder holds a layout's issues while it is made, by place: a grouped profile numbers its places
// project by project, and order is the order the places were made in, which interleaves the
// projects.
type builder struct {
	projects []project
	issues   []issue
	order    []int
}

// newBuilder lays out the places of projects, each project's issues numbered from 1.
func newBuilder(projects []project) *builder {
	b := &builder{projects: projects}
	for index, p := range projects {
		for number := 1; number <= p.issues; number++ {
			b.add(index, number, -1)
		}
	}
	return b
}

// add appends one issue of project index, with its number and parent, and answers its place.
func (b *builder) add(projectIndex, number, parent int) int {
	key := b.projects[projectIndex].key + "-" + strconv.Itoa(number)
	depth := 0
	if parent >= 0 {
		depth = b.issues[parent].depth + 1
	}
	b.issues = append(b.issues, issue{key: key, project: projectIndex, number: number, parent: parent, depth: depth, hash: keyHash(key)})
	return len(b.issues) - 1
}

// plant makes nodes one tree, a heap in which the node at position k hangs under the node at
// (k-1)/branching.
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

// swapHalves swaps every every'th issue of the first half of a group's list (from the 8th) with
// the one half the list further on, which lies in another project: so a share of the trees cut
// from the list hang an issue of one project under an issue of another, as production's do.
func swapHalves(list []int, every int) {
	half := len(list) / 2
	for k := 7; k < half; k += every {
		list[k], list[k+half] = list[k+half], list[k]
	}
}

// groupedLayout lays out a profile of projects whose issues fall into groups: each group's issues
// spread evenly over every project's (interleave), every swapEvery'th of its first half swapped
// with one of its second (swapHalves), its trees cut from them, the special trees first, and the
// roots of a priority group's trees each stating that group's priority, prefix and its number its
// id. It answers the layout and the issues of each special tree, by role, and of the largest tree.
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

// finish turns the builder's places into the layout's issues in the order they were made: their
// statuses, an even spread of production's open statuses over the open issues in that order; each
// issue's fields and moments; and the priorities' roots as indexes of those issues. It answers the
// layout and each place's index in it.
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

// fill decides an issue's fields and the moments of its events from its hash, as production's
// issues carry them on 2026-12-03: a title of 101 to 140 characters; labels on about 34% of the
// issues, 0.4 of one an issue; a priority of its own on nine roots in ten and one child in eight; a
// repository of its own on two roots in three and every second child; an assignee on 39 issues in
// 40; a route on one in 100; the writer a session on seven in ten; and a claim, by a session, on
// every open issue in flight and three in five of those in `todo`, about 14% of the issues. Its
// issue.updated comes up to three days after it was made, its claim up to six hours after that,
// and its close up to 14 days after its update.
func (l *layout) fill(node *issue) {
	projectKey := l.projects[node.project].key
	node.title = title(node)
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

// blockers are the numbers of the issues this one is blocked by: about 31% of the issues draw 1
// to 4 of them, 0.56 an issue in all, the issues 1, 3, 7 and 12 numbers before it that its
// project holds.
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

// componentsPerProject is how many components each project's architecture model holds.
const componentsPerProject = 6

// componentID is the id of a project's n'th component, from 0.
func componentID(n int) string { return "component-" + strconv.Itoa(n+1) }

// title is the issue's title: a verb, then words its hash picks, up to a length of 112 to 140
// characters it also picks, so the title is 101 to 140 characters long.
func title(node *issue) string {
	pick := node.draw(drawTitle)
	limit := 112 + int(pick%29)
	var text strings.Builder
	text.WriteString(titleVerbs[pick>>8%uint64(len(titleVerbs))])
	for k := uint64(0); ; k++ {
		word := titleWords[mix(pick+k)%uint64(len(titleWords))]
		if text.Len()+1+len(word) > limit {
			return text.String()
		}
		text.WriteString(" " + word)
	}
}

// rank is the board key of an issue numbered number: base 62, four digits, in the order of the
// numbers, as a board key compares (bytes, collation "C"), up to maxRankedNumber.
func rank(number int) string {
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	key := []byte("0000")
	for k, value := 3, number*100; k >= 0 && value > 0; k, value = k-1, value/62 {
		key[k] = digits[value%62]
	}
	return string(key)
}

// maxRankedNumber is the largest number rank keeps in order: its number·100 fits in four base-62
// digits (62⁴ = 14,776,336), and from 147,764 on the keys wrap.
const maxRankedNumber = (62*62*62*62 - 1) / 100

// inFlightStatuses and seedActor are model.IssueStatusesInFlight and model.Actor's JSON as far as
// the corpus fills it: the corpora sit under the store, which imports no domain module
// (.dispatch/architecture/dispatch-corpora.md), and TestTheCorpusWritesTheServersVocabulary holds
// both to the server's.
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

// userActors are person-0 to person-9's actors (userActor) and sessionActors the sessions'
// (sessionActor), each encoded once as a jsonb column holds it, which an issue's writer and claim
// index.
var (
	userActors    = encodedActors(people, userActor)
	sessionActors = encodedActors(sessions, sessionActor)
)

// encodedActors are actor(0) to actor(n-1), each as a jsonb column holds it (encodeActor).
func encodedActors(n int, actor func(int) seedActor) []string {
	encoded := make([]string, n)
	for k := range encoded {
		encoded[k] = encodeActor(actor(k))
	}
	return encoded
}

// userActor is person n's actor as a signed-in browser's write records it.
func userActor(n int) seedActor { return seedActor{Kind: "user", ID: Login(n), Proven: true} }

// sessionActor is the n'th session's actor as a write under a token the secrets broker issued for
// a person records it: the session the token proved, the origin the session sent, the person it
// acts for, and the act that names it (the api package's bearerSessionActor). A claim's actor is
// such an actor too, whole.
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

// encodeActor is actor as a jsonb column holds it.
func encodeActor(actor seedActor) string {
	encoded, err := json.Marshal(actor)
	if err != nil {
		panic(fmt.Sprintf("issuelistseed: encode an actor: %v", err))
	}
	return string(encoded)
}

// count plans the events (planEvents), fills each priority's counts, down the trees its roots
// stand at the top of, each issue once where one root stands in another's tree, each project's and
// the corpus's totals and windows, and picks person-0's pins. Seed calls it once, on the profile's
// whole layout, before it writes a row.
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

// newestTenth is the window, in whole seconds, that holds the newest tenth of moments: from the
// moment nine tenths of them in, in time order, to a second past the newest. The zero window for
// no moment.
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

// planEvents lays out every issue's events, as the routes that make and change an issue append
// them: its issue.created, standing in triage; an issue.updated that moves it to its status (to
// in_progress for a done issue, and its priority alone for one that stays in triage); an
// issue.claimed where it is claimed; an issue.closed where it is done; and a child.added for each
// child, a minute after the later of the two was made, since a child made before its parent was
// moved under it. An issue with no event appends none, child.added included. Each issue's events
// take their seq in the order of their moments, and the log takes them all in that order, so its
// ids rise with time as a deployment's do. It sets each issue's lastSeq, lastEventAt and
// updatedAt from its events, and answers each issue's children.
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

// groupedProjects are the projects P01 onwards of sizes, in their order, the first six with a
// default repository.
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

// productionLayout is Production's layout.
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

// tenfoldLayout is Tenfold's layout: Production's 25 projects with P01 at 75,580 issues and the
// other 24 production's apportioned over the 88,130 issues the 163,710 leave, and production's
// groups scaled to 163,710 as Scale scales them, tenfoldTrees in the place of the two subtrees, with
// its walk reader on P01 (LargestProjectReader).
func tenfoldLayout() *layout {
	sizes := append([]int{tenfoldLargest}, apportion(tenfoldIssues-tenfoldLargest, productionSizes[1:])...)
	l, roles, largest := groupedLayout("tenfold", groupedProjects(sizes), scaleGroups(tenfoldIssues, tenfoldTrees), "priority-", tenfoldSwapEvery)
	l.corpus.Profile = Tenfold.String()
	l.corpus.LargestProjectReader = LargestProjectReader
	l.nameTrees(roles, largest)
	return l
}

// scaleLayout is Scale(n)'s layout: one project, PS, of n issues, its groups production's scaled
// to n (scaleGroups), each special tree written where its group holds it.
func scaleLayout(n int) *layout {
	projects := []project{{key: "PS", issues: n, defaultRepo: "example-org/ps"}}
	l, roles, largest := groupedLayout("scale", projects, scaleGroups(n, nil), "scale-", productionSwapEvery)
	l.corpus.Profile = Scale(n).String()
	l.nameTrees(roles, largest)
	return l
}

// scaleGroups are productionGroups scaled by n over production's 17,502 issues: each priority's
// list and its open issues rounded down, the issues advancing none taking the issues the lists
// leave and, of them, the open issues production's share of n leaves; each special tree
// production's, or the one trees holds under its role.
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

// productionAtSizes are Production's 25 project sizes scaled from 17,502 to n issues by their
// shares, the largest remainders taking what the floors leave (apportion), so they sum to n and
// each is its production size scaled, within one.
func productionAtSizes(n int) []int { return apportion(n, productionSizes) }

// productionAtLayout is ProductionAt(n)'s layout: Production's projects at productionAtSizes(n),
// their issues falling into production's groups scaled to n (scaleGroups, with production's
// special trees), as Scale(n)'s fall into its one project's, a group's issues swapped across
// projects as Production's are (productionSwapEvery). Production's named projects of 2,243, 108,
// 12 to 49 and one issue hold other sizes here, so the corpus names none of them.
func productionAtLayout(n int) *layout {
	l, roles, largest := groupedLayout("production", groupedProjects(productionAtSizes(n)), scaleGroups(n, nil), "priority-", productionSwapEvery)
	l.corpus.Profile = ProductionAt(n).String()
	l.nameTrees(roles, largest)
	return l
}

// nameTrees names in the corpus the roots of the special trees, the largest tree's root and the
// issues below it, the first issue 3 levels below that root, and that tree's last issue, a leaf.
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

// The shape of AccessTree: a tree of accessTreeIssues issues under its root, each issue with up to
// three children, so its deepest issues are 6 levels below the root; a chain of
// accessChainDepth links; two roots with no child; and the stating child, the issue below it and
// the restating child, three more issues of the tree, under its two issues of the private project.
const (
	accessTreeIssues = 900
	accessChainDepth = 32
)

// The places in AccessTree's tree of the issues its two chains through the private project name
// (accessTreeLayout): the hidden middle (accessHiddenMiddle, of PB) under accessAboveHidden, of
// PA, with accessVisibleChild, of PA, under it and accessVisibleGrandchild, of PA, under that; and
// accessPriorityTop, of PA, with accessHiddenLink, of PB, under it, accessBelowHiddenLink, of PA,
// under that and accessUnderBelowHiddenLink, of PA, under that.
const (
	accessAboveHidden          = 1
	accessPriorityTop          = 2
	accessHiddenMiddle         = 6
	accessHiddenLink           = 9
	accessVisibleChild         = 19
	accessBelowHiddenLink      = 28
	accessVisibleGrandchild    = 58
	accessUnderBelowHiddenLink = 85
)

// The priorities AccessTree's hidden middle, its priority top and its stating child hold of their
// own, each passed down to the issues below it that hold none.
const (
	accessHiddenMiddlePriority = int16(2)
	accessPriorityTopPriority  = int16(3)
	accessStatingChildPriority = int16(1)
)

// accessTreeLayout is AccessTree's layout. An issue of the tree is in PB, the private project,
// where it is the third child of its parent at an even depth (2, 4 or 6), and in PA otherwise, so
// an issue of PA at depth 3 or 5 hangs under an issue of PB, which hangs under one of PA. The
// chain is PA's. The tree's root's first two children, the hidden middle's parent and the priority
// top, state access-01, the hidden link states access-03, and the tree's issue at position 899, a
// leaf of PA 6 levels down, has no event.
//
// Two chains of the tree pass through PB, each with priorities fixed in place of the ones its
// issues draw. The hidden middle holds a priority of its own, which the visible child below it and
// the visible grandchild below that, holding none, inherit. The priority top, of PA, holds one,
// and the hidden link below it, of PB, the issue below that and the issue below that, of PA and
// holding none, inherit it. The two roots after the chain, of PA and with no child, are blocked
// across into PB, in place of the links they draw: the first by the hidden middle alone, the second
// by the hidden middle and two issues of PA. Last come the stating child, of PA under the hidden
// middle, which holds a priority of its own and states access-02, and the issue below it, of PA,
// which holds neither: what a reader that may not read the hidden middle still takes from an issue
// below it; and the restating child, of PA under the hidden link and holding no priority, which
// states access-01 as the priority top above the hidden link does, so a reader that may not read
// the hidden link reads it to originate access-01. They come after every other issue so that no
// issue the corpus names changes its key.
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
	node := &l.issues[eventless]
	node.claimed, node.claimedBy = time.Time{}, nil
	l.issues[accessHiddenMiddle].priority = accessHiddenMiddlePriority
	l.issues[accessPriorityTop].priority = accessPriorityTopPriority
	l.issues[statingChild].priority = accessStatingChildPriority
	for _, inherits := range []int{accessVisibleChild, accessVisibleGrandchild, accessHiddenLink, accessBelowHiddenLink, accessUnderBelowHiddenLink, belowStatingChild, restatingChild} {
		l.issues[inherits].priority = nil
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
