package natslayout

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestRoleIdentitiesUseSeparateNonJetStreamAccounts(t *testing.T) {
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			l := declared(t, step, Inputs{})
			rpc := Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}
			storage := Occupant{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser}
			require.Equal(t, "SERVING", l.Place(rpc))
			require.Equal(t, "ROLE", l.Place(storage))
			require.Nil(t, mustAccount(t, l, "SERVING").JetStream)
			require.Nil(t, mustAccount(t, l, "ROLE").JetStream)
			for _, p := range l.Placements {
				if p.Account == "ROLE" {
					require.Equal(t, storage, p.Occupant)
				}
			}
			for _, occupant := range []Occupant{
				{Kind: natsgrant.KindRoleRPC, User: natscred.RoleStorageUser},
				{Kind: natsgrant.KindRoleStorage, User: natscred.RoleRPCUser},
			} {
				require.Equal(t, "CLIENTS", l.Place(occupant))
			}
		})
	}
	l := declared(t, StepNone, Inputs{})
	require.Empty(t, l.Accounts)
	for _, occupant := range []Occupant{
		{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser},
		{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser},
	} {
		require.Empty(t, l.Place(occupant))
	}
}

func TestRoleRequestsCrossOnlyDeployedVerbsAndCallerForms(t *testing.T) {
	want := []string{
		"envoy.roles.v1.read.session.*.*", "envoy.roles.v1.send.session.*.*",
		"envoy.roles.v1.read.listener.*.*", "envoy.roles.v1.send.listener.*.*",
		"envoy.roles.v1.read.dispatch.*", "envoy.roles.v1.send.dispatch.*",
		"envoy.roles.v1.read.daemon.*", "envoy.roles.v1.send.daemon.*",
		"envoy.roles.v1.read.operator.*", "envoy.roles.v1.send.operator.*",
		"envoy.roles.v1.complete.listener.*.*",
		"envoy.roles.v1.claim.listener.*.*",
		"envoy.roles.v1.release.listener.*.*",
	}
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			l := declared(t, step, Inputs{})
			var got []string
			for _, account := range l.Accounts {
				for _, imp := range account.ServiceImports {
					if !strings.HasPrefix(imp.Subject, "envoy.roles.v1.") {
						continue
					}
					require.Empty(t, imp.Alias)
					require.NotEqual(t, "envoy.roles.v1.execute", imp.Subject, "%s must not import execute as a service", account.Name)
					require.Equal(t, "CLIENTS", account.Name)
					require.Equal(t, "SERVING", imp.From)
					got = append(got, imp.Subject)
					exporter := mustAccount(t, l, imp.From)
					at := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == imp.Subject })
					require.GreaterOrEqual(t, at, 0)
					require.Equal(t, []string{account.Name}, exporter.ServiceExports[at].To)
					require.Equal(t, Response{Type: topology.ResponseSingleton}, exporter.ServiceExports[at].Response)
				}
			}
			require.ElementsMatch(t, want, got)
			var executeStreams, replyStreams []struct {
				account string
				imp     StreamImport
			}
			for _, account := range l.Accounts {
				for _, imp := range account.StreamImports {
					if natsgrant.SubjectsOverlap(imp.Subject, "envoy.roles.v1.execute") || natsgrant.SubjectsOverlap(imp.LocalSubject(), "envoy.roles.v1.execute") {
						executeStreams = append(executeStreams, struct {
							account string
							imp     StreamImport
						}{account.Name, imp})
					}
					if natsgrant.SubjectsOverlap(imp.Subject, "_INBOX_envoy.role-storage.service.>") || natsgrant.SubjectsOverlap(imp.LocalSubject(), "_INBOX_envoy.role-storage.service.>") {
						replyStreams = append(replyStreams, struct {
							account string
							imp     StreamImport
						}{account.Name, imp})
					}
				}
			}
			require.Equal(t, []struct {
				account string
				imp     StreamImport
			}{{account: "CLIENTS", imp: StreamImport{Subject: "envoy.roles.v1.execute", From: "ROLE", Local: SameName()}}}, executeStreams)
			wantReplies := []struct {
				account string
				imp     StreamImport
			}{{account: "ROLE", imp: StreamImport{Subject: "_INBOX_envoy.role-storage.service.>", From: "CLIENTS", Local: SameName()}}}
			if step == StepFirstHold {
				wantReplies = append([]struct {
					account string
					imp     StreamImport
				}{{account: "CLIENTS", imp: StreamImport{Subject: "_INBOX_envoy.>", From: "JETSTREAM", Local: SameName()}}}, wantReplies...)
			}
			require.Equal(t, wantReplies, replyStreams)
			role := mustAccount(t, l, "ROLE")
			require.Contains(t, role.StreamExports, StreamExport{Subject: "envoy.roles.v1.execute", To: []string{"CLIENTS"}})
			clients := mustAccount(t, l, "CLIENTS")
			require.Contains(t, clients.StreamExports, StreamExport{Subject: "_INBOX_envoy.role-storage.service.>", To: []string{"ROLE"}})
		})
	}
}

func TestRoleStorageCrossesOnlyItsBoundedCalls(t *testing.T) {
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			l := declared(t, step, Inputs{})
			want := []ServiceImport{
				{Subject: "$JS.API.INFO", From: "JETSTREAM"},
				{Subject: "notifications.legion.wake", From: "JETSTREAM"},
				{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness", From: roleGraphHolder(step, "STORE")},
				{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-reconciled", From: roleGraphHolder(step, "STORE")},
			}
			add := func(holder, subject string) {
				want = append(want, ServiceImport{Subject: subject, From: roleGraphHolder(step, holder)})
			}
			for _, family := range []string{
				"notifications.envoy.kept.session.>", "notifications.envoy.kept.daemon.>",
				"notifications.envoy.kept.fence.>", "notifications.envoy.kept.expired.>",
				"notifications.envoy.deadletter.r.*.*",
				"notifications.envoy.ownerwake.*",
			} {
				add("JETSTREAM", family)
			}
			add("MAILBOXES", "notifications.envoy.mailbox.role.>")
			add("MAILBOXES", "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES")
			for _, row := range []struct{ bucket, holder string }{
				{"envoy_role_leases", "ROLELEASES"}, {"envoy_role_succession", "ROLESUCCESSION"},
			} {
				stream := "KV_" + row.bucket
				add(row.holder, "$KV."+row.bucket+".>")
				for _, verb := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.PURGE."} {
					add(row.holder, "$JS.API."+verb+stream)
				}
				for _, verb := range []string{"CONSUMER.CREATE.", "CONSUMER.INFO.", "CONSUMER.MSG.NEXT.", "CONSUMER.DELETE."} {
					add(row.holder, "$JS.API."+verb+stream+".*")
				}
			}
			add("STORE", "$KV.envoy_session_marks.roles-fence")
			add("STORE", "$JS.API.DIRECT.GET.KV_envoy_session_marks")
			add("STORE", "$JS.API.CONSUMER.INFO.KV_envoy_session_marks.envoy-roles-envoy_session_marks")
			add("STORE", "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks.envoy-roles-envoy_session_marks")
			add("ROLELEASES", "$JS.API.DIRECT.GET.KV_envoy_role_leases")
			for _, row := range []struct{ stream, holder string }{
				{"ENVOY_MAILBOXES", "MAILBOXES"}, {"ENVOY_NOTIFICATIONS", "JETSTREAM"},
				{"KV_envoy_roles", "ROLECLAIMS"}, {"KV_envoy_sessions", "LEGACY"},
				{"KV_envoy_known_sessions", "LEGACY"}, {"KV_envoy_interests", "LEGACY"},
				{"KV_envoy_private_projects", "CISTATE"}, {"KV_envoy_presence", "PRESENCE"},
				{"KV_envoy_sender_budget", "STORE"},
				{"KV_envoy_session_marks", "STORE"},
			} {
				add(row.holder, "$JS.API.STREAM.INFO."+row.stream)
				add(row.holder, "$JS.API.STREAM.MSG.GET."+row.stream)
			}
			add("STORE", "$KV.envoy_sender_budget.*")
			role := mustAccount(t, l, "ROLE")
			require.ElementsMatch(t, want, role.ServiceImports)
			require.Equal(t, []StreamImport{
				{Subject: "_INBOX_envoy.role-storage.service.>", From: "CLIENTS", Local: SameName()},
			}, role.StreamImports)
			clients := mustAccount(t, l, "CLIENTS")
			require.Contains(t, clients.StreamExports, StreamExport{Subject: "_INBOX_envoy.role-storage.service.>", To: []string{"ROLE"}})
			for _, imp := range role.ServiceImports {
				exporter := mustAccount(t, l, imp.From)
				at := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == imp.Subject })
				require.GreaterOrEqual(t, at, 0, "%s", imp.Subject)
				export := exporter.ServiceExports[at]
				require.Contains(t, export.To, "ROLE")
				streamed := imp.Subject == "$JS.API.DIRECT.GET.KV_envoy_role_leases" || imp.Subject == "$JS.API.DIRECT.GET.KV_envoy_session_marks" || strings.HasPrefix(imp.Subject, "$JS.API.CONSUMER.MSG.NEXT.")
				require.Equal(t, streamed, export.Response.Type == topology.ResponseStream, "%s", imp.Subject)
				if !strings.HasPrefix(imp.Subject, "$JS.API.") {
					require.Equal(t, Response{}, export.Response, "%s", imp.Subject)
				}
				if strings.HasPrefix(imp.Subject, "$JS.API.STREAM.") || strings.HasPrefix(imp.Subject, "$JS.API.CONSUMER.CREATE.") || strings.HasPrefix(imp.Subject, "$JS.API.CONSUMER.INFO.") || strings.HasPrefix(imp.Subject, "$JS.API.CONSUMER.DELETE.") {
					require.Equal(t, Response{}, export.Response, "%s", imp.Subject)
				}
			}
		})
	}
}

func TestRoleListenerLeaseGuardKeepsOnlyLeaderReads(t *testing.T) {
	l := declared(t, StepContainment, Inputs{})
	var got []ServiceImport
	for _, imp := range mustAccount(t, l, "CLIENTS").ServiceImports {
		if strings.Contains(imp.Subject, "KV_envoy_role_leases") && !strings.HasPrefix(imp.Subject, "$JS.FC.") {
			got = append(got, imp)
		}
	}
	require.ElementsMatch(t, []ServiceImport{
		{Subject: "$JS.API.STREAM.INFO.KV_envoy_role_leases", From: "ROLELEASES"},
		{Subject: "$JS.API.STREAM.MSG.GET.KV_envoy_role_leases", From: "ROLELEASES"},
	}, got)
}

func roleGraphHolder(step Step, containment string) string {
	if step == StepFirstHold {
		return "JETSTREAM"
	}
	return containment
}

func TestRoleMarksStorePlacementAndLiteralReadResponses(t *testing.T) {
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			l := declared(t, step, Inputs{})
			holder := roleGraphHolder(step, "STORE")
			require.Equal(t, holder, holderOf(l, "KV_envoy_session_marks"))
			role := mustAccount(t, l, "ROLE")
			require.Nil(t, role.JetStream)
			for _, row := range []struct {
				subject  string
				response Response
			}{
				{"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-reconciled", Response{Type: topology.ResponseSingleton}},
				{"$JS.API.DIRECT.GET.KV_envoy_session_marks", Response{Type: topology.ResponseStream}},
				{"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks.envoy-roles-envoy_session_marks", Response{Type: topology.ResponseStream}},
				{"$JS.API.STREAM.INFO.KV_envoy_session_marks", Response{}},
				{"$JS.API.STREAM.MSG.GET.KV_envoy_session_marks", Response{}},
				{"$JS.API.CONSUMER.INFO.KV_envoy_session_marks.envoy-roles-envoy_session_marks", Response{}},
				{"$KV.envoy_session_marks.roles-fence", Response{}},
			} {
				require.Contains(t, role.ServiceImports, ServiceImport{Subject: row.subject, From: holder})
				exporter := mustAccount(t, l, holder)
				i := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == row.subject })
				require.GreaterOrEqual(t, i, 0, row.subject)
				require.Equal(t, row.response, exporter.ServiceExports[i].Response, row.subject)
				require.Equal(t, []string{"ROLE"}, exporter.ServiceExports[i].To, row.subject)
			}
			for _, account := range l.Accounts {
				if account.Name == "ROLE" {
					continue
				}
				for _, imp := range account.ServiceImports {
					require.NotContains(t, imp.Subject, "envoy_session_marks", "%s imports it", account.Name)
				}
				if account.Name == "FANOUT" {
					continue
				}
				for _, imp := range account.ServiceImports {
					require.False(t, natsgrant.SubjectsOverlap(imp.Subject, "notifications.envoy.ownerwake.*"), "%s imports %s", account.Name, imp.Subject)
					require.False(t, natsgrant.SubjectsOverlap(imp.LocalSubject(), "notifications.envoy.ownerwake.*"), "%s imports %s", account.Name, imp.LocalSubject())
				}
				for _, imp := range account.StreamImports {
					require.False(t, natsgrant.SubjectsOverlap(imp.Subject, "notifications.envoy.ownerwake.*") || natsgrant.SubjectsOverlap(imp.LocalSubject(), "notifications.envoy.ownerwake.*"), "%s imports %s", account.Name, imp.Subject)
				}
			}
		})
	}
}
