package onesource_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheComparisonNamesTheColumnsThatLeftTheGraphAndNoValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var log bytes.Buffer
	faults, err := onesource.Faults(ctx, onesource.NewLog(&log, time.Now), config)
	if err != nil || faults != 0 {
		t.Fatalf("an empty database has %d faults, %v", faults, err)
	}
	mustExec(t, conn, `insert into projects (key, name, default_assignee) values ('ONE', 'one', 'a-planted-word')`)
	mustExec(t, conn, `set session_replication_role = replica`)
	mustExec(t, conn, `insert into issues (key, project_key, number, title, rank, created_by) values ('ONE-1', 'ONE', 1, 'a-planted-word', 'a', '{"kind": "user", "id": "a-planted-word"}')`)
	mustExec(t, conn, `insert into comments (issue_key, author, body) values ('ONE-1', '{"kind": "user", "id": "a-planted-word"}', 'a-planted-word')`)
	log.Reset()
	faults, err = onesource.Faults(ctx, onesource.NewLog(&log, time.Now), config)
	if err != nil || faults == 0 {
		t.Fatalf("a comment without its node gives %d faults, %v", faults, err)
	}
	if !strings.Contains(log.String(), "has no node") || strings.Contains(log.String(), "a-planted-word") {
		t.Errorf("the log does not name the missing node, or holds a value: %s", log.String())
	}
	if rows, err := onesource.StillGoing(ctx, conn); err != nil || rows != 0 {
		t.Errorf("%d short answers, %v", rows, err)
	}
}
