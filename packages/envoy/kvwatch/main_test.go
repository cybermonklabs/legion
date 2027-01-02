package kvwatch_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }
