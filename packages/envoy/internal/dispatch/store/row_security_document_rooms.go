package store

import "strings"

const documentRoomState = "doc_room_state"

// RowSecurityDocumentRoomsSQL renders the stamp of doc_room_state and the function that passes a document's keys on to it.
func RowSecurityDocumentRoomsSQL() (string, error) {
	classes := contentFinalRegistry()
	stamp, err := classes.stampSQL(documentRoomState)
	if err != nil {
		return "", err
	}
	propagation, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	if err != nil {
		return "", err
	}
	passes, _, _ := strings.Cut(propagation, "create or replace trigger ")
	return stamp + passes, nil
}
