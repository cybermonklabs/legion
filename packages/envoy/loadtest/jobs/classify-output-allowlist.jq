# Fail-closed output allowlist for the de491400 owed-document metadata classifier (v2).
# Enforces the exact same closed key/type/enum/UUID allowlist on stdout, stderr, logs, and archives.
# Any unexpected line, key, type, enum value, UUID, body, or error text is withheld explicitly.

def is_int:
  (type == "number") and (floor == .) and (. >= -9007199254740991) and (. <= 9007199254740991);

def is_opt_int:
  . == null or is_int;

def is_bool:
  type == "boolean";

def is_opt_bool:
  . == null or is_bool;

def is_rfc3339:
  (type == "string") and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$");

def is_hex40:
  (type == "string") and test("^[0-9a-f]{40}$");

def is_hex64:
  (type == "string") and test("^[0-9a-f]{64}$");

def is_hex64_or_not_provided:
  (type == "string") and (. == "not_provided" or test("^[0-9a-f]{64}$"));

def is_digits:
  (type == "string") and test("^[0-9]{1,32}$");

def is_allowed_uuid:
  . == "6d24d231-20c9-41b1-9d43-8ac68d79b843" or
  . == "8d394b39-3288-41c8-b7c9-b3ddd3374ae6" or
  . == "ab484197-58f4-4279-bcbb-ec453dbb47ac" or
  . == "ec571e3c-d70e-4ea1-abdb-997dc40d3321";

def is_in($list):
  . as $v | ($v | type == "string") and (($list | index($v)) != null);

def pmdoc_statuses:
  ["not_attempted","ok","err_block_html","err_table_padding","err_unknown_element",
   "err_too_many_elements","err_misread_rendering","err_rendering_refused","err_schema",
   "err_panic","other_error"];

def node_types:
  ["none","doc","paragraph","heading","blockquote","bullet_list","ordered_list","list_item",
   "code_block","hr","frontmatter","table","table_row","table_cell","table_header",
   "footnote_definition","hardbreak","text","typed_block","unknown_node_type_withheld"];

def valid_bounds:
  (type == "object") and
  ((keys | sort) == [
    "fold_buffer_bytes","kill_grace_seconds","lock_timeout_ms","max_documents",
    "max_output_bytes","max_update_bytes","per_doc_hard_timeout_seconds",
    "query_timeout_seconds","statement_timeout_ms","total_hard_timeout_seconds"
  ]) and
  (.max_documents | is_int) and (.lock_timeout_ms | is_int) and
  (.statement_timeout_ms | is_int) and (.query_timeout_seconds | is_int) and
  (.per_doc_hard_timeout_seconds | is_int) and (.total_hard_timeout_seconds | is_int) and
  (.kill_grace_seconds | is_int) and (.fold_buffer_bytes | is_int) and
  (.max_update_bytes | is_int) and (.max_output_bytes | is_int);

def valid_doc:
  (type == "object") and
  ((keys | sort) == [
    "artifact_exists","artifact_id","artifact_kind","block_version_row_exists",
    "built_renderer_version","byte_equal","first_diff_byte_readback_vs_live",
    "first_diff_byte_stored_vs_live","first_diff_live_node_type",
    "first_diff_readback_node_type","first_diff_top_block_index",
    "fold_fallback_to_merged","fold_status","has_issue_owner",
    "has_latest_markdown_version","has_project_owner","has_prune_checkpoint",
    "has_state","holds_rendering","indexed_version","latest_content_is_null",
    "latest_doc_update_version","latest_markdown_bytes",
    "latest_recorded_doc_update_row_matches_stamp","latest_recorded_doc_update_row_present",
    "latest_recorded_head_version","latest_renderer_version","latest_version",
    "live_block_count","live_hard_break_count","live_heading_count","live_line_count",
    "live_markdown_bytes","live_rerender_parse_status","live_rerender_render_status",
    "live_table_count","live_top_block_count","live_total_node_count",
    "live_trailing_lf_count","live_typed_block_count","other_renderer","prune_ceiling",
    "readback_byte_equal_to_live","readback_byte_equal_to_stored",
    "readback_equals_live_rerender","readback_hard_break_count","readback_heading_count",
    "readback_line_count","readback_markdown_bytes","readback_parse_status",
    "readback_render_status","readback_same_rendering","readback_table_count",
    "readback_top_block_count","readback_total_node_count","readback_trailing_lf_count",
    "readback_typed_block_count","recorded_head_relation","retired",
    "same_rendering_direct","settlement_pending",
    "state_content_updates_after_doc_update_version","state_head_version",
    "state_max_update_version","state_read_status","state_update_row_count",
    "state_update_total_bytes","state_updates_above_head",
    "state_updates_after_doc_update_version","status","store_owed","store_version",
    "stored_line_count","stored_trailing_lf_count","version_count",
    "version_state_head_relation"
  ]) and
  (.artifact_id | is_allowed_uuid) and
  (.status | is_in(["classified","artifact_missing","partial","per_document_deadline_exceeded",
    "worker_process_failed","worker_output_withheld","unexpected_artifact_id_refused",
    "disallowed_database_name","read_only_not_enforced","schema_not_migrated",
    "db_tx_begin_failed","db_session_pin_failed","schema_version_read_failed",
    "schema_version_check_failed","block_schema_read_failed","block_schema_install_failed",
    "metadata_query_failed","state_log_query_failed","state_counts_query_failed",
    "state_updates_read_failed","context_deadline_exceeded","context_canceled"])) and
  (.artifact_exists | is_bool) and
  (.artifact_kind | is_in(["doc","file","image","other_withheld","missing","unavailable"])) and
  (.has_issue_owner | is_bool) and (.has_project_owner | is_bool) and (.retired | is_bool) and
  (.block_version_row_exists | is_bool) and (.indexed_version | is_opt_int) and
  (.store_version | is_opt_int) and (.store_owed | is_bool) and (.settlement_pending | is_bool) and
  (.has_prune_checkpoint | is_bool) and (.prune_ceiling | is_opt_int) and
  (.version_count | is_int) and (.has_latest_markdown_version | is_bool) and
  (.latest_version | is_opt_int) and (.latest_markdown_bytes | is_opt_int) and
  (.latest_content_is_null | is_opt_bool) and (.latest_renderer_version | is_opt_int) and
  (.latest_doc_update_version | is_opt_int) and (.latest_recorded_head_version | is_opt_int) and
  (.latest_recorded_doc_update_row_present | is_opt_bool) and
  (.latest_recorded_doc_update_row_matches_stamp | is_opt_bool) and
  (.state_head_version | is_int) and (.state_update_row_count | is_int) and
  (.state_update_total_bytes | is_int) and (.state_max_update_version | is_int) and
  (.state_updates_above_head | is_int) and
  (.state_updates_after_doc_update_version | is_opt_int) and
  (.state_content_updates_after_doc_update_version | is_opt_int) and
  (.version_state_head_relation | is_in(["no_version","no_state","equal","state_ahead_of_version","state_behind_version","unavailable"])) and
  (.recorded_head_relation | is_in(["null_recorded_head","no_state","equal","state_ahead_of_recorded_head","state_behind_recorded_head","unavailable"])) and
  (.fold_status | is_in(["not_attempted","ok","no_state","unloadable","state_bytes_over_limit","context_deadline_exceeded","context_canceled","other_error"])) and
  (.fold_fallback_to_merged | is_bool) and
  (.state_read_status | is_in(["not_attempted","ok","no_state","fold_failed","newer_content","outside_schema","doc_schema","too_large","panic","other_error"])) and
  (.has_state | is_bool) and (.live_markdown_bytes | is_opt_int) and (.live_block_count | is_opt_int) and
  (.built_renderer_version | is_int) and (.byte_equal | is_opt_bool) and
  (.same_rendering_direct | is_opt_bool) and (.other_renderer | is_opt_bool) and
  (.holds_rendering | is_opt_bool) and
  (.readback_parse_status | is_in(pmdoc_statuses)) and
  (.readback_render_status | is_in(pmdoc_statuses)) and
  (.readback_same_rendering | is_opt_bool) and
  (.readback_byte_equal_to_live | is_opt_bool) and
  (.readback_byte_equal_to_stored | is_opt_bool) and
  (.readback_markdown_bytes | is_opt_int) and
  (.live_rerender_parse_status | is_in(pmdoc_statuses)) and
  (.live_rerender_render_status | is_in(pmdoc_statuses)) and
  (.readback_equals_live_rerender | is_opt_bool) and
  (.stored_line_count | is_opt_int) and (.live_line_count | is_opt_int) and (.readback_line_count | is_opt_int) and
  (.stored_trailing_lf_count | is_opt_int) and (.live_trailing_lf_count | is_opt_int) and (.readback_trailing_lf_count | is_opt_int) and
  (.first_diff_byte_stored_vs_live | is_opt_int) and (.first_diff_byte_readback_vs_live | is_opt_int) and
  (.live_top_block_count | is_opt_int) and (.readback_top_block_count | is_opt_int) and
  (.live_total_node_count | is_opt_int) and (.readback_total_node_count | is_opt_int) and
  (.first_diff_top_block_index | is_opt_int) and
  (.first_diff_live_node_type | is_in(node_types)) and
  (.first_diff_readback_node_type | is_in(node_types)) and
  (.live_heading_count | is_opt_int) and (.readback_heading_count | is_opt_int) and
  (.live_hard_break_count | is_opt_int) and (.readback_hard_break_count | is_opt_int) and
  (.live_table_count | is_opt_int) and (.readback_table_count | is_opt_int) and
  (.live_typed_block_count | is_opt_int) and (.readback_typed_block_count | is_opt_int);

def valid_report:
  (type == "object") and
  ((keys | sort) == [
    "block_schema_installed","bounds","built_renderer_version","classifier_patch_sha256",
    "database_name_verified","database_state","documents","documents_classified",
    "documents_missing","documents_partial_or_failed","documents_requested",
    "expected_migration","observed_database","observed_migration","pinned_base_commit",
    "raw_text_and_errors_policy","read_only_verified","record","recorded_at",
    "seed_dump_sha256","status","store_block_schema_version","unapplied_migrations_count"
  ]) and
  (.record == "owed-document-classification") and
  (.recorded_at | is_rfc3339) and
  (.status | is_in(["ok","partial","too_many_documents_refused","unexpected_artifact_id_refused",
    "disallowed_database_name","read_only_not_enforced","schema_not_migrated",
    "db_tx_begin_failed","db_session_pin_failed","schema_version_read_failed",
    "schema_version_check_failed","block_schema_read_failed","block_schema_install_failed",
    "context_deadline_exceeded","context_canceled"])) and
  (.pinned_base_commit == "de4914008508f10fd3e9c1c29d258890e58fae73") and
  (.classifier_patch_sha256 | is_hex64_or_not_provided) and
  (.seed_dump_sha256 | is_hex64_or_not_provided) and
  (.database_state | is_in(["unverified","verified_disposable_copy_migrated_to_de491400","verified_synthetic_test_database_at_de491400"])) and
  (.database_name_verified | is_bool) and
  (.observed_database | is_in(["dispatch_replay_classify_de491400","synthetic_test_database","withheld"])) and
  (.read_only_verified | is_bool) and
  (.observed_migration | is_int) and (.expected_migration | is_int) and
  (.unapplied_migrations_count | is_int) and (.block_schema_installed | is_bool) and
  (.store_block_schema_version | is_int) and (.built_renderer_version | is_int) and
  (.documents_requested | is_int) and (.documents_classified | is_int) and
  (.documents_missing | is_int) and (.documents_partial_or_failed | is_int) and
  (.raw_text_and_errors_policy == "withheld-by-policy") and
  (.bounds | valid_bounds) and
  ((.documents | type) == "array") and ((.documents | length) <= 4) and
  ([.documents[] | valid_doc] | all);

def valid_error_frame:
  (type == "object") and
  ((keys | sort) == ["record","status","stderr_detail"]) and
  (.record == "owed-document-classifier-error") and
  (.stderr_detail == "withheld-by-policy") and
  (.status | is_in([
    "invalid_arguments","unexpected_positional_arguments","pg_file_read_failed",
    "missing_database_url","invalid_database_url","disallowed_database_host",
    "disallowed_database_name","unexpected_artifact_id_refused","db_connect_failed",
    "report_marshal_failed","report_validation_failed","output_write_failed",
    "stdout_write_failed","process_deadline_exceeded","internal_panic_withheld"
  ]));

def migrate_sqlstates:
  ["08000","08001","08003","08006","08P01","0A000","22001","22P02","23502","23503","23505","23514",
   "25006","28000","28P01","2BP01","3D000","3F000","40001","40P01","42501","42601","42701",
   "42703","42704","42710","42804","42846","42883","42P01","42P07","42P16","53100","53200",
   "53300","53400","54000","55000","55006","55P03","57014","57P01","57P02","57P03","P0001",
   "other_sqlstate_withheld"];

def valid_failure_metadata:
  (type == "object") and
  ((keys | sort) == [
    "chain_canceled","chain_deadline_exceeded","context_state",
    "first_refusal_recorded_version","identity_refusal_present","lock_run_deadline",
    "lock_timeout_present","migration_elapsed_ms","migration_version",
    "numeric_metadata_withheld","pg_error_present","phase","sqlstate"
  ]) and
  (.phase | is_in(["refused_before_apply","apply","other"])) and
  (.migration_version | is_opt_int) and
  (.migration_version == null or (.phase == "apply" and .migration_version > 0)) and
  (.migration_elapsed_ms | is_int) and (.migration_elapsed_ms >= 0) and
  (.context_state | is_in(["active","deadline_exceeded","canceled"])) and
  (.chain_deadline_exceeded | is_bool) and (.chain_canceled | is_bool) and
  (.pg_error_present | is_bool) and
  (if .pg_error_present then (.sqlstate | is_in(migrate_sqlstates)) else .sqlstate == null end) and
  (.lock_timeout_present | is_bool) and
  (if .lock_timeout_present then (.lock_run_deadline | is_bool) else .lock_run_deadline == null end) and
  (.identity_refusal_present | is_bool) and
  (.first_refusal_recorded_version | is_opt_int) and
  (.first_refusal_recorded_version == null or (.identity_refusal_present and .first_refusal_recorded_version >= 0)) and
  (.numeric_metadata_withheld | is_bool);

def valid_migrate_frame:
  (type == "object") and
  ((tojson | length) <= 4096) and
  (if .status == "migrate_failed" then
     ((keys | sort) == ["database","failure_metadata","migration_after","migration_before","record","status","stderr_detail"]) and
     (.failure_metadata | valid_failure_metadata)
   else
     ((keys | sort) == ["database","migration_after","migration_before","record","status","stderr_detail"])
   end) and
  (.record == "disposable-copy-migrated") and
  (.database | is_in(["dispatch_replay_classify_de491400","withheld"])) and
  (.migration_before | is_int) and (.migration_after | is_int) and
  (.stderr_detail == "withheld-by-policy") and
  (.status | is_in([
    "ok","invalid_arguments","disallowed_database_name","disallowed_database_host",
    "pg_file_read_failed","missing_database_url","invalid_database_url","db_connect_failed",
    "preflight_read_failed","unexpected_initial_migration","store_open_failed",
    "migrate_failed","postflight_read_failed","unexpected_final_migration"
  ]));

def valid_stage:
  (type == "object") and
  ((keys | sort) == ["bound_seconds","exit_status","kill_grace_seconds","status"]) and
  (.status | is_in(["not-attempted","complete","timed-out","failed"])) and
  (.exit_status | is_opt_int) and
  (.bound_seconds | is_int) and
  (.kill_grace_seconds | is_int);

def valid_stages_frame:
  (type == "object") and
  ((keys | sort) == [
    "build_helpers","classify","cleanup","copy_database","copy_fixup","exit_status",
    "interrupted_step","migrate_copy","raw_output_policy","record","recorded_at",
    "restore_seed","set_db_read_only","step_elapsed_ms","upload","verify_inputs"
  ]) and
  (.record == "owed-document-classifier-stages") and
  (.recorded_at | is_rfc3339) and
  (.exit_status | is_int) and
  (.raw_output_policy == "withheld-by-policy") and
  (.step_elapsed_ms | (type == "object") and
    ((keys | sort) == ["copy_database","fixup_legacy","fixup_person","migrate_copy"]) and
    all(.[]; . == null or (is_int and . >= 0))) and
  (.interrupted_step | . == null or is_in(["copy_database","fixup_person","fixup_legacy","migrate_copy","between_steps"])) and
  (.verify_inputs | valid_stage) and
  (.restore_seed | valid_stage) and
  (.copy_database | valid_stage) and
  (.copy_fixup | (type == "object") and (.shares_bound_with == "copy_database") and
    (del(.shares_bound_with) | valid_stage)) and
  (.build_helpers | valid_stage) and
  (.migrate_copy | valid_stage) and
  (.set_db_read_only | valid_stage) and
  (.classify | valid_stage) and
  (.upload | valid_stage) and
  (.cleanup | valid_stage);

def valid_inputs_frame:
  (type == "object") and
  ((keys | sort) == [
    "base_commit","base_tree","classifier_patch_generation","classifier_patch_sha256",
    "disposable_database","record","recorded_at","seed_dump_sha256","seed_migration",
    "staged_index_generation","staged_index_sha256","verified_parts_count"
  ]) and
  (.record == "owed-document-classifier-inputs") and
  (.recorded_at | is_rfc3339) and
  (.base_commit == "de4914008508f10fd3e9c1c29d258890e58fae73") and
  (.base_tree == "b0f605450da96ab1dc792d543629e621225e5083") and
  (.classifier_patch_generation | is_digits) and
  (.classifier_patch_sha256 | is_hex64) and
  (.disposable_database == "dispatch_replay_classify_de491400") and
  (.seed_dump_sha256 | is_hex64) and
  (.seed_migration | is_int) and
  (.staged_index_generation | is_digits) and
  (.staged_index_sha256 | is_hex64) and
  (.verified_parts_count | is_int);

input_line_number as $line | (try fromjson catch null) as $obj
| if ($obj != null) and (($obj | valid_report) or ($obj | valid_error_frame) or ($obj | valid_migrate_frame) or ($obj | valid_stages_frame) or ($obj | valid_inputs_frame)) then
    {source_line: $line, record_withheld: false, payload: $obj}
  else
    {source_line: $line, record_withheld: true, reason: "unexpected-output-withheld"}
  end
