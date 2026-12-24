package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/natsgrant"
)

// allows reports whether p's publish allow list admits subject, as nats-server matches a literal
// subject against an entry (routing.Match).
func allows(p natsgrant.Permissions, subject string) bool {
	return slices.ContainsFunc(p.Publish, func(entry string) bool { return routing.Match(entry, subject) })
}

const (
	exampleMachine = "example-dispatch"
	ownGen         = "GenNowA1b2C3d4E5f6G7h8"
	oldGen         = "GenOldA1b2C3d4E5f6G7h8"
	otherGen       = "GenElseA1b2C3d4E5f6G7h"
)

func consumerCall(call, name string) string {
	return "$JS.API.CONSUMER." + call + "." + bus.Stream + "." + name
}

func consumerCreate(name string) string {
	return consumerCall("CREATE", name) + ".notifications.github.example"
}

func consumerAck(name string) string {
	return "$JS.ACK." + bus.Stream + "." + name + ".1.7.7.1700000000000000000.0"
}

// A Dispatch connection's name is read as the intake it asks for only in the three shapes Dispatch
// names its own connections, for one of Dispatch's three durables and generation tokens of letters
// and digits alone. Any other name, Dispatch's fixed-mode intakes' and its publisher's included,
// asks for nothing, so a name can never widen the grant past Dispatch's own three durables.
func TestADispatchConnectionNameIsReadAsTheIntakeItNames(t *testing.T) {
	for name, want := range map[string]natsgrant.DispatchIntake{
		natsgrant.DispatchIntakeConnection(bus.DispatchDeliveryDurable, ownGen, ""):        {Logical: bus.DispatchDeliveryDurable, Generation: ownGen},
		natsgrant.DispatchIntakeConnection(bus.DispatchJobDurable, ownGen, oldGen):         {Logical: bus.DispatchJobDurable, Generation: ownGen, Old: oldGen},
		natsgrant.DispatchCleanupConnection(bus.DispatchDeliveryDurable, oldGen):           {Logical: bus.DispatchDeliveryDurable, Generation: oldGen, Cleanup: true},
		natsgrant.DispatchIntakeConnection(bus.DispatchLegionStateDurable, ownGen, oldGen): {Logical: bus.DispatchLegionStateDurable, Generation: ownGen, Old: oldGen},
		natsgrant.DispatchCleanupConnection(bus.DispatchLegionStateDurable, oldGen):        {Logical: bus.DispatchLegionStateDurable, Generation: oldGen, Cleanup: true},
		"dispatch-intake/delivery-events/" + ownGen:                                        {Logical: bus.DispatchDeliveryDurable, Generation: ownGen},
		"dispatch-intake/delivery-jobs/" + ownGen + "/" + oldGen:                           {Logical: bus.DispatchJobDurable, Generation: ownGen, Old: oldGen},
		"dispatch-cleanup/delivery-jobs/" + oldGen:                                         {Logical: bus.DispatchJobDurable, Generation: oldGen, Cleanup: true},
		"dispatch-intake/legion-state-events/" + ownGen:                                    {Logical: bus.DispatchLegionStateDurable, Generation: ownGen},
		"dispatch-cleanup/legion-state-events/" + oldGen:                                   {Logical: bus.DispatchLegionStateDurable, Generation: oldGen, Cleanup: true},
		"dispatch-intake":                  {},
		"dispatch-job-intake":              {},
		"dispatch-legion-intake":           {},
		"dispatch":                         {},
		"":                                 {},
		"dispatch-intake/delivery-events":  {},
		"dispatch-intake/delivery-events/": {},
		"dispatch-intake/delivery-events/" + ownGen + "/":                                  {},
		"dispatch-intake/delivery-events/" + ownGen + "/" + oldGen + "/" + otherGen:        {},
		"dispatch-cleanup/delivery-events/" + ownGen + "/" + oldGen:                        {},
		"dispatch-intake/listener-m2/" + ownGen:                                            {},
		"dispatch-intake/legion-go-p-github/" + ownGen:                                     {},
		"dispatch-intake/s-x/" + ownGen:                                                    {},
		"dispatch-intake/delivery-events/*":                                                {},
		"dispatch-intake/delivery-events/>":                                                {},
		"dispatch-intake/delivery-events/a.b":                                              {},
		"dispatch-intake/delivery-events/a b":                                              {},
		"dispatch-intake/delivery-events/a~b":                                              {},
		"dispatch-intake/delivery-events/" + ownGen + "/" + ownGen:                         {},
		"dispatch-intake/delivery-events/" + strings.Repeat("a", 65):                       {},
		"other-intake/delivery-events/" + ownGen:                                           {},
		"dispatch-intake/delivery-events/" + ownGen + " dispatch-cleanup/delivery-jobs/":   {},
		natsgrant.ListenerIntakeConnection(exampleMachine, ownGen, oldGen):                 {ListenerMachine: exampleMachine, Generation: ownGen, Old: oldGen},
		"listener-intake/" + exampleMachine + "/" + ownGen:                                 {ListenerMachine: exampleMachine, Generation: ownGen},
		"listener-intake//" + ownGen:                                                       {},
		"listener-intake/" + exampleMachine + "/" + ownGen + "/" + ownGen:                  {},
		"listener-intake/" + exampleMachine + "/*":                                         {},
		"listener-intake/" + exampleMachine + "/" + ownGen + "/" + oldGen + "/" + otherGen: {},
		natsgrant.ListenerCleanupConnection(exampleMachine, ownGen):                        {ListenerMachine: exampleMachine, Generation: ownGen, Cleanup: true},
		"listener-cleanup/" + exampleMachine + "/" + ownGen + "/" + oldGen:                 {},
		"listener-cleanup//" + ownGen:                                                      {},
	} {
		require.Equal(t, want, natsgrant.ParseDispatchConnection(name), "connection name %q", name)
	}
}

// A deployed build names every connection `<name> legion@<commit>` (bus.connectionName), and a
// listener of a private hub `… privacy-required` after it, and the auth service reads the name as
// the client sent it: such a name asks for the intake its first word names. Any other trailing word,
// a build that is not 40 hexadecimal characters among them, still asks for nothing.
func TestADeployedBuildsConnectionNameIsReadAsTheIntakeItsFirstWordNames(t *testing.T) {
	build := " legion@" + strings.Repeat("0123456789", 4)
	intake := natsgrant.DispatchIntakeConnection(bus.DispatchLegionStateDurable, ownGen, oldGen)
	want := natsgrant.DispatchIntake{Logical: bus.DispatchLegionStateDurable, Generation: ownGen, Old: oldGen}
	listener := natsgrant.ListenerIntakeConnection(exampleMachine, ownGen, "")
	for name, want := range map[string]natsgrant.DispatchIntake{
		intake + build: want,
		intake + build + bus.PrivacyRequiredSuffix: want,
		intake + bus.PrivacyRequiredSuffix:         want,
		listener + build:                           {ListenerMachine: exampleMachine, Generation: ownGen},
		natsgrant.DispatchCleanupConnection(bus.DispatchJobDurable, oldGen) + build: {Logical: bus.DispatchJobDurable, Generation: oldGen, Cleanup: true},
		intake + " legion@0123":                       {},
		intake + " legion@" + strings.Repeat("g", 40): {},
		intake + build + " " + natsgrant.DispatchCleanupConnection(bus.DispatchJobDurable, oldGen): {},
		intake + " " + natsgrant.DispatchCleanupConnection(bus.DispatchJobDurable, oldGen):         {},
		intake + build + build: {},
		build:                  {},
	} {
		require.Equal(t, want, natsgrant.ParseDispatchConnection(name), "connection name %q", name)
	}
}

// The grant rows of an intake connection named for one generation and the one it replaces, for
// each of Dispatch's durables: it creates, reads and acknowledges its own generation and reads and
// deletes the old one, and nothing else of any consumer the fixed grant does not already reach,
// another of Dispatch's durables' generations included. Its own listener durable is still its own,
// and the fixed names stay until their rights are revoked separately.
func TestAnIntakeConnectionIsGrantedItsOwnGenerationsExactly(t *testing.T) {
	durables := natsgrant.DispatchDurables()
	for i, logical := range durables {
		t.Run(logical, func(t *testing.T) {
			anIntakeConnectionIsGrantedItsOwnGenerationsExactly(t, logical, durables[(i+1)%len(durables)])
		})
	}
}

func anIntakeConnectionIsGrantedItsOwnGenerationsExactly(t *testing.T, logical, another string) {
	own, old, other := logical+"~"+ownGen, logical+"~"+oldGen, logical+"~"+otherGen
	grant := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection(natsgrant.DispatchIntakeConnection(logical, ownGen, oldGen)))
	for subject, want := range map[string]bool{
		consumerCreate(own):                                       true,
		consumerCall("CREATE", own):                              logical == bus.DispatchDeliveryDurable,
		consumerCall("INFO", own):                                 true,
		consumerAck(own):                                          true,
		consumerCall("INFO", old):                                 true,
		consumerCall("DELETE", old):                               true,
		consumerCall("DELETE", own):                               false,
		consumerCreate(old):                                       false,
		consumerCall("CREATE", old):                              false,
		consumerAck(old):                                          false,
		consumerCreate(other):                                     false,
		consumerCall("CREATE", other):                            false,
		consumerCall("INFO", other):                               false,
		consumerCall("DELETE", other):                             false,
		consumerAck(other):                                        false,
		consumerCreate("s-x"):                                     false,
		consumerCall("INFO", "s-x"):                               false,
		consumerCall("DELETE", "s-x"):                             false,
		consumerCreate("listener-m2"):                             false,
		consumerCall("INFO", "listener-m2"):                       false,
		consumerCreate("legion-go-p-github"):                      false,
		consumerCall("INFO", "legion-go-p-github"):                false,
		consumerAck("legion-go-p-github"):                         false,
		consumerCall("INFO", bus.ListenerDurable(exampleMachine)): true,
		consumerCall("CREATE", bus.ListenerDurable(exampleMachine)) + ".notifications.>": false,
		consumerCall("CREATE", bus.ListenerDurable(exampleMachine)):                      true,
		consumerCreate(another + "~" + ownGen):                                           false,
		consumerCall("CREATE", another+"~"+ownGen):                                       false,
		consumerCreate(logical):                                                          true,
		consumerCall("DELETE", logical):                                                  true,
	} {
		require.Equal(t, want, allows(grant, subject), "%s for an intake of %s over %s", subject, ownGen, oldGen)
	}
	// Control: the same rows under Dispatch's fixed grant, with no intake, refuse every fresh name.
	fixed := natsgrant.Dispatch(exampleMachine, natsgrant.DispatchIntake{})
	for _, subject := range []string{consumerCall("CREATE", own), consumerCreate(own), consumerCall("INFO", own), consumerAck(own), consumerCall("DELETE", old)} {
		require.False(t, allows(fixed, subject), "the fixed grant admits %s", subject)
	}
	require.Equal(t, fixed.Publish, grant.Publish[:len(fixed.Publish)], "an intake's grant is the fixed grant followed by its own entries")
	require.Equal(t, fixed.Subscribe, grant.Subscribe)
}

// A cleanup connection reads and deletes its one generation and nothing more of the fresh names,
// for each of Dispatch's durables: it creates nothing and acknowledges nothing, and reaches no
// generation of another of Dispatch's durables.
func TestACleanupConnectionReadsAndDeletesItsOneGeneration(t *testing.T) {
	durables := natsgrant.DispatchDurables()
	for i, logical := range durables {
		t.Run(logical, func(t *testing.T) {
			aCleanupConnectionReadsAndDeletesItsOneGeneration(t, logical, durables[(i+1)%len(durables)])
		})
	}
}

func aCleanupConnectionReadsAndDeletesItsOneGeneration(t *testing.T, logical, another string) {
	gone, other := logical+"~"+oldGen, logical+"~"+otherGen
	grant := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection(natsgrant.DispatchCleanupConnection(logical, oldGen)))
	for subject, want := range map[string]bool{
		consumerCall("INFO", gone):                 true,
		consumerCall("DELETE", gone):               true,
		consumerCreate(gone):                       false,
		consumerCall("CREATE", gone):              false,
		consumerAck(gone):                          false,
		consumerCall("INFO", other):                false,
		consumerCall("DELETE", other):              false,
		consumerCall("DELETE", another+"~"+oldGen): false,
	} {
		require.Equal(t, want, allows(grant, subject), "%s for a cleanup of %s", subject, oldGen)
	}
}

// selectionKey is the selection bucket's subject of the listener durable of machine id.
func selectionKey(machineID string) string {
	return "$KV." + consumernames.SessionBucket + "." + consumernames.DurableKey(bus.ListenerDurable(machineID))
}

// The listener beside Dispatch shares Dispatch's grant, so that grant carries the one selection
// record that listener keeps: the write of its own durable's key, for the machine the auth service
// granted (never one a connection name says), and the bucket's leader-answered get it reads that
// key and the sentinel with: the two calls its store makes (consumernames.KVStore). Another
// machine's key, a session's key, the sentinel's write, the whole bucket and the bucket's stream
// info, which the store never asks, are refused, whatever the connection is named. The control is
// the bucket's wildcard: a grant holding it admits another machine's key, so the refusal rows can
// fail.
func TestDispatchsListenerWritesOnlyItsOwnSelectionKey(t *testing.T) {
	stream := "KV_" + consumernames.SessionBucket
	for _, name := range []string{"dispatch", natsgrant.DispatchIntakeConnection(bus.DispatchDeliveryDurable, ownGen, oldGen), "listener-intake/m2/" + ownGen} {
		grant := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection(name))
		for subject, want := range map[string]bool{
			selectionKey(exampleMachine):                                           true,
			"$JS.API.STREAM.MSG.GET." + stream:                                     true,
			"$JS.API.STREAM.INFO." + stream:                                        false,
			selectionKey("m2"):                                                     false,
			"$KV." + consumernames.SessionBucket + ".s-x":                          false,
			"$KV." + consumernames.SessionBucket + "." + consumernames.SentinelKey: false,
			"$KV." + consumernames.SessionBucket + ".durable.other":                false,
			"$JS.API.STREAM.CREATE." + stream:                                      false,
			"$JS.API.STREAM.UPDATE." + stream:                                      false,
			"$JS.API.STREAM.PURGE." + stream:                                       false,
			"$JS.API.STREAM.DELETE." + stream:                                      false,
			"$JS.API.STREAM.MSG.DELETE." + stream:                                  false,
		} {
			require.Equal(t, want, allows(grant, subject), "%s for the connection %q", subject, name)
		}
		for _, entry := range grant.Publish {
			require.False(t, strings.HasPrefix(entry, "$KV."+consumernames.SessionBucket+".") && strings.ContainsAny(entry, "*>"),
				"the connection %q holds the bucket wildcard %s", name, entry)
		}
	}
	wildcard := natsgrant.Dispatch(exampleMachine, natsgrant.DispatchIntake{})
	wildcard.Publish = append(wildcard.Publish, "$KV."+consumernames.SessionBucket+".>")
	require.True(t, allows(wildcard, selectionKey("m2")), "control: the bucket's wildcard admits another machine's key")
}

// A listener intake connection, listener-intake/<machine>/<generation>[/<old generation>], is
// granted the consumer calls of its own listener durable's fresh generation, as the listener's
// fixed durable is granted today (info, create, acknowledgements: a push consumer), and the info
// and delete of the generation it replaces; nothing of another generation, another machine's
// listener durable or a session's consumer. The machine is the auth service's (the grant's
// machine id): a name naming another machine is granted no generation at all.
func TestAListenerIntakeConnectionIsGrantedItsOwnGenerationsExactly(t *testing.T) {
	durable := bus.ListenerDurable(exampleMachine)
	own, old, other := durable+"~"+ownGen, durable+"~"+oldGen, durable+"~"+otherGen
	elsewhere := bus.ListenerDurable("m2") + "~" + ownGen
	grant := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection("listener-intake/"+exampleMachine+"/"+ownGen+"/"+oldGen))
	for subject, want := range map[string]bool{
		consumerCall("CREATE", own):       true,
		consumerCall("INFO", own):         true,
		consumerAck(own):                  true,
		consumerCall("INFO", old):         true,
		consumerCall("DELETE", old):       true,
		consumerCall("DELETE", own):       false,
		consumerCall("CREATE", old):       false,
		consumerAck(old):                  false,
		consumerCall("CREATE", other):     false,
		consumerCall("INFO", other):       false,
		consumerCall("DELETE", other):     false,
		consumerCall("CREATE", elsewhere): false,
		consumerCall("INFO", elsewhere):   false,
		consumerCall("CREATE", "s-x"):     false,
		consumerCall("DELETE", "s-x"):     false,
	} {
		require.Equal(t, want, allows(grant, subject), "%s for a listener intake of %s over %s", subject, ownGen, oldGen)
	}
	// A listener cleanup connection reads and deletes its one generation, and creates nothing.
	cleanup := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection(natsgrant.ListenerCleanupConnection(exampleMachine, oldGen)))
	for subject, want := range map[string]bool{
		consumerCall("INFO", old):                                    true,
		consumerCall("DELETE", old):                                  true,
		consumerCall("CREATE", old):                                  false,
		consumerAck(old):                                             false,
		consumerCall("DELETE", own):                                  false,
		consumerCall("DELETE", other):                                false,
		consumerCall("DELETE", bus.ListenerDurable("m2")+"~"+oldGen): false,
	} {
		require.Equal(t, want, allows(cleanup, subject), "%s for a listener cleanup of %s", subject, oldGen)
	}
	// The name's machine is not the grant's: no generation of either machine, for an intake or a
	// cleanup connection.
	foreignCleanup := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection(natsgrant.ListenerCleanupConnection("m2", oldGen)))
	for _, subject := range []string{consumerCall("DELETE", old), consumerCall("DELETE", bus.ListenerDurable("m2")+"~"+oldGen)} {
		require.False(t, allows(foreignCleanup, subject), "a listener cleanup named for m2 was granted %s", subject)
	}
	foreign := natsgrant.Dispatch(exampleMachine, natsgrant.ParseDispatchConnection("listener-intake/m2/"+ownGen+"/"+oldGen))
	for _, subject := range []string{consumerCall("CREATE", own), consumerCall("CREATE", elsewhere), consumerCall("DELETE", old), consumerCall("DELETE", bus.ListenerDurable("m2")+"~"+oldGen)} {
		require.False(t, allows(foreign, subject), "a listener intake named for m2 was granted %s", subject)
	}
	// Control: the fixed grant refuses the same generation, so the rows above read the name.
	require.False(t, allows(natsgrant.Dispatch(exampleMachine, natsgrant.DispatchIntake{}), consumerCall("CREATE", own)))
	// A dotted machine id: the listener names its connections by its durable's spelling
	// (bus.ListenerSpelling, `host%2Eexample%2Einternal`), and that name is granted the generations
	// of the durable bus.ListenerDurable makes of the entry's machine id.
	const dotted = "host.example.internal"
	dottedDurable := bus.ListenerDurable(dotted)
	dottedGrant := natsgrant.Dispatch(dotted, natsgrant.ParseDispatchConnection(natsgrant.ListenerIntakeConnection(bus.ListenerSpelling(dotted), ownGen, oldGen)))
	for subject, want := range map[string]bool{
		consumerCall("CREATE", dottedDurable+"~"+ownGen): true,
		consumerAck(dottedDurable + "~" + ownGen):        true,
		consumerCall("DELETE", dottedDurable+"~"+oldGen): true,
		consumerCall("CREATE", own):                      false,
	} {
		require.Equal(t, want, allows(dottedGrant, subject), "%s for a listener intake of the dotted machine %s", subject, dotted)
	}
}

// Dispatch is exported, and a DispatchIntake can be built by hand as well as read from a name, so
// the grant itself, not ParseDispatchConnection alone, refuses an intake no name could ask for: a
// durable that is a wildcard or none of DispatchDurables, a generation or old generation that is
// no generation token (a wildcard, a dot, empty, too long), an old generation that is the new one,
// a cleanup that names an old generation, and an intake that names both a listener machine and a
// durable. Each is granted exactly the fixed grant. The control is each well-formed kind of
// intake, which is granted more than the fixed grant, so a row above cannot pass by a grant that
// ignores its intake.
func TestAnIntakeNoConnectionNameAsksForIsGrantedTheFixedGrantAlone(t *testing.T) {
	fixed := natsgrant.Dispatch(exampleMachine, natsgrant.DispatchIntake{})
	long := strings.Repeat("a", 65)
	for name, intake := range map[string]natsgrant.DispatchIntake{
		"a wildcard durable":                              {Logical: "*", Generation: ownGen},
		"a full wildcard durable":                         {Logical: ">", Generation: ownGen},
		"a full wildcard durable's cleanup":               {Logical: ">", Generation: ownGen, Cleanup: true},
		"a durable not Dispatch's":                        {Logical: "listener-m2", Generation: ownGen},
		"a session's durable":                             {Logical: "s-x", Generation: ownGen, Old: oldGen},
		"a full wildcard generation":                      {Logical: bus.DispatchDeliveryDurable, Generation: ">"},
		"a wildcard generation":                           {Logical: bus.DispatchDeliveryDurable, Generation: "*"},
		"a dotted generation":                             {Logical: bus.DispatchDeliveryDurable, Generation: "a.b"},
		"an empty generation":                             {Logical: bus.DispatchDeliveryDurable},
		"an empty generation's cleanup":                   {Logical: bus.DispatchDeliveryDurable, Cleanup: true},
		"a wildcard generation's cleanup":                 {Logical: bus.DispatchJobDurable, Generation: "*", Cleanup: true},
		"a 65-character generation":                       {Logical: bus.DispatchDeliveryDurable, Generation: long},
		"a wildcard old generation":                       {Logical: bus.DispatchDeliveryDurable, Generation: ownGen, Old: "*"},
		"a full wildcard old generation":                  {Logical: bus.DispatchDeliveryDurable, Generation: ownGen, Old: ">"},
		"a 65-character old generation":                   {Logical: bus.DispatchDeliveryDurable, Generation: ownGen, Old: long},
		"an old generation that is the new one":           {Logical: bus.DispatchLegionStateDurable, Generation: ownGen, Old: ownGen},
		"a cleanup with an old generation":                {Logical: bus.DispatchJobDurable, Generation: ownGen, Old: oldGen, Cleanup: true},
		"a listener intake that names a durable":          {ListenerMachine: exampleMachine, Logical: bus.DispatchDeliveryDurable, Generation: ownGen},
		"a listener intake that names a wildcard durable": {ListenerMachine: exampleMachine, Logical: "*", Generation: ownGen},
		"a listener full wildcard generation":             {ListenerMachine: exampleMachine, Generation: ">"},
		"a listener empty generation":                     {ListenerMachine: exampleMachine},
		"a listener wildcard old generation":              {ListenerMachine: exampleMachine, Generation: ownGen, Old: "*"},
		"a listener old generation that is the new one":   {ListenerMachine: exampleMachine, Generation: ownGen, Old: ownGen},
		"a listener cleanup with an old generation":       {ListenerMachine: exampleMachine, Generation: ownGen, Old: oldGen, Cleanup: true},
		"a listener wildcard generation's cleanup":        {ListenerMachine: exampleMachine, Generation: "*", Cleanup: true},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, fixed, natsgrant.Dispatch(exampleMachine, intake), "the grant of the intake %+v", intake)
		})
	}
	t.Run("control: each well-formed kind of intake is granted more than the fixed grant", func(t *testing.T) {
		for _, intake := range []natsgrant.DispatchIntake{
			{Logical: bus.DispatchDeliveryDurable, Generation: ownGen, Old: oldGen},
			{Logical: bus.DispatchJobDurable, Generation: oldGen, Cleanup: true},
			{ListenerMachine: exampleMachine, Generation: ownGen, Old: oldGen},
			{ListenerMachine: exampleMachine, Generation: oldGen, Cleanup: true},
		} {
			require.Greater(t, len(natsgrant.Dispatch(exampleMachine, intake).Publish), len(fixed.Publish), "the intake %+v", intake)
		}
	})
}
