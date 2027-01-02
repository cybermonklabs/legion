package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations/conversationhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func buildConversations(core.Deps) Built {
	var server *conversations.Server
	return Built{
		Operations: conversationhandlers.Bindings(func() conversationhandlers.Server { return server }),
		Background: func(background *api.Background) { server = &conversations.Server{Server: background.Server} },
	}
}
