package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// runProductionProof uses the isolated airlock stack to run the production shell entry point,
// including each missing-input refusal. Only this proof mode starts a Monitoring stand-in; the
// production child receives its address explicitly and starts neither a server nor a database.
func runProductionProof(ctx context.Context, w *airlockWorld) error {
	dir := filepath.Join(w.o.dir, "production-session")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(w.first.key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return err
	}
	if _, err := writeSecret(dir, "enrollment", w.first.enrollmentID); err != nil {
		return err
	}
	var mu sync.Mutex
	paged := map[string]int{}
	badRead := false
	const project, filter = "isolated-revocation-probe", `resource.type="prometheus_target"`
	monitoring := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, request *http.Request) {
		index := -1
		for i, metric := range productionMetrics {
			typeName := "prometheus.googleapis.com/" + metric.name + "/" + metric.suffix
			if request.URL.Query().Get("filter") == fmt.Sprintf("metric.type=%q AND (%s)", typeName, filter) {
				index = i
				break
			}
		}
		if index < 0 || request.Method != http.MethodGet || request.URL.Path != "/v3/projects/"+project+"/timeSeries" || request.Header.Get("Authorization") != "" {
			mu.Lock()
			badRead = true
			mu.Unlock()
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		metric := productionMetrics[index]
		// Every query has an empty first page. A client that drops nextPageToken observes no
		// points, even when this isolated instance exposes the requested metric.
		if request.URL.Query().Get("pageToken") == "" {
			_ = json.NewEncoder(rw).Encode(map[string]any{"nextPageToken": "points"})
			return
		}
		if request.URL.Query().Get("pageToken") != "points" {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		paged[metric.name]++
		mu.Unlock()
		samples, err := w.b.metric(request.Context(), metric.name)
		if err != nil {
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		var series []any
		for _, value := range samples {
			series = append(series, map[string]any{
				"metric":     map[string]any{"type": "prometheus.googleapis.com/" + metric.name + "/" + metric.suffix},
				"metricKind": metric.kind,
				"points":     []any{map[string]any{"interval": map[string]any{"endTime": time.Now().UTC().Format(time.RFC3339Nano)}, "value": map[string]any{"doubleValue": value}}},
			})
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"timeSeries": series})
	}))
	defer monitoring.Close()
	environment := make([]string, 0, len(os.Environ()))
	for _, setting := range os.Environ() {
		name, _, _ := strings.Cut(setting, "=")
		if strings.HasPrefix(name, "CIPHER_") || strings.HasPrefix(name, "BROKER_") || strings.HasPrefix(name, "REVOCATION_") {
			continue
		}
		environment = append(environment, setting)
	}
	environment = append(environment,
		"CIPHER_CHECK_API_URL="+w.b.base, "CIPHER_CHECK_PROXY_URL=http://"+w.b.proxy,
		"CIPHER_CHECK_SESSION_DIR="+dir, "CIPHER_CHECK_SECRET=GITHUB_READ",
		"CIPHER_MONITORING_PROJECT="+project, "CIPHER_MONITORING_FILTER="+filter,
		"CIPHER_MONITORING_API_URL="+monitoring.URL, "CIPHER_CHECK_GITHUB_HOST="+githubHost, "CIPHER_CHECK_GITHUB_PATH="+etagPath)
	script := os.Getenv("REVOCATION_PROBE_SCRIPT")
	if script == "" {
		return fmt.Errorf("REVOCATION_PROBE_SCRIPT is required for the production proof")
	}
	for _, absent := range productionRequired {
		child := exec.CommandContext(ctx, "bash", script, "production")
		for _, setting := range environment {
			if !strings.HasPrefix(setting, absent+"=") {
				child.Env = append(child.Env, setting)
			}
		}
		output, err := child.CombinedOutput()
		var exit int
		if e, ok := err.(*exec.ExitError); ok {
			exit = e.ExitCode()
		}
		w.rep.check("production-proof.missing-"+absent, exit == 2 && strings.Contains(string(output), absent),
			"production mode refuses the absent input with exit 2 and its name, without local fallback",
			fmt.Sprintf("without %s: exit %d; names missing input %t", absent, exit, strings.Contains(string(output), absent)), nil)
	}
	childSummary := filepath.Join(w.o.dir, "production.jsonl")
	child := exec.CommandContext(ctx, "bash", script, "production")
	child.Env = append(environment, "REVOCATION_CHECK_SUMMARY="+childSummary)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	err = child.Run()
	exit := 0
	if err != nil {
		exit = -1
		if e, ok := err.(*exec.ExitError); ok {
			exit = e.ExitCode()
		}
	}
	w.rep.check("production-proof.client", err == nil,
		"the production shell command passes against the isolated compiled broker, with every production input explicit",
		"production command exited "+strconv.Itoa(exit), nil)
	mu.Lock()
	allPaged := !badRead
	for _, metric := range productionMetrics {
		allPaged = allPaged && paged[metric.name] >= 2
	}
	mu.Unlock()
	w.rep.check("production-proof.monitoring-read", allPaged,
		"all four typed metric queries follow pagination for the initial and later point reads, carry the explicit selector and send no credential to the stand-in",
		fmt.Sprintf("every metric paged at least twice %t; invalid read %t", allPaged, badRead), nil)
	return nil
}
