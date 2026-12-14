// Package admin serves the processor's operator requests on loopback alone. It owns no NATS
// consumer and no GitHub credential: the processor reads held records and calls through Cipher.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/held"
)

// RecordWriteTimeout bounds writing and flushing each held record, not the
// duration of the complete listing.
const RecordWriteTimeout = 30 * time.Second

// Processor is the three operations the admin port exposes.
type Processor interface {
	VisitHeldRecords(context.Context, func(held.Record) error) error
	HookDeliveries(context.Context, string, url.Values) (*http.Response, error)
	ArmFault(context.Context, string, string) error
}

// Server serves one loopback listener. Open refuses wildcard, non-loopback and unresolved hosts.
type Server struct {
	http               *http.Server
	processor          Processor
	listener           net.Listener
	errors             chan error
	clock              clock.Clock
	recordWriteTimeout time.Duration
}

func NewServer(listen string, processor Processor) *Server {
	s := &Server{
		processor: processor, errors: make(chan error, 1),
		clock: clock.Real(), recordWriteTimeout: RecordWriteTimeout,
	}
	s.http = &http.Server{
		Addr:              listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       time.Minute,
	}
	return s
}

func (s *Server) Open() error {
	host, port, err := net.SplitHostPort(s.http.Addr)
	if err != nil {
		return fmt.Errorf("intake admin: want a loopback host:port: %w", err)
	}
	// Never resolve localhost through DNS or /etc/hosts: the actual bind must remain loopback.
	if host == "localhost" {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("intake admin: the listen address must be loopback")
	}
	if s.processor == nil {
		return errors.New("intake admin: no processor")
	}
	s.listener, err = net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	go func() {
		defer close(s.errors)
		if err := s.http.Serve(s.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.errors <- err
		}
	}()
	return nil
}

func (s *Server) Addr() net.Addr       { return s.listener.Addr() }
func (s *Server) Errors() <-chan error { return s.errors }

// Stop shuts the HTTP server down gracefully, then closes the listener Open bound: Shutdown closes
// only listeners whose Serve has registered, and Open's Serve goroutine may not have run yet. The
// listener a registered Serve already closed answers net.ErrClosed, which is no failure.
func (s *Server) Stop(ctx context.Context) error {
	err := s.http.Shutdown(ctx)
	if s.listener != nil {
		if closeErr := s.listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			err = errors.Join(err, closeErr)
		}
	}
	return err
}

// Handler makes exactly one upstream request for a listed hook, without following its Link or
// redirect. GitHub's status, every body byte and every Link value are returned unchanged.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/held", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		rc := http.NewResponseController(w)
		started := false
		write := func(prefix string, record []byte) error {
			if err := s.setWriteDeadline(rc); err != nil {
				return err
			}
			if !started {
				w.Header().Set("Content-Type", "application/json")
				started = true
			}
			if _, err := io.WriteString(w, prefix); err != nil {
				return err
			}
			if len(record) > 0 {
				if _, err := w.Write(record); err != nil {
					return err
				}
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return err
			}
			return nil
		}
		err := s.processor.VisitHeldRecords(ctx, func(record held.Record) error {
			data, err := json.Marshal(record)
			if err != nil {
				return err
			}
			prefix := "["
			if started {
				prefix = ","
			}
			return write(prefix, data)
		})
		if err != nil {
			if !started {
				http.Error(w, "could not read held records", http.StatusServiceUnavailable)
			}
			return
		}
		ending := "]\n"
		if !started {
			ending = "[]\n"
		}
		_ = write(ending, nil)
	})
	mux.HandleFunc("GET /admin/hooks/{hook}/deliveries", func(w http.ResponseWriter, r *http.Request) {
		if err := s.setWriteDeadline(http.NewResponseController(w)); err != nil {
			http.Error(w, "could not write response", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		answer, err := s.processor.HookDeliveries(ctx, r.PathValue("hook"), r.URL.Query())
		if errors.Is(err, ErrUnlistedHook) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "could not read the hook's delivery page", http.StatusServiceUnavailable)
			return
		}
		defer answer.Body.Close()
		for _, name := range []string{"Link", "Content-Type"} {
			for _, value := range answer.Header.Values(name) {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(answer.StatusCode)
		_, _ = io.Copy(w, answer.Body)
	})
	mux.HandleFunc("POST /admin/fault", func(w http.ResponseWriter, r *http.Request) {
		if err := s.setWriteDeadline(http.NewResponseController(w)); err != nil {
			http.Error(w, "could not write response", http.StatusServiceUnavailable)
			return
		}
		var target struct {
			Repository string `json:"repository"`
			SHA        string `json:"sha"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&target); err != nil {
			http.Error(w, "want one JSON object with repository and sha", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "want one JSON object", http.StatusBadRequest)
			return
		}
		if err := s.processor.ArmFault(r.Context(), target.Repository, target.SHA); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (s *Server) setWriteDeadline(rc *http.ResponseController) error {
	err := rc.SetWriteDeadline(s.clock.Now().Add(s.recordWriteTimeout))
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

// ErrUnlistedHook distinguishes a hook outside the configured list from an unavailable grant.
var ErrUnlistedHook = errors.New("intake admin: hook is not on the hook list")
