package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// campaignAsk is what one Job's run asks of each line of the namespace's ResourceQuota, by the line's
// name: CPUs, bytes or objects.
type campaignAsk map[string]float64

const (
	quotaCPU       = "requests.cpu"
	quotaMemory    = "requests.memory"
	quotaEphemeral = "requests.ephemeral-storage"
	quotaStorage   = "requests.storage"
	quotaClaims    = "persistentvolumeclaims"
	quotaPods      = "pods"
	quotaServices  = "services"
)

var quotaLines = []string{quotaCPU, quotaMemory, quotaEphemeral, quotaStorage, quotaClaims, quotaPods, quotaServices}

// quotaLine is the line that name gives: a quota may name the first three without their requests. prefix.
func quotaLine(name string) (string, bool) {
	if slices.Contains([]string{"cpu", "memory", "ephemeral-storage", "storage"}, name) {
		name = "requests." + name
	}
	return name, slices.Contains(quotaLines, name)
}

func parseQuotaAmount(line, v string) (float64, error) {
	if n, ok := strings.CutSuffix(v, "m"); ok && line == quotaCPU {
		milli, err := strconv.ParseFloat(n, 64)
		return milli / 1000, err
	}
	return parseMemoryQuantity(v)
}

func quotaAmount(line string, v float64) string {
	switch line {
	case quotaCPU:
		return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64) + " CPUs"
	case quotaMemory, quotaEphemeral, quotaStorage:
		return strconv.FormatFloat(math.Round(v/(1<<30)*10)/10, 'f', -1, 64) + "Gi"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func parseRoomReserve(v string) (campaignAsk, error) {
	reserve := campaignAsk{}
	for _, pair := range splitList(v) {
		name, amount, ok := strings.Cut(pair, "=")
		line, known := quotaLine(name)
		if !ok || !known {
			return nil, fmt.Errorf("%q is not LINE=AMOUNT, LINE one of %s", pair, strings.Join(quotaLines, ", "))
		}
		n, err := parseQuotaAmount(line, amount)
		if err != nil || !(n >= 0) || math.IsInf(n, 0) {
			return nil, fmt.Errorf("%q gives %s no amount of 0 or more", pair, line)
		}
		if _, twice := reserve[line]; twice {
			return nil, fmt.Errorf("%q gives %s twice", v, line)
		}
		reserve[line] = n
	}
	return reserve, nil
}

// campaignRoomLine is one line of the ResourceQuota that leaves the least of it.
type campaignRoomLine struct {
	Hard float64 `json:"hard"`
	Free float64 `json:"free"`
	From string  `json:"from"`
}

// campaignShort is the line on which a run lacks room.
type campaignShort struct {
	Line         string
	Free, Needed float64
	From         string
}

func (a campaignAsk) String() string {
	var out []string
	for _, line := range quotaLines {
		if v, ok := a[line]; ok {
			out = append(out, quotaAmount(line, v)+" of "+line)
		}
	}
	return strings.Join(out, ", ")
}

func (s campaignShort) String() string {
	return fmt.Sprintf("%s: it needs %s, and %s is free for it (%s)", s.Line, quotaAmount(s.Line, s.Needed), quotaAmount(s.Line, max(s.Free, 0)), s.From)
}

// room is the namespace's room less what -room-reserve keeps for its other tenants.
func (c *campaign) room(ctx context.Context, runs []string) (campaignRoom, error) {
	room, err := c.kube.Room(ctx, runs)
	if err != nil {
		return room, err
	}
	reserve := c.st.Config.RoomReserve
	for line, kept := range reserve {
		if l, ok := room.Lines[line]; ok {
			l.Hard, l.Free = l.Hard-kept, l.Free-kept
			l.From += fmt.Sprintf(", %s of it kept for others", quotaAmount(line, kept))
			room.Lines[line] = l
		}
	}
	for line, free := range map[string]*float64{quotaStorage: room.Storage, quotaClaims: room.Claims} {
		if free != nil {
			*free -= reserve[line]
		}
	}
	return room, nil
}

// roomFor is the store that the run j takes and what it asks of the quota, or the line on which it lacks
// room, which is said once each time it changes.
func (c *campaign) roomFor(ctx context.Context, j *campaignJob, room campaignRoom) (store *campaignRunStore, ask campaignAsk, short *campaignShort, err error) {
	if store, err = c.storeFor(j, room); err != nil {
		return nil, nil, nil, err
	}
	switch {
	case store == nil && !c.st.Config.DryRun:
		if short, err = c.storeShort(j, room); err != nil {
			return nil, nil, nil, err
		}
	case len(room.Lines) > 0:
		if ask, err = c.askOf(ctx, *j.Planned, store); err != nil {
			return nil, nil, nil, err
		}
		short = c.shortOf(j, ask, room)
	}
	if short == nil {
		delete(c.short, j.Name)
		return store, ask, nil, nil
	}
	if c.short[j.Name] != short.Line {
		if c.short == nil {
			c.short = map[string]string{}
		}
		c.short[j.Name] = short.Line
		c.say("dump %d, wave %d: %s's %s run waits for room on %s", j.Dump, j.Wave, j.Shape, j.Kind, short)
	}
	return nil, nil, short, nil
}

// storageLeft is what the Jobs under way leave of the volumes and claims for the run j, less the private
// claim of the recall check that it is to host.
func (c *campaign) storageLeft(j *campaignJob, room campaignRoom) (bytes, claims float64) {
	bytes, claims, _, _ = c.roomLeft(room)
	claims++
	if recall := c.prospectiveRecallBytes(j); recall > 0 {
		bytes, claims = bytes-float64(recall), claims-1
	}
	return bytes, claims
}

func (c *campaign) storeShort(j *campaignJob, room campaignRoom) (*campaignShort, error) {
	plan, err := c.storePlan(*j.Planned)
	if err != nil {
		return nil, err
	}
	free, claims := c.storageLeft(j, room)
	from := cmp.Or(c.st.Config.StorageCapSource, room.From)
	if claims < campaignHubReplicas {
		return &campaignShort{Line: quotaClaims, Free: claims, Needed: campaignHubReplicas, From: room.From}, nil
	}
	return &campaignShort{Line: quotaStorage, Free: free, Needed: c.taking(plan, plan.LeastS).RoomBytes, From: from}, nil
}

// shortOf is the first line that has no room for ask beside what each Job under way asks for and has not
// taken yet, nil where every line has. storeFor holds a counted run's volumes and claims, whose size it
// chooses, so they are checked here in the dry run alone.
func (c *campaign) shortOf(j *campaignJob, ask campaignAsk, room campaignRoom) *campaignShort {
	storage, claims := c.storageLeft(j, room)
	for _, line := range quotaLines {
		l, ok := room.Lines[line]
		if !ok {
			continue
		}
		free := l.Free
		switch line {
		case quotaStorage, quotaClaims:
			if !c.st.Config.DryRun {
				continue
			}
			free = map[string]float64{quotaStorage: storage, quotaClaims: claims}[line]
		default:
			for _, o := range c.claimingJobs() {
				free -= max(o.Asks[line]-room.Used[o.Name][line], 0)
			}
		}
		if ask[line] > free {
			return &campaignShort{Line: line, Free: free, Needed: ask[line], From: l.From}
		}
	}
	return nil
}

// refuseUnheldRuns refuses the runs that would wait for good: the namespace's whole quota could not hold
// them, or, in a dry run, what its other claims leave of it (refuseLeastStores holds a counted run to that).
func (c *campaign) refuseUnheldRuns(ctx context.Context, runs []campaignPlannedRun, room campaignRoom) error {
	_, _, storage, claims := c.roomLeft(room)
	for _, r := range runs {
		var least *campaignRunStore
		if !c.st.Config.DryRun {
			p, err := c.storePlan(r)
			if err != nil {
				return err
			}
			s := c.taking(p, p.LeastS)
			least = &s
		}
		ask, err := c.askOf(ctx, r, least)
		if err != nil {
			return err
		}
		for _, line := range quotaLines {
			l, ok := room.Lines[line]
			if !ok {
				continue
			}
			whole := l.Hard
			if line == quotaStorage || line == quotaClaims {
				if !c.st.Config.DryRun {
					continue
				}
				whole = map[string]float64{quotaStorage: storage, quotaClaims: claims}[line]
			}
			if ask[line] > whole {
				return fmt.Errorf("%s's %s run asks for %s of %s, and the whole quota leaves the campaign %s (%s): no run starts",
					r.Shape, r.Kind, quotaAmount(line, ask[line]), line, quotaAmount(line, whole), l.From)
			}
		}
	}
	return nil
}

// askOf is what the run r with the store asks of the quota, as cluster.sh adds it up from the manifests
// that the run applies.
func (c *campaign) askOf(ctx context.Context, r campaignPlannedRun, store *campaignRunStore) (campaignAsk, error) {
	shape, err := c.shapeOf(r.Shape)
	if err != nil {
		return nil, err
	}
	args := []string{campaignRoleShape, "--namespace", c.st.Config.Namespace}
	if shape.DataCacheGB > 0 {
		args = append(args, "--data-cache")
	}
	size, _ := c.sizeArgs(shape, r, store)
	return c.requests(ctx, append(args, size...))
}

func (c *campaign) requests(ctx context.Context, args []string) (campaignAsk, error) {
	args = append(slices.Clone(args), "--print-requests")
	key := strings.Join(args, "\x00")
	if ask, ok := c.asks[key]; ok {
		return ask, nil
	}
	ask, err := c.tools.RunRequests(ctx, c.st.Config.ClusterSh, args)
	if err != nil {
		return nil, err
	}
	if c.asks == nil {
		c.asks = map[string]campaignAsk{}
	}
	c.asks[key] = ask
	return ask, nil
}

func (podCampaignTools) RunRequests(ctx context.Context, clusterSh string, args []string) (campaignAsk, error) {
	cmd := exec.CommandContext(ctx, clusterSh, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cluster.sh %s --print-requests: %w: %s", args[0], err, lastLines(stderr.String(), 3))
	}
	var ask campaignAsk
	if err := json.Unmarshal(out, &ask); err != nil {
		return nil, fmt.Errorf("cluster.sh %s --print-requests printed no JSON object: %w", args[0], err)
	}
	for _, line := range quotaLines {
		if ask[line] <= 0 {
			return nil, fmt.Errorf("cluster.sh %s --print-requests gives no %s: %s", args[0], line, strings.TrimSpace(string(out)))
		}
	}
	return ask, nil
}

type kubeQuota struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Scopes        []string `json:"scopes"`
		ScopeSelector struct {
			MatchExpressions []struct {
				ScopeName string `json:"scopeName"`
				Operator  string `json:"operator"`
			} `json:"matchExpressions"`
		} `json:"scopeSelector"`
	} `json:"spec"`
	Status struct {
		Hard map[string]string `json:"hard"`
		Used map[string]string `json:"used"`
	} `json:"status"`
}

// ofOtherPods says whether the quota counts only pods that name a priority class, which no pod of a run does.
func (q kubeQuota) ofOtherPods() bool {
	if slices.Contains(q.Spec.Scopes, "PriorityClass") {
		return true
	}
	for _, e := range q.Spec.ScopeSelector.MatchExpressions {
		if e.ScopeName == "PriorityClass" && (e.Operator == "Exists" || e.Operator == "In") {
			return true
		}
	}
	return false
}

func quotaRoom(quotas []kubeQuota) (map[string]campaignRoomLine, error) {
	lines := map[string]campaignRoomLine{}
	for _, q := range quotas {
		if q.ofOtherPods() {
			continue
		}
		for name, hard := range q.Status.Hard {
			line, ok := quotaLine(name)
			if !ok {
				continue
			}
			h, err := parseQuotaAmount(line, hard)
			u := 0.0
			if used, ok := q.Status.Used[name]; ok && err == nil {
				u, err = parseQuotaAmount(line, used)
			}
			if err != nil {
				return nil, fmt.Errorf("the ResourceQuota %s's %s: %w", q.Metadata.Name, name, err)
			}
			if least, ok := lines[line]; !ok || h-u < least.Free {
				lines[line] = campaignRoomLine{Hard: h, Free: h - u, From: fmt.Sprintf("the ResourceQuota %s's %s of %s", q.Metadata.Name, quotaAmount(line, h), name)}
			}
		}
	}
	return lines, nil
}

// usedBy is what the objects of each of runs take of the quota now, by the names that run-job --own-names
// gives them.
func (k kubeCampaignCluster) usedBy(ctx context.Context, runs []string) (map[string]campaignAsk, error) {
	used := map[string]campaignAsk{}
	take := func(name string, ask campaignAsk) {
		run := campaignClaimRun(name, runs)
		if run == "" {
			return
		}
		if used[run] == nil {
			used[run] = campaignAsk{}
		}
		for line, v := range ask {
			used[run][line] += v
		}
	}
	var pods struct {
		Items []kubePodRequests `json:"items"`
	}
	if err := k.list(ctx, "pods", &pods); err != nil {
		return nil, err
	}
	for _, p := range pods.Items {
		if p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
			continue
		}
		ask, err := p.ask()
		if err != nil {
			return nil, err
		}
		take(p.Metadata.Name, ask)
	}
	var services struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := k.list(ctx, "services", &services); err != nil {
		return nil, err
	}
	for _, s := range services.Items {
		take(s.Metadata.Name, campaignAsk{quotaServices: 1})
	}
	return used, nil
}

func (k kubeCampaignCluster) list(ctx context.Context, kind string, into any) error {
	out, err := k.kubectl(ctx, "get", kind, "-o", "json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		return fmt.Errorf("kubectl get %s: %w", kind, err)
	}
	return nil
}

type kubePodRequests struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Containers     []kubeContainerRequests `json:"containers"`
		InitContainers []kubeContainerRequests `json:"initContainers"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type kubeContainerRequests struct {
	RestartPolicy string `json:"restartPolicy"`
	Resources     struct {
		Requests map[string]string `json:"requests"`
	} `json:"resources"`
}

// ask is what the pod takes of the quota: its containers and sidecars together, or its largest plain init
// container, which runs before them.
func (p kubePodRequests) ask() (campaignAsk, error) {
	ask, first := campaignAsk{quotaPods: 1}, campaignAsk{}
	add := func(into campaignAsk, c kubeContainerRequests, join func(a, b float64) float64) error {
		for name, v := range c.Resources.Requests {
			line, ok := quotaLine(name)
			if !ok {
				continue
			}
			n, err := parseQuotaAmount(line, v)
			if err != nil {
				return fmt.Errorf("the pod %s's request of %s: %w", p.Metadata.Name, name, err)
			}
			into[line] = join(into[line], n)
		}
		return nil
	}
	sum := func(a, b float64) float64 { return a + b }
	for _, c := range p.Spec.Containers {
		if err := add(ask, c, sum); err != nil {
			return nil, err
		}
	}
	for _, c := range p.Spec.InitContainers {
		into, join := first, math.Max
		if c.RestartPolicy == "Always" {
			into, join = ask, sum
		}
		if err := add(into, c, join); err != nil {
			return nil, err
		}
	}
	for line, v := range first {
		ask[line] = max(ask[line], v)
	}
	return ask, nil
}
