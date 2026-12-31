package asks

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
