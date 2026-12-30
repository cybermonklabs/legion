package session

import (
	"encoding/json"
	"testing"
)

func TestOldRegistrationCannotRetainACleanTranscriptDeclaration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct { at int64; want bool }{{10,true},{9,false},{0,false}} {
		body, err := json.Marshal(SessionEntry{SessionID:"session",MachineID:"listener",UpdatedAt:10,Projects:[]string{},TranscriptSources:json.RawMessage(`{"kind":"none"}`),TranscriptSourcesAt:row.at})
		if err != nil { t.Fatal(err) }
		entry, err := DecodeEntry("session",body)
		if err != nil { t.Fatal(err) }
		if (len(entry.TranscriptSources)>0)!=row.want { t.Fatalf("timestamp=%d retained=%s, want retained=%t",row.at,entry.TranscriptSources,row.want) }
	}
}
