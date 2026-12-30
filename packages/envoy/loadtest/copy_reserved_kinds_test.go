package main

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func init() {
	graphstore.AdmitAuthorOnly(graphstore.KindArtifact, graphstore.KindIssue)
}
