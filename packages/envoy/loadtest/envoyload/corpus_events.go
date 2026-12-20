package envoyload

// CorpusFixtureMeta identifies the route and event represented by one fixture.
// For Slack, Event is the outer type and Action is the enclosed event's type, if any.
type CorpusFixtureMeta struct {
	Route  string
	Event  string
	Action string
}

// GitHubFixtureEvents maps every committed GitHub fixture to its webhook event and action.
// A new fixture needs an explicit entry: BuildFixtureCorpus refuses unmapped files.
var GitHubFixtureEvents = map[string]CorpusFixtureMeta{
	"check-run-actions-job-merge-queue.json":        {"/webhook/github", "check_run", "completed"},
	"check-run-actions-job-without-pr.json":         {"/webhook/github", "check_run", "completed"},
	"check-run-cancelled.json":                      {"/webhook/github", "check_run", "completed"},
	"check-run-first.json":                          {"/webhook/github", "check_run", "completed"},
	"check-run-second.json":                         {"/webhook/github", "check_run", "completed"},
	"check-run-superseding.json":                    {"/webhook/github", "check_run", "completed"},
	"check-suite-first.json":                        {"/webhook/github", "check_suite", "completed"},
	"check-suite-second.json":                       {"/webhook/github", "check_suite", "completed"},
	"e2e-workflow-run-default-branch-push.json":     {"/webhook/github", "workflow_run", "completed"},
	"e2e-workflow-run-default-branch-schedule.json": {"/webhook/github", "workflow_run", "completed"},
	"e2e-workflow-run-other-branch-dispatch.json":   {"/webhook/github", "workflow_run", "completed"},
	"issue-comment-created.json":                    {"/webhook/github", "issue_comment", "created"},
	"issue-comment-edited.json":                     {"/webhook/github", "issue_comment", "edited"},
	"issue-comment-pr-created.json":                 {"/webhook/github", "issue_comment", "created"},
	"issue-comment-pr-legion-footer.json":           {"/webhook/github", "issue_comment", "created"},
	"pull-request-closed-merged.json":               {"/webhook/github", "pull_request", "closed"},
	"pull-request-dequeued.json":                    {"/webhook/github", "pull_request", "dequeued"},
	"pull-request-opened-dotted-repository.json":    {"/webhook/github", "pull_request", "opened"},
	"pull-request-opened.json":                      {"/webhook/github", "pull_request", "opened"},
	"pull-request-review-comment-created.json":      {"/webhook/github", "pull_request_review_comment", "created"},
	"pull-request-review-submitted.json":            {"/webhook/github", "pull_request_review", "submitted"},
	"pull-request-synchronize.json":                 {"/webhook/github", "pull_request", "synchronize"},
	"push.json":                                     {"/webhook/github", "push", ""},
	"repository-example.json":                       {"/webhook/github", "repository", "edited"},
	"status-example.json":                           {"/webhook/github", "status", ""},
	"sub-issues-added.json":                         {"/webhook/github", "sub_issues", "sub_issue_added"},
	"workflow-run-completed.json":                   {"/webhook/github", "workflow_run", "completed"},
	"workflow-run-default-branch-push.json":         {"/webhook/github", "workflow_run", "completed"},
	"workflow-run-default-branch-schedule.json":     {"/webhook/github", "workflow_run", "completed"},
	"workflow-run-fork-pull-request.json":           {"/webhook/github", "workflow_run", "completed"},
	"workflow-run-other-branch-dispatch.json":       {"/webhook/github", "workflow_run", "completed"},
	"workflow-run-with-pr.json":                     {"/webhook/github", "workflow_run", "completed"},
	"workflow-run-without-pr.json":                  {"/webhook/github", "workflow_run", "completed"},
}

// SlackFixtureEvents maps the committed Slack bodies of testdata/slack/ to their Slack types.
var SlackFixtureEvents = map[string]CorpusFixtureMeta{
	"slack-url-verification.json": {"/webhook/slack", "url_verification", ""},
	"slack-event-callback.json":   {"/webhook/slack", "event_callback", "message"},
	"slack-empty-event-id.json":   {"/webhook/slack", "event_callback", "message"},
	"slack-app-rate-limited.json": {"/webhook/slack", "app_rate_limited", ""},
	"slack-app-mention.json":      {"/webhook/slack", "event_callback", "app_mention"},
}
