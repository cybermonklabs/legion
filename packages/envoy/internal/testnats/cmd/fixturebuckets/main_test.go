package main

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func noFixtureEnv(string) string { return "" }

func TestFixturebucketsProvisionsPrivateProjectsOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"-url", uri}, &out, noFixtureEnv); err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo("KV_envoy_private_projects"); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("unrequested bucket: %v, want stream not found", err)
	}
	if err := run([]string{"-url", uri, "-private-projects"}, &out, noFixtureEnv); err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_envoy_private_projects")
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.Replicas != 1 || info.Config.Storage != natsgo.FileStorage || info.Config.MaxMsgsPerSubject != 1 || info.Config.MaxAge != 0 {
		t.Fatalf("private-projects stream configuration: %+v", info.Config)
	}
	t.Run("both", func(t *testing.T) {
		t.Parallel()
		_, uri := testnats.Start(t)
		err := run([]string{"-url", uri, "-private-projects", "-private-projects-synced"}, io.Discard, noFixtureEnv)
		if err == nil || !strings.Contains(err.Error(), "two states of one bucket") {
			t.Fatalf("fixturebuckets answered %v for both private-projects flags, want a refusal", err)
		}
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.StreamInfo(bustest.MarkerStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("the refused fixture provisioned the server (%s read: %v)", bustest.MarkerStream, err)
		}
	})
}

func TestFixturebucketsGivesAnAlreadyMarkedServerTheSyncedBucketItAsksFor(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	if err := run([]string{"-url", uri}, io.Discard, noFixtureEnv); err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo(bustest.MarkerStream); err != nil {
		t.Fatalf("UNKNOWN: the first run left no %s, so the second run tests nothing: %v", bustest.MarkerStream, err)
	}
	if _, err := js.StreamInfo("KV_envoy_private_projects"); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("UNKNOWN: the first run made the private-projects bucket (%v), so the second run tests nothing", err)
	}
	if err := run([]string{"-url", uri, "-private-projects-synced"}, io.Discard, noFixtureEnv); err != nil {
		t.Fatal(err)
	}
	bucket, err := js.KeyValue("envoy_private_projects")
	if err != nil {
		t.Fatalf("a -private-projects-synced run on a marked server left no private-projects bucket: %v", err)
	}
	if _, err := bucket.Get("synced"); err != nil {
		t.Fatalf("a -private-projects-synced run on a marked server left no synced marker: %v", err)
	}
}

func TestFixturebucketsProvisionsBothPrivateCIStreamsOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	streams := []struct {
		name, subject string
		age           time.Duration
	}{
		{"ENVOY_CI_COPIES", "envoy.ci.copies.>", 12 * time.Hour},
		{"ENVOY_CI_RECEIPTS", "envoy.ci.receipts.>", 72 * time.Hour},
	}
	if err := run([]string{"-url", uri}, io.Discard, noFixtureEnv); err != nil {
		t.Fatal(err)
	}
	for _, stream := range streams {
		if _, err := js.StreamInfo(stream.name); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("unrequested %s must not exist: %v", stream.name, err)
		}
	}
	if err := run([]string{"-url", uri, "-ci-evidence"}, io.Discard, noFixtureEnv); err != nil {
		t.Fatal(err)
	}
	for _, stream := range streams {
		info, err := js.StreamInfo(stream.name)
		if err != nil {
			t.Fatal(err)
		}
		cfg := info.Config
		if len(cfg.Subjects) != 1 || cfg.Subjects[0] != stream.subject || cfg.MaxAge != stream.age ||
			cfg.Replicas != 1 || cfg.Storage != natsgo.FileStorage || cfg.Discard != natsgo.DiscardNew || !cfg.DenyDelete || cfg.AllowMsgTTL {
			t.Fatalf("%s has the wrong routing or retention: %+v", stream.name, cfg)
		}
	}
}

func TestFixturebucketsFinishesThePrivateProjectsListOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		flag     string
		finished bool
	}{
		{"-private-projects", false},
		{"-private-projects-synced", true},
	} {
		t.Run(row.flag, func(t *testing.T) {
			_, uri := testnats.Start(t)
			if err := run([]string{"-url", uri, row.flag}, io.Discard, noFixtureEnv); err != nil {
				t.Fatal(err)
			}
			client := bustest.HeldClient(t, uri)
			kv, err := bus.OpenKeyValue(testnats.Context(t), client.Connection(), client.JS(), bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatalf("open the bucket as the listener opens it: %v", err)
			}
			held, err := kv.HeldEntries(testnats.Context(t), ">")
			if err != nil {
				t.Fatalf("list the bucket as the listener lists it: %v", err)
			}
			finished := false
			for _, entry := range held.Entries {
				if entry.Key() != bus.PrivateProjectsSyncedKey {
					t.Errorf("the list names %s, want no private project", entry.Key())
					continue
				}
				finished = true
				if _, err := time.Parse(time.RFC3339Nano, string(entry.Value())); err != nil {
					t.Errorf("the completion marker holds no time as Dispatch stores it: %v", err)
				}
			}
			if finished != row.finished {
				t.Fatalf("the listener reads the list as finished: %t, want %t", finished, row.finished)
			}
			if !row.finished {
				return
			}
			// Dispatch's writer stores the marker once and leaves an unchanged list as it is, so a
			// second run on the provisioned server does not move it. A hand-written put would.
			js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatal(err)
			}
			marker, err := bucket.Get(bus.PrivateProjectsSyncedKey)
			if err != nil {
				t.Fatal(err)
			}
			if err := run([]string{"-url", uri, row.flag}, io.Discard, noFixtureEnv); err != nil {
				t.Fatalf("a second run on the provisioned server: %v", err)
			}
			again, err := bucket.Get(bus.PrivateProjectsSyncedKey)
			if err != nil {
				t.Fatal(err)
			}
			if again.Revision() != marker.Revision() {
				t.Fatalf("a second run moved the completion marker from revision %d to %d; Dispatch's writer moves it only for a changed list", marker.Revision(), again.Revision())
			}
		})
	}
}

func withPassword(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	parsed.User = url.UserPassword("user", "s3cret")
	return parsed.String()
}

func withToken(hostPort, token string) string {
	return (&url.URL{Scheme: "nats", User: url.User(token), Host: hostPort}).String()
}

// If this test fails because it is brittle, delete it.
func TestFixturebucketsRefusesAListOfServers(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	own := strings.TrimPrefix(uri, "nats://")
	list := withToken(own, "x") + "," + strings.TrimPrefix(withToken(own, "y"), "nats://")
	var out bytes.Buffer
	err := run([]string{"-url", list}, &out, noFixtureEnv)
	const want = "names a list of servers"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("fixturebuckets answered %v and printed %q for a list of servers, want a refusal that %s", err, out.String(), want)
	}
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, jsErr := conn.JetStream()
	if jsErr != nil {
		t.Fatalf("jetstream: %v", jsErr)
	}
	if _, err := js.StreamInfo(bustest.MarkerStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the list's loopback server holds %s (read: %v): the refused fixture provisioned it", bustest.MarkerStream, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestFixturebucketsNamesItsServerWithoutTheURLsUserInfo(t *testing.T) {
	t.Parallel()
	rest := []string{"s3cret", "user", "nats://", "/a/path", "q=1", "frag", "db.example"}
	held := func(message string) []string {
		var found []string
		for _, part := range rest {
			if strings.Contains(message, part) {
				found = append(found, part)
			}
		}
		return found
	}
	t.Run("a server it provisions", func(t *testing.T) {
		_, uri := testnats.Start(t)
		server := strings.TrimPrefix(uri, "nats://")
		var out bytes.Buffer
		if err := run([]string{"-url", withPassword(t, uri)}, &out, noFixtureEnv); err != nil {
			t.Fatalf("provision %s: %v", server, err)
		}
		if found := held(out.String()); len(found) > 0 || !strings.Contains(out.String(), "provisioned the server at "+server+":") {
			t.Fatalf("fixturebuckets printed %q, holding %q, want the server named as %s alone", out.String(), found, server)
		}
	})
	t.Run("a URL it refuses", func(t *testing.T) {
		for _, refused := range []string{
			withPassword(t, "nats://db.example:4222/a/path?q=1#frag"),
			"nats://s3cret:4222",
			"nats://user:s3cret" + string(rune(64)) + "[::1/a/path?q=1#frag",
		} {
			var out bytes.Buffer
			err := run([]string{"-url", refused}, &out, noFixtureEnv)
			const want = "the URL names no server on this machine's loopback that fixturebuckets can read (127.0.0.1, localhost or ::1): a fixture provisions only its own server"
			if err == nil || err.Error() != want || out.Len() > 0 {
				t.Fatalf("fixturebuckets answered %v and printed %q, want the refusal %q and nothing printed", err, out.String(), want)
			}
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestFixturebucketsReadsItsServersURLFromTheEnvironment(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	config := map[string]string{"FIXTUREBUCKETS_URL": withPassword(t, uri)}
	var out bytes.Buffer
	if err := run(nil, &out, func(name string) string { return config[name] }); err != nil {
		t.Fatalf("provision the server FIXTUREBUCKETS_URL names: %v", err)
	}
	if server := strings.TrimPrefix(uri, "nats://"); !strings.Contains(out.String(), "provisioned the server at "+server+":") {
		t.Fatalf("fixturebuckets printed %q, want the server FIXTUREBUCKETS_URL names provisioned as %s", out.String(), server)
	}
}

type refusedOutput struct{}

func (refusedOutput) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestFixturebucketsReportsOutputItCannotWrite(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	if err := run([]string{"-url", uri}, refusedOutput{}, noFixtureEnv); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("provision with refused output: got %v, want %v", err, io.ErrClosedPipe)
	}
}
