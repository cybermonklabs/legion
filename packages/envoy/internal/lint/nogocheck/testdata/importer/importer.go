package importer

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/lint/nogocheck/testdata/logger"
)

func logWrongly() {
	fmt.Printf("%d", "a string")
	logger.Logf("%d", "a string")
}
