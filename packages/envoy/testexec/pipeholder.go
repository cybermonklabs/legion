package testexec

import (
	"os"
	"path/filepath"
)

// PipeHolder is shell for a child that keeps its inherited output pipes open after its parent
// command exits. Run it as `sh -c <PipeHolder> sh DIR`, or inside single quotes in a script
// (`setsid sh -c '<PipeHolder>' sh DIR &`); its text holds no single quote. Its first act writes
// DIR/holding, and it waits until ReleasePipeHolder writes DIR/release or DIR is removed.
//
// The caller chooses setsid to put the child outside the command's process group, or plain sh
// to keep it in that group. This helper changes neither ownership nor the caller's cleanup order.
// Register a nonfatal cleanup before starting the command:
//
//	t.Cleanup(func() { _ = testexec.ReleasePipeHolder(dir) })
//
// That cleanup never fails the test if the directory is already gone or the child already exited.
// Removing DIR also ends the holder.
const PipeHolder = `: >"$1/holding"; while [ ! -e "$1/release" ] && [ -d "$1" ]; do sleep 0.01; done`

// PipeHolderMark is the path in dir of the mark PipeHolder writes once its shell is running.
func PipeHolderMark(dir string) string {
	return filepath.Join(dir, "holding")
}

// ReleasePipeHolder writes the empty release file the child in dir waits for, with mode 0o600.
// A test's cleanup ignores its error; a release that is part of the test checks it.
func ReleasePipeHolder(dir string) error {
	return os.WriteFile(filepath.Join(dir, "release"), nil, 0o600)
}
