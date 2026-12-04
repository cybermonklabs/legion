package testlimits

//ci:reads docs/site/src/content/docs/dispatch/running-dispatch.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check under ../../../../..: the connection counts it states of a server's purpose pools, its listeners and its ceiling must equal the constants their packages declare and ConnectionsPerProcess
//ci:reads .dispatch/architecture/dispatch-store.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check under ../../../../..: the lease pool's count, which that document states in words, must equal duty.LeasePoolSize
//ci:reads packages/envoy/cmd/dispatch/README.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check and sumTerms os.ReadFile under ../../../../..: the pool table and connection sum it states must equal the same constants

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/docnumbers"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// connectionTerm is one term of a server process's connection count: a pool's size, or the
// listeners it holds, with the package that declares it and what the document sum calls it.
type connectionTerm struct {
	value    int
	declared string
	says     string
}

// connectionTerms is every term of ConnectionsPerProcess, in the order the README's sum writes
// them: the shared pool, each purpose pool by the package that declares it, the registry's own
// pool, and the listeners. A purpose pool, a size or a listener added to the server is a term
// added here, to ConnectionsPerProcess and to the documents together, or one of the tests below
// fails by name.
var connectionTerms = []connectionTerm{
	{store.SharedPoolSize, "store.SharedPoolSize", "the shared pool"},
	{duty.LeasePoolSize, "duty.LeasePoolSize", "the lease pool"},
	{docs.RoomAppendsPoolSize, "docs.RoomAppendsPoolSize", "the room-appends pool"},
	{docs.RoomsPoolSize, "docs.RoomsPoolSize", "the rooms pool"},
	{docs.CompactionPoolSize, "docs.CompactionPoolSize", "the compaction pool"},
	{texttreefill.PoolSize, "texttreefill.PoolSize", "the display tree fill's pool"},
	{processes.HealthPoolSize, "processes.HealthPoolSize", "the health pool"},
	{outbox.PoolSize, "outbox.PoolSize", "the outbox pool"},
	{events.HorizonPoolSize, "events.HorizonPoolSize", "the horizon pool"},
	{processes.RegistryPoolSize, "processes.RegistryPoolSize", "the registry pool"},
	{pglisten.ListenerConnections, "pglisten.ListenerConnections", "the permanent listeners"},
}

// The server's connection count is the sum of what each pool's user declares: the shared pool's
// size, each purpose pool's Size as its Purpose declares it, the registry's own pool and the
// listeners. Each Purpose is held to the size constant beside it, so a pool whose declaration
// changes without its size, or the reverse, fails here, and the sum of the terms is held to
// ConnectionsPerProcess, which is 124 at this writing.
func TestDeclaredPurposePoolsSumToConnectionsPerProcess(t *testing.T) {
	t.Parallel()
	for _, purpose := range []struct {
		declared string
		spec     store.Purpose
		size     int
	}{
		{"docs.RoomsPurpose", docs.RoomsPurpose, docs.RoomsPoolSize},
		{"docs.RoomAppendsPurpose", docs.RoomAppendsPurpose, docs.RoomAppendsPoolSize},
		{"docs.CompactionPurpose", docs.CompactionPurpose, docs.CompactionPoolSize},
		{"processes.HealthPurpose", processes.HealthPurpose, processes.HealthPoolSize},
		{"outbox.PoolPurpose", outbox.PoolPurpose, outbox.PoolSize},
		{"texttreefill.PoolPurpose", texttreefill.PoolPurpose, texttreefill.PoolSize},
		{"events.HorizonPurpose", events.HorizonPurpose, events.HorizonPoolSize},
	} {
		if int(purpose.spec.Size) != purpose.size {
			t.Errorf("%s declares a pool of %d connections, and the size beside it counts %d", purpose.declared, purpose.spec.Size, purpose.size)
		}
	}
	sum := 0
	for _, term := range connectionTerms {
		sum += term.value
	}
	if sum != ConnectionsPerProcess {
		t.Errorf("the declared pools and listeners sum to %d connections and ConnectionsPerProcess is %d: a term of one is missing from the other", sum, ConnectionsPerProcess)
	}
	if ConnectionsPerProcess != 124 {
		t.Errorf("ConnectionsPerProcess = %d, want 124: a change of the server's connection count is checked against the database's max_connections and the deployments' rolls (store.SharedPoolSize), then written here", ConnectionsPerProcess)
	}
}

// Every count the three documents of the connection-count check state of the server's purpose
// pools, its listeners and its ceiling, held to the constant that decides it, with the README sum's
// own terms, the per-process total and the two-process ceiling beside them. The shared pool's own
// counts are store's registration (store's TestTheDocumentsStateTheCountsThisPackageHolds). Three
// rounds of dispatch://INFRA-558 went to one class: a constant is raised, every test of both sides
// stays green because no test reads a sentence, and the number a person reads is left behind. These
// entries read those sentences, so the next raise fails here instead of in a person's reading.
//
// The reader is internal/docnumbers; each entry names one sentence: the file, a pattern over
// docnumbers.Number, the constant that number must equal, and what the number is of. A word reads
// as readily as digits, since the site page spells several of its counts and
// .dispatch/architecture/dispatch-store.md spells the lease pool's, a pattern that matches nothing
// fails too, and a match that reads the tail of a longer token is no match at all.
//
// One sentence of the site page is declined rather than registered, and this is where that is
// said. The listeners' breakdown is two sentences, "Four of them wait on Postgres notifications"
// and "The fifth sends the cursors". The first is registered below as the total less one. The
// second is not: "fifth" is an ordinal, which the reader writes no word for, and a raise of
// pglisten.ListenerConnections is caught by the first term and by the sentences that state the
// total, so the ordinal left alone costs that raise nothing.
func TestTheDocumentsStateTheCountsThisPackageHolds(t *testing.T) {
	t.Parallel()
	const (
		site      = "docs/site/src/content/docs/dispatch/running-dispatch.md"
		readme    = "packages/envoy/cmd/dispatch/README.md"
		storeArch = ".dispatch/architecture/dispatch-store.md"
	)
	number := docnumbers.Number
	root := filepath.Join("..", "..", "..", "..", "..")
	stated := sumTerms(t, root, readme, number)
	stated = append(stated, []docnumbers.Stated{
		{File: site, Pattern: `up to ` + number + ` for the work it runs once across the servers`,
			Number: duty.LeasePoolSize,
			Says:   "the connections one server opens for the work it runs once across the servers"},
		{File: site, Pattern: `That is\s+` + number + `\s+connections for one server at its ceiling`,
			Number: ConnectionsPerProcess, Says: "the connections one server opens at its ceiling"},
		{File: readme, Pattern: `callers of the keyword fill's hold, ` + number,
			Number: duty.LeasePoolSize,
			Says:   "the lease pool's connections, one per leased name and per hold caller"},
		{File: readme, Pattern: `= ` + number + ` connections to Postgres`,
			Number: ConnectionsPerProcess,
			Says:   "the sum of the counted pools and the permanent listeners"},
		{File: readme, Pattern: `Two processes at their ceiling hold ` + number,
			Number: 2 * ConnectionsPerProcess, Says: "two processes at their ceiling"},
		{File: storeArch, Pattern: `per caller of the keyword fill's hold, ` + number,
			Number: duty.LeasePoolSize,
			Says:   "the lease pool's connections, one per leased name and per hold caller"},

		// The pool table, each row stating the constant beside its name, and the site page's
		// enumeration of the same pools in prose, where four of the counts are spelled. One
		// sentence each way for every pool, so a raise that moves one and not the other fails
		// here rather than in a person's reading.
		{File: readme, Pattern: `\| Leases \(` + "`duty.LeasePoolSize`" + `\) \| ` + number + ` \|`,
			Number: duty.LeasePoolSize, Says: "the lease pool's row of the pool table"},
		{File: readme, Pattern: `\| Room appends \(` + "`docs.RoomAppendsPoolSize`" + `\) \| ` + number + ` \|`,
			Number: docs.RoomAppendsPoolSize, Says: "the room-appends pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for saving what people type in documents`,
			Number: docs.RoomAppendsPoolSize, Says: "the connections for saving what people type"},
		{File: readme, Pattern: `\| Rooms \(` + "`docs.RoomsPoolSize`" + `\) \| ` + number + ` \|`,
			Number: docs.RoomsPoolSize, Says: "the rooms pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for loading\s+documents`,
			Number: docs.RoomsPoolSize, Says: "the connections for loading documents"},
		{File: readme, Pattern: `\| Compaction \(` + "`docs.CompactionPoolSize`" + `\) \| ` + number + ` \|`,
			Number: docs.CompactionPoolSize, Says: "the compaction pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for compacting documents`,
			Number: docs.CompactionPoolSize, Says: "the connections for compacting documents"},
		{File: readme, Pattern: `\| Display tree fill \(` + "`texttreefill.PoolSize`" + `\) \| ` + number + ` \|`,
			Number: texttreefill.PoolSize, Says: "the display tree fill pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for the background fill of documents'\s+display trees`,
			Number: texttreefill.PoolSize, Says: "the connections for the background fill of display trees"},
		{File: readme, Pattern: `\| Health \(` + "`processes.HealthPoolSize`" + `\) \| ` + number + ` \|`,
			Number: processes.HealthPoolSize, Says: "the health pool's row of the pool table"},
		{File: site, Pattern: number + ` for the health check`,
			Number: processes.HealthPoolSize, Says: "the connection for the health check"},
		{File: readme, Pattern: `\| Outbox \(` + "`outbox.PoolSize`" + `\) \| ` + number + ` \|`,
			Number: outbox.PoolSize, Says: "the outbox pool's row of the pool table"},
		{File: site, Pattern: `for the health check, ` + number + ` for publishing`,
			Number: outbox.PoolSize, Says: "the connections for publishing notifications"},
		{File: readme, Pattern: `\| Horizon \(` + "`events.HorizonPoolSize`" + `\) \| ` + number + ` \|`,
			Number: events.HorizonPoolSize, Says: "the horizon pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for reading where the event log is safe`,
			Number: events.HorizonPoolSize, Says: "the connections for reading the event horizon"},
		{File: readme, Pattern: `\| Registry \(` + "`processes.RegistryPoolSize`" + `\) \| ` + number + ` \|`,
			Number: processes.RegistryPoolSize, Says: "the registry pool's row of the pool table"},
		{File: site, Pattern: `and ` + number + ` for its entry in the list of running servers`,
			Number: processes.RegistryPoolSize, Says: "the connection for its entry in the registry"},
		{File: readme, Pattern: `\| Listeners \(` + "`pglisten.ListenerConnections`" + `\) \| ` + number + ` \|`,
			Number: pglisten.ListenerConnections, Says: "the listeners' row of the pool table"},
		{File: readme, Pattern: `up to ` + number + ` Postgres connections per process outside the shared pool`,
			Number: pglisten.ListenerConnections, Says: "the listeners a process holds outside the shared pool"},
		{File: site, Pattern: `holds up to ` + number + ` more open for as long as it runs`,
			Number: pglisten.ListenerConnections, Says: "the listeners a server holds for as long as it runs"},
		// The breakdown of that total, one level down: the listeners that wait on a Postgres
		// notification are every one of them but the cursor sender, so this term is the total
		// less one and a raise leaves it false unless it is read here. The sentence beside it,
		// "The fifth sends the cursors", is declined in the header above.
		{File: site, Pattern: number + ` of them wait on Postgres notifications`,
			Number: pglisten.ListenerConnections - 1,
			Says:   "the listeners that wait on a Postgres notification, the total less the cursor sender"},
	}...)
	docnumbers.Check(t, root, stated)
}

// sumTerms is one entry per term of the README's connection sum, "opens at most ... connections to
// Postgres", generated from the declared constants themselves (connectionTerms): the terms in the
// order the sum writes them, each entry anchored by the terms before it, which are written from the
// constants too. Nothing of the sum is a literal here, so the day a pool moves the entry moves with
// it and the sentence is held to the new value rather than to the old one.
//
// How many terms the sum has is read from the document rather than from the loop below, because
// a guard whose expectation and whose observation come from one source cannot fail: a term added
// to the README and not to this list would leave the sum unread while every other row passed,
// which is the quietest way a guard stops guarding.
func sumTerms(t *testing.T, root, readme, number string) []docnumbers.Stated {
	t.Helper()
	stated := make([]docnumbers.Stated, 0, len(connectionTerms))
	prefix := `opens at most `
	for index, term := range connectionTerms {
		stated = append(stated, docnumbers.Stated{
			File: readme, Pattern: prefix + number, Number: term.value,
			Says: "the term of the connection sum that states " + term.says + " (" + term.declared + ")",
		})
		prefix += strconv.Itoa(term.value)
		if index < len(connectionTerms)-1 {
			prefix += ` \+ `
		}
	}
	// How many terms the DOCUMENT writes, read from the document rather than from the loop above:
	// comparing the entries with the slice they came from compares a count with itself and cannot
	// fail, while a term added to the sum and not to this list would leave that term unread and
	// every row still green. This reads the sum as the README writes it and fails when the two
	// disagree, in either direction.
	body, err := os.ReadFile(filepath.Join(root, readme))
	if err != nil {
		t.Fatalf("read %s: %v", readme, err)
	}
	written := regexp.MustCompile(`opens at most ((?:\d+ \+ )+\d+) =`).FindStringSubmatch(string(body))
	if written == nil {
		t.Fatalf("%s states no connection sum this row can read, so its terms are unchecked", readme)
	}
	if got := len(strings.Split(written[1], " + ")); got != len(connectionTerms) {
		t.Fatalf("%s writes a sum of %d terms (%s) and this registers %d: a term added to the "+
			"document and not to this list would go unread", readme, got, written[1], len(connectionTerms))
	}
	return stated
}
