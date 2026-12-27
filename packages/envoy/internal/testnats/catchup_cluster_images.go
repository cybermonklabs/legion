//go:build unix

package testnats

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// catchupImage is one member of an image catch-up cluster: its client URL and its monitoring URL,
// each as Docker published the port, and the configuration file it was started with.
type catchupImage struct {
	url, monitor, config string
}

// startCatchupImages starts the three members of an image catch-up cluster on image, each
// configured with authorization, and answers them in order (catchup_cluster_image.go): nil in a
// build without the natslive tag, which links no container runtime.
var startCatchupImages func(t testing.TB, image, authorization string) []catchupImage

// URLs are the members' client URLs, each the same for the test's life.
func (c *CatchupCluster) URLs() []string {
	if c.images == nil {
		return c.Cluster.URLs()
	}
	urls := make([]string, len(c.images))
	for i, member := range c.images {
		urls[i] = member.url
	}
	return urls
}

// URL is every member's client URL in one, comma-separated, as nats.go takes a server list.
func (c *CatchupCluster) URL() string { return strings.Join(c.URLs(), ",") }

// Name is member i's server name.
func (c *CatchupCluster) Name(i int) string {
	if c.images == nil {
		return c.Cluster.Name(i)
	}
	return memberName(i)
}

// AwaitReady is Cluster.AwaitReady; of an image cluster it waits, until the end of a wait on a
// server's own fact, until each member's monitoring endpoint reports a leader of the JetStream meta
// group among three, and a route to each other member.
func (c *CatchupCluster) AwaitReady(t testing.TB) {
	t.Helper()
	if c.images == nil {
		c.Cluster.AwaitReady(t)
		return
	}
	for i, member := range c.images {
		until(t, boundOf(t), fmt.Sprintf("member %s to route to the others and see a JetStream meta leader of three", c.Name(i)), func() (string, bool) {
			var jsz struct {
				Meta *struct {
					Leader string `json:"leader"`
					Size   int    `json:"cluster_size"`
				} `json:"meta_cluster"`
			}
			var routez struct {
				Routes int `json:"num_routes"`
			}
			if err := monitorRead(t, member.monitor, "/jsz", nil, &jsz); err != nil {
				return err.Error(), false
			}
			if err := monitorRead(t, member.monitor, "/routez", nil, &routez); err != nil {
				return err.Error(), false
			}
			reading := fmt.Sprintf("routes %d, meta %+v", routez.Routes, jsz.Meta)
			return reading, routez.Routes >= len(c.images)-1 && jsz.Meta != nil && jsz.Meta.Leader != "" && jsz.Meta.Size == len(c.images)
		})
	}
}

// AwaitAccountInterest is Cluster.AwaitAccountInterest; of an image cluster it reads each member's
// monitoring endpoint for a subscription in account that subject matches: one of the member's own
// clients (subsz), or one a route carried to it from another member (routez).
func (c *CatchupCluster) AwaitAccountInterest(t testing.TB, account, subject string) {
	t.Helper()
	if c.images == nil {
		c.Cluster.AwaitAccountInterest(t, account, subject)
		return
	}
	for i, member := range c.images {
		until(t, boundOf(t), fmt.Sprintf("member %s to hold interest in %s in account %s", c.Name(i), subject, account), func() (string, bool) {
			held, err := imageInterest(t, member.monitor, account, subject)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("interest %t", held), held
		})
	}
}

// imageInterest reports whether the member whose monitoring endpoint is monitor holds a
// subscription in account that subject matches.
func imageInterest(t testing.TB, monitor, account, subject string) (bool, error) {
	var subsz struct {
		Total int `json:"total"`
	}
	if err := monitorRead(t, monitor, "/subsz", url.Values{"acc": {account}, "test": {subject}, "subs": {"1"}}, &subsz); err != nil {
		return false, err
	}
	if subsz.Total > 0 {
		return true, nil
	}
	var routez struct {
		Routes []struct {
			Account string `json:"account"`
			Subs    []struct {
				Subject string `json:"subject"`
				Sid     string `json:"sid"`
			} `json:"subscriptions_list_detail"`
		} `json:"routes"`
	}
	if err := monitorRead(t, monitor, "/routez", url.Values{"subs": {"detail"}}, &routez); err != nil {
		return false, err
	}
	for _, route := range routez.Routes {
		for _, sub := range route.Subs {
			ofAccount := routeSubscriptionAccount(route.Account, sub.Sid) == account
			if ofAccount && subjectMatches(subject, sub.Subject) {
				return true, nil
			}
		}
	}
	return false, nil
}

// AwaitNoRoutedInterest returns once no other member holds interest in one of subjects, each a
// subscription's own subject, in account that a route from member carried to it, so none sends
// member a request on them. It reads each member's monitoring endpoint (routez).
func (c *CatchupCluster) AwaitNoRoutedInterest(t testing.TB, member int, account string, subjects ...string) {
	t.Helper()
	for i := range c.URLs() {
		if i == member {
			continue
		}
		var monitor string
		if c.images == nil {
			monitor = c.Servers[i].MonitorURL()
		} else {
			monitor = c.images[i].monitor
		}
		until(t, boundOf(t), fmt.Sprintf("member %s to hold no interest from member %s in account %s", c.Name(i), c.Name(member), account), func() (string, bool) {
			var routez struct {
				Routes []struct {
					RemoteName string `json:"remote_name"`
					Account    string `json:"account"`
					Subs       []struct {
						Subject string `json:"subject"`
						Sid     string `json:"sid"`
					} `json:"subscriptions_list_detail"`
				} `json:"routes"`
			}
			if err := monitorRead(t, monitor, "/routez", url.Values{"subs": {"detail"}}, &routez); err != nil {
				return err.Error(), false
			}
			var held []string
			for _, route := range routez.Routes {
				for _, sub := range route.Subs {
					if route.RemoteName == c.Name(member) && routeSubscriptionAccount(route.Account, sub.Sid) == account && slices.Contains(subjects, sub.Subject) {
						held = append(held, sub.Subject)
					}
				}
			}
			return fmt.Sprintf("held %v", held), len(held) == 0
		})
	}
}

// nats-server keys routed interest as `R account subject [queue]`, `L origin account subject
// [queue]` or, on a route without that marker, `account subject [queue]`; a pinned route omits the
// account from the key and reports it on the route instead.
func routeSubscriptionAccount(pinned, sid string) string {
	if pinned != "" {
		return pinned
	}
	account, rest, ok := strings.Cut(sid, " ")
	switch account {
	case "R":
		account, rest, ok = strings.Cut(rest, " ")
	case "L":
		_, rest, ok = strings.Cut(rest, " ")
		if !ok {
			return ""
		}
		account, rest, ok = strings.Cut(rest, " ")
	}
	if !ok || account == "" || rest == "" {
		return ""
	}
	return account
}

// subjectMatches reports whether literal, a publish subject, matches filter, a subscription's
// subject: a * matches one token and a > the rest.
func subjectMatches(literal, filter string) bool {
	tokens, filters := strings.Split(literal, "."), strings.Split(filter, ".")
	for i, f := range filters {
		switch {
		case f == ">":
			return len(tokens) > i
		case i >= len(tokens):
			return false
		case f != "*" && f != tokens[i]:
			return false
		}
	}
	return len(tokens) == len(filters)
}

// AwaitStreamApplied is Cluster.AwaitStreamApplied; of an image cluster it reads the members'
// monitoring endpoints: every member has applied the JetStream meta group's entries up to the
// highest commit index a member reported at the first read (raftz), and one member lists stream of
// account with a leader (jsz).
func (c *CatchupCluster) AwaitStreamApplied(t testing.TB, account, stream string) {
	t.Helper()
	if c.images == nil {
		c.Cluster.AwaitStreamApplied(t, account, stream)
		return
	}
	var commit uint64
	until(t, boundOf(t), fmt.Sprintf("stream %s to be applied by every member and led by one", stream), func() (string, bool) {
		committed, applied := make([]uint64, len(c.images)), make([]uint64, len(c.images))
		for i, member := range c.images {
			var raftz map[string]map[string]struct {
				Committed uint64 `json:"committed"`
				Applied   uint64 `json:"applied"`
			}
			if err := monitorRead(t, member.monitor, "/raftz", url.Values{"group": {"_meta_"}}, &raftz); err != nil {
				return err.Error(), false
			}
			for _, groups := range raftz {
				if meta, ok := groups["_meta_"]; ok {
					committed[i], applied[i] = meta.Committed, meta.Applied
				}
			}
		}
		if commit == 0 {
			commit = slices.Max(committed)
		}
		if commit == 0 || slices.Min(applied) < commit {
			return fmt.Sprintf("meta applied %v, want each at %d", applied, commit), false
		}
		for _, member := range c.images {
			var jsz struct {
				Accounts []struct {
					Name    string `json:"name"`
					Streams []struct {
						Name    string `json:"name"`
						Cluster *struct {
							Leader string `json:"leader"`
						} `json:"cluster"`
					} `json:"stream_detail"`
				} `json:"account_details"`
			}
			if err := monitorRead(t, member.monitor, "/jsz", url.Values{"acc": {account}, "accounts": {"true"}, "streams": {"true"}}, &jsz); err != nil {
				return err.Error(), false
			}
			for _, held := range jsz.Accounts {
				for _, s := range held.Streams {
					if held.Name == account && s.Name == stream && s.Cluster != nil && s.Cluster.Leader != "" {
						return "led by " + s.Cluster.Leader, true
					}
				}
			}
		}
		return "no member lists the stream with a leader", false
	})
}

// AwaitStreamRestored waits for every expected live copy of stream in account to finish restoring.
// Remote members must apply the stream's greatest commit without paused applies or snapshot catch-up.
func (c *CatchupCluster) AwaitStreamRestored(t testing.TB, js natsgo.JetStreamContext, account, stream string) {
	t.Helper()
	if c.images == nil && !c.config.MemberProcesses {
		c.Cluster.AwaitStreamRestored(t, js, account, stream)
		return
	}
	if !c.config.MemberProcesses || len(c.processMembers) == len(c.images) {
		AwaitSettledStream(t, js, stream)
	}
	untilErr(t, boundOf(t), fmt.Sprintf("every live copy of stream %s to finish restoring", stream), func() (error, bool) {
		err := c.imageStreamRestored(t, account, stream)
		return err, err == nil
	})
}

func (c *CatchupCluster) imageStreamRestored(t testing.TB, account, stream string) error {
	running, hosts, copies := 0, 0, 0
	var committed, applied uint64
	for i, member := range c.images {
		if c.config.MemberProcesses && !slices.ContainsFunc(c.processMembers, func(process CatchupMemberProcess) bool {
			return process.Name == memberName(i)
		}) {
			continue
		}
		running++
		var jsz natsserver.JSInfo
		query := url.Values{"acc": {account}, "accounts": {"true"}, "streams": {"true"}, "config": {"true"}, "raft": {"true"}}
		if err := monitorRead(t, member.monitor, "/jsz", query, &jsz); err != nil {
			return err
		}
		var detail *natsserver.StreamDetail
		for _, held := range jsz.AccountDetails {
			if held.Name != account {
				continue
			}
			for j := range held.Streams {
				if held.Streams[j].Name == stream {
					detail = &held.Streams[j]
					break
				}
			}
		}
		if detail == nil {
			continue
		}
		hosts++
		if detail.Config == nil {
			return fmt.Errorf("member %s reports no configuration for stream %s", c.Name(i), stream)
		}
		copies = max(copies, max(1, detail.Config.Replicas))
		if detail.Config.Replicas <= 1 {
			continue
		}
		if detail.RaftGroup == "" {
			return fmt.Errorf("member %s reports no Raft group for stream %s", c.Name(i), stream)
		}
		var raftz natsserver.RaftzStatus
		if err := monitorRead(t, member.monitor, "/raftz", url.Values{"acc": {account}, "group": {detail.RaftGroup}}, &raftz); err != nil {
			return err
		}
		group, found := raftz[account][detail.RaftGroup]
		if !found {
			return fmt.Errorf("member %s reports no Raft state for stream %s", c.Name(i), stream)
		}
		if group.Paused || group.CatchingUp {
			return fmt.Errorf("member %s is restoring stream %s: paused=%t catching_up=%t", c.Name(i), stream, group.Paused, group.CatchingUp)
		}
		committed = max(committed, group.Committed)
		if hosts == 1 || group.Applied < applied {
			applied = group.Applied
		}
	}
	if hosts == 0 {
		return fmt.Errorf("no running member hosts stream %s", stream)
	}
	if expected := min(copies, running); hosts != expected {
		return fmt.Errorf("%d running members host stream %s, want %d live copies of %d configured", hosts, stream, expected, copies)
	}
	if copies > 1 && (committed == 0 || applied < committed) {
		return fmt.Errorf("stream %s has applied through %d, want every live copy at commit %d", stream, applied, committed)
	}
	return nil
}

// monitorRead decodes into what the JSON a member's monitoring endpoint at monitor answers on path
// with query, within the test's own wait (Context).
func monitorRead(t testing.TB, monitor, path string, query url.Values, what any) error {
	target := monitor + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(Context(t), http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("read %s: %s", target, response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(what); err != nil {
		return fmt.Errorf("decode %s: %w", target, err)
	}
	return nil
}
