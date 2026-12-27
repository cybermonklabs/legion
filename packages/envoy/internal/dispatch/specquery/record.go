package specquery

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

const Definition = graphstore.SpecDefinition

func Record(q Query) []byte { return graphstore.SpecRecord(q) }
func Digest(record []byte) string { return graphstore.SpecDigest(record) }
