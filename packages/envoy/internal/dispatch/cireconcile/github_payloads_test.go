package cireconcile

import (
	"fmt"
	"strings"
)

// checkRun is one check run object as GitHub's listing answers it, and as its webhook carries it.
// Its suite is named by id alone, as the listing names it (a webhook also carries the suite's
// head branch; a test that needs it sets it on the delivered object).
func checkRun(id int64, name, status, conclusion string, appID int, observedAt string) object {
	return object{
		"id":           id,
		"name":         name,
		"status":       status,
		"conclusion":   conclusion,
		"head_sha":     headSHA,
		"completed_at": observedAt,
		"started_at":   observedAt,
		"html_url":     fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id),
		"app":          object{"id": appID},
		"check_suite":  object{"id": 900},
	}
}

// checkSuite is one check suite object as GitHub's listing answers it.
func checkSuite(id int64, status, conclusion string, appID int, observedAt string) object {
	return object{
		"id":         id,
		"status":     status,
		"conclusion": conclusion,
		"head_sha":   headSHA,
		"app":        object{"id": appID},
		"updated_at": observedAt,
	}
}

// atHead is item, a check object, as GitHub lists it for sha of repository.
func atHead(repository, sha string, item object) object {
	item["head_sha"] = sha
	item["html_url"] = fmt.Sprintf("https://github.com/%s/runs/%v", repository, item["id"])
	return item
}

// listsPulls is item, a check run or a check suite object, listing the pull requests of these
// numbers as GitHub's listings list them: each as GitHub's minimal pull request, its number and its
// base repository's name and API URL, the repository base names as owner/name. It answers item.
func listsPulls(item object, base string, numbers ...int64) object {
	_, name, _ := strings.Cut(base, "/")
	pulls := make([]any, 0, len(numbers))
	for _, number := range numbers {
		pulls = append(pulls, object{
			"number": number,
			"base":   object{"repo": object{"name": name, "url": "https://api.github.com/repos/" + base}},
		})
	}
	item["pull_requests"] = pulls
	return item
}
