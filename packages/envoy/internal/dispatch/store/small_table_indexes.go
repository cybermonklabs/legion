package store

import (
	"cmp"
	"slices"
	"strings"
)

type tableIndex struct{ table, name, on, why string }

// smallTableIndexFiles names, for each relation that holds less than 16 MB in production, the one migration that builds
// its indexes. A plain build holds up the writers of one relation for a moment, while a concurrent one waits for every
// older transaction of the database. The indexes of issue_external_links have a file each, so that its writers wait for
// one build at a time.
var smallTableIndexFiles = map[string]string{
	"branch_commits":            "20261227134601_branch_commits_sha",
	"commit_holds":              "20261227134602_commit_holds_commits",
	"delivery_pull_requests":    "20261225191830_delivery_pull_requests_indexes",
	"delivery_runs":             "20261227134604_delivery_runs_indexes",
	"deploys":                   "20261227134606_deploys_commit",
	"merge_bot_merges":          "20261227134608_merge_bot_merges_pull_requests",
	"merge_bot_run_causes":      "20261227134610_merge_bot_run_causes_indexes",
	"merge_bot_staging_cancels": "20261227134613_merge_bot_staging_cancels_run",
	"merge_bot_staging_pushes":  "20261227134614_merge_bot_staging_pushes_run",
	"merge_bot_stagings":        "20261225193812_merge_bot_stagings_indexes",
	"merge_window_merge_groups": "20261227134618_merge_window_merge_groups_pull_request",

	"issue_external_links_repository_project": "20261227134624_issue_external_links_repository_project",
	"issue_external_links_item":               "20261227134625_issue_external_links_item",
}

func smallTableIndexes() []tableIndex {
	indexes := []tableIndex{
		{
			"delivery_pull_requests", "delivery_pull_requests_deploy", "(deploy_id)\n    where deploy_id is not null",
			"The delivery measures read the pull requests that one deploy shipped, and so does the delete of a deploy.",
		},
		{
			"delivery_runs", "delivery_runs_kind_created_or_started",
			"(repo, kind, " + FallbackKey("created_at", "started_at") + ")",
			"A window reads the runs created in it. delivery_runs_kind_created holds the same times by COALESCE, which a policy\n" +
				"-- keeps out of a request's search.",
		},
		{
			"merge_bot_stagings", "merge_bot_stagings_member_prefixes",
			"using gin (public.merge_bot_member_keys(members))\n    where sha is not null", "A built batch is found by its first members.",
		},
	}
	for _, index := range repositoryRowIndexes {
		indexes = append(indexes, tableIndex{
			index.table, index.name, index.on,
			"A changed pull request must find its rows of " + index.table + " without reading the rest.",
		})
	}
	for _, link := range repositoryNamings {
		if link.index != "" && link.migration == "" {
			indexes = append(indexes, link.tableIndex())
		}
	}
	return append(indexes, tableIndex{
		"issue_external_links", "issue_external_links_item",
		"((" + GitHubItemOfLink("url") + "))\n    where " + GitHubItemOfLink("url") + " is not null",
		"Each settled pull request asks which issues link it, and must not read every link for that.",
	})
}

const smallTableIndexHeader = `-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
`

// SmallTableIndexMigrations renders the files of smallTableIndexFiles.
func SmallTableIndexMigrations() []RowSecurityMigration {
	files := map[string]*RowSecurityMigration{}
	reasons := map[string]string{}
	for _, index := range smallTableIndexes() {
		name := cmp.Or(smallTableIndexFiles[index.name], smallTableIndexFiles[index.table])
		file := files[name]
		if file == nil {
			file = &RowSecurityMigration{Name: name, Up: smallTableIndexHeader, Down: "set local lock_timeout = '500ms';\n"}
			files[name] = file
			if index.table == "merge_bot_stagings" {
				file.Up += stagingKeysOfNumbers
				file.Down = stagingKeysRestored + file.Down + stagingKeysOfHeads
			}
		}
		if reasons[name] != index.why {
			reasons[name] = index.why
			file.Up += "-- " + index.why + "\n"
		}
		file.Up += "-- squawk-ignore require-concurrent-index-creation\ncreate index " + index.name +
			"\n    on public." + index.table + " " + index.on + ";\n"
		file.Down += "drop index public." + index.name + ";\n"
	}
	var migrations []RowSecurityMigration
	for _, file := range files {
		migrations = append(migrations, *file)
	}
	slices.SortFunc(migrations, func(a, b RowSecurityMigration) int { return strings.Compare(a.Name, b.Name) })
	return migrations
}

const stagingKeysOfNumbers = `-- A batch holds up to 64 pull requests, and the heads of 55 exceed what a row of an index holds. So these keys name the
-- numbers alone, and each reader compares the heads.
-- squawk-ignore require-concurrent-index-deletion
drop index public.merge_bot_stagings_unknown_unit, public.merge_bot_stagings_unknown_prefix,
    public.merge_bot_stagings_cooldown, public.merge_bot_stagings_unit_cooldown;
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_unit
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown';
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_prefix
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown' and unit_count = 1;
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_cooldown
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null;
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unit_cooldown
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null and unit_count = 1;
`

const stagingKeysRestored = `-- This fails while an ended batch of more than 54 pull requests is stored: its heads do not fit the keys that come back.
-- A deleted batch can count until a vacuum of the table has removed it.
`

const stagingKeysOfHeads = `drop index public.merge_bot_stagings_unknown_unit, public.merge_bot_stagings_unknown_prefix,
    public.merge_bot_stagings_cooldown, public.merge_bot_stagings_unit_cooldown;
create index merge_bot_stagings_unknown_unit on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown';
create index merge_bot_stagings_unknown_prefix on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown' and unit_count = 1;
create index merge_bot_stagings_cooldown on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null;
create index merge_bot_stagings_unit_cooldown on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null and unit_count = 1;
`
