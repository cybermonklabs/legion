package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// spawns is Bazel's own record of how each spawn of one mnemonic ended in one invocation, read
// from the invocation's compact execution log through the one reader of an invocation directory
// (bep.ReadInvocation). A spawn failed where it exited nonzero or has a failure status (as
// analyze reads a test spawn), was served where a cache gave its result (cache_hit: the remote or
// the disk cache, which its runner names), and ran otherwise. A test leg reads the OciArchive
// spawn with it: a test result served from the cache does not say whether its image archive was
// built in the run or served.
func newSpawns(stdout io.Writer) *cobra.Command {
	var mnemonic string
	cmd := &cobra.Command{
		Use:   "spawns --mnemonic M DIR",
		Short: "Print whether each spawn of a mnemonic was served, ran or failed",
		Long: "DIR is one invocation's directory: a results directory, or the invocation's bep.json and execution-log.binpb.zst as Bazel left them on the runner.\n" +
			"Print one line for each spawn of mnemonic M in the compact log, in the log's order: <label> <served|ran|failed> runner=<runner> remote_cacheable=<bool>.\n" +
			"With no spawn of M, print UNKNOWN: no <M> spawn in DIR, and exit 1.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			if mnemonic == "" {
				return usageError{fmt.Errorf("--mnemonic names the spawns to read, and it is empty")}
			}
			dir := args[0]
			a, err := bep.ReadInvocation(dir)
			if err != nil {
				return fmt.Errorf("%s: %w", dir, err)
			}
			found := 0
			for i := range a.Log.Spawns {
				s := &a.Log.Spawns[i]
				if s.Mnemonic != mnemonic {
					continue
				}
				found++
				fmt.Fprintf(stdout, "%s %s runner=%s remote_cacheable=%t\n", plain(s.TargetLabel), spawnStatus(s), plain(s.Runner), s.RemoteCacheable)
			}
			if found == 0 {
				fmt.Fprintf(stdout, "UNKNOWN: no %s spawn in %s\n", plain(mnemonic), plain(dir))
				return fmt.Errorf("the compact log of %s holds no %s spawn, so it cannot say whether one was served", dir, mnemonic)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&mnemonic, "mnemonic", "", "the mnemonic of the spawns to read, such as OciArchive")
	return cmd
}

// spawnStatus is how a spawn ended: failed, served or ran.
func spawnStatus(s *execlog.Spawn) string {
	switch {
	case s.ExitCode != 0 || s.Status != "":
		return statusFailed
	case s.CacheHit:
		return statusServed
	default:
		return statusRan
	}
}
