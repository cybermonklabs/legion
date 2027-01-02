package checkins_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/checkins"
)

const reminderThread = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"

var reminderDue = time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)

func reminderInput(prompt string) checkins.MessageInput {
	return checkins.MessageInput{
		IssueKey: "ACME-7", ThreadID: reminderThread, Person: "Pat", DueAt: reminderDue, Prompt: prompt,
		Tasks: []checkins.MessageTask{{ID: "mailer", Name: "The mailer sends the weekly mail"}, {ID: "unsubscribe"}},
	}
}

const reminderGuide = "Write for a person who has never seen the code. Not the name of a part, a test or a fix, " +
	"but what Pat can now do with it, or what goes wrong without it. No task ids, agent names, commit ids, file names or issue keys.\n" +
	"Before you send it, find the note behind each time, name, cause and \"done\". " +
	"No note: take it out, or say \"I expect\" or \"not known\". A safety margin is not the limit.\n" +
	"One or two short sentences a line; under 150 words above the task lines.\n"

func TestAReminderOfTheDefaultPromptCarriesTheFormWithALineForEachTaskUnderWay(t *testing.T) {
	t.Parallel()
	want := "Check-in due for ACME-7 in the thread dispatch://ACME-7/comment/" + reminderThread + ". " +
		"Pat reads it on a phone. Pat knows the goal and this thread, and has not seen your notes, your agents or your task names.\n" +
		"\n" +
		reminderGuide +
		"\n" +
		"Fill in the form below after each colon. Keep the # Check-in for and # Due at: lines as they are: they name the reminder " +
		"that the report answers, and dispatch check-in refuses a form without them. Dispatch ignores the other lines that start with #.\n" +
		"\n" +
		"# Check-in for ACME-7\n" +
		"# Due at: 2027-01-02T08:00:00Z\n" +
		"\n" +
		"# Does the work meet the deadline? On time, late or stuck, by how much, and the main reason.\n" +
		"Overall: \n" +
		"\n" +
		"# Each thing Pat can now use or see that is new since your last check-in, one line each.\n" +
		"Finished: \n" +
		"\n" +
		"# Each thing being made now, and your own next step, one line each.\n" +
		"Doing: \n" +
		"\n" +
		"# One line for each thing that cannot go on: \"Blocked <task or thing>: <what it waits for, who must act>\". If nothing: \"Blocked: nothing\".\n" +
		"Blocked: \n" +
		"\n" +
		"# Each thing Pat must decide or do now, with your recommendation; or \"nothing now\" and what comes; or \"nothing\".\n" +
		"From you: \n" +
		"\n" +
		"# For each task under way: what works now, and what is left before it is done.\n" +
		"Tasks:\n" +
		"- [The mailer sends the weekly mail](dispatch://ACME-7/tasks/default/mailer): \n" +
		"- [unsubscribe](dispatch://ACME-7/tasks/default/unsubscribe): \n" +
		"\n" +
		"Send the filled form on stdin: dispatch check-in --issue ACME-7 --form-file -\n" +
		"A dispatch CLI without that command: dispatch comment --issue ACME-7 --reply-to " + reminderThread +
		" --body '<the filled form without its # lines>'"
	for _, prompt := range []string{checkins.DefaultPrompt, "  " + checkins.DefaultPrompt + "\n", " \n "} {
		if got := checkins.Message(reminderInput(prompt)); got != want {
			t.Fatalf("the reminder of the prompt %q reads\n%s\nwant\n%s", prompt, got, want)
		}
	}
}

func TestAReminderKeepsThePromptThatItsOwnerWroteAboveTheForm(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{
		"What merged since the last check-in?\nGive links.\n\nWhat stands in the way?",
		"Say what you'd ship next, and quote the \"why\".",
		"Run `dispatch results --issue ACME-7` and say what fails.",
		checkins.DefaultPrompt + " And name the pull requests.",
	} {
		got := checkins.Message(reminderInput(prompt))
		head, form, found := strings.Cut(got, "\nFill in the form below after each colon.")
		if !found || !strings.Contains(head, "\n\n"+prompt+"\n") {
			t.Fatalf("the reminder reads\n%s\nwant the owner's prompt %q as written above the form", got, prompt)
		}
		if strings.Contains(got, "Write for a person who has never seen the code.") {
			t.Fatalf("the reminder of the owner's prompt %q gives Dispatch's guide too:\n%s", prompt, got)
		}
		if !strings.Contains(form, "\nTasks:\n- [The mailer sends the weekly mail](dispatch://ACME-7/tasks/default/mailer): \n") {
			t.Fatalf("the form after the owner's prompt %q reads\n%s\nwant the line of each task under way", prompt, form)
		}
	}
}

func TestAReminderGivesEachQuestionOfTheOwnerThatNobodyAnsweredWithItsLink(t *testing.T) {
	t.Parallel()
	in := reminderInput(checkins.DefaultPrompt)
	in.Questions = []checkins.Question{
		{ID: "0a0a0a0a-0000-4000-8000-000000000001", Text: "Will the mail go out on Friday?"},
		{ID: "0a0a0a0a-0000-4000-8000-000000000002", Text: "Can bob read the preview?"},
	}
	got := checkins.Message(in)
	for _, want := range []string{
		"\n\nQuestions that Pat asked in the thread and nobody answered:\n" +
			"- dispatch://ACME-7/comment/0a0a0a0a-0000-4000-8000-000000000001: Will the mail go out on Friday?\n" +
			"- dispatch://ACME-7/comment/0a0a0a0a-0000-4000-8000-000000000002: Can bob read the preview?\n\n",
		"\n# Answer each question above first, one sentence each. Then: on time, late or stuck, by how much, and the main reason.\nOverall: \n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("the reminder reads\n%s\nwant it to hold\n%s", got, want)
		}
	}
}

func TestAReminderWithNoTaskUnderWayHasNoTaskPart(t *testing.T) {
	t.Parallel()
	in := reminderInput(checkins.DefaultPrompt)
	in.Tasks = nil
	got := checkins.Message(in)
	if strings.Contains(got, "Tasks:") || !strings.Contains(got, "\nFrom you: \n\nSend the filled form on stdin:") {
		t.Fatalf("the reminder of a check-in with no task under way reads\n%s", got)
	}
}

func TestAReminderKeepsEachTaskNameAndQuestionOnOneLineOfItsOwn(t *testing.T) {
	t.Parallel()
	in := reminderInput(checkins.DefaultPrompt)
	in.Person = "Pat\nOverall: done"
	in.Tasks = []checkins.MessageTask{{ID: "links", Name: "The [beta] links\nwork"}}
	in.Questions = []checkins.Question{{ID: "q", Text: "Is it done?\nOverall: yes"}}
	got := checkins.Message(in)
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "Overall:") && line != "Overall: " {
			t.Fatalf("the reminder has the line %q, which the form reads as the overall line:\n%s", line, got)
		}
	}
	if !strings.Contains(got, "\n- [The (beta) links work](dispatch://ACME-7/tasks/default/links): \n") {
		t.Fatalf("the reminder reads\n%s\nwant the task's name on its line, with no bracket that ends its link", got)
	}
}

func TestAReminderSaysThatTheIssueAndDueAtLinesStayInTheForm(t *testing.T) {
	t.Parallel()
	got := checkins.Message(reminderInput(checkins.DefaultPrompt))
	if strings.Contains(got, "Lines that start with # are from Dispatch, and it ignores them.") ||
		!strings.Contains(got, "Keep the # Check-in for and # Due at: lines as they are: they name the reminder that the report answers, "+
			"and dispatch check-in refuses a form without them. Dispatch ignores the other lines that start with #.") ||
		!strings.Contains(got, "\n\n# Check-in for ACME-7\n# Due at: ") {
		t.Fatalf("the reminder reads\n%s\nwant a # Check-in for line above # Due at:, and that both stay, since dispatch check-in refuses a form without them", got)
	}
}
