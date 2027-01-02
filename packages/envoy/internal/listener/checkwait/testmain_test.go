package checkwait

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/answer/answertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return answertest.Run(func() int { return testwait.Run(m) }) }))
}
