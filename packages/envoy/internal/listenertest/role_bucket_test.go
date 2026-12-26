package listenertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestRoleLeaseProvisionUsesAdminRatherThanRestrictedListener(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := natsgrant.Listener("role-fixture")
	delta, err := natsgrant.ListenerExecutor("role-fixture")
	if err != nil {
		t.Fatal(err)
	}
	grant.Publish = append(grant.Publish, delta.Publish...)
	grant.Subscribe = append(grant.Subscribe, delta.Subscribe...)
	grant.PublishDeny = append(grant.PublishDeny, delta.PublishDeny...)
	grant.SubscribeDeny = append(grant.SubscribeDeny, delta.SubscribeDeny...)
	server := testnats.StartGranted(t, testnats.GrantedUser{
		Public: public,
		Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		},
	})
	Provision(t, server.AdminURL, replicasEnvOnly([]string{bus.NkeySeedEnvVar + "=" + seed, bus.ReplicasEnvVar + "=1"}))
	conn, err := testnats.ConnectSeed(t, server.URL(), seed)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_"+topology.RoleLeaseBucket, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("restricted listener cannot read the administrator-provisioned role bucket: %v", err)
	}
	if info.Config.Name != "KV_envoy_role_leases" || info.Config.Replicas != 1 {
		t.Fatalf("provisioned role bucket config = %+v", info.Config)
	}
	for _, subject := range grant.Publish {
		if subject == "$JS.API.STREAM.CREATE.KV_envoy_role_leases" || subject == "$KV.envoy_role_leases.>" {
			t.Fatalf("fixture granted listener privileged provisioning/writes through %s", subject)
		}
	}
}
