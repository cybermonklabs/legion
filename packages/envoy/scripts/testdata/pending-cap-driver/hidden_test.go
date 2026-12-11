package pendingcap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type hiddenFixture struct {
	provider  *projectaccesstest.Server
	tokenFile string
	pod       podclient.Pod
	ids       []string
	enabled   bool
}

func (s *service) pods(t *testing.T) podclient.Pods {
	backend, _ := s.output.addresses()
	return podclient.Pods{
		T:    t,
		Base: "http://" + backend,
		Token: func(subject, podUID string) string {
			if podUID == "" {
				podUID = "pending-cap-private"
			}
			body, _ := json.Marshal(map[string]string{
				"subject":  subject,
				"audience": os.Getenv("BROKER_K8S_OIDC_AUDIENCE"),
				"pod_uid":  podUID,
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, os.Getenv("BROKER_K8S_OIDC_ISSUER")+"/_dev/mint", bytes.NewReader(body))
			if err != nil {
				t.Fatal("create local issuer request")
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal("local issuer unavailable")
			}
			defer res.Body.Close()
			var answer struct {
				Token string `json:"token"`
			}
			if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&answer) != nil || answer.Token == "" {
				t.Fatal("local issuer refused private fixture token")
			}
			return answer.Token
		},
	}
}

func (s *service) enableHidden(ctx context.Context, approver string) error {
	if s.hidden.enabled {
		return errors.New("private fixture already enabled")
	}
	if err := s.stop(ctx); err != nil {
		return err
	}
	s.hidden.provider = projectaccesstest.NewServer(
		s.t,
		map[string]projectaccesstest.Row{
			"PRIV":    {Visibility: "private", Owner: "carol@example.com"},
			"EXAMPLE": {Visibility: "public", Owner: approver},
		},
		map[string]string{approver: "full", "carol@example.com": "full"},
	)
	s.hidden.tokenFile = filepath.Join(s.t.TempDir(), "project-access-token")
	if err := os.WriteFile(s.hidden.tokenFile, []byte(s.hidden.provider.Token+"\n"), 0o600); err != nil {
		return errors.New("write private synthetic provider token")
	}
	s.hidden.enabled = true
	if err := s.start(); err != nil {
		return err
	}
	if err := s.awaitReady(ctx); err != nil {
		return err
	}
	completed := s.t.Run("hidden-signed-corpus", func(t *testing.T) {
		pods := s.pods(t)
		launcher := pods.LogIn("legion-priv", "system:serviceaccount:legion-priv:legion-priv-worker")
		pod := pods.Enroll(launcher, "pending-cap-private", "system:serviceaccount:legion-priv:legion-priv-worker")
		request := pods.Ask(pod, "DEMO_API_KEY")
		if request.RecordID == nil || request.State != "pending" {
			t.Fatal("authentic private request did not pend")
		}
		st, err := store.Open(t.Context(), s.raw)
		if err != nil {
			t.Fatal("connect private clone fixture")
		}
		defer st.Close()
		s.hidden.ids = storetest.ClonePendingRecords(t, st, *request.RecordID, 151)
		s.hidden.pod = pod
	})
	if !completed {
		return errors.New("private signed corpus did not complete")
	}
	return nil
}

func (s *service) clearHidden(ctx context.Context) error {
	if !s.hidden.enabled {
		return errors.New("private fixture not enabled")
	}
	completed := s.t.Run("hidden-authentic-cancel", func(t *testing.T) {
		conn, err := store.Open(t.Context(), s.raw)
		if err != nil {
			t.Fatal("connect private fixture teardown")
		}
		defer conn.Close()
		rows, err := conn.Pool.Query(t.Context(), `select id from requests where record_id=any($1::text[])`, s.hidden.ids)
		if err != nil {
			t.Fatal("read private request identities")
		}
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) != nil {
				rows.Close()
				t.Fatal("decode private request identity")
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil || len(ids) != len(s.hidden.ids) {
			t.Fatal("private cancellation identities incomplete")
		}
		pods := s.pods(t)
		for _, id := range ids {
			pods.Cancel(s.hidden.pod, id)
		}
	})
	if !completed {
		return errors.New("private authentic cancellation failed")
	}
	if err := s.stop(ctx); err != nil {
		return err
	}
	s.hidden.enabled = false
	if err := s.start(); err != nil {
		return err
	}
	return s.awaitReady(ctx)
}

func (s *service) hiddenEvidence() any {
	calls := 0
	if s.hidden.provider != nil {
		calls = s.hidden.provider.ProjectCalls()
	}
	return map[string]any{
		"status":        "PASS",
		"provider":      "projectaccesstest HTTP synthetic visibility facts only",
		"project_calls": calls,
		"hidden_ids":    s.hidden.ids,
	}
}

func (s *service) hiddenEnvironment(env []string) []string {
	if s.hidden.enabled {
		env = setEnv(env, "BROKER_PROJECT_ACCESS_URL", s.hidden.provider.URL)
		env = setEnv(env, "BROKER_PROJECT_ACCESS_TOKEN_FILE", s.hidden.tokenFile)
		return env
	}
	out := env[:0]
	for _, v := range env {
		if !strings.HasPrefix(v, "BROKER_PROJECT_ACCESS_URL=") && !strings.HasPrefix(v, "BROKER_PROJECT_ACCESS_TOKEN_FILE=") {
			out = append(out, v)
		}
	}
	return out
}
