package envoyload

import (
	"errors"
	"net/http"
	"slices"
	"time"
)

func mentionProgramIssues(at string, d jvDrive, builds []BuildSpec) []string {
	var issues issueList
	programs, programsErr := driveReadAs[[]DriveProgram](d, "programs")
	copies, copiesErr := driveReadAs[[]DriveMessage](d, "stored_mention")
	if err := errors.Join(programsErr, copiesErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	for _, name := range driveStarts[mentionDrive] {
		i := slices.IndexFunc(programs, func(p DriveProgram) bool { return p.Program == name })
		if i < 0 || programs[i].InstanceID == "" || programs[i].Build == "" {
			issues.addf("%s names no %s that it acted on, with its build", at, name)
			continue
		}
		program := programs[i]
		for _, build := range builds {
			if own := build.revision(); build.Drive == mentionDrive && build.Program == name && (!program.Own || program.Build != own) {
				issues.addf("%s acted on %s %s at %s, not on one of its own at %s, which its run gives it", at, name, program.InstanceID, program.Build, own)
			}
		}
		if name != programDispatch {
			continue
		}
		if program.Build != d.Build {
			issues.addf("%s names build %s, and the Dispatch it acted on ran at %s", at, d.Build, program.Build)
		}
		for _, copy := range copies {
			if copy.Path != mentionSend {
				issues.addf("%s's session received the mention as %q, not by Dispatch's own send of it (%s)", at, copy.Path, mentionSend)
			}
		}
	}
	return issues
}

func failedRequestIssues(at string, d jvDrive, wait time.Duration) []string {
	var issues issueList
	requests, err := driveReadAs[[]FailedRequest](d, "requests")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	outcome := func(want string) int {
		return slices.IndexFunc(requests, func(r FailedRequest) bool { return r.Outcome == want })
	}
	i, j := outcome(requestUnanswered), outcome(requestRefused)
	if len(requests) != 2 || i < 0 || j < 0 {
		issues.addf("%s holds %d requests, not one that got no answer and one that NATS refused", at, len(requests))
		return issues
	}
	unanswered, refused := requests[i], requests[j]
	if unanswered.Subject == "" || refused.Subject == "" || unanswered.Subject == refused.Subject {
		issues.addf("%s's two requests are on %q and %q, not on two subjects", at, unanswered.Subject, refused.Subject)
	}
	if why := overlapIssue(unanswered, refused, wait); why != "" {
		issues.addf("%s's two requests did not fail at the same time: %s", at, why)
	}
	if text := unanswered.answer(); unanswered.Status < http.StatusBadRequest || text == "" {
		issues.addf("%s's unanswered request was answered %d %q, not with an error", at, unanswered.Status, text)
	}
	if text := refused.answer(); !slices.Equal(deniedSubjects(text), []string{refused.Subject}) {
		issues.addf("%s's refused request does not name the refusal of its own subject %s alone, in its %s answer: %d %q", at, refused.Subject, refused.AnswerFrom, refused.Status, text)
	}
	return issues
}
