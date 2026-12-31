package telemetry

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestASnapshotStoresEachProjectTheStoreHoldsOtherwise(t *testing.T) {
	t.Parallel()
	const insert = "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n"
	held := strings.Join([]string{
		`{"project":"PB","held_visibility":"public","newest_event_id":7,"held_repositories":["acme/pub"],"has_snapshot":1}`,
		`{"project":"PV","held_visibility":"private","newest_event_id":9,"held_repositories":[],"has_snapshot":1}`,
		`{"project":"PT","held_visibility":"private","newest_event_id":11,"held_repositories":["acme/tied"],"repositories_disagree":1,"has_snapshot":1}`,
		`{"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":0}`,
	}, "\n") + "\n"
	heldAfterStreamSnapshot := strings.Replace(held,
		`"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":0`,
		`"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":1`, 1)
	asHeld := []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 9},
	}
	changedTo := func(project Visibility) []Visibility {
		current := slices.DeleteFunc(slices.Clone(asHeld), func(each Visibility) bool { return each.Project == project.Project })
		return append(current, project)
	}
	for _, row := range []struct {
		name     string
		current  []Visibility
		refusals int
		want     []string
		thenHeld string
	}{
		{"what the store holds, read with a lower event id", asHeld, 0, nil, ""},
		{"disagreeing newest rows whose selected list already matches", changedTo(Visibility{Project: "PT", Visibility: "private", EventID: 11, Repositories: []string{"acme/tied"}}), 0,
			[]string{`{"project_key":"PT","visibility":"private","event_id":11,"is_snapshot":1,"repositories":["acme/tied"]}`}, ""},
		{"a repository the store does not hold", changedTo(Visibility{Project: "PV", Visibility: "private", EventID: 9, Repositories: []string{"acme/new"}}), 0,
			[]string{`{"project_key":"PV","visibility":"private","event_id":9,"is_snapshot":1,"repositories":["acme/new"]}`}, ""},
		{"a project made private with no event", changedTo(Visibility{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}}), 0,
			[]string{`{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`}, ""},
		{"a newer visibility event the store does not hold", changedTo(Visibility{Project: "PV", Visibility: "private", EventID: 21}), 0,
			[]string{`{"project_key":"PV","visibility":"private","event_id":21,"is_snapshot":1,"repositories":[]}`}, ""},
		{"a project the store does not hold", changedTo(Visibility{Project: "PN", Visibility: "private", EventID: 15}), 0,
			[]string{`{"project_key":"PN","visibility":"private","event_id":15,"is_snapshot":1,"repositories":[]}`}, ""},
		{"a project held by a stream row alone", append(slices.Clone(asHeld), Visibility{Project: "PS", Visibility: "public", EventID: 11}), 0,
			[]string{`{"project_key":"PS","visibility":"public","event_id":11,"is_snapshot":1,"repositories":[]}`}, heldAfterStreamSnapshot},
		{"a project held by a stream row alone, read with a lower event id", append(slices.Clone(asHeld), Visibility{Project: "PS", Visibility: "public", EventID: 4}), 0,
			[]string{`{"project_key":"PS","visibility":"public","event_id":11,"is_snapshot":1,"repositories":[]}`}, heldAfterStreamSnapshot},
		{"a change ClickHouse refuses once", changedTo(Visibility{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}}), 1,
			[]string{`{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeClickHouse{projects: held, failAt: insert, failures: row.refusals}
			stored := &Snapshot{client: startFake(t, fake)}
			read := func(context.Context) ([]Visibility, error) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if !slices.Equal(fake.statements, []string{heldVisibilitiesStatement}) {
					t.Errorf("Update read Dispatch's database after the statements %q, want after the read of the store alone", fake.statements)
				}
				return row.current, nil
			}
			for range row.refusals {
				if n, err := stored.Update(t.Context(), read, false); n != 0 || !IsCode(err, 999) {
					t.Fatalf("Update of a change ClickHouse refuses = %d, %v; want 0 and refusal code 999", n, err)
				}
				fake.mu.Lock()
				fake.statements = nil
				fake.mu.Unlock()
			}
			n, err := stored.Update(t.Context(), read, false)
			if err != nil || n != len(row.want) {
				t.Errorf("Update = %d, %v; want %d", n, err, len(row.want))
			}
			var rows []string
			for _, statement := range fake.statements[1:] {
				rows = append(rows, strings.Split(strings.TrimSuffix(strings.TrimPrefix(statement, insert), "\n"), "\n")...)
			}
			if !slices.Equal(rows, row.want) {
				t.Errorf("Update stored %q, want %q", rows, row.want)
			}
			if row.thenHeld != "" {
				fake.mu.Lock()
				fake.projects = row.thenHeld
				fake.statements = nil
				fake.mu.Unlock()
				if n, err := stored.Update(t.Context(), read, false); err != nil || n != 0 {
					t.Errorf("second pass after snapshot = %d, %v; want 0", n, err)
				}
				fake.mu.Lock()
				sent := slices.Clone(fake.statements)
				fake.mu.Unlock()
				if len(sent) != 1 {
					t.Errorf("second pass after snapshot sent %q, want the held read alone", sent)
				}
			}
		})
	}
}

func TestAStoreInWhichNoProjectHasASnapshotTakesOneOnlyOnceItMayOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, held string
	}{
		{"no project", ""},
		{"a project held by a stream row alone", `{"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":0}` + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeClickHouse{projects: row.held}
			stored := &Snapshot{client: startFake(t, fake)}
			reads := 0
			read := func(context.Context) ([]Visibility, error) {
				reads++
				return []Visibility{{Project: "PS", Visibility: "public", EventID: 11}}, nil
			}
			if n, err := stored.Update(t.Context(), read, false); n != 0 || !errors.Is(err, ErrNoSnapshot) {
				t.Errorf("Update while migrations wait = %d, %v; want 0 and ErrNoSnapshot", n, err)
			}
			if reads != 0 || !slices.Equal(fake.statements, []string{heldVisibilitiesStatement}) {
				t.Errorf("Update while migrations wait read Dispatch's database %d times and sent %q, want the read of the store alone", reads, fake.statements)
			}
			if n, err := stored.Update(t.Context(), read, true); n != 1 || err != nil {
				t.Errorf("Update once every migration has applied = %d, %v; want 1", n, err)
			}
		})
	}
}
