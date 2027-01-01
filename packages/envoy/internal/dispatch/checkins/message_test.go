package checkins_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/checkins"
)

func TestAReminderMessageGivesTheThreadTheCommandAndThePromptAsWritten(t *testing.T) {
	t.Parallel()
	const thread = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	head := "Check-in for the thread dispatch://ABC-1/comment/" + thread + ". Report in that thread: dispatch check-in --issue ABC-1. " +
		"A dispatch CLI without that command answers with: dispatch comment --issue ABC-1 --reply-to " + thread + " --body '<your answer>'\n\n"
	for _, tc := range []struct {
		name, prompt string
	}{
		{"a prompt of several lines", "What merged since the last check-in?\nGive links.\n\nWhat stands in the way?"},
		{"a prompt with a quote character", "Say what you'd ship next, and quote the \"why\"."},
		{"a prompt with a backtick", "Run `dispatch results --issue ABC-1` and say what fails."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := checkins.Message(checkins.MessageInput{IssueKey: "ABC-1", ThreadID: thread, Prompt: tc.prompt})
			if want := head + tc.prompt; got != want {
				t.Fatalf("the message reads\n%s\nwant\n%s", got, want)
			}
		})
	}
}
