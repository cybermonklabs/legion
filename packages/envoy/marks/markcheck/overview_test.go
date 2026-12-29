package markcheck

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/topology"
)

const privateProject = "SECRET"

type viewer struct {
	projects    []string
	seesPrivate bool
}

func (v viewer) sees(projects []string) bool {
	if len(projects) == 0 {
		return true
	}
	return slices.ContainsFunc(projects, func(project string) bool {
		if project == privateProject {
			return v.seesPrivate
		}
		return slices.Contains(v.projects, project)
	})
}

func TestOverview(t *testing.T) {
	t.Parallel()
	c := begin(t)
	live := map[string][]string{"a1": {"ALPHA", "BETA"}, "a2": {privateProject}, "a3": {}}
	var agents []*agent
	for session, projects := range live {
		agents = append(agents, c.agent(session, statement{projects: projects}))
	}
	c.owns(agents...)
	began := time.Now().Add(-time.Second)
	c.freezes("a1", "a2", "a3")

	conn := c.connect(ownerB)
	side, err := markstore.NewOwner(conn, ownerB)
	require.NoError(t, err)
	store, err := side.Store(testwait.Context(t))
	require.NoError(t, err)
	unlisted := native.Mark{State: native.MarkStateStands, ID: newID(), At: time.Now().UTC().Truncate(time.Millisecond), Host: "host", Title: "a title of a wrong owner"}
	for _, session := range []string{"a1", "a4"} {
		look, err := side.Look(testwait.Context(t), native.MarkKindMark, session)
		require.NoError(t, err)
		_, err = side.Set(testwait.Context(t), store, look, unlisted)
		require.NoError(t, err)
		testwait.Eventually(t, "fan-out answers the mark of owner-b on "+session, func() bool { return c.mail(ownerB, session) != nil })
	}
	require.Equal(t, native.AnswerStateRefused, c.mail(ownerB, "a1").State)

	for name, v := range map[string]viewer{
		"a viewer of one of two projects":        {projects: []string{"BETA"}},
		"a viewer of another project":            {projects: []string{"GAMMA"}},
		"a viewer of the private project":        {seesPrivate: true},
		"a viewer of everything but the private": {projects: []string{"ALPHA", "BETA", "GAMMA"}},
	} {
		t.Run(name, func(t *testing.T) {
			for session, projects := range live {
				mark, shown, isKnown := c.shown(ownerA, session)
				require.True(t, isKnown, session)
				require.ElementsMatch(t, projects, shown, session)
				require.Equal(t, v.sees(projects), v.sees(shown), session)
				require.Equal(t, "title of "+session, mark.Title)
				require.Equal(t, "host", mark.Host)
				require.True(t, mark.At.After(began) && mark.At.Before(time.Now()))
			}
			_, _, isKnown := c.shown(ownerB, "a4")
			require.False(t, isKnown, "nobody sees the session without a list")
			_, _, isKnown = c.shown(ownerB, "a1")
			require.False(t, isKnown, "nobody sees the mark of a wrong owner")
		})
	}

	t.Run("an owner says nothing of the projects", func(t *testing.T) {
		text, err := native.EncodeMark(unlisted)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(text, &fields))
		fields["projects"] = []string{"ALPHA"}
		widened, err := json.Marshal(fields)
		require.NoError(t, err)
		_, err = native.DecodeMark(widened)
		require.Error(t, err)
		_, err = conn.Request(markKey(ownerB, "a4").subject(), widened, 5*time.Second)
		require.NoError(t, err)
		standing, _ := c.standing(ownerB, "a4")
		require.Equal(t, marks.Unknown, standing)
		_, _, isKnown := c.shown(ownerB, "a4")
		require.False(t, isKnown, "an owner's word on the projects counts for nothing")

		name, err := native.ProjectsKey(ownerA, "a1")
		require.NoError(t, err)
		subject := key{fanoutStore, name}.subject()
		mine := c.connect(ownerA)
		require.NoError(t, mine.PublishRequest("$JS.API.DIRECT.GET."+fanoutStore+"."+subject, "_INBOX.markcheck", nil))
		c.refused(mine, `Publish to "$JS.API.DIRECT.GET.`+fanoutStore+"."+subject+`"`)
		c.owner.ends()
		_, err = c.js.ResetConsumerToSequence(testwait.Context(t), fanoutStore, topology.OwnerReaderName(ownerA), 1)
		require.NoError(t, err)
		reader, err := markstore.NewOwner(mine, ownerA)
		require.NoError(t, err)
		brought := map[native.MarkKeyName]struct{}{}
		for looks := []markstore.Look{{}}; len(looks) > 0; {
			looks, err = reader.Changes(testwait.Context(t), native.MarkKindMail, time.Second)
			require.NoError(t, err)
			for _, look := range looks {
				brought[look.Key] = struct{}{}
			}
		}
		want := map[native.MarkKeyName]struct{}{}
		for session := range live {
			want[native.MarkKeyName{Kind: native.MarkKindMail, Owner: ownerA, Session: session}] = struct{}{}
		}
		require.Equal(t, want, brought, "the reader brings no key of the projects")
	})
}

func TestOverviewASessionThatLosesAProjectIsNoLongerShownByIt(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", statement{projects: []string{"ALPHA", "BETA"}})
	c.owns(a)
	c.freezes("a1")
	_, shown, _ := c.shown(ownerA, "a1")
	require.ElementsMatch(t, []string{"ALPHA", "BETA"}, shown)
	c.restates("a1", "BETA")
	testwait.Eventually(t, "who sees ALPHA alone sees the session no longer", func() bool {
		_, shown, isKnown := c.shown(ownerA, "a1")
		return isKnown && slices.Equal(shown, []string{"BETA"})
	})
	c.passes(2)
	require.True(t, a.frozen())
}
