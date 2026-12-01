package store

//ci:reads docs/site/src/content/docs/dispatch/running-dispatch.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check os.ReadFile under ../../../../..: each count of this package's pools in a sentence its entries name must equal the constant that decides it: store.LeasePoolSize, store.ConnectionsPerProcess and every pool of the sum (SharedPoolSize, backgroundPoolSize, livePoolSize, settlementsPoolSize, RoomsPoolSize, roomAppendsPoolSize, compactionPoolSize, textTreePoolSize, healthPoolSize, outboxPoolSize, horizonPoolSize, registryPoolSize, listenerConnections)
//ci:reads .dispatch/architecture/dispatch-store.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check os.ReadFile under ../../../../..: the budget, each pool's size, the listener connections and the LISTEN ones among them, and the lease pool's callers it states must equal the constants that decide them: store.ConnectionsPerProcess, every pool of the sum and leaseCallerConnections
//ci:reads packages/envoy/cmd/dispatch/README.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check and sumTerms os.ReadFile under ../../../../..: the pool table, the connection sum and the sentences around them, the lease pool's callers, the request pool's size in the DATABASE_URL entry and the background pool's in the sweep's share must equal the same constants

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/docnumbers"
)

// The counts of this package's pools that three documents state, each in a sentence an entry
// below names and held to the constant that decides it: each pool's size, from the request pool
// to the listeners, the lease pool's callers, the sum's own terms, the per-process total and the
// two-process ceiling. Three rounds of dispatch://INFRA-558 went to one class: a constant is
// raised, every test of both sides stays green because no test reads a sentence, and the number a
// person reads is left behind. These entries read those sentences, so the next raise fails here
// instead of in a person's reading. A count stated in a sentence no entry names is held by
// nothing, so a sentence that states one of these counts gets its entry in the same change.
//
// This header states no count of its own and names no line number. An earlier one did, said
// "three documents and two constants" of a registration that held far more, and was prose this
// very change had made false, which is the class inside the guard against the class. What the
// registration holds is the entries below and the terms sumTerms generates, and they say it
// better than a number here can.
//
// The reader is internal/docnumbers, which internal/dispatch/delivery and
// internal/dispatch/processes register their own constants and documents with in the same shape;
// what is here is the registration, and nothing else. Each entry names one sentence: the file, a
// pattern over docnumbers.Number, the constant that number must equal, and what the number is of.
// A word reads as readily as digits, since the site page spells several of its counts and
// .dispatch/architecture/dispatch-store.md spells the lease pool's callers and its LISTEN
// connections, a pattern that matches nothing fails too, and a match that reads the tail of a
// longer token is no match at all.
//
// One sentence of the site page is declined rather than registered, and this is where that is
// said. The listeners' breakdown is two sentences, "Four of them wait on Postgres notifications"
// and "The fifth sends the cursors". The first is registered below as the total less one. The
// second is not: "fifth" is an ordinal, which the reader writes no word for, and a raise of
// listenerConnections is caught by the first term and by the sentences that state the total, so
// the ordinal left alone costs that raise nothing.
//
// Keep it to the counts these three documents state of this package. A number another package
// owns belongs to that package's own registration (the heartbeat and the live window are
// internal/dispatch/processes'), and a number of something else - a migration version, a review
// round - belongs to no entry anywhere here.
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
			Number: LeasePoolSize,
			Says:   "the connections one server opens for the work it runs once across the servers"},
		{File: site, Pattern: `That is\s+` + number + `\s+connections for one server at its ceiling`,
			Number: ConnectionsPerProcess, Says: "the connections one server opens at its ceiling"},
		{File: readme, Pattern: `callers of the keyword fill's hold, ` + number,
			Number: leaseCallerConnections,
			Says:   "the lease pool's callers, one per leased name and per hold caller"},
		{File: readme, Pattern: `callers of the keyword fill's hold, \d+, and two spare, ` + number,
			Number: LeasePoolSize,
			Says:   "the lease pool's connections, its callers' and the two spare"},
		{File: readme, Pattern: `refuses to serve unless the reservations are exactly those ` + number + ` callers`,
			Number: leaseCallerConnections,
			Says:   "the reservations a server must hold before it serves"},
		{File: readme, Pattern: `= ` + number + ` connections to Postgres`,
			Number: ConnectionsPerProcess,
			Says:   "the sum of the counted pools and the listener connections"},
		{File: readme, Pattern: `at most ` + number + ` connections a process in all`,
			Number: ConnectionsPerProcess,
			Says:   "the connections a process opens, in the connection string's entry"},
		{File: readme, Pattern: `the request pool's ` + number + ` is ` + "`store.SharedPoolSize`",
			Number: SharedPoolSize,
			Says:   "the request pool's connections, in the connection string's entry"},
		// The sum's own terms, one entry each, are generated by sumTerms below from the
		// constants themselves, so no term of it is written here as a literal.
		{File: readme, Pattern: `\| Leases \(` + "`store.LeasePoolSize`" + `\) \| ` + number + ` \|`,
			Number: LeasePoolSize, Says: "the lease pool's row of the pool table"},
		{File: readme, Pattern: `at once \(` + "`store.LeaseCallers`" + `, ` + number + `\), and two spare`,
			Number: leaseCallerConnections, Says: "the lease pool's callers in its row of the pool table"},
		{File: readme, Pattern: `Two processes at their ceiling hold ` + number,
			Number: 2 * ConnectionsPerProcess, Says: "two processes at their ceiling"},
		{File: storeArch, Pattern: `one budget of ` + number + ` \(` + "`store.ConnectionsPerProcess`",
			Number: ConnectionsPerProcess, Says: "the connections one process opens"},
		{File: storeArch, Pattern: `leases ` + number + ` \(two spare`,
			Number: LeasePoolSize, Says: "the lease pool's connections, its callers' and the two spare"},
		{File: storeArch, Pattern: `per caller of the keyword fill's hold, ` + number,
			Number: leaseCallerConnections,
			Says:   "the lease pool's callers, one per leased name and per hold caller"},

		// The rest of the pool table, each row stating the constant beside its name, and the
		// site page's and the store's architecture note's enumerations of the same pools in
		// prose, where the site page spells some of the counts. One sentence in each document
		// for every pool, so a raise that moves one and not another fails here rather than in a
		// person's reading.
		{File: readme, Pattern: `\| Requests \(` + "`store.SharedPoolSize`" + `\) \| ` + number + ` \|`,
			Number: SharedPoolSize, Says: "the request pool's row of the pool table"},
		{File: site, Pattern: `up\s+to ` + number + ` connections for requests`,
			Number: SharedPoolSize, Says: "the connections one server opens for requests"},
		{File: storeArch, Pattern: `requests ` + number + `, background loops`,
			Number: SharedPoolSize, Says: "the request pool's connections"},
		{File: readme, Pattern: `\| Background \(` + "`backgroundPoolSize`" + `\) \| ` + number + ` \|`,
			Number: backgroundPoolSize, Says: "the background pool's row of the pool table"},
		{File: readme, Pattern: `the delivery sweep's resume \(at most [a-z]+ of the ` + number + ` at once\)`,
			Number: backgroundPoolSize, Says: "the background pool's connections the delivery sweep's resume takes a share of"},
		{File: site, Pattern: number + ` for its background work`,
			Number: backgroundPoolSize, Says: "the connections for background work"},
		{File: storeArch, Pattern: `background loops ` + number + `, live-update readers`,
			Number: backgroundPoolSize, Says: "the background pool's connections"},
		{File: readme, Pattern: `\| Live \(` + "`livePoolSize`" + `\) \| ` + number + ` \|`,
			Number: livePoolSize, Says: "the live pool's row of the pool table"},
		{File: site, Pattern: number + ` for reading the live updates`,
			Number: livePoolSize, Says: "the connections for the live readers"},
		{File: storeArch, Pattern: `live-update readers ` + number + `, settlements`,
			Number: livePoolSize, Says: "the live pool's connections"},
		{File: readme, Pattern: `\| Settlements \(` + "`settlementsPoolSize`" + `\) \| ` + number + ` \|`,
			Number: settlementsPoolSize, Says: "the settlements pool's row of the pool table"},
		{File: site, Pattern: number + ` for\s+settling documents`,
			Number: settlementsPoolSize, Says: "the connections for settling documents"},
		{File: storeArch, Pattern: `settlements ` + number + `, document loads`,
			Number: settlementsPoolSize, Says: "the settlements pool's connections"},
		{File: readme, Pattern: `\| Display tree fill \(` + "`textTreePoolSize`" + `\) \| ` + number + ` \|`,
			Number: textTreePoolSize, Says: "the display tree fill's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for the background fill of documents'`,
			Number: textTreePoolSize, Says: "the connections for the display tree fill"},
		{File: storeArch, Pattern: `the display tree fill ` + number + `, the event log's safe horizon`,
			Number: textTreePoolSize, Says: "the display tree fill's connections"},
		{File: readme, Pattern: `\| Room appends \(` + "`roomAppendsPoolSize`" + `\) \| ` + number + ` \|`,
			Number: roomAppendsPoolSize, Says: "the room-appends pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for saving what people type in documents`,
			Number: roomAppendsPoolSize, Says: "the connections for saving what people type"},
		{File: storeArch, Pattern: `the document rooms' appends ` + number + `, document compactions`,
			Number: roomAppendsPoolSize, Says: "the room-appends pool's connections"},
		{File: readme, Pattern: `\| Rooms \(` + "`RoomsPoolSize`" + `\) \| ` + number + ` \|`,
			Number: RoomsPoolSize, Says: "the rooms pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for loading\s+documents`,
			Number: RoomsPoolSize, Says: "the connections for loading documents"},
		{File: storeArch, Pattern: `document loads ` + number + `, the document rooms' appends`,
			Number: RoomsPoolSize, Says: "the rooms pool's connections"},
		{File: readme, Pattern: `\| Compaction \(` + "`compactionPoolSize`" + `\) \| ` + number + ` \|`,
			Number: compactionPoolSize, Says: "the compaction pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for compacting documents`,
			Number: compactionPoolSize, Says: "the connections for compacting documents"},
		{File: storeArch, Pattern: `document compactions ` + number + `, the display tree fill`,
			Number: compactionPoolSize, Says: "the compaction pool's connections"},
		{File: readme, Pattern: `\| Health \(` + "`healthPoolSize`" + `\) \| ` + number + ` \|`,
			Number: healthPoolSize, Says: "the health pool's row of the pool table"},
		{File: site, Pattern: number + ` for the health check`,
			Number: healthPoolSize, Says: "the connection for the health check"},
		{File: storeArch, Pattern: `the health probe ` + number + `, the outbox`,
			Number: healthPoolSize, Says: "the health pool's connection"},
		{File: readme, Pattern: `\| Outbox \(` + "`outboxPoolSize`" + `\) \| ` + number + ` \|`,
			Number: outboxPoolSize, Says: "the outbox pool's row of the pool table"},
		{File: site, Pattern: `for the health check, ` + number + ` for publishing`,
			Number: outboxPoolSize, Says: "the connections for publishing notifications"},
		{File: storeArch, Pattern: `the outbox ` + number + `, the server process registry`,
			Number: outboxPoolSize, Says: "the outbox pool's connections"},
		{File: readme, Pattern: `\| Horizon \(` + "`horizonPoolSize`" + `\) \| ` + number + ` \|`,
			Number: horizonPoolSize, Says: "the horizon pool's row of the pool table"},
		{File: site, Pattern: `up to ` + number + ` for reading where the event log is safe`,
			Number: horizonPoolSize, Says: "the connections for reading the event horizon"},
		{File: storeArch, Pattern: `the event log's safe horizon ` + number + `, the health probe`,
			Number: horizonPoolSize, Says: "the horizon pool's connections"},
		{File: readme, Pattern: `\| Registry \(` + "`registryPoolSize`" + `\) \| ` + number + ` \|`,
			Number: registryPoolSize, Says: "the registry pool's row of the pool table"},
		{File: site, Pattern: `and ` + number + ` for its entry in the list of running servers`,
			Number: registryPoolSize, Says: "the connection for its entry in the registry"},
		{File: storeArch, Pattern: `the server process registry ` + number + `, `,
			Number: registryPoolSize, Says: "the registry pool's connection"},
		{File: readme, Pattern: `\| Listeners \(` + "`listenerConnections`" + `\) \| ` + number + ` \|`,
			Number: listenerConnections, Says: "the listeners' row of the pool table"},
		{File: readme, Pattern: `up to ` + number + ` Postgres connections per process outside the request pool`,
			Number: listenerConnections, Says: "the listeners a process holds outside the request pool"},
		{File: site, Pattern: `holds up to ` + number + ` more open for as long as it runs`,
			Number: listenerConnections, Says: "the listeners a server holds for as long as it runs"},
		{File: storeArch, Pattern: `, ` + number + ` listener connections and leases`,
			Number: listenerConnections, Says: "the listener connections a process may hold at once"},
		// The breakdown of that total, one level down: the listeners that wait on a Postgres
		// notification are every one of them but the cursor sender, so this term is the total
		// less one and a raise leaves it false unless it is read here. The site page's sentence
		// beside it, "The fifth sends the cursors", is declined in the header above.
		{File: site, Pattern: number + ` of them wait on Postgres notifications`,
			Number: listenerConnections - 1,
			Says:   "the listeners that wait on a Postgres notification, the total less the cursor sender"},
		{File: storeArch, Pattern: number + ` of the listener connections ` + "`LISTEN`",
			Number: listenerConnections - 1,
			Says:   "the listener connections that LISTEN, the total less the NOTIFY sender"},
	}...)
	docnumbers.Check(t, root, stated)
}

// sumTerms is one entry per term of the README's connection sum, "opens at most 48 + 6 + 4 + 4 +
// 32 + 8 + 4 + 2 + 2 + 1 + 2 + 2 + 1 + 5 = 121 connections to Postgres", generated from the pools
// themselves: the terms in the order the sum writes them, each entry anchored by the terms before
// it, which are written from the constants too. Nothing of the sum is a literal here, so the day a
// pool moves the entry moves with it and the sentence is held to the new value rather than to the
// old one.
//
// How many terms the sum has is read from the document rather than from the loop below, because
// a guard whose expectation and whose observation come from one source cannot fail: a term added
// to the README and not to this list would leave the sum unread while every other row passed,
// which is the quietest way a guard stops guarding.
func sumTerms(t *testing.T, root, readme, number string) []docnumbers.Stated {
	t.Helper()
	terms := []struct {
		value int
		says  string
	}{
		{SharedPoolSize, "the request pool"},
		{backgroundPoolSize, "the background pool"},
		{livePoolSize, "the live pool"},
		{settlementsPoolSize, "the settlements pool"},
		{LeasePoolSize, "the lease pool"},
		{roomAppendsPoolSize, "the room-appends pool"},
		{RoomsPoolSize, "the rooms pool"},
		{compactionPoolSize, "the compaction pool"},
		{textTreePoolSize, "the display tree fill's pool"},
		{healthPoolSize, "the health pool"},
		{outboxPoolSize, "the outbox pool"},
		{horizonPoolSize, "the horizon pool"},
		{registryPoolSize, "the registry pool"},
		{listenerConnections, "the listener connections"},
	}
	stated := make([]docnumbers.Stated, 0, len(terms))
	prefix := `opens at most `
	for index, term := range terms {
		stated = append(stated, docnumbers.Stated{
			File: readme, Pattern: prefix + number, Number: term.value,
			Says: "the term of the connection sum that states " + term.says,
		})
		prefix += strconv.Itoa(term.value)
		if index < len(terms)-1 {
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
	if got := len(strings.Split(written[1], " + ")); got != len(terms) {
		t.Fatalf("%s writes a sum of %d terms (%s) and this registers %d: a term added to the "+
			"document and not to this list would go unread", readme, got, written[1], len(terms))
	}
	return stated
}
