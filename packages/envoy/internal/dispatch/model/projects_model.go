package model

import (
	"time"
)

// MemberKind is how a person belongs to the deployment: a full member signed in under the
// sign-in domain, and a restricted member signed in because a project's access list names them.
// MemberNone is a login no `people` row holds.
type MemberKind string

const (
	MemberNone       MemberKind = ""
	MemberFull       MemberKind = "full"
	MemberRestricted MemberKind = "restricted"
)

// MemberKinds are the stored kinds of a member. MemberNone means there is no member row.
var MemberKinds = []MemberKind{MemberFull, MemberRestricted}

// Member is one person Dispatch holds, as the member routes answer it (GET /api/v2/members): the
// email they signed in with and their member kind.
type Member struct {
	Email      string `json:"email"`
	MemberKind string `json:"member_kind" enum:"full,restricted"`
}

// Project groups native issues under a short key.
type Project struct {
	Key            string    `json:"key"`
	Name           string    `json:"name"`
	OpenAsks       int       `json:"open_asks"`
	GatedSteps     []string  `json:"gated_steps"`
	DefaultRepo    *string   `json:"default_repo,omitempty"`
	ProvenSessions bool      `json:"proven_sessions"`
	RankRevision   *int64    `json:"rank_revision,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// ProjectCreatedPayload is `project.created`'s row: the project as the create wrote it, and its
// visibility after the write, which Legion's event store reads to keep a private project's rows
// out of what every tailnet member reads (internal/dispatch/telemetry). The project reads answer
// Project, which carries no visibility.
type ProjectCreatedPayload struct {
	Project
	Visibility string `json:"visibility" enum:"public,private"`
}

// WithRankRevision records the project's delivery-rank revision at event insertion.
func (p ProjectCreatedPayload) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
}

const ProjectRankOrderField = "rank_order"

// ProjectRankOrder is the committed order of issues that wait for a slot.
type ProjectRankOrder struct {
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys" nullable:"false"`
}

// ProjectUpdatedEventPayload is `project.updated`: the project as the write left it. The write of a
// project's rank order alone names that field in Changed and carries the order; every other write
// leaves both out.
type ProjectUpdatedEventPayload struct {
	Project
	Changed   []string          `json:"changed,omitempty"`
	RankOrder *ProjectRankOrder `json:"rank_order,omitempty"`
}

// WithRankRevision records the project's delivery-rank revision at event insertion.
func (p ProjectUpdatedEventPayload) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
}

// The two visibilities a project has (projects.visibility). Every full member sees a public
// project; a private one is seen only by its owner and the people and groups its access list
// names.
const (
	ProjectPublic  = "public"
	ProjectPrivate = "private"
)

// ProjectVisibilities are the visibility settings a project may store.
var ProjectVisibilities = []string{ProjectPublic, ProjectPrivate}

// ProjectAccess is who may see one project and who changes that: its owner, its visibility, and
// the people (lowercase emails) and groups its access list names, each list sorted and never
// null. The access package's writes answer it (access.SetOwner), and GET and PUT
// /api/v2/projects/{key}/access read and write it.
type ProjectAccess struct {
	Project                string          `json:"project"`
	Owner                  string          `json:"owner"`
	Visibility             string          `json:"visibility" enum:"public,private"`
	People                 []string        `json:"people"`
	Groups                 []string        `json:"groups"`
	SlackChannels          []string        `json:"slack_channels"`
	SlackChannelsChangedAt *time.Time      `json:"slack_channels_changed_at"`
	NotSignedIn            []string        `json:"not_signed_in"`
	Closing                *ProjectClosing `json:"closing,omitempty"`
}

// ProjectClosing is what a project that goes private still waits for: when its owner or an
// administrator made it private, null where no click is stored, and the names of what is missing,
// never null, which hold none before Envoy's waiting time has passed.
type ProjectClosing struct {
	ClickedAt *time.Time `json:"clicked_at"`
	Missing   []string   `json:"missing"`
}

// AccessGroup is a named list of people, full or restricted members, that an access list can name:
// its one owner, the full member who made it or was given it, and its members, sorted and never null.
type AccessGroup struct {
	Name        string   `json:"name"`
	Owner       string   `json:"owner"`
	Members     []string `json:"members"`
	NotSignedIn []string `json:"not_signed_in"`
}

// MaxGroupsPerOwner is how many groups one owner holds at most: a write that would make, or give
// them, one more is refused (access.PutGroup).
const MaxGroupsPerOwner = 100

// AccessGroupPage is one page of the groups (access.ListGroups), which a later slice serves: the
// groups after the page before it, in name order, and Next, the name the next page starts after,
// absent on the last page.
type AccessGroupPage struct {
	Groups []AccessGroup `json:"groups"`
	Next   string        `json:"next,omitempty"`
}

// AccessAnswer is the membership answer the secrets broker reads (access.Answer, served by GET
// /api/v1/projects/{key}/membership): one project's owner and visibility, the person's member kind
// (MemberAnswerFull, MemberAnswerRestricted or MemberAnswerNone), whether the read rule lets that
// person see the project at a browser, and the project's Slack channels. It names no
// repositories: GitHub events carry no project, so no reader needs a project's repositories.
type AccessAnswer struct {
	Project                string     `json:"project"`
	Visibility             string     `json:"visibility" enum:"public,private"`
	Owner                  string     `json:"owner"`
	Person                 string     `json:"person"`
	MemberKind             string     `json:"member_kind" enum:"full,restricted,none"`
	Visible                bool       `json:"visible"`
	SlackChannels          []string   `json:"slack_channels"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
	Holder                 *bool      `json:"holder,omitempty"`
}

// PrivateProjectChannels is one private project's Slack channels as the secrets broker is to read
// them, which a later slice serves (access.PrivateProjects): the project's key, its channels,
// sorted and [] for none, and when that list last changed, null until a write changes the list.
type PrivateProjectChannels struct {
	Project                string     `json:"project"`
	SlackChannels          []string   `json:"slack_channels" nullable:"false"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
}

// PersonAnswer is one person's member kind as the membership answer spells it (access.PersonAnswer,
// served by GET /api/v1/access/person), with Holder as AccessAnswer carries it. AsOf is the
// database time of the read the answer rests on. Held is whether Dispatch holds the person's
// personal tokens and broker credentials until they sign in again: the route answers false, since
// this Dispatch holds no person's. NotHeldUntil, when an answer that is not held stops being
// served under IAP identity, is left absent.
type PersonAnswer struct {
	Person       string     `json:"person"`
	MemberKind   string     `json:"member_kind" enum:"full,restricted,none"`
	Holder       *bool      `json:"holder,omitempty"`
	Held         *bool      `json:"held,omitempty"`
	AsOf         time.Time  `json:"as_of"`
	NotHeldUntil *time.Time `json:"not_held_until,omitempty"`
}

// The member kinds the membership answer spells: MemberKind's two, and MemberAnswerNone for a
// login no `people` row holds, which MemberKind leaves empty.
const (
	MemberAnswerFull       = string(MemberFull)
	MemberAnswerRestricted = string(MemberRestricted)
	MemberAnswerNone       = "none"
)

// ProjectAccessEventPayload is `project.access_changed`: one write of a project's owner,
// visibility, access list or Slack channels, or a step of its switch to private, committed. It
// names the project, which change it was,
// the project's visibility as the write left it and its delivery-rank revision, and nothing else:
// every reader of the project's events reads it - the event log, the live socket's events view and
// the bus, credentials without the person scope included - so it carries no email, group name or
// channel id. The visibility is what Legion's event store reads to keep a private project's rows
// out of what every tailnet member reads (internal/dispatch/telemetry). Who the change named, and
// the project's owner as it left it, are the server's own record of the event
// (project_access_changes), which access.LossesSince reads to tell whether the change took the
// project from a viewer. A reader that needs the list reads it under the read rule of
// the route a later slice adds, and every reader that resolved a viewer resolves again. It is
// owned by the project and never notifies.
type ProjectAccessEventPayload struct {
	Project      string `json:"project"`
	Change       string `json:"change"`
	Visibility   string `json:"visibility" enum:"public,private"`
	RankRevision *int64 `json:"rank_revision,omitempty"`
}

// WithRankRevision records the project's delivery-rank revision at event insertion.
func (p ProjectAccessEventPayload) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
}

// The Change of a ProjectAccessEventPayload.
const (
	AccessOwnerChanged      = "owner"
	AccessVisibilityChanged = "visibility"
	AccessPersonAdded       = "person_added"
	AccessPersonRemoved     = "person_removed"
	AccessGroupAdded        = "group_added"
	AccessGroupRemoved      = "group_removed"
	// AccessSlackChannelsChanged is a write of the project's Slack channels.
	AccessSlackChannelsChanged = "slack_channels"
	// AccessPrivateSwitchChanged is a step of the switch of a project that was private before the
	// write and stays so: the switch began again, or it ended. It takes the project from nobody.
	AccessPrivateSwitchChanged = "private_switch"
)

// The Change of an AccessGroupEventPayload.
const (
	AccessGroupCreated = "created"
	AccessGroupUpdated = "updated"
	AccessGroupDeleted = "deleted"
)
