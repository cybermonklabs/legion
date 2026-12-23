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
type DaemonConsumer struct {
	Name, Filter string
	Intake       bool   // Opened by the daemon's shared intake loop.
	Dispatch     bool   // Its progress counts toward Dispatch admission.
	Probe        bool   // Intake reads waiting metadata on <Name>-probe.
	StartsAfter  string // The old durable whose ack floor seeds this new row.
	MoveFailures bool   // This filter matched the predecessor; carry its open retry records.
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
	wake := name(consumernames.DaemonWake)
	return []DaemonConsumer{
		{Name: dispatch, Filter: issues, Intake: true, Dispatch: true, Probe: true},
		{Name: name(consumernames.DaemonProject), Filter: updated("*"), Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch, MoveFailures: true},
		{Name: name(consumernames.DaemonProjectAccess), Filter: bus.DispatchTopicPrefix + "project.*.project.access_changed", Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch, MoveFailures: true},
		{Name: name(consumernames.DaemonGitHub), Filter: contracts.GithubTopicPrefix + ">", Intake: true, Probe: true},
		{Name: wake, Filter: bus.LegionWakeTopic, Intake: true, Probe: true},
		{Name: name(consumernames.DaemonPrivateDispatch), Filter: privatePrefix + issues, Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch},
		{Name: name(consumernames.DaemonPrivateProject), Filter: privatePrefix + updated(project), Intake: true, Dispatch: true, Probe: true, StartsAfter: dispatch},
		{Name: name(consumernames.DaemonPrivateWake), Filter: privatePrefix + bus.LegionWakeTopic, Intake: true, Probe: true, StartsAfter: wake},
		{Name: name(consumernames.DaemonProjectWake), Filter: plain, Probe: true},
		{Name: name(consumernames.DaemonProjectWake), Filter: private, Probe: true},
		{Name: consumernames.DaemonHandoffName(token), Filter: listenerwire.LegionHandoffSubject(token, ">")},
	}, nil
}

func DaemonEarlierConsumers(project string) []string {
	return []string{daemonConsumerPrefix + project + "-dispatch-server"}
}

// DaemonWakeRetirementAllows gives only the two literal deletes for a fixed project wake pair.
func DaemonWakeRetirementAllows(project string) ([2]string, error) {
	if !daemonProjectKey.MatchString(project) {
		return [2]string{}, fmt.Errorf("natsgrant: invalid daemon project %q", project)
	}
	name := consumernames.DaemonConsumerName(project, consumernames.DaemonProjectWake)
	return [2]string{
		daemonConsumerCall("DELETE", name),
		daemonConsumerCall("DELETE", consumernames.FixedAlternateName(name)),
	}, nil
}

// CheckScopedDaemonDeletes checks the final scoped grant, including wildcards
// and allows added after the initial grant was scoped.
func CheckScopedDaemonDeletes(grant Permissions, projects []string, retireProject string) error {
	var pair [2]string
	if retireProject != "" {
		var err error
		pair, err = DaemonWakeRetirementAllows(retireProject)
		if err != nil {
			return err
		}
		if len(projects) != 1 || projects[0] != retireProject {
			return fmt.Errorf("retirement project is not the daemon's only exchange project")
		}
		for _, allow := range pair {
			if !slices.Contains(grant.Publish, allow) {
				return fmt.Errorf("the scoped daemon grant lacks a fixed wake retirement allow")
			}
		}
	}
	for _, allow := range grant.Publish {
		if !bus.SubjectsOverlap(allow, jsAPI+"CONSUMER.DELETE.>") {
			continue
		}
		if retireProject != "" && (allow == pair[0] || allow == pair[1]) ||
			slices.ContainsFunc(projects, func(project string) bool {
				return slices.ContainsFunc(DaemonEarlierConsumers(project), func(name string) bool {
					return allow == daemonConsumerCall("DELETE", name)
				})
			}) {
			continue
		}
		return fmt.Errorf("the scoped daemon grant has an unauthorized consumer DELETE allow")
	}
	return nil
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
			physical := logical + "~" + generation
			// The public and private forms of wake-project use the same durable name.
			grant := Permissions{
				Publish: []string{
					daemonConsumerCall("INFO", physical),
					daemonConsumerCall("MSG.NEXT", physical),
					jsAck + bus.Stream + "." + physical + ".>",
				},
				Subscribe: []string{InboxPrefix(account) + ".>"},
			}
			for _, variant := range rows {
				if variant.Name == logical {
					grant.Publish = append(grant.Publish, daemonConsumerCall("CREATE", physical)+"."+variant.Filter)
				}
			}
			return grant, nil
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

// WithinProjects narrows the daemon grant using the account's exchange projects.
// Recognize every input entry so a wider grant cannot silently enter this path.
func WithinProjects(grant Permissions, projects []string, account string) (Permissions, error) {
	if account == "" || len(projects) == 0 {
		return Permissions{}, fmt.Errorf("natsgrant: scoped daemon needs an account and at least one project")
	}
	if len(grant.PublishDeny)+len(grant.SubscribeDeny) != 0 {
		return Permissions{}, fmt.Errorf("natsgrant: scoped daemon does not accept deny entries in its source grant")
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
	const roleExceptions = bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"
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
			// This call returns any stored message by sequence, regardless of filters.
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
			// The rate publisher checks that ClickHouse will keep its message before sending it.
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
		case roleExceptions:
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
	}
	pub(daemonFanoutReadiness)
	return out, nil
}
