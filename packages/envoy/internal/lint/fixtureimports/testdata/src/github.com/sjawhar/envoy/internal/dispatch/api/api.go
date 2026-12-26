package api

import (
	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist/issuestore/sub"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist/issuestore/types"
)

func Serve() {
	sub.Rows()
	_ = types.Row{}
	eval.WriteSeed()
}
