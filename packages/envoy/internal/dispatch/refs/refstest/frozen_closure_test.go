package refstest

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

// TestTheFrozenClosureStatementsAreMainsAt2847aebb holds each frozen statement of refs.Closure to
// the digest of the text main 2847aebb64af rendered, so an edit of a file, which would move the
// oracle with the code it judges, fails here.
func TestTheFrozenClosureStatementsAreMainsAt2847aebb(t *testing.T) {
	t.Parallel()
	frozen := Main2847aebbClosure(t)
	for _, statement := range []struct{ name, text, digest string }{
		{"out", frozen.Out, "5ad5016c6e3a0c826dd922b656dcbf75d2ea7094fd84dc345215d3c3422505e7"},
		{"in", frozen.In, "24bb27346fbbd99c152177a35097c17cebb746ed7dbe26d7fdbcd1cf7b552ad1"},
		{"load-artifact-one", frozen.ArtifactOne, "e76bfb16580bf369688bb15bf0bde2cffb2c74d128dac42c841b76612483bb52"},
		{"load-artifact-many", frozen.ArtifactMany, "dcedbe34695fbe44230ed68267e2d5f31318b676397d6453a34afa08a6c63efe"},
		{"load-issue", frozen.Issue, "21ef014d53c04931361cab9188c5f5e52b58a0b81e6bce6ec652fb945e670a72"},
		{"load-comment", frozen.Comment, "79b1357b7e4ab816b85e97795a3265a860976eded2f865a45c1319eeed8b330d"},
		{"load-message", frozen.Message, "9b1f0ff7635a03ea9a9c59cd38ceb8f0cb000000c3fadd37ab7531efcd7a9879"},
		{"load-ask", frozen.Ask, "8c75f10fb60a697e990acb378e975f4033e165f28d6325b8a74da29697b5f892"},
		{"load-block-one", frozen.BlockOne, "81a50ca63bca05bc9a1ea31079a4f4947d72acc23640f2015b942ebcf59ab524"},
		{"load-block-kept", frozen.BlockKept, "1d19e25fd1ba9ad5c79dcfcd347aa28928d6be212cb5d8959e3f2092c7f52ebe"},
		{"load-block-described", frozen.BlockDescribed, "6907151b3492052b5617a3ecbe312c9ef8c7f9c121019800f42bc2c477f22846"},
	} {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(statement.text))); got != statement.digest {
			t.Errorf("the frozen %s statement's digest is %s, want %s", statement.name, got, statement.digest)
		}
	}
}
