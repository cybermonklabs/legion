package store

import "slices"

func sessionOriginCatalogue() map[string][]RowSecuritySessionOrigin {
	actorSession := func(actor string) string {
		return "case when (" + actor + ") ->> 'kind' = 'session' then (" + actor + ") ->> 'id' else (" + actor + ") -> 'act' ->> 'session' end"
	}
	writtenBy := func(actor, writtenAt, when string) RowSecuritySessionOrigin {
		session := actorSession(actor)
		if when == "" {
			when = "(" + session + ") is not null"
		} else {
			when = "(" + when + ") and (" + session + ") is not null"
		}
		return RowSecuritySessionOrigin{
			Session:   session,
			WrittenAt: writtenAt,
			When:      when,
			Kind:      RowSecuritySessionWriter,
			Writer:    "public.session_use_writer(" + actor + ")",
		}
	}
	writer := func(name, writtenAt, when string) RowSecuritySessionOrigin {
		return writtenBy(RowSecurityClasses[name].writerActor(), writtenAt, when)
	}
	conversationSession := `(select file.session_id from public.artifacts file where file.id = t.artifact_id)`
	conversationArtifact := `exists (select from public.artifacts file where file.id = t.artifact_id and file.session_id is not null)`
	partOfConversation := func(row string) string {
		return `coalesce(` + row + `.writer_origin, '') not in ('` + UnseenSessionOrigin + `', '` + AbsentSessionOrigin + `')`
	}
	fileOfConversation := func(file string) string {
		return file + `.session_id is not null and ` + partOfConversation(file) + `
		and not exists (select from public.artifact_versions first where first.artifact_id = ` + file + `.id and first.number = 1 and not (` + partOfConversation("first") + `))`
	}
	conversationFile := `exists (select from public.artifacts file where file.id = t.artifact_id and ` + fileOfConversation("file") + `)`
	conversation := func(writtenAt, when string) RowSecuritySessionOrigin {
		return RowSecuritySessionOrigin{
			Session:   conversationSession,
			WrittenAt: writtenAt,
			When:      conversationFile + " and (" + when + ")",
			Kind:      RowSecuritySessionConversation,
		}
	}
	definitionSubject := `not exists (select from public.artifacts subject where subject.id = t.artifact_id and subject.session_id is null and subject.project_key is not null)
		and not exists (select from public.asks subject left join public.artifacts document on document.id = subject.artifact_id
			where subject.id = t.ask_id and (subject.issue_key is not null or document.session_id is null and document.project_key is not null))`
	eventParents := append(slices.Clone(RowSecurityClasses["events"].Parents), priorityOfEvent)
	reportedError := `t.type in ('message.delivery', 'comment.delivery') and coalesce(t.payload ->> 'error', '') not in ('', '` + WithheldReason + `') and (t.artifact_id is null or ` + conversationArtifact + `)`
	eventSource := `t.issue_key is null and t.project_key is null and (` + noneOf(eventParents) + ` or ` + reportedError + `)`
	errorOf := func(post, id string) string {
		return "t.error <> '" + WithheldReason + "' and exists (select from public." + post + " post where post.id = t." + id + " and post.issue_key is null"
	}
	runWriterSession := `case when t.caller_kind = 'session' and octet_length(t.caller_id) < 253 then t.caller_id end`
	runIssue := slices.DeleteFunc(slices.Clone(RowSecurityClasses["going_runs"].Parents), func(parent RowSecurityParent) bool { return parent.Table != "issues" })
	runOffIssue := "(coalesce(t.writer_decides, false) or " + noneOf(runIssue) + ")"
	lastWritten := "coalesce(t.edited_at, t.created_at)"
	return map[string][]RowSecuritySessionOrigin{
		"artifact_reviews": {
			writer("artifact_reviews", "t.created_at", conversationArtifact),
			conversation("t.created_at", "true"),
		},
		"artifact_versions": {
			writer("artifact_versions", "t.created_at", conversationArtifact),
			conversation("t.created_at", partOfConversation("t")),
		},
		"artifacts": {
			writer("artifacts", "null::timestamptz", "t.session_id is not null"),
			{
				Session:   "t.session_id",
				WrittenAt: "null::timestamptz",
				When:      fileOfConversation("t"),
				Kind:      RowSecuritySessionConversation,
			},
		},
		"asks": {
			writtenBy("t.author", lastWritten, "t.issue_key is null and "+conversationArtifact),
		},
		"broadcasts": {
			writer("broadcasts", "t.created_at", ""),
		},
		"comment_deliveries": {
			writtenBy("t.error_author", "null::timestamptz", errorOf("comments", "comment_id")+
				" and exists (select from public.artifacts file where file.id = post.artifact_id and file.session_id is not null))"),
		},
		"comments": {
			writtenBy("t.author", lastWritten, "t.issue_key is null and "+conversationArtifact),
		},
		"decision_keeps": {
			conversation("null::timestamptz", "true"),
		},
		"definitions": {
			{
				Session:   "t.writer",
				WrittenAt: "t.created_at",
				When:      "t.writer is not null and t.agent_question is not null and (" + definitionSubject + ")",
				Kind:      RowSecuritySessionRecipient,
			},
			{
				Session:   "t.writer",
				WrittenAt: "t.agent_answered_at",
				When:      "t.writer is not null and t.agent_answer is not null and (" + definitionSubject + ")",
				Kind:      RowSecuritySessionWriter,
				Writer:    "'session:' || t.writer",
			},
			conversation("t.created_at", "true"),
		},
		"events": {
			writer("events", "t.created_at", eventSource),
			conversation("t.created_at", "t.issue_key is null and t.project_key is null"),
		},
		"going_requests": {
			writer("going_requests", "t.created_at", ""),
		},
		"going_runs": {
			{
				Session:   runWriterSession,
				WrittenAt: "t.created_at",
				When:      runWriterSession + " is not null and " + runOffIssue,
				Kind:      RowSecuritySessionWriter,
			},
			{
				Session:   "null::text",
				WrittenAt: "null::timestamptz",
				When:      "t.caller_kind = 'session' and octet_length(t.caller_id) >= 253 and " + runOffIssue,
				Kind:      RowSecuritySessionWriter,
			},
		},
		"graph_nodes": {
			writtenBy("t.made_by", "t.made_at", "t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests'"),
		},
		"message_deliveries": {
			writtenBy("t.error_author", "null::timestamptz", errorOf("messages", "message_id")+")"),
		},
		"messages": {
			writer("messages", lastWritten, "t.issue_key is null"),
			{
				Session:   "substring(t.target from 9)",
				WrittenAt: lastWritten,
				When:      "t.issue_key is null and t.target like 'session:%' and coalesce(t.recipient_decided, '" + RecipientSeen + "') = '" + RecipientSeen + "'",
				Kind:      RowSecuritySessionRecipient,
			},
		},
		"session_titles": {
			{
				Session:   "t.session_id",
				WrittenAt: "t.titled_at",
				Kind:      RowSecuritySessionWriter,
			},
		},
		"user_document_reads": {
			conversation("t.read_at", "true"),
		},
	}
}
