import shutil,os
C='/legion/scratch/tmp/impl/component/'
fs=[l.strip() for l in open(C+'files-red16.txt') if l.strip()]
for f in fs:
    os.makedirs(os.path.dirname(C+'red16/'+f),exist_ok=True); shutil.copy(C+'tree/'+f,C+'red16/'+f)
def edit(path, pairs):
    p=C+'red16/packages/envoy/infra/'+path; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,a[:90],s.count(a)); s=s.replace(a,b)
    open(p,'w').write(s)
edit('core/envoy_login.go',[
('	if t.Kubernetes != nil {\n		required = append','	if t.Kubernetes != nil && pods == "" {\n		required = append'),
('	case servers && cut == "":','	case files.SeedDir != "":\n		return nil\n	case servers && cut == "":'),
('	if audience == c.HubTokens.audience() {','	if audience == "" {'),
('	if natsurl.UserinfoPastHost(parsed) {','	if natsurl.UserinfoPastHost(parsed) && address == "" {'),
('	if c.DatabaseID != "" && !envoyLoginDatabaseID','	if c.DatabaseID == "-" && !envoyLoginDatabaseID'),
('		if slices.Contains(first, server(address)) {','		if address == "" && slices.Contains(first, server(address)) {'),
('	if slices.Contains(names, envoyLoginServerNames) {\n		return ""\n','	if len(names) > 0 {\n		return ""\n'),
])
edit('core/envoy_login_test.go',[
('	settings := loginSettingsOnAWS(map[string]string{\n		"BROKER_K8S_OIDC_ISSUER": loginPodIssuer, "BROKER_K8S_OIDC_AUDIENCE": "example-login",\n	})\n','	settings := loginSettingsOnAWS(nil)\n'),
('"example-mailboxes-0", "BROKER_NATS_SERVICES": loginCut,\n','"example-mailboxes-0",\n'),
])
edit('gcp/envoy_login_test.go',[
('			"BROKER_K8S_OIDC_AUDIENCE":         pulumi.String("example-login"),\n			"BROKER_K8S_OIDC_ISSUER":           pulumi.String("https://cluster.example.invalid"),\n',''),
('			"BROKER_NATS_SERVICES":             pulumi.String("connection-cut/-/*=system:serviceaccount:envoy:example-login"),\n',''),
])
