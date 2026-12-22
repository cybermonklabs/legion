package receiver_test

import (
	"bytes"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	appIDHeader   = "X-GitHub-Hook-Installation-Target-ID"
	appTypeHeader = "X-GitHub-Hook-Installation-Target-Type"
)

func TestStatusReceiptsKeepBothAppsOnOneGUID(t *testing.T) {
	t.Parallel()
	for _, reversed := range []bool{false, true} {
		name := "123 first"
		if reversed {
			name = "456 first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, served := realReceiver(t, nil, intaketest.BodiesLimit(8<<20))
			const guid = "status-guid"
			apps := [...]struct{ id, token string }{
				{"123", "stat67d2334f3a3944676e4feb0a5c60"},
				{"456", "stat5de69d6f8078753f4d0963c65345"},
			}
			if reversed {
				apps[0], apps[1] = apps[1], apps[0]
			}
			first := paddedBody(delivery.InlineLimit + 1)
			second := []byte(`{"state":"success"}`)
			retry := paddedBody(delivery.InlineLimit + 2)
			send := func(id string, body []byte) {
				answer := served.serve(intaketest.GitHubRequest(t, "/webhook/github", "status", guid, body, intaketest.AppHeaders("51", id)))
				require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
			}
			send(apps[0].id, first)
			require.Len(t, rig.Objects(t), 1)
			original := rig.Objects(t)[0]
			send(apps[1].id, second)
			send(apps[0].id, retry)
			require.Equal(t, uint64(2), rig.Stored(t), "one receipt per App, even with one GUID")
			require.Equal(t, []string{original}, rig.Objects(t), "only the original object's name should remain")
			require.Equal(t, int64(1), intaketest.Count(served.registry, receiver.DeliveriesMetric, map[string]string{
				"route": "github", "hook": "51", "outcome": "duplicate",
			}))
			objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			for i, msg := range intaketest.Take(t, rig.JS, delivery.GitHub, 2) {
				d, err := delivery.Read(testnats.Context(t), msg, objects)
				require.NoError(t, err)
				require.Equal(t, guid, d.SenderID)
				require.Equal(t, "status", d.Event)
				require.Equal(t, "integration", d.TargetType)
				require.Equal(t, apps[i].id, msg.Header.Get(appIDHeader))
				require.Equal(t, "github."+apps[i].token, msg.Header.Get(nats.MsgIdHdr))
				require.Equal(t, "envoy.intake.deliveries.github."+apps[i].token+"."+d.Attempt, msg.Subject)
				if i == 0 {
					require.Equal(t, original, d.Object)
					require.Equal(t, "github."+apps[i].token+"."+d.Digest+"."+d.Attempt, d.Object)
					require.True(t, bytes.Equal(first, d.Body), "duplicate replaced the original object bytes")
				} else {
					require.Empty(t, d.Object)
					require.Equal(t, second, d.Body)
				}
			}
		})
	}
	t.Run("ordinary receipts", func(t *testing.T) {
		rig, served := realReceiver(t, nil)
		cases := [...]struct{ event, target, id string }{
			{"status", "integration", ""},
			{"status", "integration", "0123"},
			{"status", "integration", "1e3"},
			{"status", "repository", "123"},
			{"status", "organization", "123"},
			{"push", "integration", "123"},
		}
		for i, row := range cases {
			head := intaketest.AppHeaders("51", row.id)
			head[appTypeHeader] = row.target
			request := intaketest.GitHubRequest(t, "/webhook/github", row.event, "plain-"+strconv.Itoa(i), []byte(`{}`), head)
			if row.id == "" {
				request.Header.Del(appIDHeader)
			}
			require.Equal(t, http.StatusOK, served.serve(request).Code)
		}
		require.Equal(t, uint64(len(cases)), rig.Stored(t))
		for i, msg := range intaketest.Take(t, rig.JS, delivery.GitHub, len(cases)) {
			d, err := delivery.Read(testnats.Context(t), msg, nil)
			require.NoError(t, err)
			require.Equal(t, "plain-"+strconv.Itoa(i), d.SenderID)
			require.Equal(t, cases[i].event, d.Event)
			require.Equal(t, cases[i].target, d.TargetType)
			require.Equal(t, []byte(`{}`), d.Body)
			require.Empty(t, msg.Header.Values(appIDHeader))
			require.Equal(t, "github."+bus.SenderToken(d.SenderID), msg.Header.Get(nats.MsgIdHdr))
		}
	})
}

func TestStatusAppIDFitsAdmittedHeaderBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		bodySize int
		limit    int
	}{
		{"HTTP1-fresh", 512 << 10, 53_262},
		{"HTTP1-kept", (512 << 10) + 1, 57_344},
		{"HTTP2-inline", 512 << 10, (48 << 10) + 320},
		{"HTTP2-object", (512 << 10) + 1, (48 << 10) + 320},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, served := realReceiver(t, nil, intaketest.BodiesLimit(4<<20))
			at := time.Now().UTC().Truncate(time.Second).Add(123456789)
			address := serveOnReceiverServer(t, served, fixedClock{Clock: clock.Real(), at: at})
			body := paddedBody(row.bodySize)
			const hook = "7394029847409284723437384938237"
			var appID string
			if strings.HasPrefix(row.name, "HTTP1") {
				raw := func(sender, app string) []byte {
					base := rawGitHubRequest(sender, hook, body)
					head, payload, _ := bytes.Cut(base, []byte("\r\n\r\n"))
					head = bytes.Replace(head, []byte("\r\nX-GitHub-Event: e\r\nX-GitHub-Hook-Installation-Target-Type: t"),
						[]byte("\r\nX-GitHub-Event: status\r\n"+appTypeHeader+": integration"), 1)
					return append(append(head, "\r\n"+appIDHeader+": "+app+"\r\n\r\n"...), payload...)
				}
				appID = strings.Repeat("3", row.limit-(len(raw("exact", ""))-len(body)))
				below, above := raw("exact", appID), raw("above", appID+"3")
				require.Equal(t, row.limit, len(below)-len(body))
				if row.name == "HTTP1-kept" {
					primer := rawGitHubRequest("primer", "1", []byte(`{}`))
					require.Equal(t, []int{200, 431}, exchange(t, address, primer, above))
					require.Equal(t, []int{200, 200}, exchange(t, address, primer, below))
				} else {
					require.Equal(t, []int{431}, exchange(t, address, above))
					require.Equal(t, []int{200}, exchange(t, address, below))
				}
			} else {
				fields := []hpack.HeaderField{
					{Name: ":method", Value: "POST"}, {Name: ":scheme", Value: "http"},
					{Name: ":path", Value: "/webhook/github"}, {Name: ":authority", Value: "a"},
					{Name: "content-length", Value: strconv.Itoa(len(body))},
					{Name: "x-hub-signature-256", Value: intaketest.GitHubSignature(intaketest.GitHubSecret, body)},
					{Name: "x-github-delivery", Value: "exact"}, {Name: "x-github-event", Value: "status"},
					{Name: "x-github-hook-id", Value: hook}, {Name: strings.ToLower(appTypeHeader), Value: "integration"},
					{Name: strings.ToLower(appIDHeader)},
				}
				budget := row.limit
				for _, f := range fields {
					budget -= len(f.Name) + len(f.Value) + 32
				}
				appID = strings.Repeat("3", budget)
				fields[len(fields)-1].Value = appID + "3"
				require.Equal(t, "431", h2Status(t, address, fields, nil, row.limit))
				fields[len(fields)-1].Value = appID
				require.Equal(t, "200", h2Status(t, address, fields, body, row.limit))
			}
			require.Greater(t, len(appID), 20)
			count := uint64(1)
			if row.name == "HTTP1-kept" {
				count++ // One distinct primer, retried on the other connection.
			}
			require.Equal(t, count, rig.Stored(t), "only requests admitted by the transport are stored")
			msg := intaketest.Take(t, rig.JS, delivery.GitHub, int(count))[count-1]
			objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			d, err := delivery.Read(testnats.Context(t), msg, objects)
			require.NoError(t, err)
			require.Equal(t, "exact", d.SenderID)
			require.Equal(t, "status", d.Event)
			require.Equal(t, hook, d.Hook)
			require.Equal(t, "integration", d.TargetType)
			require.True(t, msg.Header.Get(appIDHeader) == appID, "stored App ID: got %d bytes, want %d", len(msg.Header.Get(appIDHeader)), len(appID))
			require.True(t, bytes.Equal(body, d.Body), "receipt body changed")
			require.Equal(t, row.bodySize > 512<<10, d.Object != "")
			block := wireHeaderBlock(msg.Header)
			t.Logf("admitted header bytes=%d App ID bytes=%d NATS header bytes=%d message bytes=%d", row.limit, len(appID), block, block+len(msg.Data))
			require.LessOrEqual(t, block, 65_535)
			require.LessOrEqual(t, block+len(msg.Data), 1<<20)
		})
	}
}

// A Transport refuses an oversized header list locally; send frames to exercise the server's 431.
func h2Status(t *testing.T, address string, fields []hpack.HeaderField, body []byte, budget int) string {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(15*time.Second)))
	_, err = conn.Write([]byte(http2.ClientPreface))
	require.NoError(t, err)
	fr := http2.NewFramer(conn, conn)
	fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	require.NoError(t, fr.WriteSettings())
	connCredit, streamCredit, headLimit := 65535, 65535, 0
	for headLimit == 0 || connCredit < len(body) {
		f, err := fr.ReadFrame()
		require.NoError(t, err)
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				if v, ok := f.Value(http2.SettingMaxHeaderListSize); ok {
					headLimit = int(v)
				}
				if v, ok := f.Value(http2.SettingInitialWindowSize); ok {
					streamCredit = int(v)
				}
				require.NoError(t, fr.WriteSettingsAck())
			}
		case *http2.WindowUpdateFrame:
			require.Zero(t, f.StreamID)
			connCredit += int(f.Increment)
		}
	}
	require.Equal(t, budget, headLimit)
	require.GreaterOrEqual(t, streamCredit, len(body))
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, f := range fields {
		require.NoError(t, encoder.WriteField(f))
	}
	const maxFrame = 16 << 10
	first := block.Next(maxFrame)
	require.NoError(t, fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: first, EndHeaders: block.Len() == 0}))
	for block.Len() > 0 {
		fragment := block.Next(maxFrame)
		require.NoError(t, fr.WriteContinuation(1, block.Len() == 0, fragment))
	}
	for len(body) > 0 {
		n := min(len(body), maxFrame)
		require.NoError(t, fr.WriteData(1, n == len(body), body[:n]))
		body = body[n:]
	}
	for {
		f, err := fr.ReadFrame()
		require.NoError(t, err)
		switch f := f.(type) {
		case *http2.MetaHeadersFrame:
			require.Equal(t, uint32(1), f.StreamID)
			return f.PseudoValue("status")
		case *http2.GoAwayFrame, *http2.RSTStreamFrame:
			t.Fatalf("native HTTP/2 stream ended before response headers: %v", f)
		}
	}
}
