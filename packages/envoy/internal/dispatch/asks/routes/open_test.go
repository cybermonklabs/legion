package routes

import (
	"slices"
	"testing"
)

// A create that sends pictures comes from a client that knows the record of attachments, whether
// or not it also sends its authored wording: Dispatch adds each picture that the question does not
// already show, and records every picture.
func TestACreateWithPicturesRecordsThem(t *testing.T) {
	t.Parallel()
	const shownRef, addedRef = "dispatch://ACME-1/artifact/ridge-png@v1", "dispatch://ACME-1/artifact/cliff-png@v1"
	ridge, cliff := "![ridge.png]("+shownRef+")", "![cliff.png]("+addedRef+")"
	for _, row := range []struct {
		name, question, want string
		pictures             []AskPictureInput
		lines                []string
	}{
		{"a picture the question shows", "Which way is this? " + ridge, "Which way is this? " + ridge,
			[]AskPictureInput{{Name: "ridge.png", Ref: shownRef}}, []string{ridge}},
		{"a picture it does not show", "Which way?\n", "Which way?\n\n\n" + cliff,
			[]AskPictureInput{{Name: "cliff.png", Ref: addedRef}}, []string{cliff}},
		{"one picture it shows and one it does not", "Which way is this? " + ridge, "Which way is this? " + ridge + "\n\n" + cliff,
			[]AskPictureInput{{Name: "ridge.png", Ref: shownRef}, {Name: "cliff.png", Ref: addedRef}}, []string{ridge, cliff}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ask, err := NewAskOf(CreateAskInput{Question: row.question, Pictures: row.pictures}, true, false)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if ask.Question != row.want {
				t.Errorf("stored %q, want %q", ask.Question, row.want)
			}
			if ask.Attachments == nil || ask.Attachments.Ref != "" || !slices.Equal(ask.Attachments.Pictures, row.lines) {
				t.Errorf("recorded %+v, want the pictures %q", ask.Attachments, row.lines)
			}
		})
	}
}
