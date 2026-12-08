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
	r.exec(`
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('carol@example.com', 'full'), ('dave@example.com', 'full'),
			('erin@example.com', 'full'), ('bob@other.example', 'restricted'), ('lena@example.com', 'restricted');
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'private'),
			('OTHER', 'Other', 'olga@example.com', 'private');
		update projects set slack_channels = '{C0PRIV0001}' where key = 'PRIV';
		insert into access_groups (name, owner) values ('crew', 'olga@example.com');
		insert into access_group_members (group_name, person) values ('crew', 'dave@example.com');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}'),
			('OTHER', 'person', 'bob@other.example', '{"kind":"user","id":"olga@example.com"}');
	`)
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

// tables captures every table from which access computes the bucket, as the access writer
// regressions do, so rollback assertions still include unrelated projects, groups and people.
func (r *invitationBucketRig) tables() string {
	r.t.Helper()
	var state string
	if err := r.database.Pool.QueryRow(r.ctx, `select concat_ws(' | ',
		(select string_agg(key || ':' || coalesce(owner, '') || ':' || visibility || ':' || (closing_since is not null)::text || ':' || coalesce(private_since::text, '') || ':' || array_to_string(slack_channels, ','), ' ' order by key) from projects),
		(select string_agg(project_key || ':' || principal_kind || ':' || principal, ' ' order by project_key, principal_kind, principal) from project_access),
		(select string_agg(name || ':' || owner, ' ' order by name) from access_groups),
		(select string_agg(group_name || ':' || person, ' ' order by group_name, person) from access_group_members),
		(select string_agg(email || ':' || member_kind, ' ' order by email) from people))`).Scan(&state); err != nil {
		r.t.Fatalf("read the tables: %v", err)
	}
	return state
}
