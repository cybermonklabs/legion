package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BlockReadiness answers model.BlockReadiness for block blockID of document artifactID from one
// tree, so the node, the content version and the document's since cannot come from two states.
// The node keeps `invalid`, which the text routes take off. The admission follows the socket's
// reads in the socket's order (issue, retirement, document, fleet) and its one rule
// (admitsWriting), and the page's query is read by the socket's parser (schemaPageOf), so the two
// cannot disagree; a retired document is refused there before any admission, so here too. It opens
// no room, offers no preload and admits no socket. A document the socket refuses for its content
// (ErrDocOutsideSchema, ErrDocNewerContent) has no node to answer, so that is the error.
func (s *Service) BlockReadiness(ctx context.Context, artifactID, blockID, schemaVersion string, schemaCreatable *string) (model.BlockReadiness, error) {
	issue, err := s.readIssue(ctx, s.queryFrom(ctx), artifactID)
	if err != nil {
		return model.BlockReadiness{}, err
	}
	retired, err := documentRetired(ctx, s.queryFrom(ctx), artifactID)
	if err != nil {
		return model.BlockReadiness{}, err
	}
	tree, err := s.readinessTree(ctx, artifactID)
	if err != nil {
		return model.BlockReadiness{}, err
	}
	block := readinessBlock(tree, blockID)
	if block == nil {
		return model.BlockReadiness{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
	}
	node, err := block.JSON()
	if err != nil {
		return model.BlockReadiness{}, err
	}
	whole, err := tree.JSON()
	if err != nil {
		return model.BlockReadiness{}, err
	}
	sum := sha256.Sum256(whole)
	answer := model.BlockReadiness{Node: node, Document: "sha256:" + hex.EncodeToString(sum[:])}
	if pmdoc.TypeWaitsOnPerson(block.Type) {
		served, _ := servedAskTree(tree, false)
		entries, err := s.textAsks(ctx, artifactID, served)
		if err != nil {
			return model.BlockReadiness{}, err
		}
		for index := range entries {
			if entries[index].BlockID == blockID {
				answer.Ask = &entries[index]
				break
			}
		}
	}
	if retired {
		answer.Admission = model.BlockAdmission{State: model.AdmissionRefused, Code: documentRetiredCode}
		return answer, nil
	}
	fleet, err := readSchemaFleet(ctx, s.queryFrom(ctx))
	if err != nil {
		return model.BlockReadiness{}, err
	}
	open := issue.open
	if state := s.lockExistingState(artifactID); state != nil {
		failed := state.failed
		open = state.issueOpenLocked(issue)
		s.unlockState(artifactID, state)
		if failed != nil {
			return model.BlockReadiness{}, fmt.Errorf("%w: %w", ErrServiceUnavailable, failed)
		}
	}
	page := url.Values{"schema_version": {schemaVersion}}
	if schemaCreatable != nil {
		page.Set("schema_creatable", *schemaCreatable)
	}
	answer.Admission.State = model.AdmissionReadOnly
	if admitsWriting(open, fleet, schemaPageOf(page), pmdoc.DocumentSince(tree)) {
		answer.Admission.State = model.AdmissionWritable
	}
	return answer, nil
}

// readinessTree is the tree of artifactID the text routes read (readDocumentForAsks), which
// refuses a document outside the schema or holding an element this build does not know exactly
// as a socket's admission does (admitDocument). The read keeps a tree beside its rendering only
// for a document holding an ask block, so one holding none is read as the admission reads it
// (loadTree), with no preload offered. A document with no stored state has no tree.
func (s *Service) readinessTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	read, tree, err := s.readDocumentForAsks(ctx, artifactID)
	if err != nil || tree != nil || read == nil {
		return tree, err
	}
	if read.tree != nil {
		return read.tree, nil
	}
	tree, _, err = s.loadTree(ctx, artifactID)
	return tree, err
}

// readinessBlock is the first block of tree carrying blockID, nil where none does.
func readinessBlock(tree *pmdoc.Node, blockID string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "doc" && node.ID() == blockID {
			found = node
		}
		return found == nil
	})
	return found
}
