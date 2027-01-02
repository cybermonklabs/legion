import subprocess,re,os
W=os.environ['LEGION_WORKSPACE']
P={'20257':('7d673cb7486be17e5f5c2b1422fa38d57c8835c2','4c1ec4f8028b55e7bec0210ad3302390b2928fe6'),'21551':('72e6d2006f85e0da10c12da07f35c069251aaa26','1fbad249024749ad075fe91aec50e690400b1666'),'20221':('5e07117fdeb6fa3aa6fe575d12889b1d29f92ed8','d6c56eef3aaf2b85935287fc4b08e96505b4cd03'),'21499':('ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424','ccb40e6b5f840b0f5f3b4702974c1af66ce301e6'),'22458':('c3f0dbe61b91e9116dc010645fc560b9b7e8f92c','854b93653ab'),'20148':('a81f3478b34d','d25a01fdebef530c27c7fb7cc3e1ff30ba396e5d')}
O={'20257':'merge_window_verdicts merge_window_post_attempts check_run_verdicts check_run_post_attempts',
'21551':'spec_sources component_facts architecture_sources components component_check_facts answered_marks settings_saves',
'20221':'project_role_holder_marks repo_projects merge_bot_runner_event_failures merge_bot_runner_events_parked merge_bot_runner_events merge_bot_runner_event_positions ci_loss_interior_scan',
'21499':'refs_forms_owed refs_grammar_owed block_grammar_owed refs_decisions_forms_relay refs_store_forms_relay refs_result_forms_relay refs_one_source_relay refs_grammar_owe block_grammar_owe',
'22458':'approval_check_answered approval_check_app_id approval_check_asked approval_check_asked_at approval_check_completed_at approval_check_conclusion approval_check_head approval_check_name approval_check_run_id approval_history approval_history_at attribution_absent_at attribution_refused_at dispatch_intent dispatch_refusal dispatch_refusals dispatch_started_at mergeability_owed_at mergeable_unknown_base mergeable_unknown_reads tree_heads_recorded_at graph_copies_run task_run_starts_fill_unreadable merge_window_code_owners merge_window_file_bootstrap_budget merge_window_file_failures comment_watermark_bump merge_window_journal_dispatch_changes dependency_trees_hold priority_members_lock',
'20148':'server_process_rank_lock_order server_process_keyword_spec_vectors server_process_version_forms server_process_fence_protocols server_process_excerpts_owed_by_document server_process_mergeable_barriers embedding_window_states search_term_queue search_term_stats search_term_totals legion-fence-activation'}
E=dict(os.environ,GIT_CONFIG_COUNT='2',GIT_CONFIG_KEY_0='core.packedGitLimit',GIT_CONFIG_VALUE_0='64m',GIT_CONFIG_KEY_1='core.deltaBaseCacheLimit',GIT_CONFIG_VALUE_1='16m')
for p,(a,b) in P.items():
    names={n:q for q,s in O.items() if q!=p for n in s.split()}
    rx=re.compile(r'(?<![\w-])('+'|'.join(sorted(map(re.escape,names),key=len,reverse=True))+r')(?![\w-])')
    f='';n=0;seen={}
    pr=subprocess.Popen(['git','-C',W,'diff','--no-renames','-U0',a,b,'--','packages','dispatch','scripts'],stdout=subprocess.PIPE,env=E,text=True,errors='replace')
    for l in pr.stdout:
        if l.startswith('+++ '): f=l[6:].strip(); continue
        if not l.startswith('+') or 'CHANGELOG' in f or '/.changes/' in f: continue
        for m in set(rx.findall(l)): seen.setdefault((f,m),[]).append(l[1:].strip()[:150])
    pr.wait()
    print('== #%s adds lines that name:'%p)
    for (f,m),ls in sorted(seen.items()): print('  ',m,'(#%s)'%names[m],f.replace('packages/envoy/internal/dispatch/','~/'),len(ls),'|',ls[0])
