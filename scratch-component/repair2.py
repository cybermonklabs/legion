R='/legion/scratch/tmp/impl/component/tree/packages/envoy/infra/'
def edit(path, pairs):
    p=R+path; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,a[:90],s.count(a)); s=s.replace(a,b)
    open(p,'w').write(s)
edit('gcp/envoy_login_kube.go',[
('core.EnvoyLoginFiles{SeedDir: envoyLoginSeedDir, TokenDir: natsCredentialDir}\n','''core.EnvoyLoginFiles{
			SeedDir:   envoyLoginSeedDir,
			TokenPath: func(token core.EnvoyLoginToken) string { return natsCredentialDir + "/" + token.File },
		}
'''),
])
edit('gcp/envoy_login.go',[
('''	comp.ServiceAccount = pulumi.String("system:serviceaccount:" + s.namespace + ":" + s.Name).ToStringOutput()
''','''	if warning := s.CutWarning(slices.Collect(maps.Keys(args.Settings))); warning != "" {
		if err := ctx.Log.Warn(warning, &pulumi.LogArgs{Resource: comp}); err != nil {
			return nil, err
		}
	}
	comp.ServiceAccount = pulumi.String("system:serviceaccount:" + s.namespace + ":" + s.Name).ToStringOutput()
'''),
('''// are the program's settings that no other input gives, each by its name. ProgramRecords is required where
// they let in Dispatch.
''','''// are the program's settings that no other input gives, each by its name. They have to hold the projects, the
// listeners, and the issuer and the audience by which the program checks the tokens of the cluster's accounts.
// ProgramRecords is required where they let in Dispatch.
'''),
])
edit('gcp/envoy_login_test.go',[
('import (\n	"encoding/json"\n	"strings"\n	"testing"\n','import (\n	"context"\n	"encoding/json"\n	"strings"\n	"sync"\n	"testing"\n'),
('	p "github.com/pulumi/pulumi-go-provider"\n','	p "github.com/pulumi/pulumi-go-provider"\n	"github.com/pulumi/pulumi-go-provider/integration/fake"\n'),
('	"github.com/stretchr/testify/require"\n','	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"\n	"github.com/stretchr/testify/require"\n	"google.golang.org/protobuf/types/known/emptypb"\n'),
('	"github.com/sjawhar/envoy/infra/internal/pulumitest"\n','	"github.com/sjawhar/envoy/infra/internal/logintest"\n	"github.com/sjawhar/envoy/infra/internal/pulumitest"\n'),
('		Settings: map[string]pulumi.StringInput{\n			"BROKER_NATS_LEGION_PROJECTS"','		Settings: map[string]pulumi.StringInput{\n			"BROKER_K8S_OIDC_AUDIENCE":         pulumi.String("example-login"),\n			"BROKER_K8S_OIDC_ISSUER":           pulumi.String("https://cluster.example.invalid"),\n			"BROKER_NATS_LEGION_PROJECTS"'),
('			"BROKER_NATS_SERVER_NAMES":         pulumi.String("example-nats-0"),\n','			"BROKER_NATS_SERVER_NAMES":         pulumi.String("example-nats-0"),\n			"BROKER_NATS_SERVICES":             pulumi.String("connection-cut/-/*=system:serviceaccount:envoy:example-login"),\n'),
('	delete(args.Settings, "BROKER_NATS_SERVER_NAMES")\n','	delete(args.Settings, "BROKER_NATS_SERVER_NAMES")\n	delete(args.Settings, "BROKER_NATS_SERVICES")\n'),
('func TestTheLoginTakesWhatTheOperatorNames(','''func TestTheLoginOfEachGoldenIsOneThatTheProgramReads(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]*gcp.EnvoyLoginArgs{"with Cipher": loginArgs(), "without Cipher": loginArgsWithoutCipher()} {
		t.Run(name, func(t *testing.T) {
			m, err := runLogin(args)
			require.NoError(t, err)
			settings := map[string]string{}
			for _, entry := range podContainer(t, deploymentPodTemplate(t, m, "example-login"), "login")["env"].([]any) {
				variable := entry.(map[string]any)
				value, plain := variable["value"].(string)
				if !plain {
					value = "postgres://example@example-login.example.invalid/example"
				}
				settings[variable["name"].(string)] = value
			}
			require.NoError(t, logintest.Refusal(t, settings))
		})
	}
}

type warnedEngine struct {
	pulumitest.Engine
	mu       sync.Mutex
	warnings []string
}

func (e *warnedEngine) Log(_ context.Context, request *pulumirpc.LogRequest) (*emptypb.Empty, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if request.GetSeverity() == pulumirpc.LogSeverity_WARNING {
		e.warnings = append(e.warnings, request.GetMessage())
	}
	return &emptypb.Empty{}, nil
}

func TestTheLoginTakesWhatTheOperatorNames('''),
('"BROKER_NATS_LEGION_PROJECTS": projects, "BROKER_NATS_LISTENER_MACHINE_IDS": property.New("example-listener"),\n','''"BROKER_K8S_OIDC_AUDIENCE": property.New("example-login"), "BROKER_K8S_OIDC_ISSUER": property.New("https://cluster.example.invalid"),
			"BROKER_NATS_LEGION_PROJECTS": projects, "BROKER_NATS_LISTENER_MACHINE_IDS": property.New("example-listener"),
'''),
('''	build := func(inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
		m := newMocks()
		resp, err := pulumitest.Construct(t, m, loginType, "example-login", inputs, dryRun, nil)
''','''	engine := &warnedEngine{Engine: pulumitest.NewEngine()}
	build := func(inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
		m := newMocks()
		resp, err := pulumitest.ConstructOn(t, engine, fake.NewResourceMonitorServer(m), loginType, "example-login", inputs, dryRun, nil)
'''),
('''	inputs["natsUrls"], inputs["settings"] = unknown, settings(unknown)
	_, _, err = build(inputs, true)
	require.NoError(t, err)
''','''	inputs["natsUrls"], inputs["settings"] = unknown, settings(unknown)
	engine.warnings = nil
	_, _, err = build(inputs, true)
	require.NoError(t, err)
	require.Len(t, engine.warnings, 1, "the preview warns of a login that ends no connection")
	require.Contains(t, engine.warnings[0], "settings.BROKER_NATS_SERVER_NAMES is not given")
'''),
])
