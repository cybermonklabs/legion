package rolestore_test

import (
	"reflect"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

func TestStoreContractBehind(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, conn *nats.Conn, name string) *rolestore.Bucket {
		t.Helper()
		bucket, err := rolestore.OpenBucket(t.Context(), conn, name)
		if err != nil {
			t.Fatal(err)
		}
		return bucket
	}
	t.Run("a lease", func(t *testing.T) {
		t.Parallel()
		split := testnats.StartSplit(t, rolestoretest.Configs()[leasesStream])
		leases, behind := open(t, split.Leader, bus.RoleLeasesBucket), open(t, split.Behind, bus.RoleLeasesBucket)
		const moved, first = "INFRA.moved", "INFRA.first"
		write := func(key, value string) {
			t.Helper()
			old, err := leases.Read(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			if landed, err := leases.Write(t.Context(), key, []byte(value), old.Revision); !landed || err != nil {
				t.Fatalf("the write of %s: %t, %v", value, landed, err)
			}
		}
		write(moved, `{"v":1,"holder":"a"}`)
		split.Cut(t)
		write(moved, `{"v":1,"holder":"b"}`)
		write(first, `{"v":1,"holder":"c"}`)
		for name, key := range map[string]string{"with a new holder": moved, "with its first holder": first} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				newest, err := leases.Read(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				if got, err := behind.Read(t.Context(), key); err == nil && !reflect.DeepEqual(got, newest) {
					t.Errorf("a server that is behind gives %+v, and the leader %+v", got, newest)
				}
			})
		}
	})
	t.Run("a private project", func(t *testing.T) {
		t.Parallel()
		split := testnats.StartSplit(t, rolestoretest.Configs()[projectsStream])
		list, old := open(t, split.Leader, bus.PrivateProjectsBucket), open(t, split.Behind, bus.PrivateProjectsBucket)
		rolestoretest.Private(t, split.Leader)
		if got := rolestore.ProjectsIn(list).Public(t.Context(), "CORE"); got != rolelease.Yes {
			t.Fatalf("CORE is public: %v", got)
		}
		split.Cut(t)
		rolestoretest.Private(t, split.Leader, "CORE")
		if got := rolestore.ProjectsIn(list).Public(t.Context(), "CORE"); got != rolelease.No {
			t.Fatalf("CORE is public once it is private: %v", got)
		}
		if got := rolestore.ProjectsIn(old).Public(t.Context(), "CORE"); got == rolelease.Yes {
			t.Error("a server that is behind has a private project as public")
		}
	})
}
