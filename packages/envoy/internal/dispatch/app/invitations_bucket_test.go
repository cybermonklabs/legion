package app

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/privatebucket"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

const erin = "erin@example.com"

// invitationBucketRig keeps the invitation regressions on a real database and bucket. The shared
// hub fixture supplies the writer and put-denied clients; storetest supplies the isolated schema.
// Its projects, people, groups and access lists include unrelated public and private projects,
// so rollback assertions include changes beyond the invited person's row.
type invitationBucketRig struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	writer   *bus.Client
	bucket   *access.Bucket
	refused  *access.Bucket
	connects atomic.Int32
}

func newInvitationBucketRig(t *testing.T) *invitationBucketRig {
	t.Helper()
	writer, putDenied := bustest.StartPrivateProjectsHub(t)
	r := &invitationBucketRig{t: t, ctx: t.Context(), database: storetest.Open(t), writer: writer}
	r.bucket = access.NewBucket(func(context.Context) (access.BusClient, error) {
		r.connects.Add(1)
		return privatebucket.NewClient(writer), nil
	}, 1, r.database.Pool)
	r.refused = access.NewBucket(func(context.Context) (access.BusClient, error) {
		return privatebucket.NewClient(putDenied), nil
	}, 1, r.database.Pool)
	storetest.SeedPrivateProjects(t, r.ctx, r.database.Pool)
	return r
}

func (r *invitationBucketRig) invitations() *Invitations {
	return NewInvitations(r.database.Pool, r.bucket, store.NewPgPeopleStore(r.database.Pool, invitationsSigningKey, nil))
}

func (r *invitationBucketRig) exec(sql string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(r.ctx, sql); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *invitationBucketRig) reconcile() {
	r.t.Helper()
	if err := access.ReconcilePrivateBucket(r.ctx, r.bucket); err != nil {
		r.t.Fatalf("reconcile the bucket: %v", err)
	}
}

func (r *invitationBucketRig) limited() []byte {
	r.t.Helper()
	_, data, _ := bustest.PrivateProjectsLimitedMembers(r.t, r.writer)
	return data
}

// tables uses the shared snapshot of every table from which access computes the bucket,
// so rollback assertions still include unrelated projects, groups and people.
func (r *invitationBucketRig) tables() string {
	r.t.Helper()
	return storetest.PrivateProjectsTables(r.t, r.ctx, r.database.Pool)
}
