package server

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type groupsRig struct {
	*testing.T
	cluster *testnats.Cluster
	admin   *nats.Conn
	values  Values
}

func newGroupsRig(t *testing.T) *groupsRig {
	t.Helper()
	r := &groupsRig{T: t, cluster: testnats.StartCluster(t, 3)}
	r.admin = testnats.Connect(t, r.cluster.Servers[0].URL(), nats.ReconnectBufSize(-1))
	for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		rolestoretest.Make(t, r.cluster, r.admin, rolestoretest.Configs()["KV_"+bucket])
	}
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("a token"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if r.values, err = ReadSettings([]string{"NATS_URLS=" + r.cluster.Servers[0].URL(), "NATS_SERVICE_TOKEN_FILE=" + token}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *groupsRig) runs(args ...string) (string, error) {
	r.Helper()
	var out strings.Builder
	err := Groups(testwait.Context(r), r.values, args, &out, slog.New(slog.DiscardHandler))
	return out.String(), err
}

func (r *groupsRig) refused(why string, args ...string) {
	r.Helper()
	before := r.held()
	if out, err := r.runs(args...); err == nil || !strings.Contains(err.Error(), why) {
		r.Errorf("groups %q = %v, want %q\n%s", args, err, why, out)
	}
	if after := r.held(); !slices.Equal(after, before) {
		r.Errorf("groups %q was refused and wrote %q over %q", args, after, before)
	}
}

func (r *groupsRig) held() []string {
	r.Helper()
	out, err := r.runs()
	if err != nil {
		r.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(out), "\n")
}

func (r *groupsRig) want(when string, small, rest roles.Group) {
	r.Helper()
	var want []string
	for i, g := range []roles.Group{small, rest} {
		text, err := roles.EncodeGroup(groupKeys[i], g)
		if err != nil {
			r.Fatal(err)
		}
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			want = append(want, fmt.Sprintf("%s %s %s", bucket, groupKeys[i], text))
		}
	}
	if got := r.held(); !slices.Equal(got, want) {
		r.Errorf("%s the stores hold\n%s\nwant\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (r *groupsRig) does(args ...string) (from, to time.Time) {
	r.Helper()
	from = time.Now().Truncate(time.Millisecond)
	if out, err := r.runs(args...); err != nil {
		r.Fatalf("groups %q = %v\n%s", args, err, out)
	}
	return from, time.Now()
}

func (r *groupsRig) of(key string) roles.Group {
	r.Helper()
	for _, line := range r.held() {
		if text, ok := strings.CutPrefix(line, bus.RoleGroupsCopyBucket+" "+key+" "); ok {
			g, err := roles.DecodeGroup(key, []byte(text))
			if err != nil {
				r.Fatal(err)
			}
			return g
		}
	}
	r.Fatalf("the second store has no %s", key)
	return roles.Group{}
}

func TestAnOperatorWritesTheRecordsOfTheGroups(t *testing.T) {
	r := newGroupsRig(t)
	small, rest := roles.Group{Side: roles.GroupListener, Number: 3, Roles: []string{}}, roles.Group{Side: roles.GroupListener, Number: 5}
	rolestoretest.Serve(t, r.admin, small, rest)
	r.want("at first", small, rest)

	r.does("list", "ACME.reviewer", "ACME.tester")
	small.Number, small.Roles = 4, []string{"ACME.reviewer", "ACME.tester"}
	r.want("after the list", small, rest)
	r.refused("no role of the small group", "list", "ACME.legion-acme-acme-1-architect")
	r.refused("no role of the small group", "list", "reviewer.")

	rest.Side = roles.GroupService
	rest.Number = 6
	rolestoretest.Serve(t, r.admin, small, rest)
	small.Number = 5
	r.refused("only while both groups are with the listener", "list", "ACME.tester")

	from, to := r.does("note-loss")
	lost := [2]time.Time{r.of(bus.RoleGroupSmall).LeasesLostAt, r.of(bus.RoleGroupRest).LeasesLostAt}
	small.Number, small.LeasesLostAt, rest.Number, rest.LeasesLostAt = 6, lost[0], 7, lost[1]
	r.want("after the note of a loss", small, rest)
	from2, to2 := r.does("note-restore")
	restored := [2]time.Time{r.of(bus.RoleGroupSmall).RestoredAt, r.of(bus.RoleGroupRest).RestoredAt}
	small.Number, small.RestoredAt, rest.Number, rest.RestoredAt = 7, restored[0], 8, restored[1]
	r.want("after the note of a restore", small, rest)
	for i := range lost {
		if lost[i].Before(from) || lost[i].After(to) || restored[i].Before(from2) || restored[i].After(to2) {
			t.Errorf("the loss is noted at %s and the restore at %s, want the times of the two calls", lost[i], restored[i])
		}
	}

	text := func(key string, g roles.Group) string {
		t.Helper()
		text, err := roles.EncodeGroup(key, g)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	r.refused("holds a good record", "write", text(bus.RoleGroupSmall, small), text(bus.RoleGroupRest, rest))
	small.Number, rest.Number = 11, 12
	r.does("write", text(bus.RoleGroupSmall, small), text(bus.RoleGroupRest, rest))
	small.Number, rest.Number = 12, 13
	r.want("after records that a process remembers and no store has any more", small, rest)

	for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		for range 3 {
			rolestoretest.Put(t, r.admin, bucket, bus.RoleGroupSmall, []byte("OK"))
			rolestoretest.Put(t, r.admin, bucket, bus.RoleGroupRest, []byte("OK"))
		}
	}
	r.refused(roles.ErrNoGroup.Error(), "note-loss")
	r.does("write", text(bus.RoleGroupSmall, small), text(bus.RoleGroupRest, rest))
	small.Number, small.LeasesLostAt, rest.Number, rest.LeasesLostAt = 13, r.of(bus.RoleGroupSmall).LeasesLostAt, 14, r.of(bus.RoleGroupRest).LeasesLostAt
	r.want("after every value was spoiled", small, rest)
	if !small.LeasesLostAt.After(lost[0]) || !rest.LeasesLostAt.After(lost[1]) {
		t.Errorf("records that nobody could read are written without a new loss: %s and %s", small.LeasesLostAt, rest.LeasesLostAt)
	}

	for _, args := range [][]string{{"note-loss", "now"}, {"note"}, {"write", "{}"}, {"write", "{}", "{}"}} {
		if _, err := r.runs(args...); !errors.Is(err, ErrGroupsUsage) {
			t.Errorf("groups %q = %v, want %v", args, err, ErrGroupsUsage)
		}
	}
}

func TestAnOperatorNotesALossWhileOneStoreIsGone(t *testing.T) {
	r := newGroupsRig(t)
	rolestoretest.Serve(t, r.admin, roles.Group{Side: roles.GroupService, Roles: []string{"ACME.reviewer"}}, roles.Group{Side: roles.GroupListener})
	rolestoretest.Delete(t, r.admin, "KV_"+bus.RoleGroupsBucket)
	r.does("note-loss")
	if small, rest := r.of(bus.RoleGroupSmall), r.of(bus.RoleGroupRest); small.LeasesLostAt.IsZero() || small.Side != roles.GroupService || rest.LeasesLostAt.IsZero() {
		t.Errorf("the store that is left holds %+v and %+v", small, rest)
	}
	rolestoretest.Delete(t, r.admin, "KV_"+bus.RoleGroupsCopyBucket)
	if _, err := r.runs("note-loss"); !errors.Is(err, roles.ErrNoGroupStore) {
		t.Errorf("without both stores the note = %v", err)
	}
}
