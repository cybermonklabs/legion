package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (ws *mixEditWalks) storedTree(ctx context.Context, id string) (pmdoc.ValidDocument, error) {
	loaded, err := ws.documentsStore.LoadDocument(ctx, id)
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	if loaded.Doc == nil {
		return pmdoc.ValidDocument{}, errors.New("the edit's document has no stored tree")
	}
	return pmdoc.ReadUnshared(loaded.Doc.GetXmlFragment("prosemirror"))
}

func (ws *mixEditWalks) storedToken(ctx context.Context, id string) (string, error) {
	tree, err := ws.storedTree(ctx, id)
	if errors.Is(err, pmdoc.ErrSchema) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	encoded, err := tree.TokenJSON(nil)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func refusedToken(res callResult) string {
	var refused struct {
		Current struct {
			Document string `json:"document"`
		} `json:"current"`
	}
	if res.code != "PRECONDITION_FAILED" || json.Unmarshal(res.body, &refused) != nil {
		return ""
	}
	return refused.Current.Document
}
