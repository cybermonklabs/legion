package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

func steppedBlockAsks(is *replayIssue, a *replayArtifact) []*replayAsk {
	steps, _ := blockSteps(is, a)
	var stepped []*replayAsk
	for _, st := range steps {
		if ask := &is.Asks[st.Ask]; len(stepped) == 0 || stepped[len(stepped)-1] != ask {
			stepped = append(stepped, ask)
		}
	}
	return stepped
}

type servedAnswer struct {
	state, user string
	selected    []string
	text        *string
}

func (s servedAnswer) digest() string { return answerDigest(s.state, s.user, s.selected, s.text) }

func (a *replayAsk) answerDigest() string {
	if a.Answer == nil {
		return answerDigest(a.State, "", nil, nil)
	}
	return answerDigest(a.State, a.Answer.User, a.Answer.Selected, a.Answer.Text)
}

func answerDigest(state, user string, selected []string, text *string) string {
	if state != "answered" {
		return state
	}
	words := strings.Join(selected, "\n") + "\x00"
	if text != nil {
		words += "\x01" + *text
	}
	return fmt.Sprintf("answered by %s, %d selected, %s", fold.Login(user), len(selected), textDigest(words))
}

var servedAnswersQuery = `
select a.block_id, a.state, a.answer, ` + askrows.NodeAnswerColumnIn(`public.graph_tuples`, `a`) + `
  from public.asks a
 where a.block_artifact_id = $1 and a.block_id is not null`

func servedAnswers(ctx context.Context, conn *pgx.Conn, local string) (map[string]servedAnswer, error) {
	rows, err := conn.Query(ctx, servedAnswersQuery, local)
	if err != nil {
		return nil, fmt.Errorf("read the answers of document %s: %w", local, err)
	}
	out := map[string]servedAnswer{}
	var block, state string
	var answer, nodeAnswer []byte
	_, err = pgx.ForEachRow(rows, []any{&block, &state, &answer, &nodeAnswer}, func() error {
		ask, err := asks.ReadAnswer(block, state, answer, nodeAnswer)
		if err != nil {
			return fmt.Errorf("read the answer of block %s of document %s: %w", block, local, err)
		}
		served := servedAnswer{state: ask.State}
		if ask.Answer != nil {
			served.user, served.selected, served.text = ask.Answer.User, ask.Answer.Selected, ask.Answer.Text
		}
		out[block] = served
		return nil
	})
	return out, err
}
