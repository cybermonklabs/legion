package language

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/generichelper"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/promoted"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type resultTarget struct {
	name    string
	effects *[]string
	done    chan<- struct{}
	js      nats.JetStreamContext
}

func (target resultTarget) record(first, second string) {
	*target.effects = append(*target.effects, target.name+":"+first+":"+second)
	_, err := target.js.StreamInfo("S")
	*target.effects = append(*target.effects, text(err))
	target.done <- struct{}{}
}
func launchedResultsMethod(js nats.JetStreamContext) []string {
	var effects []string
	done := make(chan struct{})
	target := resultTarget{name: "before", effects: &effects, done: done, js: js}
	pair := func() (string, string) { effects = append(effects, "pair"); target.name = "after"; return "a", "b" }
	go target.record(pair())
	<-done
	makeTarget := func() resultTarget {
		effects = append(effects, "make")
		return resultTarget{name: "made", effects: &effects, done: done, js: js}
	}
	go makeTarget().record(pair())
	<-done
	return effects
}
func launchedResultsValue(js nats.JetStreamContext) []string {
	var effects []string
	done := make(chan struct{})
	target := resultTarget{name: "before", effects: &effects, done: done, js: js}
	run := target.record
	pair := func() (string, string) { effects = append(effects, "pair"); target.name = "after"; return "a", "b" }
	go run(pair())
	<-done
	return effects
}
func launchedPromoted() []string {
	var effects []string
	done := make(chan struct{}, 1)
	shell := promoted.NewShell(&effects, done)
	func() { go shell.Record("x"); <-done; defer shell.Record("y") }()
	return effects
}
func subjectAndData(effects *[]string) (string, []byte) {
	*effects = append(*effects, "operands")
	return "$JS.API.STREAM.INFO.S", nil
}
func publicationResults(ctx context.Context, conn *nats.Conn) []string {
	var effects []string
	request := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	err := conn.Publish(subjectAndData(&effects))
	request.Published()
	request.Returned(err)
	effects = append(effects, text(err))
	func() {
		request := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
		defer func() { request.Published(); request.Returned(nil) }()
		defer conn.Publish(subjectAndData(&effects))
	}()
	return effects
}
func publicationPromoted(ctx context.Context, conn *nats.Conn) []string {
	link := promoted.NewLink(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	first := link.PublishMsg(message)
	request.Published()
	request.Returned(first)
	publish := link.PublishMsg
	request = siterecord.Raw(ctx, conn, message.Subject)
	second := publish(message)
	request.Published()
	request.Returned(second)
	return []string{text(first), text(second)}
}
func genericPartial(js nats.JetStreamContext) []string {
	var read func(nats.JetStreamContext, string) (*nats.StreamInfo, error) = generichelper.LookupAs[*nats.StreamInfo]
	_, err := read(js, "S")
	return []string{text(err)}
}

type nilTarget interface{ record(string) }

func launchedNilInterface() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "parent-panic")
		}
	}()
	var target nilTarget
	go target.record("x")
	return []string{"launched"}
}
func deferredNilInterface() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "parent-panic")
		}
	}()
	var target nilTarget
	defer target.record("x")
	effects = append(effects, "registered")
	return effects
}
func variadicStore(js nats.JetStreamContext, effects *[]string, original *[]int, numbers ...int) {
	*effects = append(*effects, fmt.Sprintf("nil=%t,len=%d", numbers == nil, len(numbers)))
	if len(numbers) > 0 {
		*effects = append(*effects, fmt.Sprint(&numbers[0] == &(*original)[0]))
		numbers[0] = 9
	}
	js.StreamInfo("S")
}
func variadicValue(js nats.JetStreamContext) []string {
	var effects []string
	var original []int
	consume := variadicStore
	var absent []int
	consume(js, &effects, &original, absent...)
	consume(js, &effects, &original, []int{}...)
	original = []int{1, 2}
	consume(js, &effects, &original, original...)
	return append(effects, fmt.Sprint(original))
}
func savedRecover(js nats.JetStreamContext) []string {
	var recovered any
	var requestError string
	target := recoverDirect
	func() { defer target(&recovered, &requestError, js); panic("sentinel") }()
	return []string{fmt.Sprint(recovered), requestError}
}

func panickingSaved(js nats.JetStreamContext) (effects []string) {
	callback := js.StreamInfo
	defer func() { effects = append(effects, fmt.Sprint(recover())) }()
	defer callback("S")
	panic("sentinel")
}
