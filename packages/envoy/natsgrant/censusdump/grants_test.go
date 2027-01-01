package censusdump_test

import (
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func censusStoreWords() []string {
	return natslayout.StoreAccountWords()
}

func censusGrants() (map[string]natsgrant.Permissions, error) {
	return natsgrant.Grants("ses_census", []string{censusMachine}, []string{censusProject}, censusStoreWords(), "system:serviceaccount:census:daemon")
}
