package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"
)

// ColdLoadForTest is the load a cold write makes of artifactID's stored history, the calls coldFork
// makes: the service's persistence read (Load) and the decode of what it read under a client of its
// own (buildFork). BenchmarkAgentEditRoute measures it as its load arm, which a package outside docs
// reaches through this method alone.
func (s *Service) ColdLoadForTest(ctx context.Context, artifactID string) (*crdt.Doc, error) {
	loaded, err := s.persistence.Load(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	return buildFork(crdt.NewClientID(), loaded.Update)
}

// ColdLoadRenderingForTest is the one render a cold write's load makes of fork, the document that
// load decoded of artifactID: loadRendering itself, on a cold write of fork, reading the rendering's
// stored totals in ctx's joined transaction as the write reads them. It answers the rendering's
// markdown. BenchmarkAgentEdit and BenchmarkAgentEditRoute measure it as their render arm, so the
// arm makes the cold edit's own calls. A ctx joined to no transaction, which would leave the totals
// unread, and a document loadRendering renders none of are errors.
func (s *Service) ColdLoadRenderingForTest(ctx context.Context, artifactID string, fork *crdt.Doc) (string, error) {
	if _, joined := txFromContext(ctx); !joined {
		return "", errUnjoined
	}
	write := s.newLiveWrite(artifactID, operationSchema(ctx))
	write.takeCold(fork)
	rendering, err := s.loadRendering(ctx, write)
	if err != nil {
		return "", err
	}
	if rendering == nil {
		return "", errors.New("docs: the cold load rendered no layout of the document")
	}
	return rendering.markdown, nil
}
