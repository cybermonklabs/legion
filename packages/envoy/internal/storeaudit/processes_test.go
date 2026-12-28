package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	webhookListener  = "webhook-listener"
	dispatchListener = "dispatch-listener"
	dispatchWorker   = "dispatch-worker"
	dispatchAPI      = "dispatch-api"

	listenerProgram = "envoy-listener"
	dispatchProgram = "envoy-dispatch"

	perLaunch   = "<set>"
	appClientID = "Iv1.storeaudit"
)

type process struct {
	name, program  string
	kind, machine  string
	serviceAccount string
	servingPoint   string
	readiness      probe
	settings       map[string]string
	testSettings   map[string]string
	events         []event
	durables       []string
	passes         []pass
	stores         int
	makes          string
	readsUnheld    string
	leavesUnnamed  string
	besideAPI      bool
	grant          func(machine string) natsgrant.Permissions
	privateGrant   func() []string
}

type probe struct {
	path    string
	timeout time.Duration
}

type pass struct {
	done, failed string
	paced        bool
}

func processes() []process {
	const notifications = bus.Stream + "/"
	registry := pass{done: "legion agent registry opened"}
	return append(listeners(registry, notifications), dispatchHalves(notifications)...)
}

func listeners(registry pass, notifications string) []process {
	return []process{
		{
			name: webhookListener, program: listenerProgram,
			kind: "webhook-listener", machine: "gke", serviceAccount: "system:serviceaccount:envoy:envoy-listener",
			servingPoint: "/v1/sessions", readiness: probe{"/readyz", 6 * time.Second},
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
			events:       []event{reconnect, ciCopyReference},
			durables:     []string{notifications + "listener-gke", notifications + bus.ListenerCIRepairsDurable},
			passes:       []pass{registry, {done: "listener merge state ready"}},
			stores:       12,
			makes:        "KV_" + bus.MergeStateBucket,
			readsUnheld:  "KV_" + consumernames.SessionBucket,
			grant:        natsgrant.WebhookListener,
			privateGrant: natsgrant.PrivateProjectsRead,
		},
		{
			name: dispatchListener, program: listenerProgram,
			kind: "dispatch", machine: "dispatch-listener", serviceAccount: "system:serviceaccount:dispatch:dispatch-listener",
			servingPoint: "/v1/sessions", readiness: probe{"/healthz", 6 * time.Second},
			settings: map[string]string{
				bus.StreamsOperatorMadeEnvVar: "1",
				"ENVOY_MACHINE_ID":            "dispatch-listener",
				"ENVOY_NATS_REPLICAS":         "3",
				"HOME":                        perLaunch,
			},
			events:       []event{reconnect},
			durables:     []string{notifications + "listener-dispatch-listener"},
			passes:       []pass{registry},
			stores:       8,
			makes:        "KV_" + bus.LegionAgentBucket,
			readsUnheld:  "KV_" + consumernames.SessionBucket,
			grant:        natsgrant.Dispatch,
			privateGrant: natsgrant.PrivateProjectsWrite,
		},
	}
}

func dispatchHalves(notifications string) []process {
	half := func(name, roles string) process {
		return process{
			name: name, program: dispatchProgram,
			kind: "dispatch", machine: "dispatch", serviceAccount: "system:serviceaccount:dispatch:dispatch",
			servingPoint: "/readyz", readiness: probe{"/readyz", 2 * time.Second},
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
			testSettings: map[string]string{
				"DISPATCH_TEST_CI_RECONCILE_AT_START": "1",
				"DISPATCH_TEST_HOOKS":                 "1",
				"DISPATCH_TEST_RECONCILE_AT_START":    "1",
				"DISPATCH_TEST_REDELIVERY_INTERVAL":   "2s",
			},
			leavesUnnamed: "KV_" + bus.RoleClaimBucket,
			grant:         natsgrant.Dispatch,
			privateGrant:  natsgrant.PrivateProjectsWrite,
		}
	}
	worker := half(dispatchWorker, "worker")
	worker.events = []event{reconnect, issueOutbox, roleRoutedOutbox}
	worker.durables = []string{
		notifications + consumernames.DispatchDeliveryDurable,
		notifications + consumernames.DispatchJobDurable,
		notifications + bus.DispatchLegionStateDurable,
		notifications + cievidence.NotificationsDurable,
		topology.CICopiesStream + "/" + cievidence.CopiesDurable,
		topology.CIReceiptsStream + "/" + cievidence.ReceiptsDurable,
	}
	worker.passes = []pass{
		{done: "dispatch: the private-projects bucket holds the private projects"},
		{done: "webhook redelivery sweep", failed: "webhook redelivery sweep failed", paced: true},
	}
	worker.stores, worker.makes = 9, "KV_"+bus.WebhookRedeliveryBucket
	worker.besideAPI = true
	api := half(dispatchAPI, "api,rooms")
	api.events = []event{reconnect, ciVerificationRead, roleComment}
	api.stores = 4
	return []process{worker, api}
}

func sessionListener() process {
	return process{
		name: "session-listener", program: listenerProgram,
		kind: "listener", machine: "envoy-hub", serviceAccount: "system:serviceaccount:envoy:envoy-nats-listener",
		servingPoint: "/v1/sessions",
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

func (p process) with(key, value string) process {
	p.settings = maps.Clone(p.settings)
	p.settings[key] = value
	return p
}

func (p process) withoutSwitch() process {
	p.settings = maps.Clone(p.settings)
	delete(p.settings, bus.StreamsOperatorMadeEnvVar)
	return p
}

func (p process) user() string { return p.kind + "/" + p.machine }

func (p process) service() string { return p.user() + "/*=" + p.serviceAccount }

func (p process) releaseGrant() natsgrant.Permissions {
	grant := p.grant(p.machine)
	grant.Publish = slices.Concat(grant.Publish, p.privateGrant())
	return grant
}

func storeOf(subject string) string {
	tokens := strings.Split(subject, ".")
	if tokens[0] == "$KV" && len(tokens) > 1 {
		return "KV_" + tokens[1]
	}
	for _, token := range tokens {
		if strings.HasPrefix(token, "KV_") || strings.HasPrefix(token, "ENVOY_") {
			return token
		}
	}
	return ""
}

func reducedGrant(grant natsgrant.Permissions, kept []string) (natsgrant.Permissions, []string, error) {
	var removed []string
	reduce := func(subjects []string) []string {
		return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
			store := storeOf(subject)
			if store == "" || slices.Contains(kept, store) {
				return false
			}
			removed = append(removed, subject)
			return true
		})
	}
	grant.Publish, grant.Subscribe = reduce(grant.Publish), reduce(grant.Subscribe)
	if len(grant.Publish) == 0 || len(grant.Subscribe) == 0 {
		return natsgrant.Permissions{}, nil, fmt.Errorf("the grant less every store but %v allows every subject, as one of its sides is empty: it lost %v", kept, removed)
	}
	return grant, removed, nil
}
