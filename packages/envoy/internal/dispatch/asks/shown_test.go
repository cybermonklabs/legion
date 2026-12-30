package asks

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAListOfTheAsksThatWaitOnAnEmptyLoginIsEmpty(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	seedAsk(t, database, question("Who follows?"))
	reads := NewReads(database.Pool, Settings{})
	reader := alice
	reader.Credential = &model.Credential{}
	credential, err := access.CredentialArgument(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, waits := range []struct {
		name string
		on   *string
		want int
	}{{"anybody", nil, 1}, {"alice", new("alice"), 1}, {"an empty login", new(""), 0}} {
		lists := map[string]Case{
			"Across":  Across(credential, Filter{State: StateOpen, WaitsOn: waits.on}, nil),
			"Waiting": Waiting(credential, "", waits.on, false),
		}
		for name, list := range lists {
			answer, err := reads.Read(ctx, Reader{Who: alice}, list)
			if err != nil {
				t.Fatalf("%s, on %s: %v", name, waits.name, err)
			}
			if len(answer.Asks) != waits.want {
				t.Errorf("%s lists %d asks that wait on %s, want %d", name, len(answer.Asks), waits.name, waits.want)
			}
		}
	}
}

func TestAListThatLeavesOutEveryAskAnswersNoAccess(t *testing.T) {
	database := storetest.Open(t)
	seedIssues(t, database)
	seedAsk(t, database, question("Who follows?"))
	cut := asof.CutAt(time.Now().Add(time.Minute))
	past := asof.WithCut(context.Background(), cut)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ('FLOCK', 1000, 'settings.project_default_assignee.updated', '{"kind":"user","id":"alice"}', '{"assignee":"alice"}', false, $1)
	`, cut.Time().Add(time.Minute)); err != nil {
		t.Fatalf("change the default assignee after the cut: %v", err)
	}
	reads := NewReads(database.Pool, Settings{})
	reader := alice
	reader.Credential = &model.Credential{}
	credential, err := access.CredentialArgument(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range []struct {
		name   string
		nobody bool
		want   int
	}{{"the open asks", false, 1}, {"the open asks that wait on nobody", true, 0}} {
		answer, err := reads.Read(past, Reader{Who: alice}, Waiting(credential, "", nil, list.nobody))
		if err != nil {
			t.Fatalf("%s: %v", list.name, err)
		}
		if len(answer.Asks) != list.want || (answer.Viewer != nil) != (list.want != 0) {
			t.Errorf("%s at a past time: %d asks and the access %v, want %d asks, and an access only with an ask", list.name, len(answer.Asks), answer.Viewer, list.want)
		}
	}
}
