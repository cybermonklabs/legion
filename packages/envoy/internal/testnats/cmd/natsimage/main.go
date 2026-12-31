package main

import (
	"context"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/cmd/natsimage/helper"
)

func main() { os.Exit(helper.Run(startRelease)) }

func startRelease(ctx context.Context, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	binary, err := serverOf(args.Release)
	if err != nil {
		return helper.StartReply{}, nil, err
	}
	return startProcess(ctx, binary, args, log)
}
