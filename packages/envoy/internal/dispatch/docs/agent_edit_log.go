package docs

import (
	"context"
	"strings"
)

func (w *liveWrite) startAgentEdit() {
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
	w.wholeWork, w.wholeCauses, w.forkTreeReads = 0, nil, 0
}

func noteAgentEdit(ctx context.Context, artifactID string) {
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		write.agentEdit = true
	}
}

func (s *Service) logAgentEdit(write *liveWrite) {
	if !write.agentEdit {
		return
	}
	write.agentEdit = false
	path := "warm"
	if write.cold {
		path = "cold"
	}
	write.scope.mu.Lock()
	defer write.scope.mu.Unlock()
	fields := []any{"room", write.artifactID, "path", path, "whole_renders", write.wholeWork, "fork_reads", write.forkTreeReads}
	if len(write.wholeCauses) > 0 {
		fields = append(fields, "whole_causes", strings.Join(write.wholeCauses, ","))
	}
	s.log().Info("dispatch: agent edit", fields...)
}
