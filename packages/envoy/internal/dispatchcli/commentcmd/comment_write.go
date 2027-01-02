package commentcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

type commentWrite struct {
	comment posts.Comment
	answer  []byte
	label   string
}

func writeOnComment(ctx context.Context, x dispatchcli.Exec, reference, step string, body func(*posts.PostAct) any) (commentWrite, error) {
	actor, err := actorOf(ctx, x)
	if err != nil {
		return commentWrite{}, err
	}
	resolved, err := postref.CommentID(ctx, x, reference)
	if err != nil {
		return commentWrite{}, err
	}
	var w commentWrite
	answer, err := x.Step(ctx, step, dispatchcli.StepInput{Path: map[string]string{"id": resolved.ID}, Body: body(&posts.PostAct{Actor: actor})}, &w.comment)
	if err != nil {
		return commentWrite{}, err
	}
	w.answer = answer.Body
	if w.label, err = ownerLabel(ctx, x, w.comment, resolved.Document); err != nil {
		return commentWrite{}, err
	}
	return w, nil
}

func act(a *posts.PostAct) any { return a }

func commentDeclaration(description, output string, examples ...string) clikit.Declaration {
	d := clikit.Declaration{
		Kind: clikit.Resource, Source: source, Description: description,
		Arguments: []clikit.Argument{idArgument}, Input: noInput, Output: output,
		Errors:    "Dispatch refused the write, the comment was not found, or Dispatch did not answer.",
		Authority: "Acts for the calling session, or for the signed-in person outside a session.",
		Marks:     clikit.Marks{Writes: true},
	}
	for _, e := range examples {
		d.Examples = append(d.Examples, clikit.Example{Command: e, Class: "fake"})
	}
	return d
}
