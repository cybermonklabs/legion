package main

import (
	"os"

	"github.com/sjawhar/envoy/internal/testnats/cmd/natsimage/helper"
)

func main() { os.Exit(helper.Run(startRelease)) }
