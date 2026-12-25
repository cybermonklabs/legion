package jetstream

import "context"

type RawStreamMsg struct {
	Subject  string
	Sequence uint64
}

type apiMsgGetRequest struct {
	Seq     uint64
	NextFor string
}

type GetMsgOpt func(*apiMsgGetRequest) error

func WithGetMsgSubject(subject string) GetMsgOpt {
	return func(req *apiMsgGetRequest) error {
		req.NextFor = subject
		return nil
	}
}

type Stream interface {
	GetMsg(ctx context.Context, seq uint64, opts ...GetMsgOpt) (*RawStreamMsg, error)
	GetLastMsgForSubject(ctx context.Context, subject string) (*RawStreamMsg, error)
}
