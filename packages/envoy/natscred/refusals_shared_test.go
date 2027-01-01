package natscred_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

const presentsNothing = "nothing"

type sharedRefusalCase struct {
	Name   string `json:"name"`
	Trades []struct {
		Status  int    `json:"status"`
		Problem string `json:"problem"`
		Differs string `json:"differs"`
	} `json:"trades"`
	Dials []struct {
		After    int    `json:"after"`
		Presents string `json:"presents"`
		Hub      string `json:"hub"`
	} `json:"dials"`
}

func readSharedRefusalCases(t *testing.T) []sharedRefusalCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/refusals.json")
	require.NoError(t, err)
	var file struct {
		Cases []sharedRefusalCase `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&file))
	require.NotEmpty(t, file.Cases)
	presents := regexp.MustCompile(`^(tok-\d+|` + presentsNothing + `)$`)
	for _, row := range file.Cases {
		require.NotEmpty(t, row.Dials, row.Name)
		for _, trade := range row.Trades {
			require.Contains(t, []int{0, http.StatusServiceUnavailable}, trade.Status, row.Name)
			require.Contains(t, []string{"", "try_again", "another_list"}, trade.Problem, row.Name)
			require.Equal(t, trade.Problem == "another_list", trade.Differs != "", row.Name)
			require.False(t, trade.Status != 0 && trade.Problem != "", row.Name)
		}
		for _, dial := range row.Dials {
			require.Regexp(t, presents, dial.Presents, row.Name)
			require.Contains(t, []string{"refuses", "admits", "silent"}, dial.Hub, row.Name)
			require.False(t, dial.Presents == presentsNothing && dial.Hub != "silent", row.Name)
		}
	}
	return file.Cases
}

func (c sharedRefusalCase) answers() []tradeAnswer {
	var answers []tradeAnswer
	for _, trade := range c.Trades {
		status := http.StatusOK
		if trade.Status != 0 {
			status = trade.Status
		}
		answers = append(answers, tradeAnswer{status: status, problem: trade.Problem, differs: trade.Differs})
	}
	return answers
}

func (c sharedRefusalCase) differs(token string) string {
	for n, trade := range c.Trades {
		if token == fmt.Sprintf("tok-%d", n+1) {
			return trade.Differs
		}
	}
	return ""
}

func presentedAtLogin(o *nats.Options) (string, error) {
	if _, err := o.SignatureCB([]byte("nonce")); err != nil {
		return presentsNothing, err
	}
	return o.TokenHandler(), nil
}

func TestTheRefusalCasesOfBothClients(t *testing.T) {
	t.Parallel()
	for _, row := range readSharedRefusalCases(t) {
		for _, how := range []string{"redials", "first-connection"} {
			t.Run(row.Name+"/"+how, func(t *testing.T) {
				hub := newSessionHub(t, row.answers()...)
				option, keeper := natscred.Session(hub.client)
				options := nats.GetDefaultOptions()
				require.NoError(t, option(&options))
				admitted := options.ReconnectedCB
				failed := func(err error) { options.ReconnectErrCB(nil, err) }
				if how == "first-connection" {
					admitted, failed = options.ConnectedCB, keeper.Failed
				}
				var want, presented, wantDiffers, differs []string
				for _, dial := range row.Dials {
					hub.clock.Advance(time.Duration(dial.After) * time.Second)
					token, err := presentedAtLogin(&options)
					want, presented = append(want, dial.Presents), append(presented, token)
					if err == nil {
						held, err := hub.client.Token(t.Context())
						require.NoError(t, err)
						wantDiffers, differs = append(wantDiffers, row.differs(held.AccessToken)), append(differs, held.ListDiffers)
					}
					switch {
					case err != nil:
						failed(err)
					case dial.Hub == "refuses":
						failed(nats.ErrAuthorization)
					case dial.Hub == "silent":
						failed(io.EOF)
					default:
						admitted(nil)
						admitted = options.ReconnectedCB
						failed = func(err error) { options.ReconnectErrCB(nil, err) }
					}
				}
				require.Equal(t, want, presented, "the token of each dial")
				require.Equal(t, wantDiffers, differs, "what differs, as the token of each dial says")
			})
		}
	}
}
