import pathlib,sys
root=pathlib.Path(sys.argv[1])/'packages/daemon/internal/daemon'
def sub(f,*pairs):
    p=root/(f+'_test.go'); s=p.read_text()
    for a,b in pairs:
        n=s.count(a)
        if n!=1: print('COUNT',n,f,a[:90]); continue
        s=s.replace(a,b)
    p.write_text(s)
sub('architect_world_live',('"/api/v1/whoami"','"/api/v2/me"'))
sub('event_progress',
 ('	var events []json.RawMessage\n	if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", issue, changed.LastSeq-1), &events)',
  '	var events pageRows[json.RawMessage]\n	if err := r.personRead(fmt.Sprintf("/api/v2/issues/%s/events?after=%d", issue, changed.LastSeq-1), &events)'))
sub('goal_check_live',
 ('path := "/api/v1/artifacts/" + url.PathEscape(document) + "/text"','path := "/api/v2/artifacts/" + url.PathEscape(document) + "?include=text"'),
 ('''	var inbox, replies json.RawMessage
	r.person(http.MethodGet, "/api/v1/inbox?project="+r.cfg.Project, nil, http.StatusOK, &inbox)
	r.person(http.MethodGet, "/api/v1/me/replies?state=inbox", nil, http.StatusOK, &replies)
''','''	var inbox, replies json.RawMessage
	r.person(http.MethodGet, "/api/v2/me/inbox", nil, http.StatusOK, &inbox)
	r.person(http.MethodGet, "/api/v2/me/threads?state=inbox", nil, http.StatusOK, &replies)
'''))
sub('owner_steps_live',
 ('	var listed []ownerStepsHandoff\n	if err := l.personRead("/api/v1/issues/"+issue+"/handoffs", &listed)','	var listed wholeList[ownerStepsHandoff]\n	if err := l.personRead("/api/v2/issues/"+issue+"/handoffs?limit=200", &listed)'),
 ('"/api/v1/handoffs/"','"/api/v2/handoffs/"'))
sub('composed_workflows_return_lifecycle_live',
 ('''http.MethodPost, "/api/v1/results/"+failedResult+"/retract", map[string]string{
		"reason":''','''http.MethodPut, "/api/v2/results/"+failedResult+"/state", map[string]string{
		"state": "retracted", "reason":'''),
 ('''	var retraction struct {
		ResultID string `json:"result_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &retraction) != nil || retraction.ResultID != failedResult {''',
  '''	var retraction struct {
		ID        string          `json:"id"`
		Retracted json.RawMessage `json:"retracted"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &retraction) != nil || retraction.ID != failedResult || len(retraction.Retracted) == 0 {'''))
sub('whole_lists_scratch_dispatch',('"/api/v1/artifacts/"+notes+"/text"','"/api/v2/artifacts/"+notes+"?include=text"'))
# force on each created issue
sub('linked_root_dispatch_unlink',('"parent": key, "repo": repo, "labels": []string{"legion"},\n','"parent": key, "repo": repo, "labels": []string{"legion"}, "force": true,\n'))
sub('native_reopen_grant',
 ('"spec": specText, "repo": "acme/widgets",\n','"spec": specText, "repo": "acme/widgets", "force": true,\n'),
 ('"title": "Unrelated work", "labels": []string{"legion"}}','"title": "Unrelated work", "labels": []string{"legion"}, "force": true}'))
sub('pod_hold_mixed',('"title": "Second issue", "labels": []string{"legion"}}','"title": "Second issue", "labels": []string{"legion"}, "force": true}'))
sub('project_release_kind_live',('strings.ToLower(randomSuffix(w.t)), "parent": issue}','strings.ToLower(randomSuffix(w.t)), "parent": issue, "force": true}'))
sub('task_wait_two_holders',('body := map[string]any{"project": cfg.Project, "title": title}','body := map[string]any{"project": cfg.Project, "title": title, "force": true}'))
sub('tasks_findings',('''"/api/v2/issues", map[string]string{
			"project": r.cfg.Project, "parent": root, "title": "Deliver the child change", "spec": "Deliver the child change.",
''','''"/api/v2/issues", map[string]any{
			"project": r.cfg.Project, "parent": root, "title": "Deliver the child change", "spec": "Deliver the child change.", "force": true,
'''))
sub('verified_child_reopen_order',('''		"labels": []string{dispatch.LegionLabel},
	}, &child, asPerson)''','''		"labels": []string{dispatch.LegionLabel}, "force": true,
	}, &child, asPerson)'''))
# fakes that no longer serve /api/v1
sub('dispatch_board',('''	rest, ok := strings.CutPrefix(path, "/api/v1/issues/")
	if !ok {
		rest = strings.TrimPrefix(path, "/api/v2/issues/")
	}
	key, _, _ := strings.Cut(rest, "/")
''','''	key, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v2/issues/"), "/")
'''))
sub('retained_relist_daemon',
 ('			v1 := strings.TrimPrefix(path, "/api/v1/issues/")\n',''),
 ('			case path == "/api/v1/issues":\n				body = b.rows\n',''),
 ('''			case v1 != path && strings.HasSuffix(v1, "/events"):
				if key := strings.TrimSuffix(v1, "/events"); b.row(key) != nil {
					body = b.page(key, r.URL.Query())
				}
''',''),
 ('			case v1 != path && !strings.Contains(v1, "/"):\n				body = b.show(v1)\n',''),
 ('		case path == "/api/v2/issues/"+r.moved || path == "/api/v1/issues/"+r.moved:','		case path == "/api/v2/issues/"+r.moved:'))
p=root/'retained_relist_daemon_test.go'; s=p.read_text(); a='case path == "/api/v2/issues" || path == "/api/v1/issues":'; print('relist',s.count(a)); p.write_text(s.replace(a,'case path == "/api/v2/issues":'))
sub('message_key_scratch_dispatch',('''	version := "/api/v1"
	if route == "notice-comments" {
		version = "/api/v2"
	}
''',''),('d.base+version+"/issues/"+issue+"/"+route','d.base+"/api/v2/issues/"+issue+"/"+route'))
