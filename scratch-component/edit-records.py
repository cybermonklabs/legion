T='/legion/scratch/tmp/impl/component/tree/packages/envoy/'
def sub(path, pairs):
    s=open(T+path).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,a[:70],s.count(a)); s=s.replace(a,b)
    open(T+path,'w').write(s)
sub('infra/core/envoy_login.go',[
('	"github.com/sjawhar/envoy/natsurl"\n','	"github.com/sjawhar/envoy/natsgrant"\n	"github.com/sjawhar/envoy/natsurl"\n'),
('	envoyLoginServerNames   = "BROKER_NATS_SERVER_NAMES"\n','	envoyLoginServerNames   = "BROKER_NATS_SERVER_NAMES"\n	envoyLoginServices      = "BROKER_NATS_SERVICES"\n'),
('''// EnvoyLoginFiles says where a setup puts the files of the seeds and of the tokens.
type EnvoyLoginFiles struct{ SeedDir, TokenDir string }
''','''// EnvoyLoginFiles says where a setup puts the files of the seeds and of the tokens. ProgramRecords is the
// whole path of the file that says what Dispatch and other programs may do at the hub, and it is empty where a
// setup has none.
type EnvoyLoginFiles struct{ SeedDir, TokenDir, ProgramRecords string }
'''),
('''	c := w.config
	seed := func(''','''	if files.ProgramRecords == "" {
		for _, entry := range strings.Fields(settings[envoyLoginServices]) {
			if strings.HasPrefix(entry, natsgrant.KindDispatch+"/") {
				return nil, InputErrorf("programRecords", "programRecords is required with the entry %q of settings.%s: Dispatch has the rights that the program records give it, and a copy does not start without them", entry, envoyLoginServices)
			}
		}
	}
	c := w.config
	seed := func('''),
('''	for _, token := range w.Tokens {
		env = append(''','''	if files.ProgramRecords != "" {
		env = append(env, EnvoyLoginSetting{Name: envoyLoginRecordsFile, Value: files.ProgramRecords})
	}
	for _, token := range w.Tokens {
		env = append('''),
('''		case name == envoyLoginRecordsFile:
			return InputErrorf("settings", "settings.%s names a file that the component cannot mount: it has no input for that file, and a copy does not start without it", name)
''',''),
('''	envoyLoginTradeSetting:            "cipher",
''','''	envoyLoginTradeSetting:            "cipher",
	envoyLoginRecordsFile:             "programRecords",
'''),
])
sub('internal/envoylogin/settingnames/settingnames.go',[('		"BROKER_NATS_PATH_POOL_SIZE",\n','		"BROKER_NATS_PATH_POOL_SIZE",\n		"BROKER_NATS_PROGRAM_RECORDS_FILE",\n')])
sub('infra/core/envoy_login_test.go',[
('return core.EnvoyLoginFiles{SeedDir: "/seeds", TokenDir: "/tokens"}','return core.EnvoyLoginFiles{SeedDir: "/seeds", TokenDir: "/tokens", ProgramRecords: "/records/program-records.json"}'),
('''		"BROKER_NATS_SEED_FILE=/seeds/callout.nk",
''','''		"BROKER_NATS_PROGRAM_RECORDS_FILE=/records/program-records.json",
		"BROKER_NATS_SEED_FILE=/seeds/callout.nk",
'''),
('''		{"a file that the component does not mount", loginSettings(map[string]string{"BROKER_NATS_PROGRAM_RECORDS_FILE": "/etc/example/records.json"}), "settings.BROKER_NATS_PROGRAM_RECORDS_FILE names a file that the component cannot mount"},
''','''		{"the path of a file that an input gives", loginSettings(map[string]string{"BROKER_NATS_PROGRAM_RECORDS_FILE": "/etc/example/records.json"}), "settings.BROKER_NATS_PROGRAM_RECORDS_FILE: the component writes this setting from programRecords"},
'''),
('''func TestALoginSetupRollsOutOneCopyAtATime(''','''func TestALoginSetupWithDispatchNeedsTheProgramRecords(t *testing.T) {
	t.Parallel()
	w, err := loginWithCipher().Workload()
	require.NoError(t, err)
	files := loginFiles()
	files.ProgramRecords = ""
	const listener = "dispatch-listener/example/*=system:serviceaccount:envoy:example-listener"
	env, err := w.Env([]string{loginHubURL}, nil, loginSettings(map[string]string{"BROKER_NATS_SERVICES": listener}), files)
	require.NoError(t, err)
	require.NotContains(t, strings.Join(loginLines(env), "\\n"), "BROKER_NATS_PROGRAM_RECORDS_FILE")
	services := loginSettings(map[string]string{"BROKER_NATS_SERVICES": listener + "\\n  dispatch/example/*=system:serviceaccount:envoy:example"})
	_, err = w.Env([]string{loginHubURL}, nil, services, files)
	requireInputError(t, err, "programRecords", `programRecords is required with the entry "dispatch/example/*=system:serviceaccount:envoy:example" of settings.BROKER_NATS_SERVICES`)
	_, err = w.Env([]string{loginHubURL}, nil, services, loginFiles())
	require.NoError(t, err)
}

func TestALoginSetupRollsOutOneCopyAtATime('''),
('	"slices"\n	"testing"\n','	"slices"\n	"strings"\n	"testing"\n'),
])
sub('infra/gcp/envoy_login.go',[
('''// are the program's settings that no other input gives, each by its name.
''','''// are the program's settings that no other input gives, each by its name. ProgramRecords is required where
// they let in Dispatch.
'''),
('''	Settings          map[string]pulumi.StringInput `pulumi:"settings"`
''','''	Settings          map[string]pulumi.StringInput `pulumi:"settings"`
	ProgramRecords    *EnvoyLoginProgramRecordsArgs `pulumi:"programRecords,optional"`
'''),
('''// EnvoyLogin is the login of the NATS hub, envoy-login, on GKE.''','''// EnvoyLoginProgramRecordsArgs is the entry Key of a ConfigMap in the component's namespace. Its text is the
// file of the program records, which say what Dispatch and other programs may do at the hub.
type EnvoyLoginProgramRecordsArgs struct {
	ConfigMapName string `pulumi:"configMapName"`
	Key           string `pulumi:"key"`
}

// Annotate names the type in the schema.
func (r *EnvoyLoginProgramRecordsArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "EnvoyLoginProgramRecords")
}

// EnvoyLogin is the login of the NATS hub, envoy-login, on GKE.'''),
('''	routesNamespaces, metricsNamespaces []string
}
''','''	routesNamespaces, metricsNamespaces []string
	programRecords                      *EnvoyLoginProgramRecordsArgs
}
'''),
('''	for i, namespace := range args.MetricsNamespaces {
		fields =''','''	if r := args.ProgramRecords; r != nil {
		fields = append(fields, field{"programRecords.configMapName", r.ConfigMapName}, field{"programRecords.key", r.Key})
	}
	for i, namespace := range args.MetricsNamespaces {
		fields ='''),
('''	if _, _, err := autopilotPodSize(''','''	if r := args.ProgramRecords; r != nil {
		if !dnsSubdomain(r.ConfigMapName) {
			return envoyLoginSettings{}, core.InputErrorf("programRecords.configMapName", "programRecords.configMapName %q must be the name of a ConfigMap in the component's namespace", r.ConfigMapName)
		}
		if !isSecretKey(r.Key) {
			return envoyLoginSettings{}, core.InputErrorf("programRecords.key", "programRecords.key %q must be the name of an entry of a ConfigMap: letters, digits, \\"-\\", \\"_\\" and \\".\\"", r.Key)
		}
	}
	if _, _, err := autopilotPodSize('''),
])
sub('infra/gcp/envoy_login_kube.go',[
('''	envoyLoginSeedMode       = 0o440
''','''	envoyLoginSeedMode       = 0o440
	envoyLoginRecordsDir     = "/etc/envoy-login"
	envoyLoginRecordsFile    = "program-records.json"
'''),
('''		env, err := s.Env(natsURLs, nativeURLs, settings, core.EnvoyLoginFiles{SeedDir: envoyLoginSeedDir, TokenDir: natsCredentialDir})
''','''		files := core.EnvoyLoginFiles{SeedDir: envoyLoginSeedDir, TokenDir: natsCredentialDir}
		if s.programRecords != nil {
			files.ProgramRecords = envoyLoginRecordsDir + "/" + envoyLoginRecordsFile
		}
		env, err := s.Env(natsURLs, nativeURLs, settings, files)
'''),
('''	return corev1.VolumeArray{
		corev1.VolumeArgs{Name: pulumi.String("tokens"),''','''	volumes := corev1.VolumeArray{
		corev1.VolumeArgs{Name: pulumi.String("tokens"),'''),
('''			SecretName: pulumi.String(s.secretName), DefaultMode: pulumi.Int(envoyLoginSeedMode), Items: seeds,
		}},
	}
}
''','''			SecretName: pulumi.String(s.secretName), DefaultMode: pulumi.Int(envoyLoginSeedMode), Items: seeds,
		}},
	}
	if r := s.programRecords; r != nil {
		volumes = append(volumes, corev1.VolumeArgs{Name: pulumi.String("program-records"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{
			Name:  pulumi.String(r.ConfigMapName),
			Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String(r.Key), Path: pulumi.String(envoyLoginRecordsFile)}},
		}})
	}
	return volumes
}

// volumeMounts mounts the program records as a directory: Kubernetes never renews a file that is mounted by
// subPath, and the program reads a change of the records while it runs.
func (s envoyLoginSettings) volumeMounts() corev1.VolumeMountArray {
	mounts := corev1.VolumeMountArray{
		corev1.VolumeMountArgs{Name: pulumi.String("tokens"), MountPath: pulumi.String(natsCredentialDir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeMountArgs{Name: pulumi.String("seeds"), MountPath: pulumi.String(envoyLoginSeedDir), ReadOnly: pulumi.Bool(true)},
	}
	if s.programRecords != nil {
		mounts = append(mounts, corev1.VolumeMountArgs{Name: pulumi.String("program-records"), MountPath: pulumi.String(envoyLoginRecordsDir), ReadOnly: pulumi.Bool(true)})
	}
	return mounts
}
'''),
('''			Resources: resources(s.CPU, s.Memory),
			VolumeMounts: corev1.VolumeMountArray{
				corev1.VolumeMountArgs{Name: pulumi.String("tokens"), MountPath: pulumi.String(natsCredentialDir), ReadOnly: pulumi.Bool(true)},
				corev1.VolumeMountArgs{Name: pulumi.String("seeds"), MountPath: pulumi.String(envoyLoginSeedDir), ReadOnly: pulumi.Bool(true)},
			},
''','''			Resources:       resources(s.CPU, s.Memory),
			VolumeMounts:    s.volumeMounts(),
'''),
])
sub('infra/gcp/envoy_login_test.go',[
('''			"BROKER_NATS_SERVER_NAMES":         pulumi.String("example-nats-0"),
		},
''','''			"BROKER_NATS_SERVER_NAMES":         pulumi.String("example-nats-0"),
		},
		ProgramRecords: &gcp.EnvoyLoginProgramRecordsArgs{ConfigMapName: "example-program-records", Key: "records.json"},
'''),
('''	delete(args.Settings, "BROKER_NATS_SERVER_NAMES")
	return args
''','''	delete(args.Settings, "BROKER_NATS_SERVER_NAMES")
	args.ProgramRecords = nil
	return args
'''),
('''		{"no copy", func(a *A)''','''		{"program records without their ConfigMap", func(a *A) { a.ProgramRecords.ConfigMapName = "" }, "programRecords.configMapName", `programRecords.configMapName "" must be the name of a ConfigMap`},
		{"program records at a path", func(a *A) { a.ProgramRecords.Key = "example/records.json" }, "programRecords.key", `programRecords.key "example/records.json" must be the name of an entry of a ConfigMap`},
		{"no copy", func(a *A)'''),
('''		{"a seed as a setting", func(a *gcp.EnvoyLoginArgs)''','''		{"Dispatch without the program records", func(a *gcp.EnvoyLoginArgs) {
			a.ProgramRecords = nil
			a.Settings["BROKER_NATS_SERVICES"] = pulumi.String("dispatch/example/*=system:serviceaccount:envoy:example")
		}, "programRecords is required with the entry"},
		{"a seed as a setting", func(a *gcp.EnvoyLoginArgs)'''),
])
g='infra/gcp/testdata/envoy-login-objects.golden'
sub(g,[
('''                {
                  "name": "NATS_SERVICE_TOKEN_FILE",
''','''                {
                  "name": "BROKER_NATS_PROGRAM_RECORDS_FILE",
                  "value": "/etc/envoy-login/program-records.json"
                },
                {
                  "name": "NATS_SERVICE_TOKEN_FILE",
'''),
('''                  "mountPath": "/var/run/secrets/envoy-login",
                  "name": "seeds",
                  "readOnly": true
                }
''','''                  "mountPath": "/var/run/secrets/envoy-login",
                  "name": "seeds",
                  "readOnly": true
                },
                {
                  "mountPath": "/etc/envoy-login",
                  "name": "program-records",
                  "readOnly": true
                }
'''),
('''                "secretName": "example-login-keys"
              }
            }
          ]
''','''                "secretName": "example-login-keys"
              }
            },
            {
              "configMap": {
                "items": [
                  {
                    "key": "records.json",
                    "path": "program-records.json"
                  }
                ],
                "name": "example-program-records"
              },
              "name": "program-records"
            }
          ]
'''),
])
sub('infra/provider/provider_test.go',[
('"databaseId", "routesNamespaces", "replicas", "cpu", "memory", "metricsNamespaces"),\n		slices.Collect(maps.Keys(login.InputProperties)))','"databaseId", "programRecords", "routesNamespaces", "replicas", "cpu", "memory", "metricsNamespaces"),\n		slices.Collect(maps.Keys(login.InputProperties)))'),
('''	require.ElementsMatch(t, []string{"url", "audience"}, s.Types["envoy-infra:gcp:EnvoyLoginSignInService"].Required)
''','''	require.ElementsMatch(t, []string{"url", "audience"}, s.Types["envoy-infra:gcp:EnvoyLoginSignInService"].Required)
	require.ElementsMatch(t, []string{"configMapName", "key"}, s.Types["envoy-infra:gcp:EnvoyLoginProgramRecords"].Required)
'''),
])
