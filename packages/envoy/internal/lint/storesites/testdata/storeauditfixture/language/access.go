package language

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/generichelper"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/promoted"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/shadowed"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type flag bool

func launchedHidden(js nats.JetStreamContext) []string {
	done := make(chan string)
	go generichelper.Report(generichelper.LookupHidden, js, done)
	return []string{<-done}
}

func shelf(js nats.JetStreamContext, effects *[]string) generichelper.Shelf {
	_, err := js.StreamInfo("S")
	*effects = append(*effects, "shelf", text(err))
	return generichelper.Shelf{}
}

func launchedMethod(js nats.JetStreamContext) []string {
	var effects []string
	done := make(chan string)
	go generichelper.Report(shelf(js, &effects).Lookup, js, done)
	return append(effects, <-done)
}

func wanted(js nats.JetStreamContext, asked flag, done chan<- string) {
	_, err := js.StreamInfo("S")
	done <- fmt.Sprintf("%T=%t", asked, asked)
	done <- text(err)
}

func launchedComparison(js nats.JetStreamContext) []string {
	first, second := "same", "same"
	done := make(chan string)
	go wanted(js, first == second, done)
	return []string{<-done, <-done}
}

func dialSecond(conn *nats.Conn) (*nats.Conn, error) {
	return bus.Dial("generated-second", []string{conn.ConnectedUrl()}, func(string) (string, bool) { return "", false })
}

func hangUp(conn *nats.Conn) {
	siterecord.Closing(conn)
	conn.Close()
}

func sender(first, second *nats.Conn, send func()) string {
	before, other := first.Stats().OutMsgs, second.Stats().OutMsgs
	send()
	var used []string
	if first.Stats().OutMsgs != before {
		used = append(used, "first")
	}
	if second.Stats().OutMsgs != other {
		used = append(used, "second")
	}
	return strings.Join(used, "+")
}

func promotedSaved(ctx context.Context, conn *nats.Conn) ([]string, error) {
	second, err := dialSecond(conn)
	if err != nil {
		return nil, err
	}
	defer hangUp(second)
	holder := promoted.NewHolder(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	saved := holder.PublishMsg
	holder.Replace(second)
	used := sender(conn, second, func() {
		request := siterecord.Raw(ctx, conn, message.Subject)
		err = saved(message)
		request.Published()
		request.Returned(err)
	})
	return []string{used, text(err)}, nil
}

func promotedMutated(ctx context.Context, conn *nats.Conn) ([]string, error) {
	second, err := dialSecond(conn)
	if err != nil {
		return nil, err
	}
	defer hangUp(second)
	holder := promoted.NewHolder(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	later := func() time.Duration {
		holder.Replace(second)
		return 5 * time.Second
	}
	used := sender(conn, second, func() {
		request := siterecord.Raw(ctx, second, message.Subject)
		reply, failed := holder.RequestMsg(message, later())
		request.Published()
		if reply != nil {
			request.Answered()
		}
		request.Returned(failed)
		err = failed
	})
	return []string{used, text(err)}, nil
}

func promotedAnonymous(ctx context.Context, conn *nats.Conn) []string {
	outer := promoted.NewOuter(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := outer.Held.PublishMsg(message)
	request.Published()
	request.Returned(err)
	return []string{text(err)}
}

func promotedDeferred(ctx context.Context, conn *nats.Conn) []string {
	holder := promoted.NewHolder(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	func() {
		request := siterecord.Raw(ctx, conn, message.Subject)
		defer func() { request.Published(); request.Returned(nil) }()
		defer holder.PublishMsg(message)
	}()
	return []string{"deferred"}
}

func promotedMethods() []string {
	var added []string
	for _, holder := range []reflect.Type{reflect.TypeFor[*promoted.Holder](), reflect.TypeFor[generichelper.Reader](), reflect.TypeFor[generichelper.Shelf]()} {
		for i := range holder.NumMethod() {
			if name := holder.Method(i).Name; strings.HasPrefix(name, "Storeaudit") {
				added = append(added, holder.String()+"."+name)
			}
		}
	}
	return append(added, fmt.Sprint(reflect.TypeFor[generichelper.Reader]().NumMethod()))
}

func dispatchedHolder(ctx context.Context, conn *nats.Conn) []string {
	var target publisher = promoted.NewHolder(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := target.PublishMsg(message)
	request.Published()
	request.Returned(err)
	return []string{text(err)}
}

func launchedGenericMethod(conn *nats.Conn) ([]string, error) {
	answered := make(chan string)
	js, err := bus.RecordedJetStream(conn, nats.MaxWait(5*time.Second), nats.ClientTrace{
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) { answered <- subject },
	})
	if err != nil {
		return nil, err
	}
	target := generichelper.Shelf{}
	go target.Lookup(js, "S")
	return []string{<-answered}, nil
}

func reflectedMethodParameter(ctx context.Context, conn *nats.Conn) []string {
	factory := promoted.Factory{}
	target := promoted.MakeAccepted(conn)
	factory.Accept(target)
	var dispatched publisher = target
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	err := dispatched.PublishMsg(message)
	request.Published()
	request.Returned(err)
	return []string{text(err)}
}

func shadowedRecover(js nats.JetStreamContext) (effects []string) {
	defer func() {
		if value := recover(); value != nil {
			effects = append(effects, fmt.Sprint(value))
		}
		effects = append(effects, fmt.Sprint(shadowed.RecoverCalls()))
	}()
	shadowed.Deferred(js, func() { panic("sentinel") })
	return effects
}
