package outbox

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// No reader but one of every project gets the event of a batch, and the measures of delivery read its numbers from what
// the outbox sends. So the outbox, which is the server, sends it whole.
func TestABatchEventStillLeavesWithItsNumbers(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	database := storetest.Open(t)
	broker := events.NewBroker()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo, visibility) values ('PRIV', 'Private', 'alice', 'acme/widgets', 'private')`,
		`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice', 'public')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('OPEN-1', 'OPEN', 1, 'Open', 'todo', '{"kind":"system","id":"test"}', 'U', 'acme/widgets')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	rank := mergewindow.DeliveryRank{Known: true}
	group := mergebot.Group{
		Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: at, Judgement: storetest.Judgement(t, database.Pool, at),
		BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{{Number: 7007, Head: "head-7007", Rank: rank}, {Number: 7008, Head: "head-7008", Rank: rank, Lower: 7007}},
		LeftOut: []mergebot.LeftOut{{Number: 7010, Head: "head-7010", Rank: rank, Reason: mergebot.LeftOutWaitsForLayer, Behind: 7009}},
	}
	if recorded, err := mergebotstore.New(database.Pool).WithEvents(broker).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record the batch: %t, %v", recorded, err)
	}
	rows := map[string]int64{}
	read, err := database.Pool.Query(t.Context(), `select project_key, id from events where type = $1 and target_project_keys = '{*}'`, model.GroupRecordedEventType)
	if err != nil {
		t.Fatal(err)
	}
	for read.Next() {
		var project string
		var id int64
		if err := read.Scan(&project, &id); err != nil {
			t.Fatal(err)
		}
		rows[project] = id
	}
	if err := read.Err(); err != nil || len(rows) != 2 {
		t.Fatalf("the batch stands in the marked events %v (%v), want one of each project of the repository", rows, err)
	}

	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()
	for project, id := range rows {
		waitFor(t, "the batch's event on "+project, func() bool { return publishedAt(t, database, id) != nil })
	}
	sent := map[string][]int{}
	for _, item := range publisher.all() {
		var event struct {
			Type    string  `json:"type"`
			Project *string `json:"project"`
			Payload struct {
				Members []struct {
					Number int `json:"number"`
					Lower  int `json:"lower"`
				} `json:"members"`
				Waits []struct {
					Number int `json:"number"`
					Behind int `json:"behind"`
				} `json:"waits"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type != model.GroupRecordedEventType {
			continue
		}
		var numbers []int
		for _, member := range event.Payload.Members {
			numbers = append(numbers, member.Number, member.Lower)
		}
		for _, wait := range event.Payload.Waits {
			numbers = append(numbers, wait.Number, wait.Behind)
		}
		sent[item.Topic] = numbers
	}
	if len(sent) == 0 {
		t.Fatal("the outbox sends no event of the batch")
	}
	for topic, numbers := range sent {
		if want := []int{7007, 0, 7008, 7007, 7010, 7009}; !slices.Equal(numbers, want) {
			t.Errorf("on %s the event holds the numbers %v, want %v", topic, numbers, want)
		}
	}
}
