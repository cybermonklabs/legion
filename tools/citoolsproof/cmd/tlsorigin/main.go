// Command tlsorigin serves the TLS case of .github/scripts/ci-tools.test.sh: a token service, a
// registry and a store, each an HTTPS origin of its own on 127.0.0.1, and a plain-HTTP origin the
// store redirects to, so the fetch helper's token, registry and store requests reach three
// origins and a protocol downgrade has somewhere to go.
//
//	tlsorigin <state-directory> <body-file>
//
// The token service answers /redirect with a 302 to the store's /token and every other request
// with the token fixture-token. The registry answers every request with a 307 to the store's
// /blob, or to the address the file redirect-target of the state directory holds, read at each
// request. The store answers /downgrade with a 307 to the plain-HTTP origin's /blob, a request
// that carries an X-Curlrc-Control header with 418, and every other request with the bytes of
// <body-file>, as the plain-HTTP origin does; a HEAD gets the length alone.
//
// Each origin appends one JSON line per request to <origin>.jsonl in the state directory, the
// origin being token, registry, store or downgrade: the method, the path, the X-Curlrc-Control
// header, and the Authorization header as none, expected-bearer (Bearer fixture-token) or other.
// The three HTTPS origins share one test certificate. Once every origin listens, ca.pem in the
// state directory holds that certificate and endpoints.json the three HTTPS origins' addresses,
// written whole, so a reader that finds endpoints.json finds ca.pem too. SIGTERM or an interrupt
// stops every origin.
package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
)

func main() {
	if err := tlsRun(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func tlsRun() error {
	if len(os.Args) != 3 {
		return errors.New("usage: tlsorigin <state-directory> <body-file>")
	}
	root := os.Args[1]
	body, err := os.ReadFile(os.Args[2])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	var mu sync.Mutex
	record := func(origin string, r *http.Request) error {
		mu.Lock()
		defer mu.Unlock()
		file, err := os.OpenFile(filepath.Join(root, origin+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		auth := "other"
		switch r.Header.Get("Authorization") {
		case "":
			auth = "none"
		case "Bearer fixture-token":
			auth = "expected-bearer"
		}
		writeErr := json.NewEncoder(file).Encode(map[string]string{
			"method": r.Method, "path": r.URL.Path, "authorization": auth,
			"curlrc_header": r.Header.Get("X-Curlrc-Control"),
		})
		if err := file.Close(); writeErr == nil {
			writeErr = err
		}
		return writeErr
	}
	// handler records each request before it answers; a request it could not record is answered
	// 500, so a missing line is never an answered request.
	handler := func(origin string, answer http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := record(origin, r); err != nil {
				log.Printf("%s: %v", origin, err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			answer(w, r)
		})
	}
	serveBody := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}
	downgrade := httptest.NewServer(handler("downgrade", serveBody))
	defer downgrade.Close()
	store := httptest.NewTLSServer(handler("store", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/downgrade" {
			http.Redirect(w, r, downgrade.URL+"/blob", http.StatusTemporaryRedirect)
			return
		}
		if r.Header.Get("X-Curlrc-Control") != "" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		serveBody(w, r)
	}))
	defer store.Close()
	registry := httptest.NewTLSServer(handler("registry", func(w http.ResponseWriter, r *http.Request) {
		target := store.URL + "/blob"
		if override, err := os.ReadFile(filepath.Join(root, "redirect-target")); err == nil {
			target = string(override)
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	}))
	defer registry.Close()
	token := httptest.NewTLSServer(handler("token", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, store.URL+"/token", http.StatusFound)
			return
		}
		_, _ = fmt.Fprintln(w, `{"token":"fixture-token"}`)
	}))
	defer token.Close()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: store.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(root, "ca.pem"), certificate, 0o600); err != nil {
		return err
	}
	endpoints, err := json.Marshal(map[string]string{"token": token.URL, "registry": registry.URL, "store": store.URL})
	if err != nil {
		return err
	}
	if err := tlsWriteWhole(filepath.Join(root, "endpoints.json"), endpoints); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

// tlsWriteWhole writes data to a temporary file beside path and renames it there, so a reader
// sees either no file at path or all of it.
func tlsWriteWhole(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".tlsorigin-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}
