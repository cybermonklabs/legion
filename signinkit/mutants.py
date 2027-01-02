import difflib,pathlib,sys
root=pathlib.Path(sys.argv[1]); rel='packages/envoy/internal/cipher/natscallout/programs.go'
src=(root/rel).read_text(); out=root/'packages/envoy/internal/cipher/natscallout/testdata/mutants'
N='TestWhoeverIsNoProgramOfOursGetsNoProgramsName/'; S='TestTheServiceStartsWithProgramsOnlyWhereNoAgentCanBeOne/'
rows=[
('nats-program-agents-account-admitted','an account that agents\' pods run as signs in as a program.',[N+'the_accounts_of_agents',N+'an_agents_machine_of_Google'],'	case slices.Contains(p.AgentAccounts, account):','	case false && slices.Contains(p.AgentAccounts, account):'),
('nats-program-any-project-admitted','an account of any Google Cloud project signs in as a program.',[N+'a_project_of_another_company'],'	case !boot.IsPodKind(account.Kind) && !p.takesProjectOf(account.Address):','	case false && !boot.IsPodKind(account.Kind) && !p.takesProjectOf(account.Address):'),
('nats-program-named-by-the-settings-issuer','a program is named after the name that the settings give its cluster, so it asks for its mail under another name than its sign-in\'s.',['TestAProgramSignsInUnderTheNameThatItsOwnTokenGives'],'	name, err := program.Name(issuer, account.Address)','	name, err := program.Name(issuer+"/of-the-settings", account.Address)'),
('nats-program-of-an-ended-pod-admitted','a program is let in though the operator has ended its pod or its account.',[N+'an_ended_pod_or_account'],'	if ended {','	if ended && false {'),
('nats-program-project-by-its-end','a project whose name ends as one of ours does counts as ours.',[N+'a_project_whose_name_ends_as_ours_does'],'		return strings.HasSuffix(address, "@"+project+".iam.gserviceaccount.com")','		return strings.HasSuffix(address, project+".iam.gserviceaccount.com")'),
('nats-program-without-an-account-of-its-own','a program is let in at a server whose layout has no account for programs.',['TestAProgramIsRefusedWhereTheLayoutHasNoAccountForIt'],'	if !placed {','	if !placed && false {'),
('nats-programs-without-agents-accounts','the service starts and lets programs in though no account of agents\' pods is named.',[S+'no_account_of_agents'],'	if len(p.AgentAccounts) == 0 {','	if false && len(p.AgentAccounts) == 0 {'),
('nats-programs-with-an-unreadable-agents-account','the service starts and lets programs in though it cannot read an account of agents\' pods, so those agents could sign in.',[S+'an_account_of_no_kind',S+'an_account_in_another_writing'],'		if !isReadable(account) {','		if false && !isReadable(account) {'),
('nats-programs-with-an-agents-account-of-another-kind','an account of agents\' pods that names the wrong platform counts as readable, and matches no pod.',[S+'an_account_of_Google_as_one_of_a_cluster'],'	return account.Kind == google.Kind','	return account.Kind != ""'),
('nats-programs-from-no-project-id','the service starts though a setting names a Google Cloud project by something that is no project id.',[S+"the_name_of_a_project_for_its_id"],'		if !google.IsProjectID(project) {','		if false && !google.IsProjectID(project) {'),
('nats-programs-without-the-readers','the service starts and lets programs in though it cannot read which pods have ended, or has no key for the labels.',[S+'nobody_knows_which_pods_have_ended',S+'nobody_has_the_key_of_the_labels'],'	if deps.Ended == nil || deps.Label == nil {','	if false && (deps.Ended == nil || deps.Label == nil) {'),
]
for name,what,tests,a,b in rows:
    assert src.count(a+'\n')==1,(name,src.count(a+'\n'))
    new=src.replace(a+'\n',b+'\n')
    d=''.join(difflib.unified_diff(src.splitlines(True),new.splitlines(True),'a/'+rel,'b/'+rel))
    head=f'# {name}: {what}\n# package: ./internal/cipher/natscallout/\n'+''.join(f'# must fail: {t}\n' for t in tests)
    (out/f'{name}.patch').write_text(head+d)
