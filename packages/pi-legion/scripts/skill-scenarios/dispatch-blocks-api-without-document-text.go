package api

import "github.com/cybermonklabs/legion/dispatch/internal/text"

func skillScenariosDocumentText(content []byte, _ bool) (inHandler bool, refusal error) {
	return len(content) > maxDocumentMarkdownBytes || !text.StorableBytes(content), nil
}
