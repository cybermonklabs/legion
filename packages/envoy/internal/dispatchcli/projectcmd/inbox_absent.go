package projectcmd

import (
	"fmt"
	"slices"
	"strings"
)

var inboxAbsentWords = map[string]string{
	"route_status":                   "the route's state now",
	"route_holder":                   "the route's holder now",
	"route_status_reason":            "why the route stands as it does now",
	"holder_state":                   "whether the claim's holder runs now",
	"last_seen":                      "when the claim's holder was last seen",
	"takeable_at":                    "when another session may take the claim",
	"claim_liveness":                 "the liveness of the claim's holder now",
	"design_gates":                   "the design gates",
	"pull_request":                   "the pull request",
	"plan_needs":                     "what the issue's plan needs of other issues",
	"children/*/plan_needs":          "what each child's plan needs of other issues",
	"plan_needed_by":                 "the tasks of other issues that need the issue",
	"/holders":                       "the role holders",
	"/holders_revision":              "the revision of the role holders",
	"runs/*/agent":                   "the agent of each run",
	"runs/*/session":                 "the session of each run",
	"runs/*/model":                   "the model of each run",
	"runs/*/type":                    "the type of each run's role",
	"runs/*/repo":                    "the repository of each run",
	"runs/*/start_commit":            "the start commit of each run",
	"runs/*/end_commit":              "the end commit of each run",
	"runs/*/ended_at":                "the end of each run",
	"runs/*/result":                  "the result of each run",
	"runs/*/report":                  "the handoff of each run's report",
	"runs/*/rating":                  "the plan rating of each run",
	"runs/*/rating_reason":           "the reason of each run's plan rating",
	"referenced_by_count":            "how many nodes reference each item now",
	"conversation_nodes":             "whether the issue's conversation holds a requirement or a check",
	"last_event_id":                  "the id of each issue's last event",
	"components/ids":                 "the component ids",
	"components/unknown":             "the unknown components",
	"revision":                       "the revision of each ask's parts",
	"options/*/id":                   "the ids of ask options",
	"answer/id":                      "the ids of ask answers",
	"waiting_on_person":              "the person an ask waits on by its project's default",
	"approval/documents":             "the documents of each approval request",
	"approval/content_sha256":        "the content hash of each review pinned by the boot fill",
	"approval/content_sha256_source": "the source of each review hash pinned by the boot fill",
	"kind":                           "the kind of each document that a Markdown upload may have made of a file",
	"role":                           "the role of each document whose kind no record gives",
	"approval":                       "the approval of each document whose kind no record gives",
	"versions/*/token":               "the version tokens of each document whose kind no record gives",
	"question":                       "the question of each ask whose wording a restore changed",
	"/items":                         "the session's answers list",
	"/total":                         "the total count",
	"question_tree":                  "the question tree of each ask whose wording a restore changed",
	"options":                        "the options of each ask whose wording a restore changed",
	"multiple":                       "whether each ask whose wording a restore changed takes several options",
	"urgency":                        "the urgency of each ask whose wording a restore changed",
	"body":                           "the bodies of posts deleted or edited since",
	"reply_block/text":               "the text of the block a reply answers",
	"reply_block/removed":            "whether the block a reply answers was removed",
	"reply_block/text_tree":          "the text tree of the block a reply answers",
	"anchor_block":                   "where each anchored block stands in its document",
	"anchor/orphaned":                "whether each anchor's mark was gone",
	"anchor/block_id":                "the block id of each anchor a backfill pinned with no event",
	"rewrite":                        "the rewrite of each ask",
	"deliveries/*/state":             "the state of each delivery",
	"deliveries/*/reply_id":          "the reply of each delivery",
	"deliveries/*/envelope_id":       "the envelope of each delivery",
	"deliveries/*/resolve_error":     "the error of each delivery",
	"deliveries/*/created_at":        "the time of each delivery",
	"deliveries/*/requested_by":      "who asked for each delivery",
	"deliveries/*/delivery":          "the delivery mode of each delivery",
	"deliveries/*/session_id":        "the session of each delivery",
	"snoozed_until":                  "snoozes",
	"/items/*/thread":                "the threads",
	"/counts/asks_waiting":           "the waiting ask count",
	"/counts/threads_unread":         "the unread thread count",
	"/counts/needs_you":              "the Needs you count",
	"/counts/by_type":                "the counts by type",
	"priority_rank":                  "the priority rank of each entry",
	"/token":                         "the document token",
	"token":                          "the block tokens",
	"embedding":                      "the block embeddings",
	"references":                     "the references of each block",
	"id":                             "the ids of blocks that no index holds",
	"table/rows/*/id":                "the ids of table rows",
	"table/rows/*/cells/*/id":        "the ids of table cells",
	"compared_with":                  "what each check is compared with on GitHub now",
	"compared_nothing":               "why a check is compared with nothing",
	"pass_stands":                    "whether a pass stands now",
	"ci":                             "the CI result of each check",
	"ci_unread":                      "whether the CI of each check could be read",
	"commit_stands":                  "where the commit of each result stands now",
	"currency":                       "the GitHub currency of each result",
	"not_counted":                    "why a result counts for nothing against the current deploy or workflow",
	"checks/*/version":               "the document version of each check",
	"sha256":                         "the digest of the words of each check",
	"check_words_moved":              "whether the words of a check moved after each result",
	"checks/*/repo":                  "the repository of each check's issue",
	"href":                           "the link of each ask hit whose document changed since",
	"snippet":                        "the snippet of each ask hit whose wording a restore changed",
	"snippet_tree":                   "the snippet tree of each ask hit whose wording a restore changed",
	"snippet_tree_task_comments":     "the task-comment drawing context of each ask hit whose wording a restore changed",
}

func inboxAbsentFieldWords(pointer string) string {
	if words, ok := inboxAbsentWords[pointer]; ok {
		return words
	}
	segments := strings.Split(pointer, "/")
	for i := 1; i < len(segments); i++ {
		if segments[i] != "" && strings.Trim(segments[i], "0123456789") == "" {
			segments[i] = "*"
		}
	}
	pattern := strings.Join(segments, "/")
	words, longest := pointer, 0
	for end, named := range inboxAbsentWords {
		if !strings.HasPrefix(end, "/") && strings.HasSuffix(pattern, "/"+end) && len(end) > longest {
			words, longest = named, len(end)
		}
	}
	return words
}

func inboxLeftOut(cut string, absent []string) string {
	named := []string{"unread threads", "credential requests", "snoozes"}
	for _, header := range absent {
		for _, pointer := range strings.Split(header, ",") {
			pointer = strings.TrimSpace(pointer)
			if pointer == "" {
				continue
			}
			if words := inboxAbsentFieldWords(pointer); !slices.Contains(named, words) {
				named = append(named, words)
			}
		}
	}
	return fmt.Sprintf("Left out at %s: %s", cut, strings.Join(named, ", "))
}
