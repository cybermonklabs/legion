//go:build natslive

package markcheck_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const privateProject = "SECRET"

// viewer is a person who sees every project but the private one, and that one where seesPrivate is true.
type viewer struct {
	projects    []string
	seesPrivate bool
}

// sees is the rule for a live session, whose projects its checked token names.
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

// shown is what the overview has of a suspended session: its mark, and its projects where they are known.
func (c *rigCase) shown(owner, session string) (native.Mark, []string, bool) {
	c.t.Helper()
	standing, mark := c.standing(owner, session)
	if standing != marks.Stands {
		return mark, nil, false
	}
	ctx, cancel := c.context()
	defer cancel()
	name, err := native.ProjectsKey(owner, session)
	require.NoError(c.t, err)
	stored, err := bus.LastValue(ctx, c.api, fanoutStore, key{fanoutStore, name}.subject(), "markcheck")
	require.NoError(c.t, err)
	var known *native.Projects
	if stored.Data != nil {
		decoded, err := native.DecodeProjects(stored.Data)
		require.NoError(c.t, err)
		known = &decoded
	}
	projects, isKnown := marks.Viewers(mark, known)
	return mark, projects, isKnown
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
	own, err := side.ReadAll(testwait.Context(t))
	require.NoError(t, err)
	unlisted := native.Mark{State: native.MarkStateStands, ID: newID(), At: time.Now().UTC().Truncate(time.Millisecond), Host: "host", Title: "a session without a list"}
	_, err = side.Set(testwait.Context(t), own, "a4", unlisted)
	require.NoError(t, err)
	testwait.Eventually(t, "fan-out answers the mark of the session without a list", func() bool { return c.mail(ownerB, "a4") != nil })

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
				require.Equal(t, v.sees(projects), v.sees(shown), session)
				require.Equal(t, "title of "+session, mark.Title)
				require.Equal(t, "host", mark.Host)
				require.True(t, mark.At.After(began) && mark.At.Before(time.Now()))
			}
			_, _, isKnown := c.shown(ownerB, "a4")
			require.False(t, isKnown, "nobody sees the session without a list")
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
		require.False(t, isKnown)

		name, err := native.ProjectsKey(ownerA, "a1")
		require.NoError(t, err)
		subject := key{fanoutStore, name}.subject()
		mine := c.connect(ownerA)
		require.NoError(t, mine.PublishRequest("$JS.API.DIRECT.GET."+fanoutStore+"."+subject, "_INBOX.markcheck", nil))
		c.refused(mine, `Publish to "$JS.API.DIRECT.GET.`+fanoutStore+"."+subject+`"`)
		c.owner.ends()
		reader, err := markstore.NewReader(mine, native.FanoutBucket, ownerA)
		require.NoError(t, err)
		keys, err := reader.ReadAll(testwait.Context(t))
		require.NoError(t, err)
		require.Len(t, keys.Keys, 3)
		for _, answer := range keys.Keys {
			parsed, ok := native.ParseMarkKey(answer.Name)
			require.True(t, ok)
			require.Equal(t, native.MarkKindMail, parsed.Kind)
		}
	})
}
