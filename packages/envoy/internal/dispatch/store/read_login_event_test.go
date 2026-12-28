package store_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheReadLoginsRuleNamesTheEventThatTheMergeBotWrites(t *testing.T) {
	t.Parallel()
	rule, err := store.ReadLoginSQL([]string{"events"})
	if err != nil {
		t.Fatal(err)
	}
	if condition := " <> '" + mergebotstore.GroupRecordedEventType + "'"; !strings.Contains(rule, condition) {
		t.Errorf("the rule of events does not ask for%s: %s", condition, rule)
	}
}
