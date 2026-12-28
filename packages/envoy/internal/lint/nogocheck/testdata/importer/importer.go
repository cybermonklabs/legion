package importer

import "github.com/sjawhar/envoy/internal/lint/nogocheck/testdata/logger"

func logWrongly() {
	logger.Logf("%d", "a string")
}
