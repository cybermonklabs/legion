package receiver_test

import (
	"bytes"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
)

const (
	appIDHeader   = "X-GitHub-Hook-Installation-Target-ID"
	appTypeHeader = "X-GitHub-Hook-Installation-Target-Type"
)

func TestStatusAppIDFitsAdmittedHeaderBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		bodySize int
		limit    int
	}{
		{"HTTP1-fresh", 512 << 10, 53_262},
		{"HTTP1-kept", (512 << 10) + 1, 57_344},
		{"HTTP2-small", 512 << 10, (48 << 10) + 320},
		{"HTTP2-large", (512 << 10) + 1, (48 << 10) + 320},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			served := newRouteRig(t, nil)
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
			count := 1
			if row.name == "HTTP1-kept" {
				count += 2
			}
			messages := served.store.Calls()
			require.Len(t, messages, count, "only requests admitted by the transport are stored")
			d, err := delivery.Read(messages[count-1])
			require.NoError(t, err)
			require.Equal(t, "exact", d.ID())
			require.Equal(t, "status", d.Event())
			require.Equal(t, hook, d.Header.Get("X-GitHub-Hook-ID"))
			require.Equal(t, "integration", d.Header.Get(appTypeHeader))
			require.Equal(t, appID, d.Header.Get(appIDHeader), "stored App ID")
			require.Equal(t, body, d.Body)
		})
	}
}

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
