package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"

func skillScenariosDocumentText(content []byte, _ bool) (inHandler bool, refusal error) {
	return len(content) > maxDocumentMarkdownBytes || !text.StorableBytes(content), nil
}
