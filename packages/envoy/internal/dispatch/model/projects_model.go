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
	Key      string `json:"key"`
	Name     string `json:"name"`
	OpenAsks int    `json:"open_asks"`
	// GatedSteps are the design-gate steps the Legion deployment that serves this project
	// gates, in the order it gates them, as its daemon last published them
	// (PUT /api/v1/projects/{key}/gated-steps). Each one names a document of a root issue a
	// person must approve before the tree's work runs. The empty list is a deployment that
	// gates nothing and a deployment that has not published yet alike: neither holds a step
	// waiting for a person, so a reader need not tell them apart.
	GatedSteps []string `json:"gated_steps"`
	// DefaultRepo is the repository, owner/name, an issue of this project resolves to when
	// neither the issue nor an issue above it names one (refs.IssueRepoResolved). It is set
	// and cleared by PUT /api/v1/projects/{key}/default-repository. A project with none
	// carries no member, so a client that does not know the member reads the same project.
	DefaultRepo *string `json:"default_repo,omitempty"`
	// ProvenSessions is the project's setting that a session's credential must prove the
	// session: when it is on, a role-holder publication passes only on a credential that proves
	// legion-daemon:<project>, or legion-daemon:<P> of another project's daemon on a broker token
	// that names P, a recorded result stores its session's role only on a credential that proves
	// that session, and a parent's architect files a child with no priority under a P0 issue
	// without the p0 scope only on a credential that proves its session
	// (PUT and DELETE /api/v1/projects/{key}/proven-sessions). Off by default, and always
	// present, so a reader never has to tell an absent setting from one that is off.
	ProvenSessions bool `json:"proven_sessions"`
	// RankRevision is the project's delivery-rank revision, which a change of its visibility, or
	// of the rank setting that the delivery-rank cutover stores, advances; a project whose setting
	// and visibility never changed is at 0. The project reads answer it, and project.created and
	// project.updated carry it as their row.
	RankRevision *int64    `json:"rank_revision,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// WithRankRevision records the project's delivery-rank revision at event insertion.
func (p Project) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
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
	Project    string   `json:"project"`
	Owner      string   `json:"owner"`
	Visibility string   `json:"visibility" enum:"public,private"`
	People     []string `json:"people"`
	Groups     []string `json:"groups"`
	// SlackChannels are the Slack channel ids the project's credentials may post to, at most 16,
	// sorted, always present and [] for none. Its owner names them. The secrets broker reads a
	// private project's channels to release the Legion Slack bot token to its credentials for those
	// channels alone (R14).
	SlackChannels []string `json:"slack_channels"`
	// SlackChannelsChangedAt is when SlackChannels last changed, always present and null until a
	// write changes the list. A write of the list it already holds leaves it.
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
	// NotSignedIn are the people of People nobody has signed in as yet, sorted and never null: the
	// rule admits each of them once they sign in.
	NotSignedIn []string `json:"not_signed_in"`
}

// AccessGroup is a named list of full members that an access list can name: its one owner, the
// full member who made it or was given it, and its members, sorted and never null.
type AccessGroup struct {
	Name    string   `json:"name"`
	Owner   string   `json:"owner"`
	Members []string `json:"members"`
	// NotSignedIn are the members nobody has signed in as yet, sorted and never null. A group
	// admits only its full members, so each of them is admitted once they sign in as one.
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
	Project    string `json:"project"`
	Visibility string `json:"visibility" enum:"public,private"`
	Owner      string `json:"owner"`
	Person     string `json:"person"`
	MemberKind string `json:"member_kind" enum:"full,restricted,none"`
	Visible    bool   `json:"visible"`
	// SlackChannels is the project's own list, as ProjectAccess carries it: [] for none.
	SlackChannels []string `json:"slack_channels"`
	// SlackChannelsChangedAt is when that list last changed, as ProjectAccess carries it: null
	// until a write changes the list.
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
	// Holder is to say whether the credential a question describes holds the person's address.
	// access.Answer leaves it absent; the later slice that records a person's Google account sets
	// it, and Visible is then false whenever it is false.
	Holder *bool `json:"holder,omitempty"`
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
// visibility, access list or Slack channels committed. It names the project, which change it was,
// the project's visibility as the write left it and its delivery-rank revision, and nothing else:
// every reader of the project's events reads it - the event log, the live socket's events view and
// the bus, credentials without the person scope included - so it carries no email, group name or
// channel id. The visibility is what Legion's event store reads to keep a private project's rows
// out of what every tailnet member reads (internal/dispatch/telemetry). Who the change named, and
// the project's owner as it left it, are the server's own record of the event
// (project_access_changes), which a later slice's live resume is to read to tell whether the
// change moved what its caller sees. A reader that needs the list reads it under the read rule of
// the route a later slice adds, and every reader that resolved a viewer resolves again. It is
// owned by the project and never notifies.
type ProjectAccessEventPayload struct {
	Project string `json:"project"`
	Change  string `json:"change"`
	// Visibility is ProjectPublic or ProjectPrivate, the project's visibility after the write.
	Visibility string `json:"visibility" enum:"public,private"`
	// RankRevision is the project's delivery-rank revision after the change, which a change of
	// its visibility advances.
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
)

// The Change of an AccessGroupEventPayload.
const (
	AccessGroupCreated = "created"
	AccessGroupUpdated = "updated"
	AccessGroupDeleted = "deleted"
)
