package main

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// campaignWalkDepth is how deep the runs' server walks a meaning graph on one prepared copy: the settings that
// the copy's own reading chose, or those of the word that came where the reading chose none.
type campaignWalkDepth struct {
	Result      string            `json:"result"`
	Breaks      string            `json:"breaks,omitempty"`
	DispatchEnv map[string]string `json:"dispatch_env,omitempty"`
	Word        string            `json:"word,omitempty"`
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

var campaignWalkDepthValue = regexp.MustCompile(`^[A-Za-z0-9._:/-]{0,64}$`)

func (c *campaign) walkDepthRead(r campaignGraphReads) *campaignWalkDepth {
	if r.GraphReads == nil {
		return nil
	}
	depth := r.GraphReads.Depth
	h := &campaignWalkDepth{Result: depth.Result, DispatchEnv: depth.DispatchEnv}
	switch err := c.walkDepthEnv(depth.DispatchEnv); {
	case depth.Result == "missed":
		h.Breaks = "no depth of its graph walk finds enough of the exact answers"
	case depth.Result != "chosen" && depth.Result != "deeper":
		h.Breaks = "its prepare has no reading of the depth of the graph walk"
	case err != nil:
		h.Breaks, h.DispatchEnv = "the depth that passed cannot be set: "+err.Error(), nil
	}
	return h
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

func (h *campaignWalkDepth) text() string {
	var set []string
	for _, name := range slices.Sorted(maps.Keys(h.DispatchEnv)) {
		set = append(set, name+"="+h.DispatchEnv[name])
	}
	return cmp.Or(strings.Join(set, " "), "no setting, so the server's own depth")
}

func (c *campaign) walkDepthHolds(d *campaignDump, cp *campaignCopy) bool {
	h := c.searchIndexCopy(d, cp).WalkDepth
	return h != nil && h.Breaks != "" && h.Word == ""
}

func (c *campaign) heldForWalkDepth(j *campaignJob) bool {
	if j.Role != campaignRoleShape || j.State != jobQueued {
		return false
	}
	d := c.st.Dumps[j.Dump-1]
	cp, _ := c.copyOf(d, j.Shape)
	return c.walkDepthHolds(d, cp)
}

func walkDepthWait(d *campaignDump, cp *campaignCopy) string {
	return fmt.Sprintf("-walk-depth %s@%s=REFERENCE[,NAME=VALUE]...", cp.Instance, stampUTC(d.Snapshot))
}

func (c *campaign) walkDepthWaits() []string {
	var waits []string
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
				serving, _ := c.copyOf(d, j.Shape)
				return j.Dump == d.Index && c.heldForWalkDepth(j) && c.searchIndexCopy(d, serving) == cp
			}) {
				waits = append(waits, fmt.Sprintf("the copy %s makes no run (%s): the word on the depth, %s", cp.Key, cp.WalkDepth.Breaks, walkDepthWait(d, cp)))
			}
		}
	}
	return waits
}

func (c *campaign) walkDepthOf(v string) (*campaignDump, *campaignCopy, string, map[string]string, error) {
	key, word, _ := strings.Cut(v, "=")
	instance, snapshot, _ := strings.Cut(key, "@")
	ref, settings, more := strings.Cut(word, ",")
	when, err := time.Parse(time.RFC3339, snapshot)
	env, ok := map[string]string{}, err == nil && instance != "" && strings.TrimSpace(ref) != ""
	if more {
		for setting := range strings.SplitSeq(settings, ",") {
			name, value, set := strings.Cut(setting, "=")
			env[name], ok = value, ok && set
		}
	}
	if !ok {
		return nil, nil, "", nil, fmt.Errorf("-walk-depth %q is not COPY@SNAPSHOT=REFERENCE[,NAME=VALUE]...: the copy's instance, its dump's RFC 3339 snapshot, where the word was posted, and the server's settings, none for its own depth", v)
	}
	if err := c.walkDepthEnv(env); err != nil {
		return nil, nil, "", nil, fmt.Errorf("-walk-depth %q: %w", v, err)
	}
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if d.Snapshot.Equal(when) && cp.Instance == instance && c.walkDepthHolds(d, cp) && cp.WalkDepth != nil {
				return d, cp, ref, env, nil
			}
		}
	}
	return nil, nil, "", nil, fmt.Errorf("-walk-depth %q names no copy of the campaign on the dump of that snapshot whose runs wait for a word on the depth", v)
}
