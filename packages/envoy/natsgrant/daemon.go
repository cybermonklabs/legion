package natsgrant

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	daemonConsumerPrefix  = "legion-go-"
	daemonConsumerAPI     = jsAPI + "CONSUMER."
	daemonStreamInfo      = jsAPI + "STREAM.INFO." + bus.Stream
	daemonStreamGet       = jsAPI + "STREAM.MSG.GET." + bus.Stream
	daemonFanoutReadiness = jsAPI + "DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
)

var daemonProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

var daemonGeneration = regexp.MustCompile(fmt.Sprintf(`^[a-zA-Z0-9]{%d}$`, consumernames.FreshSuffixLength))

// DaemonConsumer is a named consumer and its one authorized filter. NATS validates
// the subject against the consumer request's filter; a bare create cannot do that.
// A daemon opens a consumer with FixedName under Name in both naming modes, and starts it at the
// beginning of its subject when it is new or lost. The auth service still grants its changing names,
// so that the two can be updated in any order, unless NoGenerations says that no daemon release opens
// one.
type DaemonConsumer struct {
	Name, Filter  string
	Intake        bool
	Dispatch      bool
	Probe         bool
	StartsAfter   string
	MoveFailures  bool
	FixedName     bool
	NoGenerations bool
}

func DaemonConsumers(project string) ([]DaemonConsumer, error) {
	if !daemonProjectKey.MatchString(project) {
		return nil, fmt.Errorf("natsgrant: invalid daemon project %q", project)
	}
	plain, err := listenerwire.ProjectWakeSubject(project, false)
	if err != nil {
		return nil, err
	}
	private, err := listenerwire.ProjectWakeSubject(project, true)
	if err != nil {
		return nil, err
	}
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return nil, err
	}
	name := func(kind consumernames.DaemonConsumerKind) string {
		return consumernames.DaemonConsumerName(project, kind)
	}
	dispatch := name(consumernames.DaemonDispatch)
	privatePrefix := "private." + project + "."
	issues := contracts.DispatchIssueTopicPrefix + ">"
	updated := func(key string) string { return bus.DispatchTopicPrefix + "project." + key + ".project.updated" }
	return []DaemonConsumer{
		{Name: dispatch, Filter: issues, Intake: true, Dispatch: true, Probe: true},
		{Name: name(consumernames.DaemonProject), Filter: updated("*"), Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch, MoveFailures: true},
		{Name: name(consumernames.DaemonProjectAccess), Filter: bus.DispatchTopicPrefix + "project.*.project.access_changed", Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch, MoveFailures: true},
		{Name: name(consumernames.DaemonGitHub), Filter: contracts.GithubTopicPrefix + ">", Intake: true, Probe: true},
		{Name: name(consumernames.DaemonWake), Filter: bus.LegionWakeTopic, Intake: true, Probe: true},
		{Name: name(consumernames.DaemonKept), Filter: bus.KeptDaemonPrefix + project + ".>", Intake: true},
		{Name: name(consumernames.DaemonPrivateDispatch), Filter: privatePrefix + issues, Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch},
		{Name: name(consumernames.DaemonPrivateProject), Filter: privatePrefix + updated(project), Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch},
		{Name: name(consumernames.DaemonPrivateWake), Filter: private, Intake: true, Probe: true, FixedName: true},
		{Name: name(consumernames.DaemonProjectWake), Filter: plain, Intake: true, Probe: true, FixedName: true, NoGenerations: true},
		{Name: consumernames.DaemonHandoffName(token), Filter: listenerwire.LegionHandoffSubject(token, ">")},
	}, nil
}

func DaemonEarlierConsumers(project string) []string {
	return []string{daemonConsumerPrefix + project + "-dispatch-server"}
}

// DeletesDaemonEarlierConsumer reports whether the publish entry is the deletion of one project's
// earlier consumer (DaemonEarlierConsumers) by its full name.
func DeletesDaemonEarlierConsumer(entry string) bool {
	name, deletes := strings.CutPrefix(entry, daemonConsumerCall("DELETE", ""))
	project, _, _ := strings.Cut(strings.TrimPrefix(name, daemonConsumerPrefix), "-")
	return deletes && daemonProjectKey.MatchString(project) && slices.Contains(DaemonEarlierConsumers(project), name)
}

// DaemonGenerationGrant holds a fresh consumer's connection to the exact physical name
// it opens. The connection name can select a generation, not a project or filter.
func DaemonGenerationGrant(projects []string, account, connection string) (Permissions, error) {
	name, _, _ := strings.Cut(connection, " ")
	logical, generation, _ := strings.Cut(name, "/")
	if !daemonGeneration.MatchString(generation) {
		return Permissions{}, fmt.Errorf("natsgrant: invalid daemon consumer generation %q", name)
	}
	for _, project := range projects {
		rows, err := DaemonConsumers(project)
		if err != nil {
			return Permissions{}, err
		}
		for _, row := range rows {
			if row.Name != logical {
				continue
			}
			if row.NoGenerations {
				return Permissions{}, fmt.Errorf("natsgrant: daemon consumer %q has a fixed name and no generations", logical)
			}
			physical := logical + "~" + generation
			grant := Permissions{
				Publish: []string{
					daemonConsumerCall("CREATE", physical) + "." + row.Filter,
					daemonConsumerCall("INFO", physical),
					daemonConsumerCall("MSG.NEXT", physical),
					jsAck + bus.Stream + "." + physical + ".>",
				},
				Subscribe: []string{InboxPrefix(account) + ".>"},
			}
			return built(grant), nil
		}
	}
	return Permissions{}, fmt.Errorf("natsgrant: daemon consumer %q is outside the account's projects", logical)
}

func daemonConsumerCall(verb, name string) string {
	return daemonConsumerAPI + verb + "." + bus.Stream + "." + name
}

// InboxPrefix is injective over verified service accounts, including ones with
// underscores. The escaped account is one NATS token, not a wildcard or prefix match.
func InboxPrefix(account string) string {
	const digits = "0123456789abcdef"
	var out strings.Builder
	out.Grow(len("_INBOX.") + len(account))
	out.WriteString("_INBOX.")
	for i := range len(account) {
		c := account[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' {
			out.WriteByte(c)
		} else {
			out.WriteByte('_')
			out.WriteByte(digits[c>>4])
			out.WriteByte(digits[c&15])
		}
	}
	return out.String()
}

// WithinProjects narrows the daemon grant using the account's exchange projects. For each project it adds
// the daemon's own rights at the role service, which a daemon with an entry for every project does not get:
// the publish of its role send and of its question who holds a role, and the subscribe of its replies.
// Recognize every input entry so a wider grant cannot silently enter this path.
// A source deny that a narrowed row still reaches must stay a deny of the result, or the
// narrowing would allow what the source refuses. built() adds its own denies wherever a row
// reaches one, so they never refuse a source.
func WithinProjects(grant Permissions, projects []string, account string) (Permissions, error) {
	if account == "" || len(projects) == 0 {
		return Permissions{}, fmt.Errorf("natsgrant: scoped daemon needs an account and at least one project")
	}
	projects = slices.Compact(slices.Sorted(slices.Values(projects)))
	var consumers, probes []DaemonConsumer
	for _, project := range projects {
		rows, err := DaemonConsumers(project)
		if err != nil {
			return Permissions{}, err
		}
		consumers = append(consumers, rows...)
		for _, row := range rows {
			if row.Probe {
				probes = append(probes, DaemonConsumer{Name: row.Name + "-probe", Filter: row.Filter})
			}
		}
	}
	calls := daemonConsumerCall
	out := Permissions{}
	pubSeen := make(map[string]struct{})
	pub := func(subject string) {
		if _, ok := pubSeen[subject]; !ok {
			pubSeen[subject] = struct{}{}
			out.Publish = append(out.Publish, subject)
		}
	}
	for _, entry := range grant.Publish {
		switch entry {
		case daemonStreamInfo, githubRateLane:
			pub(entry)
		case daemonStreamGet:
		case daemonConsumerAPI + "CREATE." + bus.Stream + ".>":
			for _, c := range consumers {
				pub(calls("CREATE", c.Name) + "." + c.Filter)
			}
			for _, c := range probes {
				pub(calls("CREATE", c.Name) + "." + c.Filter)
				pub(calls("CREATE", c.Name+"-leader") + "." + c.Filter)
			}
		case daemonConsumerAPI + "INFO." + bus.Stream + ".>":
			for _, c := range consumers {
				pub(calls("INFO", c.Name))
			}
			pub(calls("INFO", bus.ClickHouseDurable))
		case daemonConsumerAPI + "MSG.NEXT." + bus.Stream + ".>":
			for _, c := range consumers {
				pub(calls("MSG.NEXT", c.Name))
			}
			for _, c := range probes {
				pub(calls("MSG.NEXT", c.Name))
			}
		case jsAck + bus.Stream + ".>":
			for _, c := range consumers {
				pub(jsAck + bus.Stream + "." + c.Name + ".>")
			}
		default:
			return Permissions{}, fmt.Errorf("natsgrant: cannot narrow daemon publish subject %q", entry)
		}
	}
	for _, entry := range grant.Subscribe {
		switch entry {
		case inboxes:
			out.Subscribe = append(out.Subscribe, InboxPrefix(account)+".>")
		case listenerwire.GitHubRepositoryCacheSubject:
			out.Subscribe = append(out.Subscribe, entry)
		default:
			return Permissions{}, fmt.Errorf("natsgrant: cannot narrow daemon subscription %q", entry)
		}
	}
	if direction, open := OpenDirection(out); open {
		return Permissions{}, fmt.Errorf("natsgrant: scoped daemon's %s direction would be unrestricted", direction)
	}
	for _, project := range projects {
		for _, name := range DaemonEarlierConsumers(project) {
			pub(calls("DELETE", name))
		}
		role, err := roleDaemon(project)
		if err != nil {
			return Permissions{}, err
		}
		for _, subject := range role.Publish {
			pub(subject)
		}
		out.Subscribe = append(out.Subscribe, role.Subscribe...)
	}
	pub(daemonFanoutReadiness)
	out = built(out)
	if err := keepsSourceDenies(grant, out); err != nil {
		return Permissions{}, err
	}
	return out, nil
}

func roleDaemon(project string) (Permissions, error) {
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return Permissions{}, err
	}
	send, err := native.RoleSendSubject(native.RoleCallerDaemon, token, "")
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the role send of project %q: %w", project, err)
	}
	question, err := native.RoleServiceSubject(native.RoleCallVerbRead, native.RoleCallerDaemon, token, "")
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the question of project %q who holds a role: %w", project, err)
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerDaemon, token, "")
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the role service's replies to project %q: %w", project, err)
	}
	return Permissions{Publish: []string{send, question}, Subscribe: []string{replies + ".>"}}, nil
}

func keepsSourceDenies(source, scoped Permissions) error {
	var lost []string
	for _, side := range []struct {
		name                 string
		denies, allows, kept []string
	}{
		{"publish", source.PublishDeny, scoped.Publish, scoped.PublishDeny},
		{"subscribe", source.SubscribeDeny, scoped.Subscribe, scoped.SubscribeDeny},
	} {
		for _, deny := range side.denies {
			if !slices.Contains(side.kept, deny) && slices.ContainsFunc(side.allows, func(allow string) bool { return SubjectsOverlap(allow, deny) }) {
				lost = append(lost, fmt.Sprintf("%s deny %q", side.name, deny))
			}
		}
	}
	if len(lost) > 0 {
		return fmt.Errorf("natsgrant: the scoped daemon grant would drop its source's %s", strings.Join(lost, ", "))
	}
	return nil
}
