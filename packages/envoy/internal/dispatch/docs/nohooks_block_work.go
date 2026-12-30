//go:build !testhooks

package docs

type blockWorkRecorder struct{}

func (*blockWorkRecorder) readBlock(string) {}

func (*blockWorkRecorder) copiedBlock(string) {}

func (*blockWorkRecorder) renderedBlock(string, string) {}

func (*blockWorkRecorder) renderedReadBack(string) {}

func (*blockWorkRecorder) wholeDocument(string, string) {}

func (*blockWorkRecorder) streamedPass(string) {}

func (*blockWorkRecorder) loadedState(string) {}

func (*Service) blockWork() *blockWorkRecorder { return nil }

func (*Service) startBlockWork() {}

type shadowMeasureCounts struct{}

func (*shadowMeasureCounts) took(string) {}
