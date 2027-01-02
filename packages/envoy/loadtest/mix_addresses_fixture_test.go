package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const (
	addressTestIssueRead = "GET /api/v1/issues/{key}"
	addressTestLegion    = "GET /api/v1/issues/{key}/legion"
	addressTestRelated   = "GET /api/v1/projects/{key}/related"
)

func newMounts() []string {
	var out []string
	for _, old := range sortedKeys(mixAddresses) {
		for _, row := range mixAddresses[old] {
			for _, address := range []string{row.To, row.Find} {
				if address != "" {
					out = append(out, mountPattern(mountOf(address)))
				}
			}
		}
	}
	return out
}

var timeInBody = regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+Z`)

func wireText(t *testing.T, req mixRequest) string {
	t.Helper()
	switch req.body.(type) {
	case mixUpload, mixHeldWrite:
		return req.method + " " + req.path
	}
	contentType, payload, err := requestPayload(req.body)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s %s %s", req.method, req.path, contentType, timeInBody.ReplaceAll(payload, []byte("TIME"))))
}
