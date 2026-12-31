package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func runValuesKept(args []string) error {
	fs := newCommandFlagSet("values-kept", onesource.KeptSynopsis, onesource.KeptHelp)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	names := onesource.NamesOf(struct {
		Comment displaymodel.ShapedComment `json:"comment"`
		Ask     displaymodel.ShapedAsk     `json:"ask"`
		displaymodel.AskThread
	}{}, goingrun.Run{})
	return onesource.RunKept(ctx, fs, parseCommandFlags, names, args, os.Stdout)
}
