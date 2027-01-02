//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
)

// TestAReplacementControllerReadsEveryPartOfTheSamePrivateFeed: main's trigger writes one
// controller.feed larger than 64 KiB when an issue with 1,000 open children of its own project
// leaves the parent its priority came from, a change that names the issue and each child. The
// controller that held the role reads part zero; its replacement, and nobody else, reads every part
// and rebuilds the stored feed byte for byte.
func TestAReplacementControllerReadsEveryPartOfTheSamePrivateFeed(t *testing.T) {
	t.Parallel()
	const partSize, seeded = 16384, 1000
	const first, replacement, outside = "ses_feed_before", "ses_feed_after", "ses_other_controller"
	ctx := t.Context()
	_, url := testnats.Start(t)
	client, err := envoybustest.ConnectOwningStream([]string{url}, envoybustest.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	conn := testnats.Connect(t, url)
	envoybustest.Fixture(conn)
	registry := roleresolutiontest.OpenRoleRegistry(t, conn)
	sessions := roleresolutiontest.OpenSessionRegistry(t, conn)
	buckets := roleresolution.NewBuckets(client, roleresolution.Windows{})
	claim := func(project, session string) {
		t.Helper()
		if err := sessions.Put(session, roleresolution.SessionEntry{MachineID: "fixture", SelfSubscribed: true}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := registry.SetRole(session, "fixture", contracts.ControllerRoleToken(strings.ToLower(project)), false); err != nil {
			t.Fatal(err)
		}
	}
	var claimErr error
	var claimReads int
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{
		ControllerFeedHolder: func(ctx context.Context, project string) (string, error) {
			claimReads++
			if claimErr != nil {
				return "", claimErr
			}
			resolution, err := buckets.ResolveHolderFromLeader(ctx, contracts.ControllerRoleToken(strings.ToLower(project)))
			if err != nil || resolution.State != roleresolution.Live {
				return "", err
			}
			return resolution.Holder, nil
		},
	}})
	claim(apitest.BrokerTestProject, first)
	claim(apitest.OtherControllerProject, outside)
	rig.SaySession("first", apitest.BrokerTestProject, first)
	rig.SaySession("successor", apitest.BrokerTestProject, replacement)
	rig.SaySession("other-project", apitest.OtherControllerProject, outside)
	rig.SaySession("wrong-project", apitest.OtherControllerProject, first)
	unbound := apitest.LiveNamedToken(rig.Caller.Jkt)
	unbound.Session, unbound.Projects = outside, nil
	rig.Broker.Says("unbound", unbound)
	ancestor := rig.Issue(t, apitest.BrokerTestProject, "Ancestor with a priority", map[string]any{"priority": 2})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the priority cascade", map[string]any{"parent": ancestor.Key})
	if _, err := rig.Database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, apitest.BrokerTestProject); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		select $1 || '-' || n, $1, n, 'Inheritor ' || n, '{"kind":"user","id":"alice"}', 'U' || n, $2
		from generate_series(1000, $3::int) n
	`, apitest.BrokerTestProject, parent.Key, 1000+seeded-1); err != nil {
		t.Fatalf("seed inheriting issues: %v", err)
	}
	publishFeeds(t, rig.Database, apitest.BrokerTestProject)
	before := apitest.LastEventID(t, rig.Database)
	patchFeedIssue(t, rig, "move the parent out from under its ancestor", parent.Key, map[string]any{"parent": nil})
	var id int64
	var retained []byte
	if err := rig.Database.Pool.QueryRow(ctx, `select id, convert_to(payload::text, 'UTF8')
		from events where id > $1 and type = 'controller.feed' and project_key = $2`, before, apitest.BrokerTestProject).Scan(&id, &retained); err != nil {
		t.Fatal(err)
	}
	if len(retained) <= 65536 || apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and type = 'controller.feed'`, before) != 1 {
		t.Fatalf("expected one feed above 64 KiB, got a %d-byte row", len(retained))
	}
	absentID := apitest.LastEventID(t, rig.Database) + 1
	partPath := func(eventID int64, offset, project string) string {
		return fmt.Sprintf("/api/v2/controller-feeds/%d/parts/%s?project=%s", eventID, offset, project)
	}
	readPart := func(token string, offset int) *httptest.ResponseRecorder {
		return rig.Send(t, token, http.MethodGet, partPath(id, strconv.Itoa(offset), apitest.BrokerTestProject), nil)
	}
	t.Run("claim outage gives no information about the row", func(t *testing.T) {
		claimErr = errors.New("injected role read failure")
		defer func() { claimErr = nil }()
		reads := claimReads
		present := readPart("first", 0)
		presentReads := claimReads - reads
		reads = claimReads
		absent := rig.Send(t, "first", http.MethodGet, partPath(absentID, "0", apitest.BrokerTestProject), nil)
		absentReads := claimReads - reads
		apitest.RequireRefused(t, present, http.StatusNotFound, apicode.NotFound.Name())
		apitest.RequireRefused(t, absent, http.StatusNotFound, apicode.NotFound.Name())
		if present.Body.String() != absent.Body.String() || presentReads != 1 || absentReads != 1 {
			t.Fatalf("leader outage returned different answers or lookup counts for present and absent feeds: %s and %s, %d and %d claim reads", present.Body, absent.Body, presentReads, absentReads)
		}
		t.Logf("leader outage returned identical HTTP 404s with %d present and %d absent claim reads", presentReads, absentReads)
	})
	path := partPath(id, "0", apitest.BrokerTestProject)
	unproven := rig.Caller.Presenting(t, http.MethodGet, path, "first", nil)
	unproven.Header.Del("DPoP")
	apitest.RequireRefused(t, rig.Serve(unproven), http.StatusUnauthorized, apicode.BrokerTokenProofInvalid.V1Name())
	apitest.RequireRefused(t, readPart("other-project", 0), http.StatusNotFound, apicode.NotFound.V1Name())
	apitest.RequireRefused(t, readPart("wrong-project", 0), http.StatusNotFound, apicode.NotFound.V1Name())
	apitest.RequireRefused(t, rig.Send(t, "other-project", http.MethodGet, partPath(id, "0", apitest.OtherControllerProject), nil), http.StatusNotFound, apicode.NotFound.Name())
	apitest.RequireRefused(t, rig.Send(t, "first", http.MethodGet, partPath(id, "0", ""), nil), http.StatusNotFound, apicode.NotFound.Name())
	t.Run("unbound caller cannot distinguish a present feed", func(t *testing.T) {
		reads := claimReads
		present := readPart("unbound", 0)
		presentReads := claimReads - reads
		reads = claimReads
		absent := rig.Send(t, "unbound", http.MethodGet, partPath(absentID, "0", apitest.BrokerTestProject), nil)
		absentReads := claimReads - reads
		apitest.RequireRefused(t, present, http.StatusNotFound, apicode.NotFound.Name())
		apitest.RequireRefused(t, absent, http.StatusNotFound, apicode.NotFound.Name())
		if present.Body.String() != absent.Body.String() || presentReads != 1 || absentReads != 1 {
			t.Fatalf("role reads for present and absent feeds = %d and %d, want the same authorization before either row lookup", presentReads, absentReads)
		}
		t.Logf("unbound session received identical HTTP 404s with %d present and %d absent claim reads", presentReads, absentReads)
	})
	firstPart := readPart("first", 0)
	apitest.RequireTaken(t, "first controller reads part zero", firstPart, http.StatusOK)
	if part := apitest.DecodeBody[api.ControllerFeedPartForTest](t, firstPart); part.Offset != 0 || part.TotalBytes != len(retained) {
		t.Fatalf("first part has offset %d and total %d, want 0 and %d", part.Offset, part.TotalBytes, len(retained))
	}
	claim(apitest.BrokerTestProject, replacement)
	apitest.RequireRefused(t, readPart("first", partSize), http.StatusNotFound, apicode.NotFound.V1Name())
	var restored []byte
	for offset := 0; offset < len(retained); offset += partSize {
		reply := readPart("successor", offset)
		apitest.RequireTaken(t, "replacement reads retained part", reply, http.StatusOK)
		got := apitest.DecodeBody[api.ControllerFeedPartForTest](t, reply)
		part, err := base64.StdEncoding.DecodeString(got.Data)
		if err != nil || got.Offset != offset || got.TotalBytes != len(retained) || len(part) != min(partSize, len(retained)-offset) {
			t.Fatalf("part at %d has offset=%d total=%d with %d decoded bytes and error %v", offset, got.Offset, got.TotalBytes, len(part), err)
		}
		restored = append(restored, part...)
	}
	if string(restored) != string(retained) {
		t.Fatal("replacement did not receive the identical stored JSON")
	}
	var feed model.ControllerFeedEventPayload
	if err := json.Unmarshal(restored, &feed); err != nil || len(feed.Changes) != seeded+1 {
		t.Fatalf("replacement received %d changes, want %d, decode error %v", len(feed.Changes), seeded+1, err)
	}
	t.Logf("the successor reconstructed %d identical stored bytes, %d parts, %d changes, and %d text bytes", len(restored), (len(restored)+partSize-1)/partSize, len(feed.Changes), len(feed.Text))
	children := make([]string, 0, seeded)
	for n := 1000; n < 1000+seeded; n++ {
		children = append(children, fmt.Sprintf("%s-%d", apitest.BrokerTestProject, n))
	}
	lines := strings.Split(feed.Text, "\n")
	if want := "The priority of " + parent.Key + " is now none"; len(lines) != 2 || lines[0] != want {
		t.Fatalf("replacement received %d text lines starting %.200q, want 2 starting %q", len(lines), feed.Text, want)
	}
	if want := "The priority of " + strings.Join(children, ", ") + " is now none"; lines[1] != want {
		t.Fatalf("replacement's second line has %d bytes starting %.200q, want %d bytes starting %.200q", len(lines[1]), lines[1], len(want), want)
	}
	for i, change := range feed.Changes {
		issue := parent.Key
		if i > 0 {
			issue = children[i-1]
		}
		if change.Kind != "level" || change.Issue != issue || change.Field != "resolved_priority" ||
			change.Before != nil || change.After == nil || *change.After != "none" {
			t.Fatalf("change %d = %+v, want %s's priority now none", i, change, issue)
		}
	}
	apitest.RequireRefused(t, readPart("successor", (len(retained)+partSize-1)/partSize*partSize), http.StatusNotFound, apicode.NotFound.V1Name())
	for _, offset := range []string{"1", "-16384", "2147483648"} {
		target := partPath(id, offset, apitest.BrokerTestProject)
		apitest.RequireRefused(t, rig.Send(t, "successor", http.MethodGet, target, nil), http.StatusBadRequest, apicode.PositionInvalid.Name())
	}
}
