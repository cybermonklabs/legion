package asof_test

import "time"

func init() {
	entity := commentPost.postEntity(oldShadowComments)
	entity.ownerColumns = []string{"issue_key", "artifact_id"}
	document := artifactOwned(postsDocument)
	entity.commits = append(entity.commits, historyCommitRow{
		name:     "a comment on the project's document records its event under the document",
		write:    historyWrite{document, "comment.created", commentPost.payload(postB, document, "On the document", time.Time{}, time.Time{})},
		recorded: true,
		columns:  map[string]any{"comment_id": postB, "issue_key": nil, "artifact_id": postsDocument, "payload_body": "On the document", "body": "On the document"},
	})
	registerHistory(entity)
}
