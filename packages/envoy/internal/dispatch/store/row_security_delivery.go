package store

var deliveryMigrationRegistry RowSecurityList

var deliveryRowSecurityRelations = []string{
	"ci_receipt_uncovered", "ci_repair_needs", "delivery_changes_pending", "delivery_session_group_members",
	"delivery_session_groups", "delivery_settings", "merge_bot_groups", "merge_bot_judgements", "merge_bot_marks",
	"merge_bot_outcome_claims", "merge_bot_queue_reads", "merge_bot_staging_claims", "merge_bot_staging_prefixes", "merge_bot_tree_claims",
	"merge_window_current_file_lists", "merge_window_passes", "merge_window_queues", "pull_request_deploys",
	"pull_request_serving_window_checks", "pull_request_texts",
}

func init() {
	RowSecurityClasses["merge_bot_marks"] = RowSecurityTable{
		Class: RowSecurityServer,
		Holds: "a repository's judgement and outcome, staging and tree claims",
	}
}

func activateDeliveryRowSecurity(classes RowSecurityList) {
	for _, name := range deliveryRowSecurityRelations {
		table, found := classes[name]
		if !found {
			panic("delivery relation has no canonical row-security class: " + name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}

const deliveryMaintenanceFunctionsSQL = `
alter function public.issue_facts_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issue_filings_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_bot_index_staging_prefixes() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_facts_changed(), public.issue_filings_changed(),
    public.merge_bot_index_staging_prefixes(),
    public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz)
from public, dispatch_app, dispatch_row_limited;
`
