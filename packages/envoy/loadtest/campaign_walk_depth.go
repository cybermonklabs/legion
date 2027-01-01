package main

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// campaignWalkDepth is how deep the server of every run walks a meaning graph: one depth for the whole campaign,
// since its shapes are compared with each other. Breaks says why the queued runs wait for a word on it.
type campaignWalkDepth struct {
	DispatchEnv map[string]string `json:"dispatch_env,omitempty"`
	From        string            `json:"from,omitempty"`
	Breaks      string            `json:"breaks,omitempty"`
	HeldAt      *time.Time        `json:"held_at,omitempty"`
	WordAt      *time.Time        `json:"word_at,omitempty"`
}

type campaignGraphReads struct {
	GraphReads *struct {
		Depth struct {
			Result      string            `json:"result"`
			DispatchEnv map[string]string `json:"dispatch_env"`
		} `json:"depth"`
	} `json:"graph_reads"`
}

const campaignWalkDepthWait = "-walk-depth REFERENCE[,NAME=VALUE]..."

var campaignWalkDepthValue = regexp.MustCompile(`^[A-Za-z0-9._:/-]{0,64}$`)

// takeWalkDepth takes the depth that a prepared copy chose for the campaign, or holds its runs where the copy
// chose none or another than the campaign's.
func (c *campaign) takeWalkDepth(d *campaignDump, cp *campaignCopy, r campaignGraphReads) {
	if r.GraphReads == nil {
		return
	}
	depth, who := r.GraphReads.Depth, fmt.Sprintf("dump %d's copy %s", d.Index, cp.Key)
	env, why := depth.DispatchEnv, ""
	switch err := c.walkDepthEnv(env); {
	case depth.Result == "missed":
		why = "no depth of the graph walk finds enough of the exact answers on " + who
	case depth.Result != "chosen" && depth.Result != "deeper":
		why = "there is no reading of the depth of the graph walk on " + who
	case err != nil:
		why = "the depth that passed on " + who + " cannot be set: " + err.Error()
	case c.st.WalkDepth == nil:
		c.st.WalkDepth = &campaignWalkDepth{DispatchEnv: env, From: who + " (" + depth.Result + ")"}
		c.say("every run walks the meaning graphs with %s, which %s", walkDepthText(env), c.st.WalkDepth.From)
		return
	case c.st.WalkDepth.From == "":
		why = who + " chose " + walkDepthText(env)
	case !maps.Equal(c.st.WalkDepth.DispatchEnv, env):
		why = fmt.Sprintf("%s chose %s, and the campaign's runs so far have %s, from %s", who, walkDepthText(env), walkDepthText(c.st.WalkDepth.DispatchEnv), c.st.WalkDepth.From)
	default:
		return
	}
	if c.st.WalkDepth == nil {
		c.st.WalkDepth = &campaignWalkDepth{}
	}
	h, at := c.st.WalkDepth, c.now()
	if h.Breaks == "" {
		h.HeldAt, h.WordAt = &at, nil
	}
	h.Breaks = strings.TrimPrefix(h.Breaks+"; "+why, "; ")
	c.say("FOR INFRA-7302'S ARCHITECT AND INFRA-7170'S ARCHITECT: no further run is made: %s. The runs wait for the word on the one depth of the campaign, -resume %s", why, campaignWalkDepthWait)
}

func (c *campaign) walkDepthEnv(env map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(env)) {
		switch {
		case !tableEnvName.MatchString(name), !campaignWalkDepthValue.MatchString(env[name]):
			return fmt.Errorf("%q is not a setting of the server", name+"="+env[name])
		case name == tablePrewarmScopeEnv, slices.Contains(tableProductionEnv, name),
			slices.ContainsFunc(c.table.Shapes, func(s tableShape) bool { _, set := s.DispatchEnv[name]; return set }):
			return fmt.Errorf("the shapes table or the campaign sets %s", name)
		}
	}
	return nil
}

func walkDepthText(env map[string]string) string {
	var set []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		set = append(set, name+"="+env[name])
	}
	return cmp.Or(strings.Join(set, " "), "no setting, so the server's own depth")
}

func (c *campaign) walkDepthHolds() bool { return c.st.WalkDepth != nil && c.st.WalkDepth.Breaks != "" }

func (c *campaign) heldForWalkDepth(j *campaignJob) bool {
	return j.Role == campaignRoleShape && j.State == jobQueued && c.walkDepthHolds()
}

func (c *campaign) walkDepthWord(v string) error {
	ref, settings, more := strings.Cut(v, ",")
	env := map[string]string{}
	ok := strings.TrimSpace(ref) != "" && !strings.Contains(ref, "=")
	if more {
		for setting := range strings.SplitSeq(settings, ",") {
			name, value, set := strings.Cut(setting, "=")
			env[name], ok = value, ok && set
		}
	}
	if !ok {
		return fmt.Errorf("-walk-depth %q is not REFERENCE[,NAME=VALUE]...: where the word was posted, and the server's settings, none for its own depth", v)
	}
	if err := c.walkDepthEnv(env); err != nil {
		return fmt.Errorf("-walk-depth %q: %w", v, err)
	}
	if !c.walkDepthHolds() {
		return errors.New("-walk-depth comes where the campaign's runs wait for a word on the depth, and none waits for it")
	}
	h, at := c.st.WalkDepth, c.now()
	c.say("the word on the depth (%s): every run from now on walks the meaning graphs with %s; they waited since %s", ref, walkDepthText(env), h.Breaks)
	h.DispatchEnv, h.From, h.Breaks, h.WordAt = env, "the word of "+stampUTC(at)+", "+ref, "", &at
	return nil
}
