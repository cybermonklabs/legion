//go:build testhooks

package issues_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAsksRecipientReadsItsProject(t *testing.T) {
	t.Parallel()
	const limitedInsider, unknown = "dave@example.com", "nobody@example.com"
	rig := newShownRosterRig(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedInsider, "restricted", apitest.PrivateTestProject)
	pool := rig.Served.Deps.Store.Pool
	refusal := func(caller, recipient, project string) string {
		t.Helper()
		err := core.RequireAskRecipientReadsProject(rig.contextOf(t, caller), pool, recipient, model.CanonicalLogin(recipient), project)
		if err == nil {
			return ""
		}
		var refused *apicode.Refused
		if !errors.As(err, &refused) || refused.Code != apicode.AssigneeNotAllowed {
			t.Fatalf("%s names %s for %q: %v, want the refusal of an assignee", caller, recipient, project, err)
		}
		return refused.Message
	}
	requireAccepted := func(when, caller, recipient, project string) {
		t.Helper()
		if refused := refusal(caller, recipient, project); refused != "" {
			t.Errorf("%s, %s may not name %s for %q: %s", when, caller, recipient, project, refused)
		}
	}
	requireAccepted("while everything is public", apitest.BrokerTestPerson, fullOutsider, apitest.PrivateTestProject)
	requireAccepted("while everything is public", limitedInsider, fullOutsider, apitest.PrivateTestProject)
	rig.MakePrivate(t)

	for _, caller := range []string{apitest.BrokerTestPerson, limitedInsider} {
		requireAccepted("with a private project", caller, limitedInsider, apitest.PrivateTestProject)
		requireAccepted("with a private project", caller, apitest.BrokerTestPerson, apitest.PrivateTestProject)
		requireAccepted("with a private project", caller, fullOutsider, apitest.BrokerTestProject)
		requireAccepted("with a private project", caller, fullOutsider, "")
		for _, outsider := range []string{fullOutsider, limitedOutsider} {
			if refusal(caller, outsider, apitest.PrivateTestProject) == "" {
				t.Errorf("%s names %s, who may not read the project, for an ask in it", caller, outsider)
			}
		}
	}
	_, err := core.AllowedProjectLoginForTest(rig.contextOf(t, limitedInsider), pool, unknown, func() (string, error) { return apitest.PrivateTestProject, nil })
	if err == nil {
		t.Fatalf("%s names %s, whom nobody knows", limitedInsider, unknown)
	}
	if got, want := refusal(limitedInsider, fullOutsider, apitest.PrivateTestProject), strings.ReplaceAll(err.Error(), unknown, fullOutsider); got != want {
		t.Errorf("a limited member who names an outsider is told %q, and one who names nobody %q, want one answer", got, want)
	}
}

func TestALimitedMemberIsNotToldWhoHasSignedIn(t *testing.T) {
	t.Parallel()
	const unknown = "Nobody"
	rig := newShownRosterRig(t)
	rig.MakePrivate(t)
	pool := rig.Served.Deps.Store.Pool
	for _, caller := range []string{apitest.BrokerTestPerson, fullOutsider, limitedOutsider} {
		if login, err := core.WaitingOnLogin(rig.contextOf(t, caller), pool, fullOutsider); err != nil || login != fullOutsider {
			t.Errorf("%s lists what waits on %s: %q, %v", caller, fullOutsider, login, err)
		}
		login, err := core.WaitingOnLogin(rig.contextOf(t, caller), pool, unknown)
		if caller == limitedOutsider {
			if err != nil || login != model.CanonicalLogin(unknown) {
				t.Errorf("the limited member %s lists what waits on a person nobody knows: %q, %v, want the answer for a person who has signed in", caller, login, err)
			}
		} else if err == nil {
			t.Errorf("%s lists what waits on %q, whom nobody knows", caller, login)
		}
	}
}
