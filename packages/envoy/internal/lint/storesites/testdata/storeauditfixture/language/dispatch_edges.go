package language

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/promoted"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type dispatchExtra struct{}

type dispatchOwner struct{ *nats.Conn }

func (holder dispatchOwner) PublishMsg(message *nats.Msg) error {
	return holder.Conn.PublishMsg(message)
}

type dispatchGeneric[T any] struct {
	*promoted.Holder
	Value T
}

func dispatchedAnonymous(ctx context.Context, conn *nats.Conn) []string {
	var target publisher = struct {
		*promoted.Holder
		dispatchExtra
	}{Holder: promoted.NewHolder(conn)}
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := target.PublishMsg(message)
	request.Published()
	request.Returned(err)
	return []string{text(err)}
}

func dispatchedLocalFirst(conn *nats.Conn) publisher {
	type repeated struct{ *promoted.Holder }
	return repeated{promoted.NewHolder(conn)}
}

func dispatchedLocalSecond(conn *nats.Conn) publisher {
	type repeated struct{ dispatchOwner }
	return repeated{dispatchOwner{conn}}
}

func dispatchedLocal(ctx context.Context, conn *nats.Conn) []string {
	first := dispatchedLocalFirst(conn)
	second := dispatchedLocalSecond(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := first.PublishMsg(message)
	request.Published()
	request.Returned(err)
	request = siterecord.Raw(ctx, conn, message.Subject)
	other := second.PublishMsg(message)
	request.Published()
	request.Returned(other)
	return []string{text(err), text(other)}
}

func dispatchedGenericValue[T any](conn *nats.Conn, value T) publisher {
	type repeated struct {
		*promoted.Holder
		Value T
	}
	return repeated{promoted.NewHolder(conn), value}
}

func dispatchedGenericHolder(ctx context.Context, conn *nats.Conn) []string {
	var target publisher = dispatchGeneric[int]{Holder: promoted.NewHolder(conn)}
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := target.PublishMsg(message)
	request.Published()
	request.Returned(err)
	target = dispatchedGenericValue(conn, "local")
	request = siterecord.Raw(ctx, conn, message.Subject)
	other := target.PublishMsg(message)
	request.Published()
	request.Returned(other)
	return []string{text(err), text(other)}
}

func dispatchedSaved(ctx context.Context, conn *nats.Conn) []string {
	holder := promoted.NewHolder(conn)
	var target publisher = holder
	saved := target.PublishMsg
	target = nil
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := saved(message)
	request.Published()
	request.Returned(err)
	return []string{text(err)}
}

func dispatchBox[T any](value T) any { return value }

func dispatchZero[T any]() any {
	var value T
	return value
}

func dispatchedBoxed(ctx context.Context, conn *nats.Conn) []string {
	target := dispatchBox(promoted.NewHolder(conn)).(publisher)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := target.PublishMsg(message)
	request.Published()
	request.Returned(err)
	return []string{text(err)}
}

func dispatchedZero() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "panic")
		}
	}()
	target := dispatchZero[*promoted.Holder]().(publisher)
	effects = append(effects, "publisher")
	return append(effects, text(target.PublishMsg(&nats.Msg{Subject: "fixture.nil"})))
}

func deferredNilPublisher() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "panic")
		}
	}()
	var target publisher
	argument := func() *nats.Msg { effects = append(effects, "argument"); return &nats.Msg{Subject: "fixture.nil"} }
	defer target.PublishMsg(argument())
	effects = append(effects, "registered")
	return effects
}

func deferredPublisher(ctx context.Context, conn *nats.Conn, saved bool) (effects []string) {
	var target publisher = conn
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	defer func() {
		if value := recover(); value != nil {
			effects = append(effects, value.(string))
		}
		request.Published()
		request.Returned(nil)
	}()
	if saved {
		publish := target.PublishMsg
		defer publish(message)
	} else {
		defer target.PublishMsg(message)
	}
	effects = append(effects, "registered")
	panic("sentinel")
}

type recoveringPublisher struct{ effects *[]string }

func (target recoveringPublisher) PublishMsg(*nats.Msg) error {
	*target.effects = append(*target.effects, recover().(string))
	return nil
}

func recoveringDeferredPublisher(saved bool) (effects []string) {
	defer func() {
		if value := recover(); value != nil {
			effects = append(effects, "escaped:"+value.(string))
		}
	}()
	func() {
		var target publisher = recoveringPublisher{&effects}
		if saved {
			publish := target.PublishMsg
			defer publish(&nats.Msg{Subject: "fixture.recovery"})
		} else {
			defer target.PublishMsg(&nats.Msg{Subject: "fixture.recovery"})
		}
		panic("sentinel")
	}()
	return effects
}
