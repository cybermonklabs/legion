package store

import "testing"

func TestRowSecurityTargetPredicateEvaluatesStoredTargets(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	viewer := RowSecurityViewer{Projects: "$1::text[]", Open: "$2::boolean", Parties: "$3::text[]"}
	viewers := []struct {
		name     string
		projects []string
		open     bool
		parties  []string
	}{
		{"limited", []string{"ALPHA"}, false, []string{}},
		{"party", []string{"ALPHA"}, false, []string{"person:reader"}},
		{"full", []string{"ALPHA"}, true, []string{}},
		{"every-project", []string{"ALPHA", "BETA", "*"}, true, []string{}},
	}
	fixtures := []struct {
		name     string
		target   any
		targets  []string
		required any
		parties  []string
		want     [4]bool
	}{
		{"unfilled", nil, nil, nil, nil, [4]bool{false, false, true, true}},
		{"unknown-target", nil, nil, false, nil, [4]bool{false, false, true, true}},
		{"empty", "", []string{}, false, nil, [4]bool{true, true, true, true}},
		{"visible", "ALPHA", []string{"ALPHA"}, false, nil, [4]bool{true, true, true, true}},
		{"hidden", "BETA", []string{"BETA"}, false, nil, [4]bool{false, false, false, true}},
		{"every-project-marker", "*", []string{"*"}, false, nil, [4]bool{false, false, false, true}},
		{"visible-and-hidden", "BETA", []string{"ALPHA", "BETA"}, false, nil, [4]bool{false, false, false, true}},
		{"visible-and-marker", "*", []string{"ALPHA", "*"}, false, nil, [4]bool{false, false, false, true}},
		{"required-other-party", "ALPHA", []string{"ALPHA"}, true, []string{"person:other"}, [4]bool{false, false, true, true}},
		{"required-member-party", "ALPHA", []string{"ALPHA"}, true, []string{"person:reader"}, [4]bool{false, true, true, true}},
		{"required-empty-parties", "ALPHA", []string{"ALPHA"}, true, []string{}, [4]bool{false, false, true, true}},
		{"required-unknown-parties", "ALPHA", []string{"ALPHA"}, true, nil, [4]bool{false, false, true, true}},
		{"unknown-owner-requirement", "ALPHA", []string{"ALPHA"}, nil, []string{}, [4]bool{false, false, true, true}},
		{"unknown-requirement-member-party", "ALPHA", []string{"ALPHA"}, nil, []string{"person:reader"}, [4]bool{false, true, true, true}},
		{"empty-required-member-party", "", []string{}, true, []string{"person:reader"}, [4]bool{false, true, true, true}},
		{"empty-unknown-requirement", "", []string{}, nil, nil, [4]bool{false, false, true, true}},
		{"hidden-required-member-party", "BETA", []string{"BETA"}, true, []string{"person:reader"}, [4]bool{false, false, false, true}},
		{"unknown-target-member-party", nil, nil, true, []string{"person:reader"}, [4]bool{false, false, true, true}},
		{"optional-other-party", "ALPHA", []string{"ALPHA"}, false, []string{"person:other"}, [4]bool{true, true, true, true}},
	}
	for _, shape := range []struct {
		name string
		each bool
	}{{"scalar", false}, {"list", true}} {
		t.Run(shape.name, func(t *testing.T) {
			classes := RowSecurityList{
				"targets": {Class: RowSecurityLink, EachTarget: shape.each, Unkeyed: true, TargetOnly: true},
				"content": {Class: RowSecurityLink, EachTarget: shape.each, Owner: "'deployment'", Reader: true},
			}
			targetOnly, err := RowSecurityTargetPredicate(classes, "targets", `stored "target`, viewer)
			if err != nil {
				t.Fatal(err)
			}
			ordinary, err := RowSecurityTargetPredicate(classes, "content", `stored "target`, viewer)
			if err != nil {
				t.Fatal(err)
			}
			full, err := RowSecurityPredicate(classes, "content", `stored "target`, viewer)
			if err != nil {
				t.Fatal(err)
			}
			statement := `with targets as (
				select $4::text target_project_key, $5::text[] target_project_keys,
					$6::boolean target_owner_required, $7::text[] target_parties
			)
			select exists(select from targets as "stored ""target" where ` + targetOnly + `),
				exists(select from targets as "stored ""target" where ` + ordinary + `),
				exists(select from (
					select targets.*, 'ALPHA'::text project_key, null::text owner,
						'{}'::text[] parties, null::text reader_person from targets
				) as "stored ""target" where ` + full + `)`
			for viewerIndex, reader := range viewers {
				t.Run(reader.name, func(t *testing.T) {
					for _, fixture := range fixtures {
						t.Run(fixture.name, func(t *testing.T) {
							var targetOnlyRead, ordinaryRead, fullRead bool
							err := database.Pool.QueryRow(t.Context(), statement,
								reader.projects, reader.open, reader.parties,
								fixture.target, fixture.targets, fixture.required, fixture.parties,
							).Scan(&targetOnlyRead, &ordinaryRead, &fullRead)
							if err != nil {
								t.Fatal(err)
							}
							want := fixture.want[viewerIndex]
							if targetOnlyRead != want || ordinaryRead != want || fullRead != want {
								t.Errorf("target-only=%t ordinary-target=%t full-with-allowed-home=%t, want each %t",
									targetOnlyRead, ordinaryRead, fullRead, want)
							}
						})
					}
				})
			}
		})
	}
}

func TestRowSecurityTargetPredicateLeavesHomeAndReaderChecksToTheCaller(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	classes := RowSecurityList{"content": {Class: RowSecurityLink, Owner: "'deployment'", Reader: true}}
	viewer := RowSecurityViewer{Projects: "'{ALPHA}'::text[]", Open: "false", Parties: "'{person:reader}'::text[]"}
	target, err := RowSecurityTargetPredicate(classes, "content", "t", viewer)
	if err != nil {
		t.Fatal(err)
	}
	full, err := RowSecurityPredicate(classes, "content", "t", viewer)
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		name    string
		project any
		owner   any
		parties []string
		reader  any
		want    bool
	}{
		{"allowed-home", "ALPHA", nil, nil, nil, true},
		{"hidden-home", "BETA", nil, nil, nil, false},
		{"missing-home", nil, nil, nil, nil, false},
		{"owned-home", nil, "person:writer", []string{"person:reader"}, nil, true},
		{"unrelated-owner", nil, "person:writer", []string{"person:other"}, nil, false},
		{"party-without-owner", nil, nil, []string{"person:reader"}, nil, false},
		{"allowed-reader", "ALPHA", nil, nil, "reader", true},
		{"hidden-reader", "ALPHA", nil, nil, "other", false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var targetRead, fullRead bool
			err := database.Pool.QueryRow(t.Context(), `select (`+target+`), (`+full+`) is true
				from (select $1::text project_key, $2::text owner, $3::text[] parties, $4::text reader_person,
					'ALPHA'::text target_project_key, false target_owner_required, '{}'::text[] target_parties) t`,
				fixture.project, fixture.owner, fixture.parties, fixture.reader).Scan(&targetRead, &fullRead)
			if err != nil {
				t.Fatal(err)
			}
			if !targetRead || fullRead != fixture.want {
				t.Errorf("target=%t full=%t, want target=true full=%t", targetRead, fullRead, fixture.want)
			}
		})
	}
}

func TestRowSecurityTargetPredicateRequiresInstalledTargetProtection(t *testing.T) {
	t.Parallel()
	viewer := RowSecurityViewer{Projects: "'{ALPHA}'::text[]", Open: "false", Parties: "'{}'::text[]"}
	for _, fixture := range []struct {
		name   string
		table  RowSecurityTable
		viewer RowSecurityViewer
		want   bool
	}{
		{"scalar", RowSecurityTable{Class: RowSecurityLink}, viewer, true},
		{"list", RowSecurityTable{Class: RowSecurityLink, EachTarget: true}, viewer, true},
		{"target-only", RowSecurityTable{Class: RowSecurityLink, Unkeyed: true, TargetOnly: true}, viewer, true},
		{"target-only-inactive-home", RowSecurityTable{Class: RowSecurityLink, Unkeyed: true, TargetOnly: true, Surface: "test"}, viewer, true},
		{"active-surface", RowSecurityTable{Class: RowSecurityLink, Surface: "test", Activated: true}, viewer, true},
		{"project-with-targets", RowSecurityTable{Class: RowSecurityProject, EachTarget: true}, viewer, true},
		{"source-with-targets", RowSecurityTable{Class: RowSecurityServer, Source: true}, viewer, true},
		{"home-only", RowSecurityTable{Class: RowSecurityProject}, viewer, false},
		{"unkeyed", RowSecurityTable{Class: RowSecurityLink, Unkeyed: true}, viewer, false},
		{"inactive-surface", RowSecurityTable{Class: RowSecurityLink, Surface: "test"}, viewer, false},
		{"view", RowSecurityTable{Class: RowSecurityLink, View: true}, viewer, false},
		{"partition", RowSecurityTable{Class: RowSecurityLink, PartitionOf: "parent"}, viewer, false},
		{"unkeyed-class", RowSecurityTable{Class: RowSecurityNone, EachTarget: true}, viewer, false},
		{"specialized", RowSecurityTable{Class: RowSecurityLink, CustomKeyColumns: []RowSecurityColumn{{Name: "other", Type: "text"}}}, viewer, false},
		{"missing-projects", RowSecurityTable{Class: RowSecurityLink}, RowSecurityViewer{Open: "false", Parties: "'{}'::text[]"}, false},
		{"missing-membership", RowSecurityTable{Class: RowSecurityLink}, RowSecurityViewer{Projects: "'{}'::text[]", Parties: "'{}'::text[]"}, false},
		{"missing-parties", RowSecurityTable{Class: RowSecurityLink}, RowSecurityViewer{Projects: "'{}'::text[]", Open: "false"}, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			predicate, err := RowSecurityTargetPredicate(RowSecurityList{"row": fixture.table}, "row", "", fixture.viewer)
			if (err == nil) != fixture.want || (predicate != "") != fixture.want {
				t.Errorf("predicate=%q error=%v, want accepted=%t", predicate, err, fixture.want)
			}
		})
	}
	if predicate, err := RowSecurityTargetPredicate(nil, "unknown", "", viewer); err == nil || predicate != "" {
		t.Errorf("unknown table returns predicate=%q error=%v", predicate, err)
	}
	classes := RowSecurityList{"targets": {Class: RowSecurityLink, Unkeyed: true, TargetOnly: true}}
	if _, err := RowSecurityPredicate(classes, "targets", "", viewer); err == nil {
		t.Error("target-only table acquired a home predicate")
	}
	if _, err := RowSecurityMetadataFor(classes, "targets"); err == nil {
		t.Error("target-only table acquired complete row-security metadata")
	}
	if policy, err := rowSecurityPolicySQL(classes, "targets"); err != nil || policy != "" {
		t.Errorf("target-only policy=%q error=%v, want no policy", policy, err)
	}
}
