package docs

import (
	"testing"

	"github.com/google/uuid"
)

func TestAFreshBlockIDIsNoIDARestoreOfItsRequestHoldsAndIsTheSameInEachTry(t *testing.T) {
	t.Parallel()
	issue := newRestoreIssue(t, "# Spec\n")
	tx, err := issue.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	namespace := uuid.New()
	try := func() [2]string {
		restore := &issueRestore{tx: tx, issue: issue.key, idNamespace: namespace}
		var ids [2]string
		for index := range ids {
			id, err := restore.freshBlockID(t.Context(), issue.spec, "q-twice")
			if err != nil {
				t.Fatal(err)
			}
			ids[index] = id
			restore.restores = append(restore.restores, &restoredBlock{id: id})
		}
		return ids
	}
	first, second := try(), try()
	if first[0] == first[1] {
		t.Errorf("two restores of one source both took the id %s, want two ids", first[0])
	}
	if first != second {
		t.Errorf("one request's tries took the ids %v and then %v, want the same", first, second)
	}
}
