package natsgrant_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/program"
)

const (
	clusterIssuer  = "https://cluster.example"
	billingAccount = "system:serviceaccount:billing:watch"
	billingRecord  = "programs[0] (" + billingAccount + "): "
)

func grantDocument(t *testing.T, grant natsgrant.Permissions) []byte {
	t.Helper()
	type lists struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	}
	sorted := func(entries []string) []string {
		copied := append([]string{}, entries...)
		slices.Sort(copied)
		return copied
	}
	document, err := json.Marshal(map[string]lists{
		"publish":   {sorted(grant.Publish), sorted(grant.PublishDeny)},
		"subscribe": {sorted(grant.Subscribe), sorted(grant.SubscribeDeny)},
	})
	require.NoError(t, err)
	return document
}

func dispatchEntryOf(t *testing.T, machineID string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, machineID, storeWords, true, nil)
	require.NoError(t, err)
	return grant
}

func dispatchRecords(t *testing.T, grant natsgrant.Permissions) (*natsgrant.ProgramRecords, error) {
	t.Helper()
	return natsgrant.ParseProgramRecords(fmt.Appendf(nil, `{"everyone":{"follow":["notifications.>"]},"dispatch":%s}`, grantDocument(t, grant)), nil, storeWords)
}

func billingFile(parts string) string {
	return `{"everyone":{"follow":["notifications.>"]},"programs":[{"issuer":"` + clusterIssuer + `","account":"` + billingAccount + `"` + parts + `}]}`
}

func programNamed(t *testing.T, issuer, account string) string {
	t.Helper()
	name, err := program.Name(issuer, account)
	require.NoError(t, err)
	return name
}

func TestAProgramsRecordReplacesEachPartThatItNames(t *testing.T) {
	t.Parallel()
	records, err := natsgrant.ParseProgramRecords([]byte(`{
		"everyone": {"follow": ["notifications.github.>", "notifications.team.>"]},
		"programs": [
			{"issuer": "https://cluster.example", "account": "system:serviceaccount:billing:watch",
				"publish": ["notifications.team.program.billing.>"], "consumers": ["notifications.team.>", "notifications.ghostwispr.room"]},
			{"issuer": "https://cluster.example", "account": "system:serviceaccount:billing:quiet", "follow": []},
			{"issuer": "https://accounts.google.com", "account": "reports@example-project.iam.gserviceaccount.com", "follow": ["notifications.team.reports"], "publish": []}
		]
	}`), nil, storeWords)
	require.NoError(t, err)
	everyone := []string{"notifications.github.>", "notifications.team.>"}

	require.Equal(t, natsgrant.ProgramRights{
		Follow: everyone, Publish: []string{"notifications.team.program.billing.>"},
		Consumers: []string{"notifications.team.>", "notifications.ghostwispr.room"},
	}, records.Program(programNamed(t, clusterIssuer, billingAccount)), "follow is everyone's")

	quiet := records.Program(programNamed(t, clusterIssuer, "system:serviceaccount:billing:quiet"))
	require.Empty(t, quiet.Follow, "an empty list takes the place of everyone's")
	require.Empty(t, quiet.PublishEntries("x"))

	narrower := records.Program(programNamed(t, "accounts.google.com", "reports@example-project.iam.gserviceaccount.com"))
	require.Equal(t, []string{"notifications.team.reports"}, narrower.Follow)
	require.Empty(t, narrower.Publish)

	elsewhere := records.Program(programNamed(t, "https://other-cluster.example", billingAccount))
	require.Equal(t, everyone, elsewhere.Follow, "the same account of another cluster is another program")
	require.Empty(t, elsewhere.PublishEntries("x"), "everyone publishes nothing and has no consumer")
}

func TestAnEntryThatNoRecordMayHoldIsRefusedWithItsRecordAndReason(t *testing.T) {
	t.Parallel()
	const (
		noTopic   = "it is no topic"
		private   = "it belongs to a private project, and no record opens one"
		elsewhere = "a program publishes only under notifications.team.program."
		star      = "a consumer's topic has no *"
		closed    = "it is not whole in a part of the notification stream that is open"
		noFollow  = "the read service lets no program follow it"
	)
	own := "notifications.agent." + programNamed(t, clusterIssuer, billingAccount)
	for part, rows := range map[string][][2]string{
		"publish": {
			{"notifications.team.program.", noTopic},
			{"notifications.team.program", elsewhere},
			{"notifications.team.programs.x", elsewhere},
			{"notifications.team.Program.x", elsewhere},
			{"notifications.team.>", elsewhere},
			{"notifications.team.*.x", elsewhere},
			{"notifications.agent.ses_a", elsewhere},
			{"notifications.team.program..x", noTopic},
			{"notifications.team.program.a b", noTopic},
			{"notifications.team.program.>.x", noTopic},
			{"notifications.team.program.a*", noTopic},
			{"", noTopic},
			{">", noTopic},
			{"$JS.API.STREAM.DELETE.ENVOY_NOTIFICATIONS", noTopic},
			{"private.PRIV.notifications.team.program.x", private},
		},
		"consumers": {
			{"notifications.team.*", star},
			{"notifications.team.*.x", star},
			{"notifications.>", closed},
			{"notifications.team", closed},
			{"notifications.agent.ses_a", closed},
			{"notifications.github.example.example.>", closed},
			{"notifications.unmarked.x", closed},
			{"notifications.envoy.exceptions.notifications.team.x", closed},
			{">", noTopic},
			{"private.PRIV.notifications.team.x", private},
		},
		"follow": {
			{"notifications.agent.ses_a", noFollow},
			{"notifications.agent.>", noFollow},
			{"notifications.role.reviewer", noFollow},
			{"notifications.legion.wake", noFollow},
			{own, "what is sent to the program's own name reaches it without a right"},
			{"github.x", noTopic},
			{"private.PRIV.notifications.dispatch.record.x", private},
		},
	} {
		for _, row := range rows {
			_, err := natsgrant.ParseProgramRecords([]byte(billingFile(fmt.Sprintf(`,%q:[%q]`, part, row[0]))), nil, storeWords)
			require.ErrorContains(t, err, billingRecord+fmt.Sprintf("%s %q: %s", part, row[0], row[1]))
		}
	}
	for _, topic := range []string{"notifications.agent.ses_a", "notifications.role.reviewer", "private.PRIV.notifications.team.x"} {
		_, err := natsgrant.ParseProgramRecords(fmt.Appendf(nil, `{"everyone":{"follow":[%q]}}`, topic), nil, storeWords)
		require.ErrorContains(t, err, fmt.Sprintf("everyone: follow %q: ", topic))
	}
}

func TestAFileOfAnotherFormIsRefused(t *testing.T) {
	t.Parallel()
	record := func(issuer, account string) string {
		return fmt.Sprintf(`{"issuer":%q,"account":%q}`, issuer, account)
	}
	file := func(records ...string) string {
		return `{"everyone":{"follow":["notifications.>"]},"programs":[` + strings.Join(records, ",") + `]}`
	}
	billing := record(clusterIssuer, billingAccount)
	google := "reports@example-project.iam.gserviceaccount.com"
	for _, row := range []struct{ raw, reason string }{
		{`{"everyone":{"follow":[]},"everyone":{"follow":["notifications.>"]}}`, `duplicate JSON field "everyone"`},
		{billingFile(`,"publish":[],"publish":["notifications.team.program.x"]`), `duplicate JSON field "publish"`},
		{`{"everyone":{"follow":[]}} {}`, "text follows JSON value"},
		{`[]`, "the file: it is no JSON object"},
		{`{}`, "everyone: it is missing"},
		{`{"everyone":null}`, "everyone: it is no JSON object"},
		{`{"everyone":{}}`, "everyone: it has no follow"},
		{`{"Everyone":{"follow":[]}}`, `the file: "Everyone" is no part of it`},
		{`{"everyone":{"Follow":[]}}`, `everyone: "Follow" is no part of it`},
		{`{"everyone":{"follow":[],"publish":[]}}`, "everyone: publish: only the record of one program gives this right"},
		{`{"everyone":{"follow":[],"consumers":["notifications.team.x"]}}`, "everyone: consumers: only the record of one program gives this right"},
		{`{"everyone":{"follow":[]},"programs":null}`, "programs: it is no list of records"},
		{billingFile(`,"Publish":["notifications.team.program.x"]`), `programs[0]: "Publish" is no part of it`},
		{billingFile(`,"projects":["PRIV"]`), `programs[0]: "projects" is no part of it`},
		{billingFile(`,"publish":null`), billingRecord + "publish is no list of texts"},
		{billingFile(`,"publish":"notifications.team.program.x"`), billingRecord + "publish is no list of texts"},
		{billingFile(`,"publish":[null]`), billingRecord + "publish is no list of texts"},
		{billingFile(`,"publish":["notifications.team.program.x","notifications.team.program.x"]`), billingRecord + `publish "notifications.team.program.x": it stands there twice`},
		{file(`{"account":"` + billingAccount + `"}`), "programs[0]: it has no issuer"},
		{file(`{"issuer":"` + clusterIssuer + `"}`), "programs[0]: it has no account"},
		{file(billing, billing), "programs[1] (" + billingAccount + "): an earlier record is for the same program"},
		{file(record("https://accounts.google.com", google), record("accounts.google.com", google)), "programs[1] (" + google + "): an earlier record is for the same program"},
		{file(record(clusterIssuer, "person@example.com")), "this is no service account"},
		{file(record(clusterIssuer, "system:serviceaccount:billing:default")), "several programs can run as this account"},
		{file(record(clusterIssuer, google)), "signs no token of this account"},
		{file(record("https://accounts.google.com", billingAccount)), "signs no token of this account"},
		{file(record("cluster.example", billingAccount)), "is no URL"},
		{file(record("https://accounts.google.com", "system:serviceaccount:billing:watch.gserviceaccount.com")), "signs no token of this account"},
		{file(record("https://example:hidden@cluster.example", billingAccount)), "the issuer cannot be read: it holds a user name or a password"},
		{file(record("https://cluster.example?key=hidden", billingAccount)), "the issuer cannot be read: it holds a query"},
	} {
		_, err := natsgrant.ParseProgramRecords([]byte(row.raw), nil, storeWords)
		require.ErrorContains(t, err, row.reason, row.raw)
		require.NotContains(t, err.Error(), "hidden", row.raw)
	}
}

func TestARefusedFileNamesEachEntryThatMayNotStand(t *testing.T) {
	t.Parallel()
	_, err := natsgrant.ParseProgramRecords([]byte(billingFile(`,"publish":["notifications.agent.ses_a","notifications.team.program.x"],"consumers":["notifications.>"]`)), nil, storeWords)
	require.ErrorContains(t, err, `publish "notifications.agent.ses_a"`)
	require.ErrorContains(t, err, `consumers "notifications.>"`)
	require.NotContains(t, err.Error(), `"notifications.team.program.x"`, "the entry that may stand")
}

func TestNoRecordStandsForAnAccountOfEnvoysOwnServices(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind    string
		refused bool
	}{
		{natsgrant.KindDaemon, true}, {natsgrant.KindListener, true}, {natsgrant.KindEdgeListener, true}, {natsgrant.KindOperator, true},
		{natsgrant.KindTopology, true}, {natsgrant.KindFanout, true}, {natsgrant.KindCatchupStore, true}, {natsgrant.KindRoleService, true},
		{"a-kind-of-a-later-release", true},
		{natsgrant.KindProofFrontier, false}, {natsgrant.KindOSSVFind, false}, {natsgrant.KindSessionWatch, false},
		{natsgrant.KindLinuxFlush, false}, {natsgrant.KindLinuxFlushConsumers, false},
	} {
		_, err := natsgrant.ParseProgramRecords([]byte(billingFile("")), []natsgrant.Service{{Kind: row.kind, Account: billingAccount}}, storeWords)
		if !row.refused {
			require.NoError(t, err, row.kind)
			continue
		}
		require.ErrorContains(t, err, billingRecord+"the services give this account to a "+row.kind)
		_, err = natsgrant.ParseProgramRecords([]byte(billingFile("")), []natsgrant.Service{{Kind: row.kind, Account: "system:serviceaccount:billing:other"}}, storeWords)
		require.NoError(t, err, "control: %s of another account", row.kind)
	}
}

func TestAStackWithADispatchNeedsItsRecord(t *testing.T) {
	t.Parallel()
	dispatch := []natsgrant.Service{{Kind: natsgrant.KindDispatch, Account: "system:serviceaccount:example:dispatch"}}
	_, err := natsgrant.ParseProgramRecords([]byte(billingFile("")), dispatch, storeWords)
	require.ErrorContains(t, err, "dispatch: it is missing")

	records, err := natsgrant.ParseProgramRecords([]byte(billingFile("")), nil, storeWords)
	require.NoError(t, err)
	_, err = records.Dispatch("dispatch")
	require.ErrorIs(t, err, natsgrant.ErrNoDispatchRecord)
}

func TestDispatchsFirstRecordGivesEachStackTheGrantOfItsEntry(t *testing.T) {
	t.Parallel()
	records, err := dispatchRecords(t, dispatchEntryOf(t, natsgrant.DispatchRecordMachineID))
	require.NoError(t, err)
	for _, machineID := range []string{"dispatch", "dispatch-stg", "a1", "zz-example", "example.dispatch"} {
		want := dispatchEntryOf(t, machineID)
		grant, err := records.Dispatch(machineID)
		require.NoError(t, err)
		require.Equal(t, want, grant, machineID)
		require.Subset(t, grant.Publish, natsgrant.PrivateProjectsWrite(), machineID)
		roleCalls, err := natsgrant.RoleDispatch(machineID)
		if strings.Contains(machineID, ".") {
			require.Error(t, err, "control: the role service takes no call of it")
			continue
		}
		require.NoError(t, err)
		require.Subset(t, grant.Publish, roleCalls.Publish, machineID)
		require.Subset(t, grant.Subscribe, roleCalls.Subscribe, machineID)
	}
}

func TestEachEntryOfDispatchsRecordBecomesTheSameOneOfAnotherStack(t *testing.T) {
	t.Parallel()
	code := dispatchEntryOf(t, natsgrant.DispatchRecordMachineID)
	inKeys := func(machineID string) string { return strings.TrimPrefix(bus.ListenerLeaseKey(machineID), "lease.") }
	for _, machineID := range []string{"dispatch-stg", "zz-example", "example.dispatch"} {
		back := strings.NewReplacer(
			inKeys(machineID), inKeys(natsgrant.DispatchRecordMachineID),
			strings.ReplaceAll(machineID, ".", "%2E"), natsgrant.DispatchRecordMachineID,
			machineID, natsgrant.DispatchRecordMachineID,
		)
		own, changed := dispatchEntryOf(t, machineID), 0
		for _, direction := range []struct {
			name      string
			code, own []string
			of        func(*natsgrant.Permissions) *[]string
		}{
			{"publish", code.Publish, own.Publish, func(grant *natsgrant.Permissions) *[]string { return &grant.Publish }},
			{"subscribe", code.Subscribe, own.Subscribe, func(grant *natsgrant.Permissions) *[]string { return &grant.Subscribe }},
		} {
			for i, entry := range direction.code {
				one := code
				*direction.of(&one) = []string{entry}
				records, err := dispatchRecords(t, one)
				require.NoError(t, err, entry)
				grant, err := records.Dispatch(machineID)
				if i >= len(direction.own) {
					require.ErrorContains(t, err, "an empty allow, which NATS takes for every subject", entry)
					continue
				}
				require.NoError(t, err, entry)
				got := *direction.of(&grant)
				require.Len(t, got, 1, entry)
				require.Equal(t, entry, back.Replace(got[0]), "%s of %s", direction.name, machineID)
				if got[0] != entry {
					changed++
				}
			}
		}
		require.Positive(t, changed, machineID)
	}
}

func TestAListedDispatchGetsItsGrantOrTheFileIsRefused(t *testing.T) {
	t.Parallel()
	code := dispatchEntryOf(t, natsgrant.DispatchRecordMachineID)
	onlyRoleCalls := code
	roleCalls, err := natsgrant.RoleDispatch(natsgrant.DispatchRecordMachineID)
	require.NoError(t, err)
	onlyRoleCalls.Subscribe = roleCalls.Subscribe
	judge := func(machineID string, grant natsgrant.Permissions) error {
		_, err := natsgrant.ParseProgramRecords(fmt.Appendf(nil, `{"everyone":{"follow":[]},"dispatch":%s}`, grantDocument(t, grant)),
			[]natsgrant.Service{{Kind: natsgrant.KindDispatch, MachineID: machineID, Account: "system:serviceaccount:example:dispatch"}}, storeWords)
		return err
	}
	require.NoError(t, judge("example.dispatch", code))
	require.NoError(t, judge("dispatch-stg", onlyRoleCalls))
	require.ErrorContains(t, judge("example.dispatch", onlyRoleCalls), `dispatch: it leaves the machine id "example.dispatch" an empty allow`)
}

func TestDispatchsRecordNarrowsAndWidensOnlyAsItMay(t *testing.T) {
	t.Parallel()
	const log = "$JS.API.CONSUMER."
	first := dispatchEntryOf(t, natsgrant.DispatchRecordMachineID)
	added := []string{
		"notifications.team.program.dispatch.>",
		log + "CREATE." + bus.Stream + ".dispatch-new", log + "CREATE." + bus.Stream + ".dispatch-new.notifications.github.>",
		log + "INFO." + bus.Stream + ".dispatch-new", log + "DELETE." + bus.Stream + ".dispatch-new",
		log + "MSG.NEXT." + bus.Stream + ".dispatch-new", "$JS.ACK." + bus.Stream + ".dispatch-new.>",
	}
	changed := first
	taken := natsgrant.PrivateProjectsWrite()
	changed.Publish = append(slices.DeleteFunc(slices.Clone(first.Publish), func(entry string) bool { return slices.Contains(taken, entry) }), added...)
	changed.PublishDeny = []string{"notifications.slack.>"}
	records, err := dispatchRecords(t, changed)
	require.NoError(t, err)
	grant, err := records.Dispatch("dispatch-stg")
	require.NoError(t, err)
	code := dispatchEntryOf(t, "dispatch-stg")
	require.Subset(t, grant.Publish, added)
	for _, entry := range taken {
		require.NotContains(t, grant.Publish, entry, "a right that the record leaves out")
	}
	require.Equal(t, append(slices.Clone(code.PublishDeny), "notifications.slack.>"), grant.PublishDeny, "the record adds a deny and takes none away")

	for _, row := range []struct{ direction, entry string }{
		{"publish", "notifications.agent.>"},
		{"publish", "notifications.team.program."},
		{"publish", "$JS.API.>"},
		{"publish", "$JS.API.CONSUMER.CREATE." + bus.Stream + ".>"},
		{"publish", log + "CREATE." + bus.Stream + ".dispatch-"},
		{"publish", log + "CREATE." + bus.Stream + ".dispatch-*"},
		{"publish", log + "CREATE." + bus.Stream + ".legion-go-INFRA-wake"},
		{"publish", log + "CREATE.ENVOY_MAILBOXES.dispatch-new"},
		{"publish", log + "PAUSE." + bus.Stream + ".dispatch-new"},
		{"publish", log + "INFO." + bus.Stream + ".dispatch-new.x"},
		{"publish", "$JS.ACK." + bus.Stream + ".dispatch-new"},
		{"publish", log + "CREATE." + bus.Stream + ".dispatch-bad/name"},
		{"publish", log + "DELETE." + bus.Stream + "." + bus.DispatchCIDurable},
		{"publish", log + "DELETE." + bus.Stream + "." + bus.DispatchCINotificationsDurable},
		{"publish", "envoy.roles.v1.send.dispatch.dispatch-stg"},
		{"subscribe", "notifications.team.program.x"},
		{"subscribe", ">"},
	} {
		wider := first
		if row.direction == "publish" {
			wider.Publish = append(slices.Clone(first.Publish), row.entry)
		} else {
			wider.Subscribe = append(slices.Clone(first.Subscribe), row.entry)
		}
		_, err := dispatchRecords(t, wider)
		require.ErrorContains(t, err, fmt.Sprintf("dispatch %s: allow %q: ", row.direction, row.entry))
	}
	for name, open := range map[string]natsgrant.Permissions{
		"publish":   {Subscribe: first.Subscribe},
		"subscribe": {Publish: first.Publish},
	} {
		_, err := dispatchRecords(t, open)
		require.ErrorContains(t, err, "dispatch "+name+": allow is empty, which NATS takes for every subject")
	}
	blank := first
	blank.PublishDeny = []string{"notifications..x"}
	_, err = dispatchRecords(t, blank)
	require.ErrorContains(t, err, `dispatch publish: deny "notifications..x": it is no subject`)
}

func TestOnlyARightThatIsNewInTheReleaseIsNamedAsMissing(t *testing.T) {
	t.Parallel()
	first := dispatchEntryOf(t, natsgrant.DispatchRecordMachineID)
	with := func(grant natsgrant.Permissions, allow, deny []string) natsgrant.Permissions {
		grant.Publish = slices.Concat(grant.Publish, allow)
		grant.PublishDeny = slices.Concat(grant.PublishDeny, deny)
		return grant
	}
	const (
		create  = "$JS.API.CONSUMER.CREATE." + bus.Stream + ".dispatch-new.notifications.github."
		right   = create + "a.b"
		wider   = create + "a.>"
		sibling = create + "a.c"
	)
	missing := []natsgrant.DispatchRight{{Direction: "publish", Subject: right}}
	for _, row := range []struct {
		name                 string
		older, newer, record natsgrant.Permissions
		want                 []natsgrant.DispatchRight
	}{
		{"nothing changed", first, first, first, nil},
		{"a new right", first, with(first, []string{right}, nil), first, missing},
		{"the record has it", first, with(first, []string{right}, nil), with(first, []string{right}, nil), nil},
		{"a wider right of the record gives it", first, with(first, []string{right}, nil), with(first, []string{wider}, nil), nil},
		{"both releases give it, so it was taken out on purpose", with(first, []string{right}, nil), with(first, []string{right}, nil), first, nil},
		{"the older release gave it by a wider right", with(first, []string{wider}, nil), with(first, []string{right}, nil), first, nil},
		{"a narrower right of the record gives a part of it", first, with(first, []string{wider}, nil), with(first, []string{right}, nil), []natsgrant.DispatchRight{{Direction: "publish", Subject: wider}}},
		{"the older release denied it", with(first, []string{wider}, []string{right}), with(first, []string{wider}, nil), first, missing},
		{
			"the older release and the record deny it", with(first, []string{wider}, []string{right}), with(first, []string{wider}, nil), with(first, []string{wider}, []string{right}),
			[]natsgrant.DispatchRight{{Direction: "publish", Subject: right, DeniedBy: right}},
		},
		{"the newer release denies it too", first, with(first, []string{right}, []string{wider}), first, nil},
		{"both releases give it and the record denies it", with(first, []string{wider}, nil), with(first, []string{wider}, nil), with(first, []string{wider}, []string{right}), nil},
		{
			"a right that was taken out becomes a part of a wider one", with(first, []string{right}, nil), with(first, []string{wider}, nil), first,
			[]natsgrant.DispatchRight{{Direction: "publish", Subject: wider, TakenOut: []string{right}}},
		},
		{"the record denies the part that was taken out", with(first, []string{right}, nil), with(first, []string{wider}, nil), with(first, []string{wider}, []string{right}), nil},
		{
			"the record denies that part and lacks the wider right", with(first, []string{right}, nil), with(first, []string{wider}, nil), with(first, nil, []string{right}),
			[]natsgrant.DispatchRight{{Direction: "publish", Subject: wider}},
		},
		{"the record denies another right", first, with(first, []string{right}, nil), with(first, []string{right}, []string{sibling}), nil},
	} {
		records, err := dispatchRecords(t, row.record)
		require.NoError(t, err, row.name)
		require.Equal(t, row.want, records.NewDispatchRightsBetween(row.older, row.newer), row.name)
	}
}

func TestTheRightsOfThisReleaseAreComparedWithAnEarlierOnes(t *testing.T) {
	t.Parallel()
	now := dispatchEntryOf(t, natsgrant.DispatchRecordMachineID)
	earlier := now
	earlier.Publish, earlier.Subscribe = now.Publish[1:], now.Subscribe[1:]
	behind, err := dispatchRecords(t, earlier)
	require.NoError(t, err)
	whole, err := dispatchRecords(t, now)
	require.NoError(t, err)
	for _, row := range []struct {
		name    string
		records *natsgrant.ProgramRecords
		older   natsgrant.Permissions
		want    []natsgrant.DispatchRight
	}{
		{"the record lacks what is new", behind, earlier, []natsgrant.DispatchRight{
			{Direction: "publish", Subject: now.Publish[0]}, {Direction: "subscribe", Subject: now.Subscribe[0]},
		}},
		{"the record has what is new", whole, earlier, nil},
		{"nothing is new", behind, now, nil},
	} {
		rights, err := row.records.NewDispatchRights(grantDocument(t, row.older))
		require.NoError(t, err, row.name)
		require.Equal(t, row.want, rights, row.name)
	}
	for _, document := range []string{`{}`, `{"publish":{}}`, `{`} {
		_, err := whole.NewDispatchRights([]byte(document))
		require.ErrorContains(t, err, "the older grant", document)
	}
}

func TestADenyOfDispatchsRecordTakesTheSameOnEveryStack(t *testing.T) {
	t.Parallel()
	code, elsewhere := dispatchEntryOf(t, natsgrant.DispatchRecordMachineID), dispatchEntryOf(t, "dispatch-stg")
	subject := func(entry string) string {
		withoutQueue, _, _ := strings.Cut(entry, " ")
		return withoutQueue
	}
	checked := map[string]int{}
	for _, direction := range []struct {
		name            string
		code, elsewhere []string
		deny            func(*natsgrant.Permissions) *[]string
	}{
		{"publish", code.Publish, elsewhere.Publish, func(grant *natsgrant.Permissions) *[]string { return &grant.PublishDeny }},
		{"subscribe", code.Subscribe, elsewhere.Subscribe, func(grant *natsgrant.Permissions) *[]string { return &grant.SubscribeDeny }},
	} {
		with := func(entry string) (*natsgrant.ProgramRecords, error) {
			changed := code
			*direction.deny(&changed) = append(slices.Clone(*direction.deny(&code)), entry)
			return dispatchRecords(t, changed)
		}
		for i, entry := range direction.code {
			if subject(entry) == subject(direction.elsewhere[i]) {
				continue
			}
			checked[direction.name]++
			_, err := with(subject(entry))
			require.ErrorContains(t, err, fmt.Sprintf("dispatch %s: deny %q: ", direction.name, subject(entry)))
			require.ErrorContains(t, err, fmt.Sprintf("%q", entry))
			if whole, open := strings.CutSuffix(entry, ".>"); open {
				_, err = with(whole + ".a-part")
				require.ErrorContains(t, err, fmt.Sprintf("%q", entry), "a part of it")
			}
		}
		for _, sameForEachID := range []string{"envoy.>", "notifications.role.>", "notifications.role.reviewer"} {
			records, err := with(sameForEachID)
			require.NoError(t, err, sameForEachID)
			grant, err := records.Dispatch("dispatch-stg")
			require.NoError(t, err)
			require.Contains(t, *direction.deny(&grant), sameForEachID)
		}
	}
	require.Positive(t, checked["publish"])
	require.Positive(t, checked["subscribe"])
}

func TestEachPairOfProgramAndTopicHasAConsumerOfItsOwn(t *testing.T) {
	t.Parallel()
	long := "notifications.team." + strings.Repeat("a", 200)
	names := []string{
		programNamed(t, clusterIssuer, "system:serviceaccount:billing:watch"), programNamed(t, clusterIssuer, "system:serviceaccount:billing:watch.a"),
		programNamed(t, clusterIssuer, "system:serviceaccount:billing:watch-a"), programNamed(t, "https://other.example", "system:serviceaccount:billing:watch"),
		programNamed(t, clusterIssuer, "system:serviceaccount:"+strings.Repeat("n", 63)+":"+strings.Repeat("s", 253)),
	}
	seen := map[string]bool{}
	for _, name := range names {
		for _, topic := range []string{"notifications.team.a.b", "notifications.team.a-b", "notifications.team.a_b", "notifications.team.>", long, long + "b"} {
			consumer := natsgrant.ProgramConsumerName(name, topic)
			require.False(t, seen[consumer], "%s on %s has the consumer of another pair", name, topic)
			seen[consumer] = true
			require.Regexp(t, `^program_[A-Za-z0-9_-]+$`, consumer, "NATS takes no dot or wildcard in a consumer's name, and another prefix is another owner's")
			require.LessOrEqual(t, len(consumer), 255, "the longest name that NATS takes")
		}
	}
}

func TestThePublishEntriesOfAConsumerNameItsTopicInTheCreate(t *testing.T) {
	t.Parallel()
	const name, topic = "program_billing_watch_0123456789abcdef0123456789abcdef", "notifications.team.deploys"
	consumer := bus.Stream + "." + natsgrant.ProgramConsumerName(name, topic)
	require.Equal(t, []string{
		"notifications.team.program.billing",
		"$JS.API.CONSUMER.CREATE." + consumer + "." + topic,
		"$JS.API.CONSUMER.INFO." + consumer,
		"$JS.API.CONSUMER.MSG.NEXT." + consumer,
		"$JS.ACK." + consumer + ".>",
	}, natsgrant.ProgramRights{Publish: []string{"notifications.team.program.billing"}, Consumers: []string{topic}}.PublishEntries(name))
}

func TestNoProtectedFamilyLiesWhereAProgramPublishesOrReads(t *testing.T) {
	t.Parallel()
	families := natsgrant.ProtectedFamilies()
	for _, open := range []string{"notifications.team.>", "notifications.ghostwispr.>", "notifications.whatsapp.>"} {
		require.True(t, bus.OpenToPrograms(open), open)
		for _, family := range families {
			require.False(t, natsgrant.SubjectsOverlap(open, family.Capture), "%s holds the family %s", open, family.Capture)
		}
	}
	require.True(t, slices.ContainsFunc(families, func(family natsgrant.ProtectedFamily) bool {
		return natsgrant.SubjectsOverlap("notifications.envoy.>", family.Capture)
	}), "control: a lane of Envoy's holds families")
}
