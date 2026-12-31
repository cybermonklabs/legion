package storeaudit_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const (
	webhookListener               = "webhook-listener"
	dispatchListener              = "dispatch-listener"
	dispatchListenerConsumerCalls = "dispatch-listener-consumer-calls"
	dispatchWorker                = "dispatch-worker"
	dispatchAPI                   = "dispatch-api"

	listenerBinary = "envoy-listener"
	dispatchBinary = "envoy-dispatch"

	perLaunch   = "<set>"
	appClientID = "Iv1.storeaudit"
)

type process struct {
	name      string
	binary    string
	buildTags string
	kind      string
	machineID string
	account   string
	settings  map[string]string
	serving   string
	ready     readiness
	floor     int
	events    []event
	success   []string
	refused   []string
	durables  []durable
	makes     string
}

type readiness struct {
	path    string
	timeout time.Duration
}

type durable struct{ stream, name string }

func (d durable) String() string { return d.stream + "/" + d.name }

var startStores = []string{
	"ENVOY_CI_EVENTS", "ENVOY_NOTIFICATIONS", "KV_envoy_ci_state", "KV_envoy_dpop_proofs",
	"KV_envoy_interests", "KV_envoy_listener", "KV_envoy_roles", "KV_envoy_sessions",
}

var loweredAges = map[string]time.Duration{
	"KV_envoy_merge_state": time.Hour,
	"KV_envoy_sessions":    90 * time.Minute,
}

func processes() []process {
	return []process{
		webhookListenerProcess(),
		dispatchListenerProcess(dispatchListener, true),
		dispatchListenerProcess(dispatchListenerConsumerCalls, false),
		workerProcess(),
		apiProcess(),
	}
}

func onNotifications(names ...string) []durable {
	var durables []durable
	for _, name := range names {
		durables = append(durables, durable{bus.Stream, name})
	}
	return durables
}

const registryOpened = "legion agent registry opened"

func webhookListenerProcess() process {
	return process{
		name: webhookListener, binary: listenerBinary,
		kind: "webhook-listener", machineID: "gke", account: "system:serviceaccount:envoy:envoy-listener",
		serving: "/v1/sessions", ready: readiness{"/readyz", 6 * time.Second},
		settings: map[string]string{
			bus.StreamsOperatorMadeEnvVar: "1",
			"ENVOY_CI_LANE":               "on",
			"ENVOY_CI_VERIFY":             "on",
			"ENVOY_GITHUB_WEBHOOK_SECRET": perLaunch,
			"ENVOY_MACHINE_ID":            "gke",
			"ENVOY_SESSION_MAX_AGE":       "2h",
			"ENVOY_SLACK_SIGNING_SECRET":  perLaunch,
			"ENVOY_VERDICT_APP_ID":        "1",
			"ENVOY_WEBHOOKS":              "github,slack",
			"HOME":                        perLaunch,
		},
		floor:    12,
		events:   []event{reconnect, ciCopyReference},
		success:  []string{registryOpened, "listener merge state ready"},
		durables: onNotifications("listener-gke", bus.ListenerCIRepairsDurable),
		makes:    "KV_envoy_dpop_proofs",
	}
}

func dispatchListenerProcess(name string, noConsumerGrant bool) process {
	const settingLine = "the NATS user holds no session-consumer grant, so this listener makes none of the calls the setting names (deploy/README.md)"
	p := process{
		name: name, binary: listenerBinary,
		kind: "dispatch", machineID: "dispatch-listener", account: "system:serviceaccount:dispatch:dispatch-listener",
		serving: "/readyz", ready: readiness{"/healthz", 6 * time.Second},
		settings: map[string]string{
			bus.StreamsOperatorMadeEnvVar: "1",
			"ENVOY_MACHINE_ID":            "dispatch-listener",
			"ENVOY_NATS_REPLICAS":         "3",
			"HOME":                        perLaunch,
		},
		floor:    8,
		events:   []event{reconnect},
		success:  []string{registryOpened},
		refused:  []string{settingLine},
		durables: onNotifications("listener-dispatch-listener"),
		makes:    "KV_envoy_dpop_proofs",
	}
	if noConsumerGrant {
		p.kind = "dispatch-listener"
		p.settings[bus.NoSessionConsumerGrantEnvVar] = "true"
		p.floor = 7
		p.success, p.refused = []string{registryOpened, settingLine}, nil
	}
	return p
}

func dispatchProcess(name, roles string) process {
	return process{
		name: name, binary: dispatchBinary,
		kind: "dispatch", machineID: "dispatch", account: "system:serviceaccount:dispatch:dispatch",
		serving: "/readyz", ready: readiness{"/readyz", 2 * time.Second},
		settings: map[string]string{
			bus.StreamsOperatorMadeEnvVar:      "1",
			"DISPATCH_APP_CLIENT_ID":           appClientID,
			"DISPATCH_APP_PEM_B64":             perLaunch,
			"DISPATCH_MERGE_WINDOW_REPOS":      "storeaudit/merge-window",
			"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://127.0.0.1:9",
			"DISPATCH_MIGRATE_STEP":            "on",
			"DISPATCH_ROLES":                   roles,
			"ENVOY_NATS_REPLICAS":              "3",
			"HOME":                             perLaunch,
		},
	}
}

var testPeriods = map[string]string{
	"DISPATCH_TEST_CI_RECONCILE_AT_START": "1",
	"DISPATCH_TEST_RECONCILE_AT_START":    "1",
	"DISPATCH_TEST_REDELIVERY_INTERVAL":   "2s",
}

var hostedCIRepositories = []string{"example-org/example-repo"}

var hostedCISettings = map[string]string{
	"DISPATCH_HOSTED_CI_ISSUER":   "https://token.actions.githubusercontent.com",
	"DISPATCH_HOSTED_CI_AUDIENCE": "https://dispatch.example/hosted-ci",
	"DISPATCH_HOSTED_CI_GRANTS": `[{"name":"storeaudit","repository_owner_id":"1000001","repository_id":"2000001",` +
		`"ref":"refs/heads/main","job_workflow_ref":"example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main",` +
		`"events":["push"],"read":["example-org/example-repo"]}]`,
}

func workerProcess() process {
	p := dispatchProcess(dispatchWorker, "worker")
	p.buildTags = "testhooks"
	maps.Copy(p.settings, testPeriods)
	maps.Copy(p.settings, hostedCISettings)
	p.floor = 9
	p.events = []event{reconnect, issueOutbox, roleRoutedOutbox}
	p.success = []string{"dispatch: the private-projects bucket holds the private projects", "webhook redelivery sweep"}
	p.refused = []string{"webhook redelivery sweep failed"}
	p.durables = append(
		onNotifications(consumernames.DispatchDeliveryDurable, bus.DispatchLegionStateDurable, cievidence.NotificationsDurable),
		durable{topology.CICopiesStream, cievidence.CopiesDurable},
		durable{topology.CIReceiptsStream, cievidence.ReceiptsDurable},
		durable{topology.CICopiesStream, topology.HostedCIDurable},
	)
	p.makes = "KV_envoy_webhook_redelivery"
	return p
}

func apiProcess() process {
	p := dispatchProcess(dispatchAPI, "api,rooms")
	p.floor = 4
	p.events = []event{reconnect, roleComment, ciVerificationRead}
	return p
}

func sessionListener() process {
	return process{
		name: "session-listener", binary: listenerBinary,
		kind: "listener", machineID: "envoy-hub", account: "system:serviceaccount:envoy:envoy-nats-listener",
		serving: "/v1/sessions",
		settings: map[string]string{
			"ENVOY_MACHINE_ID":       "envoy-hub",
			"ENVOY_NATS_REPLICAS":    "3",
			"ENVOY_STREAM_MAX_BYTES": "1073741824",
			"HOME":                   perLaunch,
		},
	}
}

func processNamed(t testing.TB, name string) process {
	t.Helper()
	all := processes()
	i := slices.IndexFunc(all, func(p process) bool { return p.name == name })
	if i < 0 {
		t.Fatalf("the audit runs no process %s", name)
	}
	return all[i]
}

func (p process) user() string { return p.kind + "/" + p.machineID }

func (p process) service() string { return p.user() + "/*=" + p.account }

func (p process) servesNoWrites() bool {
	return p.binary == dispatchBinary && !slices.Contains(strings.Split(p.settings["DISPATCH_ROLES"], ","), "api")
}
