package envoyload

// program_lifetimes.go is the map of every measured connection to its program generation (H10A;
// COUNTERS.md, "Sources and lifetimes"). Each measured process generation has registered NATS users
// and inbox prefixes on every one of its connections, set before its first request. Each reply
// subject and connection user names one generation. The request tap (taps.go) and reply view
// (reply_tap.go) attribute by prefix, the denial
// collector (denial_logs.go, AttributeDenials) by user, and a /connz?subs=1&auth=true read names
// the generation of a connection that subscribes an inbox no prefix names. The harness's own
// observers have users and prefixes of their own, and never absorb a program's connection or
// request.

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ServedLifetime is a process lifetime as its program serves it on /metrics: the four values of
// envoy_jetstream_api_lifetime_id, one for each part metrics.LifetimeParts names, part 0 being the
// lifetime id's first 8 hexadecimal digits as an unsigned 32-bit number and part 3 its last 8, and
// envoy_jetstream_api_lifetime_start_seconds as Start (metrics.RegisterProcessLifetime). The id
// is the relay log's process_id (metrics.ProcessIdentity).
type ServedLifetime struct {
	Parts [4]uint32
	Start time.Time
}

// ParseServedLifetime is the served lifetime of a lifetime id, 32 hexadecimal digits, and its
// start.
func ParseServedLifetime(id string, start time.Time) (ServedLifetime, error) {
	if len(id) != 32 {
		return ServedLifetime{}, fmt.Errorf("envoyload: the lifetime id %q is not 32 hexadecimal digits", id)
	}
	var l ServedLifetime
	for i := range l.Parts {
		part, err := strconv.ParseUint(id[8*i:8*i+8], 16, 32)
		if err != nil {
			return ServedLifetime{}, fmt.Errorf("envoyload: the lifetime id %q is not 32 hexadecimal digits", id)
		}
		l.Parts[i] = uint32(part)
	}
	l.Start = start
	return l, nil
}

// ID is the lifetime id the four parts give back, 32 lowercase hexadecimal digits, as
// metrics.ProcessIdentity makes it.
func (l ServedLifetime) ID() string {
	return fmt.Sprintf("%08x%08x%08x%08x", l.Parts[0], l.Parts[1], l.Parts[2], l.Parts[3])
}

// ProgramLifetime is one measured process generation and every identity its connections carry:
// its program and generation ordinal (the ProgramGeneration AttributeDenials gives a denial), its
// machine id, its instance id, its main NATS user and those of its other clients, the inbox prefixes
// its connections set (ENVOY_INBOX_PREFIX, DISPATCH_NATS_INBOX_PREFIX, the operation client's prefix,
// or the edge's natsgrant.EdgeInboxPrefix it actually used), the connection names the servers saw
// from it, Started, the harness's host clock read just before it started the process (host_before),
// and Lifetime, the lifetime it serves on /metrics, nil until the harness has read it.
type ProgramLifetime struct {
	ProgramGeneration
	MachineID           string
	InstanceID          string
	NATSUser            string
	AdditionalNATSUsers []string
	InboxPrefixes       []string
	ConnectionNames     []string
	Started             time.Time
	Lifetime            *ServedLifetime
}

// HarnessObserverIdentity is a harness identity, including its driver and census reader: a name,
// a NATS user and the inbox prefixes of its connections, none overlapping a program generation's.
type HarnessObserverIdentity struct {
	Name          string
	NATSUser      string
	InboxPrefixes []string
}

// ConnzRead is one server's /connz answer read with subs=1 and auth=true: the server id of its
// process, the time it answered and its connections. A read without auth=true, such as the
// spike's connz-subs.json, names no connection's user, and no connection of it is attributed.
type ConnzRead struct {
	ServerID    string            `json:"server_id"`
	Now         time.Time         `json:"now"`
	Connections []ConnzConnection `json:"connections"`
}

// ConnzConnection is one connection of a /connz read: the id the server gave it, the name its
// client set, the user it authenticated as (authorized_user, an nkey user's public key), when it
// connected and the subjects it subscribes.
type ConnzConnection struct {
	CID            uint64    `json:"cid"`
	Name           string    `json:"name"`
	AuthorizedUser string    `json:"authorized_user"`
	Start          time.Time `json:"start"`
	Subscriptions  []string  `json:"subscriptions_list"`
}

// ObservedConnection is a connection of a /connz read with the server process that listed it.
type ObservedConnection struct {
	ServerID string
	ConnzConnection
}

// subscribes is whether one of the connection's subscriptions takes a message on subject: a
// literal token equal, a `*` one token, a `>` the rest.
func (c ConnzConnection) subscribes(subject string) bool {
	tokens := strings.Split(subject, ".")
	for _, sub := range c.Subscriptions {
		if matchAPISubjectTokens(strings.Split(sub, "."), tokens) {
			return true
		}
	}
	return false
}

// ProgramLifetimes is the checked map of a run's measured generations and the harness's
// observers. It does not change once made; a read of a served lifetime makes a new one.
type ProgramLifetimes struct {
	generations []ProgramLifetime
	observers   []HarnessObserverIdentity
	// prefixes is every prefix, longest first, as jsapitap orders its own; owners gives each its
	// holder.
	prefixes []string
	owners   map[string]prefixOwner
	byUser   map[string]prefixOwner
}

// prefixOwner is the generation or the observer, by index, holding a prefix or a user; the
// other index is -1.
type prefixOwner struct {
	generation, observer int
}

// NewProgramLifetimes checks generations and observers and makes their map. Every generation
// needs a program, an instance id of one word (authInstanceID) and unique, a program and
// generation ordinal unique, a NATS user and at least one inbox prefix; every observer a name, a
// user and a prefix. No user and no prefix is held twice, by generations or observers. An
// observer's prefix neither contains a generation's prefix nor lies inside one. A prefix
// is literal tokens: neither empty nor ending in a dot, with no wildcard and no space, since a
// reply belongs to prefix P when it begins with P and a dot. A served lifetime needs its start,
// the host reading before the process started (Started) at or before that start, and an id no
// other generation serves: a restart never carries a lifetime's identity. Any failure returns no
// map and an error naming each.
func NewProgramLifetimes(generations []ProgramLifetime, observers []HarnessObserverIdentity) (*ProgramLifetimes, error) {
	m := &ProgramLifetimes{
		generations: make([]ProgramLifetime, len(generations)),
		observers:   make([]HarnessObserverIdentity, len(observers)),
		owners:      map[string]prefixOwner{},
		byUser:      map[string]prefixOwner{},
	}
	var problems []error
	fail := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}
	holder := func(o prefixOwner) string {
		if o.generation >= 0 {
			return "generation " + m.generations[o.generation].InstanceID
		}
		return "observer " + m.observers[o.observer].Name
	}
	claimUser := func(who string, o prefixOwner, user string) {
		if user == "" {
			fail("%s has no NATS user", who)
		} else if other, held := m.byUser[user]; held {
			fail("%s and %s both hold NATS user %q", holder(other), who, user)
		} else {
			m.byUser[user] = o
		}
	}
	claim := func(who string, o prefixOwner, user string, prefixes []string) {
		claimUser(who, o, user)
		if len(prefixes) == 0 {
			fail("%s has no inbox prefix", who)
		}
		for _, prefix := range prefixes {
			if !literalPrefix(prefix) {
				fail("%s's inbox prefix %q is not literal tokens", who, prefix)
				continue
			}
			if other, held := m.owners[prefix]; held {
				fail("%s and %s both hold inbox prefix %q", holder(other), who, prefix)
				continue
			}
			m.owners[prefix] = o
			m.prefixes = append(m.prefixes, prefix)
		}
	}
	instances := map[string]bool{}
	ordinals := map[ProgramGeneration]string{}
	lifetimes := map[string]string{}
	for i, g := range generations {
		g.AdditionalNATSUsers = slices.Clone(g.AdditionalNATSUsers)
		g.InboxPrefixes = slices.Clone(g.InboxPrefixes)
		g.ConnectionNames = slices.Clone(g.ConnectionNames)
		if g.Lifetime != nil {
			l := *g.Lifetime
			g.Lifetime = &l
		}
		m.generations[i] = g
		who := fmt.Sprintf("generation %q", g.InstanceID)
		switch {
		case !authInstanceID.MatchString(g.InstanceID):
			fail("%s: an instance id is one word of letters, digits and _.:-", who)
		case instances[g.InstanceID]:
			fail("%s is listed twice", who)
		}
		instances[g.InstanceID] = true
		if g.Program == "" {
			fail("%s has no program", who)
		} else if other, held := ordinals[g.ProgramGeneration]; held {
			fail("generations %q and %q are both generation %d of %s", other, g.InstanceID, g.Generation, g.Program)
		} else {
			ordinals[g.ProgramGeneration] = g.InstanceID
		}
		claim(who, prefixOwner{generation: i, observer: -1}, g.NATSUser, g.InboxPrefixes)
		for _, user := range g.AdditionalNATSUsers {
			if user == "" {
				fail("%s has an empty NATS user for an auxiliary client", who)
				continue
			}
			claimUser(who, prefixOwner{generation: i, observer: -1}, user)
		}
		if g.Lifetime == nil {
			continue
		}
		id := g.Lifetime.ID()
		switch {
		case g.Lifetime.Start.IsZero():
			fail("%s serves lifetime %s with no start", who, id)
		case g.Started.IsZero():
			fail("%s serves lifetime %s but has no host reading before its start", who, id)
		case g.Lifetime.Start.Before(g.Started):
			fail("%s serves lifetime %s started at %s, before the host reading %s taken before it started", who, id, g.Lifetime.Start.Format(time.RFC3339Nano), g.Started.Format(time.RFC3339Nano))
		}
		if other, held := lifetimes[id]; held {
			fail("generations %q and %q both serve lifetime %s", other, g.InstanceID, id)
		}
		lifetimes[id] = g.InstanceID
	}
	names := map[string]bool{}
	for i, o := range observers {
		o.InboxPrefixes = slices.Clone(o.InboxPrefixes)
		m.observers[i] = o
		who := fmt.Sprintf("observer %q", o.Name)
		if o.Name == "" || names[o.Name] {
			fail("%s: an observer needs a name of its own", who)
		}
		names[o.Name] = true
		claim(who, prefixOwner{generation: -1, observer: i}, o.NATSUser, o.InboxPrefixes)
		for _, prefix := range o.InboxPrefixes {
			for _, g := range m.generations {
				for _, generationPrefix := range g.InboxPrefixes {
					if strings.HasPrefix(prefix, generationPrefix+".") || strings.HasPrefix(generationPrefix, prefix+".") {
						fail("%s's inbox prefix %q and generation %q's inbox prefix %q lie one inside the other", who, prefix, g.InstanceID, generationPrefix)
					}
				}
			}
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("envoyload: the program lifetime map: %w", errors.Join(problems...))
	}
	slices.SortStableFunc(m.prefixes, func(a, b string) int { return len(b) - len(a) })
	return m, nil
}

// literalPrefix is whether prefix is one or more literal tokens.
func literalPrefix(prefix string) bool {
	if prefix == "" || strings.ContainsAny(prefix, " \t\r\n") {
		return false
	}
	for _, token := range strings.Split(prefix, ".") {
		if token == "" || token == "*" || token == ">" {
			return false
		}
	}
	return true
}

// Generations is every generation, in the order the map was made with, detached from the map.
func (m *ProgramLifetimes) Generations() []ProgramLifetime {
	out := make([]ProgramLifetime, len(m.generations))
	for i := range m.generations {
		out[i] = m.generation(i)
	}
	return out
}

// Observers is every observer, in the order the map was made with, detached from the map.
func (m *ProgramLifetimes) Observers() []HarnessObserverIdentity {
	out := make([]HarnessObserverIdentity, len(m.observers))
	for i, o := range m.observers {
		o.InboxPrefixes = slices.Clone(o.InboxPrefixes)
		out[i] = o
	}
	return out
}

// generation is generation i, detached from the map.
func (m *ProgramLifetimes) generation(i int) ProgramLifetime {
	g := m.generations[i]
	g.AdditionalNATSUsers = slices.Clone(g.AdditionalNATSUsers)
	g.InboxPrefixes = slices.Clone(g.InboxPrefixes)
	g.ConnectionNames = slices.Clone(g.ConnectionNames)
	if g.Lifetime != nil {
		l := *g.Lifetime
		g.Lifetime = &l
	}
	return g
}

// Prefixes is every generation's and observer's inbox prefix, longest first: the prefixes the
// request tap gives the jsapitap core.
func (m *ProgramLifetimes) Prefixes() []string {
	return slices.Clone(m.prefixes)
}

// GenerationPrefixes is every generation's inbox prefix, longest first.
func (m *ProgramLifetimes) GenerationPrefixes() []string {
	var out []string
	for _, prefix := range m.prefixes {
		if m.owners[prefix].generation >= 0 {
			out = append(out, prefix)
		}
	}
	return out
}

// ownerOfReply is the holder of the longest prefix that reply begins with, followed by a dot,
// as jsapitap gives a request its prefix, and that prefix.
func (m *ProgramLifetimes) ownerOfReply(reply string) (prefixOwner, string, bool) {
	for _, prefix := range m.prefixes {
		if len(reply) > len(prefix) && reply[len(prefix)] == '.' && strings.HasPrefix(reply, prefix) {
			return m.owners[prefix], prefix, true
		}
	}
	return prefixOwner{generation: -1, observer: -1}, "", false
}

// ByReply is the generation a reply subject belongs to, by the longest prefix it begins with
// followed by a dot, and that prefix. A reply under an observer's prefix, or under no prefix,
// belongs to no generation.
func (m *ProgramLifetimes) ByReply(reply string) (ProgramLifetime, string, bool) {
	owner, prefix, ok := m.ownerOfReply(reply)
	if !ok || owner.generation < 0 {
		return ProgramLifetime{}, "", false
	}
	return m.generation(owner.generation), prefix, true
}

// ByUser is the generation holding a NATS user. An observer's user belongs to no generation.
func (m *ProgramLifetimes) ByUser(user string) (ProgramLifetime, bool) {
	owner, ok := m.byUser[user]
	if !ok || owner.generation < 0 {
		return ProgramLifetime{}, false
	}
	return m.generation(owner.generation), true
}

// DenialPrograms maps every generation's primary and auxiliary users to its program and ordinal
// for AttributeDenials.
func (m *ProgramLifetimes) DenialPrograms() map[string]ProgramGeneration {
	out := make(map[string]ProgramGeneration, len(m.byUser))
	for user, owner := range m.byUser {
		if owner.generation >= 0 {
			out[user] = m.generations[owner.generation].ProgramGeneration
		}
	}
	return out
}

// BySubscriber is the generation of the connections that subscribe inbox in reads, each named by
// its user: the generation a request sent with that inbox as its reply belongs to when no prefix
// names it. An observer's connection is passed over, since an observer never absorbs a program's
// inbox. It is an error, naming each such connection, when a subscribing connection names no
// user (a read without auth=true) or a user that neither a generation nor an observer holds, and
// when no generation's connection or two generations' connections subscribe it. The connection
// returned is the first of the generation's that subscribes it, in the order of reads.
func (m *ProgramLifetimes) BySubscriber(inbox string, reads []ConnzRead) (ProgramLifetime, ObservedConnection, error) {
	i, c, err := m.subscriberOf(inbox, reads)
	if err != nil {
		return ProgramLifetime{}, ObservedConnection{}, err
	}
	return m.generation(i), c, nil
}

func (m *ProgramLifetimes) subscriberOf(inbox string, reads []ConnzRead) (int, ObservedConnection, error) {
	var problems []string
	found, generations := map[int]ObservedConnection{}, []int{}
	for _, read := range reads {
		for _, c := range read.Connections {
			if !c.subscribes(inbox) {
				continue
			}
			label := fmt.Sprintf("server %s connection cid %d (%q)", read.ServerID, c.CID, c.Name)
			owner, held := m.byUser[c.AuthorizedUser]
			switch {
			case c.AuthorizedUser == "":
				problems = append(problems, label+" names no NATS user: the /connz read was made without auth=true")
			case !held:
				problems = append(problems, fmt.Sprintf("%s is NATS user %q's, which no program generation or observer holds", label, c.AuthorizedUser))
			case owner.generation >= 0:
				if _, seen := found[owner.generation]; !seen {
					found[owner.generation] = ObservedConnection{ServerID: read.ServerID, ConnzConnection: c}
					generations = append(generations, owner.generation)
				}
			}
		}
	}
	switch {
	case len(problems) > 0:
		return -1, ObservedConnection{}, fmt.Errorf("the inbox %s: %s", inbox, strings.Join(problems, "; "))
	case len(generations) == 0:
		var observers []string
		for _, read := range reads {
			for _, c := range read.Connections {
				owner, held := m.byUser[c.AuthorizedUser]
				if held && owner.observer >= 0 && c.subscribes(inbox) {
					label := fmt.Sprintf("server %s connection cid %d (%q)", read.ServerID, c.CID, c.Name)
					if !slices.Contains(observers, label) {
						observers = append(observers, label)
					}
				}
			}
		}
		if len(observers) > 0 {
			return -1, ObservedConnection{}, fmt.Errorf("no connection of a program generation subscribes the inbox %s. Only harness observer connections subscribe: %s. A harness request needs its registered inbox prefix", inbox, strings.Join(observers, "; "))
		}
		return -1, ObservedConnection{}, fmt.Errorf("no connection of a program generation subscribes the inbox %s", inbox)
	case len(generations) > 1:
		names := make([]string, len(generations))
		for k, g := range generations {
			names[k] = m.generations[g].InstanceID
		}
		return -1, ObservedConnection{}, fmt.Errorf("connections of generations %s all subscribe the inbox %s", strings.Join(names, ", "), inbox)
	}
	return generations[0], found[generations[0]], nil
}
