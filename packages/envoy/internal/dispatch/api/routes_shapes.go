// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package api

import (
	"sort"
)

type routeAnswer struct {
	Status      int
	Body        any
	Advice      any
	OtherAdvice []any
}

type routeShape struct {
	Status             int
	Response           any
	Headers            map[string]string
	Nullable           bool
	Also               []routeAnswer
	Request            any
	OptionalRequest    bool
	Multipart          bool
	Params             any
	Advice             any
	OtherAdvice        []any
	Refusals           []routeAnswer
	Opaque             string
	OpaqueContentTypes []string
	OpaqueRequest      string
	NoETag             string
	TaggedAtV1         string
}

type asOfQuery struct {
	AsOf string `query:"as_of"`
}

type issueArtifactsQuery struct {
	IncludeDeleted bool   `query:"include_deleted"`
	AsOf           string `query:"as_of"`
	Versions       string `query:"versions" enum:"latest"`
}

type issueReadQuery struct {
	AsOf              string `query:"as_of"`
	ReferencedByCount string `query:"referenced_by_count" enum:"none"`
	Artifacts         string `query:"artifacts" enum:"documents"`
	Versions          string `query:"versions" enum:"latest"`
}

type projectArtifactsQuery struct {
	Unlinked       bool   `query:"unlinked"`
	IncludeDeleted bool   `query:"include_deleted"`
	AsOf           string `query:"as_of"`
}

type relatedQuery struct {
	Title         string   `query:"title"`
	Text          string   `query:"text"`
	ExcludeIssue  string   `query:"exclude_issue"`
	ExcludeIssues []string `query:"exclude_issues"`
	KeywordsOnly  bool     `query:"keywords_only"`
}

type projectPlansQuery struct {
	Since          string `query:"since"`
	Until          string `query:"until"`
	PlannedOrRated bool   `query:"planned_or_rated"`
	Limit          int    `query:"limit"`
}

type deliveryWindowQuery struct {
	From        string   `query:"from"`
	To          string   `query:"to"`
	Q           string   `query:"q"`
	Repo        []string `query:"repo"`
	ParentAgent []string `query:"parent_agent"`
	Issue       []string `query:"issue"`
	Priority    []string `query:"priority"`
	Component   []string `query:"component"`
	Author      []string `query:"author"`
	Rework      []string `query:"rework"`
	Deployed    []string `query:"deployed"`
}

type issueResultsQuery struct {
	At          string `query:"at"`
	AsOf        string `query:"as_of"`
	Results     string `query:"results" enum:"standing"`
	Check       string `query:"check"`
	Comparisons string `query:"comparisons" enum:"none"`
}

type deliveryPipelineQuery struct {
	At string `query:"at"`
}

type issueListQuery struct {
	Order        string   `query:"order" enum:"status,rank"`
	Pinned       bool     `query:"pinned"`
	Project      string   `query:"project"`
	Status       []string `query:"status"`
	Parent       string   `query:"parent"`
	Label        []string `query:"label"`
	UpdatedSince string   `query:"updated_since"`
	ClosedSince  string   `query:"closed_since"`
	ClosedBefore string   `query:"closed_before"`
	Priority     []string `query:"priority"`
	Advances     []string `query:"advances"`
	Own          bool     `query:"own"`
	Moved        bool     `query:"moved"`
	RouteStatus  string   `query:"route_status"`
	Open         bool     `query:"open"`
	Limit        int      `query:"limit"`
	Offset       int      `query:"offset"`
	After        string   `query:"after"`
	AsOf         string   `query:"as_of"`
}

type prioritiesQuery struct {
	Project []string `query:"project"`
	Summary bool     `query:"summary"`
}

type issueResolveQuery struct {
	Ref  string `query:"ref"`
	AsOf string `query:"as_of"`
}

type eventListQuery struct {
	After        int    `query:"after"`
	Before       int    `query:"before"`
	IDs          string `query:"ids"`
	Order        string `query:"order"`
	Limit        int    `query:"limit"`
	ExcludeTypes string `query:"exclude_types"`
	AsOf         string `query:"as_of"`
}

type eventLogQuery struct {
	After int    `query:"after"`
	Limit int    `query:"limit"`
	AsOf  string `query:"as_of"`
}

type issueReferencesQuery struct {
	Versions  string `query:"versions"`
	Counts    string `query:"counts" enum:"only"`
	Direction string `query:"direction" enum:"out,in"`
	Limit     int    `query:"limit"`
	Offset    int    `query:"offset"`
}

type referenceTargetsQuery struct {
	Ref []string `query:"ref"`
}

type referencesQuery struct {
	To             string `query:"to"`
	From           string `query:"from"`
	Kind           string `query:"kind"`
	DependencyKind string `query:"dependency_kind" enum:"build,runtime"`
	Since          int64  `query:"since"`
	View           string `query:"view" enum:"node"`
}

type referenceQuestionsQuery struct {
	Kind string `query:"kind" enum:"artifact,ask,comment,message"`
	ID   string `query:"id"`
}

type blockLinksQuery struct {
	From string `query:"from"`
	To   string `query:"to"`
}

type messageReplyQuery struct {
	FollowUp bool `query:"follow_up"`
}

type postHistoryQuery struct {
	Before string `query:"before"`
	AsOf   string `query:"as_of"`
}

type inboxQuery struct {
	Project  string `query:"project"`
	Assignee string `query:"assignee"`
	AsOf     string `query:"as_of"`
}

type myAnswersQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

type myAgreementsQuery struct {
	Ask    string `query:"ask"`
	Limit  int    `query:"limit"`
	Offset int    `query:"offset"`
}

type myRepliesQuery struct {
	Kind     string `query:"kind"`
	State    string `query:"state" enum:"unread,inbox,dismissed"`
	Limit    int    `query:"limit"`
	Offset   int    `query:"offset"`
	Cursor   string `query:"cursor"`
	Issue    string `query:"issue"`
	Artifact string `query:"artifact"`
}

type searchRouteQuery struct {
	Q       string `query:"q"`
	Project string `query:"project"`
	Limit   int    `query:"limit"`
	Offset  int    `query:"offset"`
}

type searchResultsRouteQuery struct {
	Q             string   `query:"q"`
	Project       string   `query:"project"`
	NumberProject string   `query:"number_project"`
	Status        string   `query:"status"`
	Author        string   `query:"author"`
	UpdatedSince  string   `query:"updated_since"`
	KeywordsOnly  bool     `query:"keywords_only"`
	Limit         int      `query:"limit"`
	Offset        int      `query:"offset"`
	Kind          []string `query:"kind" enum:"issue,document,comment,ask,message"`
	AsOf          string   `query:"as_of"`
}

type relatedChecksQuery struct {
	Project    string `query:"project"`
	SourceKind string `query:"source_kind"`
	From       string `query:"from"`
	To         string `query:"to"`
}

type nearCopyChecksQuery struct {
	Project string `query:"project"`
	From    string `query:"from"`
	To      string `query:"to"`
	After   string `query:"after"`
	Limit   int    `query:"limit"`
}

type sessionAnswersQuery struct {
	Since            string `query:"since"`
	MaxChars         int    `query:"max_chars"`
	CommandOutcomes  bool   `query:"command_outcomes"`
	TargetedComments bool   `query:"targeted_comments"`
	After            string `query:"after"`
	AsOf             string `query:"as_of"`
}

type knownSessionsQuery struct {
	ID []string `query:"id"`
}

type handoffBodiesQuery struct {
	IDs string `query:"ids"`
}

type issueAsksQuery struct {
	State            string `query:"state"`
	Thread           string `query:"thread" enum:"1"`
	Order            string `query:"order" enum:"activity"`
	Limit            int    `query:"limit"`
	Before           string `query:"before"`
	Author           string `query:"author"`
	Document         string `query:"document" description:"Limit to asks anchored to this document ID and to the sources of its copied asks on the same issue. Cannot be combined with a request for a page."`
	IncludeIssueOpen string `query:"include_issue_open" enum:"1" description:"With document and state=all, also return all open asks on the issue for the Needs you list."`
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}

type artifactAsksQuery struct {
	State string `query:"state"`
	AsOf  string `query:"as_of"`
}

type artifactTextQuery struct {
	Blocks bool `query:"blocks"`
}

type artifactTextAsOfQuery struct {
	Blocks bool   `query:"blocks"`
	AsOf   string `query:"as_of"`
}

type artifactChangesQuery struct {
	From int `query:"from"`
	To   int `query:"to"`
}

type artifactVersionQuery struct {
	Download       bool `query:"download"`
	Blocks         bool `query:"blocks"`
	TaskIdentities bool `query:"task-identities"`
}

type artifactVersionAsOfQuery struct {
	Download       bool   `query:"download"`
	Blocks         bool   `query:"blocks"`
	TaskIdentities bool   `query:"task-identities"`
	AsOf           string `query:"as_of"`
}

type openAsksQuery struct {
	AuthorSession string `query:"author_session"`
	Project       string `query:"project"`
	Since         string `query:"since"`
	AsOf          string `query:"as_of"`
}

type issueCommentsQuery struct {
	Artifact string `query:"artifact"`
	Order    string `query:"order" enum:"activity"`
	Limit    int    `query:"limit"`
	Before   string `query:"before"`
	Author   string `query:"author"`
	Person   string `query:"person" enum:"in,none"`
	// AsOf is the cut the route answers as of (asOfQuery). With Order it is 400
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}

type issueMessagesQuery struct {
	Order  string `query:"order" enum:"activity"`
	Limit  int    `query:"limit"`
	Before string `query:"before"`
	Author string `query:"author"`
	Person string `query:"person" enum:"in,none"`
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}

type credentialApproverQuery struct {
	Approver string `query:"approver"`
}

type publishFrameQuery struct {
	As     string `query:"as"`
	Before string `query:"before"`
}

type liveWritePauseQuery struct {
	Wait string `query:"wait"`
}

type socketPauseQuery struct {
	Wait string `query:"wait"`
}

type writePauseQuery struct {
	Wait string `query:"wait"`
}

func (shape routeShape) stated() bool { return shape.Status != 0 }

func shapelessRoutes(routes []apiRoute) []string {
	var shapeless []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		shape := route.Shape
		switch {
		case !route.columns:
			if !shape.stated() {
				shapeless = append(shapeless, name+": no shape (its declaration's Shape)")
			}
		case shape.Status == 0:
			shapeless = append(shapeless, name+": no shape (its Shape column names no success status)")
		case shape.Params != nil || shape.Request != nil || shape.Multipart || shape.OptionalRequest || shape.OpaqueRequest != "":
			shapeless = append(shapeless, name+": its Shape column declares a request; a routeRow declares it in its Query and Body columns")
		}
	}
	sort.Strings(shapeless)
	return shapeless
}
