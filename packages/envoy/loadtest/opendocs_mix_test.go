package main

import (
	"strings"
	"testing"
)

func TestTheOpenDocsMixFileHoldsTheReading(t *testing.T) {
	mix, err := openDocsReadMix("open-docs-2026-11-30.json")
	if err != nil {
		t.Fatalf("read committed reading file: %v", err)
	}
	if strings.Contains(mix.Source.Query, "projects/") || strings.Contains(mix.Source.Query, "/views/") || strings.Contains(mix.Source.Query, "/buckets/") {
		t.Errorf("source.query = %q must not name a project, bucket or view", mix.Source.Query)
	}
	if !strings.Contains(mix.Source.ViewAfter30Days, "projects/<project>/locations/global/buckets/<bucket>/views/<view>") {
		t.Errorf("source.view_after_30_days = %q must use placeholders only", mix.Source.ViewAfter30Days)
	}
	if strings.Contains(mix.Source.Log, "/views/") || strings.Contains(mix.Source.Log, "projects/") {
		t.Errorf("source.log = %q must not name a project or view", mix.Source.Log)
	}
}
