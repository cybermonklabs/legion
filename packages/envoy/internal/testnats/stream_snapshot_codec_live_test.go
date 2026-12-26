//go:build natslive

package testnats

import (
	"bytes"
	"testing"
)

func TestStreamSnapshotCodecRestoresAStoredMessage(t *testing.T) {
	const stream = "RESTORE_CODEC"
	conn, js, original := snapshotForRestore(t, stream)
	var transfer bytes.Buffer
	if err := WriteStreamSnapshot(&transfer, original); err != nil {
		t.Fatal(err)
	}
	decoded, err := ReadStreamSnapshot(&transfer)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(stream); err != nil {
		t.Fatal(err)
	}
	if err := RestoreStream(Context(t), conn, stream, decoded); err != nil {
		t.Fatal(err)
	}
	message, err := js.GetMsg(stream, 41)
	if err != nil {
		t.Fatal(err)
	}
	if message.Subject != "restore.body" || message.Sequence != 41 || string(message.Data) != "the snapshotted body" {
		t.Fatalf("decoded snapshot restored %+v; want the original message at sequence 41", message)
	}
	info, err := js.StreamInfo(stream)
	if err != nil || info.State.Msgs != 1 || info.State.FirstSeq != 41 || info.State.LastSeq != 41 {
		t.Fatalf("restored state: %+v, %v; want one original message", info, err)
	}
}
