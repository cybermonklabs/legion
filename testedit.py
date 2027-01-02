import os,re
R=os.environ["TMPDIR"]+"/b3/packages/envoy/"
fs="""cmd/dispatch-seed/embeddings_test.go
internal/dispatch/api/tests/asks/ask_block_mention_test.go
internal/dispatch/api/tests/asks/decision_block_test.go
internal/dispatch/api/tests/conversations/comment_body_mentions_test.go
internal/dispatch/api/tests/conversations/comment_body_test.go
internal/dispatch/api/tests/conversations/comment_list_watermark_test.go
internal/dispatch/api/tests/conversations/message_delete_deadlock_test.go
internal/dispatch/api/tests/conversations/notice_comment_edits_test.go
internal/dispatch/api/tests/conversations/reply_blocks_test.go
internal/dispatch/api/tests/delivery/merge_bot_tell_test.go
internal/dispatch/api/tests/documents/item_blocks_test.go
internal/dispatch/api/tests/issuestate/status_change_test.go
internal/dispatch/api/tests/requests/as_of_threads_test.go
internal/dispatch/api/tests/search/search_bar_test.go
internal/dispatch/api/tests/search/search_private_project_paths_test.go
internal/dispatch/docs/refs_one_source_drain_test.go
internal/dispatch/embedqueue/lock_order_test.go
internal/dispatch/refs/ask_blocks_test.go
internal/dispatch/refs/blocks_test.go
internal/dispatch/refs/grammar_reindex_xid_window_test.go
internal/dispatch/refs/hidden_mentions_test.go
internal/dispatch/refs/item_block_nodes_test.go
internal/dispatch/refs/item_blocks_test.go
internal/dispatch/refs/item_windows_marker_test.go
internal/dispatch/refs/owner_lock_test.go
internal/dispatch/refs/refs_forms_owed_test.go
internal/dispatch/refs/refs_grammar_owed_test.go
internal/dispatch/refs/refs_one_source_indexer_oracle_test.go
internal/dispatch/refs/windows_of_a_request_test.go
internal/dispatch/refs/write_work_test.go
internal/dispatch/textversions/bodies_test.go
internal/dispatch/upkeep/legion_outage_test.go""".split()
open(os.environ["TMPDIR"]+"/st/b3tests.txt","w").write("\n".join("packages/envoy/"+f for f in fs)+"\n")
for f in fs:
    s=o=open(R+f).read()
    s=re.sub(r'(\bIndexItem\((?:[^,()]|\([^()]*\))+, [^,]+, )(?!nil)',r'\1nil, ',s)
    s=re.sub(r'(\b(?:IndexOwedItemBlocks|ReindexOwed)\((?:[^,()]|\([^()]*\))+, [^,]+,)(\s)(?!nil)',r'\1 nil,\2',s)
    s=re.sub(r'(\bReindexScopeSource\((?:[^,()]|\([^()]*\))+, [^,]+, [^,]+, )',r'\1nil, ',s)
    s=re.sub(r'\bPlanItemIndex\((?=index)','PlanItemIndex(ctx, nil, ',s)
    s=s.replace('itemblocks.Check("body"','itemblocks.Check(t.Context(), nil, "body"')
    if s==o: print("SAME",f)
    open(R+f,"w").write(s)
    for i,l in enumerate(s.split("\n"),1):
        if re.search(r'itemblocks\.Split\(|IndexItemIfOwed\(|PlanItemIfOwed\(',l): print(f,i,l.strip())
