package specsourcestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specsource"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestASpecSourceIsStoredWithItsEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatal(err)
	}
	var written []string
	refuseEvent := false
	errRefused := fmt.Errorf("the event is refused: %w", pgx.ErrNoRows)
	sources := New(
		func() (Queryer, error) { return database.Pool, nil },
		database.Pool.Begin,
		func(_ context.Context, _ pgx.Tx, event model.Event) (model.Event, error) {
			if refuseEvent {
				return model.Event{}, errRefused
			}
			payload, err := json.Marshal(event.Payload)
			if err != nil {
				return model.Event{}, err
			}
			written = append(written, fmt.Sprintf("%s %s by %s %s", event.Type, *event.ProjectKey, event.Actor.ID, payload))
			event.ID = int64(len(written))
			return event, nil
		},
	)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}

	if err := sources.RequireProject(ctx, "CORE"); err != nil {
		t.Errorf("RequireProject(CORE) = %v, want nil", err)
	}
	if err := sources.RequireProject(ctx, "NOPE"); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("RequireProject(NOPE) = %v, want pgx.ErrNoRows", err)
	}
	if _, err := sources.List(ctx, "NOPE"); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("List(NOPE) = %v, want pgx.ErrNoRows", err)
	}
	if none, err := sources.List(ctx, "CORE"); err != nil || none == nil || len(none) != 0 {
		t.Errorf("List of a project with no source = %#v, %v; want an empty list", none, err)
	}

	web, _, err := sources.Put(ctx, "CORE", "acme/web", "main", bob)
	if err != nil {
		t.Fatal(err)
	}
	first, event, err := sources.Put(ctx, "CORE", "acme/app", "main", alice)
	if err != nil {
		t.Fatal(err)
	}
	if want := (specsource.SpecSource{Project: "CORE", Repo: "acme/app", Branch: "main", Enabled: true, CreatedBy: alice, CreatedAt: first.CreatedAt, UpdatedAt: first.CreatedAt}); first.CreatedAt.IsZero() || !reflect.DeepEqual(first, want) {
		t.Errorf("the first Put = %+v, want %+v with its time", first, want)
	}
	if event.ID != 2 {
		t.Errorf("Put answers event %d, want the appended event 2", event.ID)
	}
	moved, _, err := sources.Put(ctx, "CORE", "acme/app", "release", bob)
	if err != nil {
		t.Fatal(err)
	}
	if want := (specsource.SpecSource{Project: "CORE", Repo: "acme/app", Branch: "release", Enabled: true, CreatedBy: alice, CreatedAt: first.CreatedAt, UpdatedAt: moved.UpdatedAt}); !moved.UpdatedAt.After(moved.CreatedAt) || !reflect.DeepEqual(moved, want) {
		t.Errorf("the second Put = %+v, want %+v updated after it was created", moved, want)
	}

	refuseEvent = true
	if _, _, err := sources.Put(ctx, "CORE", "acme/app", "lost", alice); !errors.Is(err, errRefused) {
		t.Errorf("Put whose event is refused = %v, want %v", err, errRefused)
	}
	if _, err := sources.Delete(ctx, "CORE", "acme/app", alice); !errors.Is(err, errRefused) || errors.Is(err, ErrNotFound) {
		t.Errorf("Delete whose event is refused = %v, want %v and not ErrNotFound", err, errRefused)
	}
	refuseEvent = false
	if got, err := sources.List(ctx, "CORE"); err != nil || !reflect.DeepEqual(got, []specsource.SpecSource{moved, web}) {
		t.Errorf("after two refused events List = %+v, %v; want %+v", got, err, []specsource.SpecSource{moved, web})
	}

	if _, err := sources.Delete(ctx, "CORE", "acme/app", bob); err != nil {
		t.Errorf("Delete = %v, want nil", err)
	}
	if _, err := sources.Delete(ctx, "CORE", "acme/app", bob); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete of a removed source = %v, want ErrNotFound", err)
	}
	if got, err := sources.List(ctx, "CORE"); err != nil || !reflect.DeepEqual(got, []specsource.SpecSource{web}) {
		t.Errorf("after the removal List = %+v, %v; want %+v", got, err, []specsource.SpecSource{web})
	}
	eventOf := func(actor string, source specsource.SpecSource, deleted bool) string {
		return fmt.Sprintf(`settings.spec_source.updated CORE by %s {"deleted":%t,"source":{"project":"CORE","repo":%q,"branch":%q,"enabled":true,"created_by":{"kind":"user","id":%q},"created_at":%q,"updated_at":%q}}`,
			actor, deleted, source.Repo, source.Branch, source.CreatedBy.ID, source.CreatedAt.Format(time.RFC3339Nano), source.UpdatedAt.Format(time.RFC3339Nano))
	}
	if want := []string{
		eventOf("bob", web, false), eventOf("alice", first, false), eventOf("bob", moved, false), eventOf("bob", moved, true),
	}; !reflect.DeepEqual(written, want) {
		t.Errorf("the events are %q, want %q", written, want)
	}
}
