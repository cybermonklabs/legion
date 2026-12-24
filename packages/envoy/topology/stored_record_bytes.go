package topology

// StoredRecordBytes is the bytes a stream's stored bytes count for one message whose subject,
// header block and data are subject, header and data bytes long, header 0 for a message with no
// header: nats-server's file store keeps it as one record of its length, sequence, time and
// subject length, the subject, the header block's length where it has one, the block, the data and
// a hash (fileStoreMsgSizeRaw, nats-server v2.15.4). A header block counts as the stream stores
// it: NATS/1.0 and CRLF, a line and CRLF for each value, and a CRLF.
func StoredRecordBytes(subject, header, data int) int {
	if header == 0 {
		return 22 + subject + data + 8
	}
	return 22 + subject + 4 + header + data + 8
}
