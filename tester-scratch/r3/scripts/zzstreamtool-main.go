// Command zzstreamtool is a tester's throwaway: it shows or sets ENVOY_NOTIFICATIONS's
// allow_batched and dumps the stream's messages on a subject filter.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const stream = "ENVOY_NOTIFICATIONS"

func main() {
	nc, err := nats.Connect(strings.Split(os.Getenv("NATS_URLS"), ",")[0])
	if err != nil {
		fail(err)
	}
	defer nc.Close()
	switch os.Args[1] {
	case "show":
		info := streamInfo(nc)
		config := info["config"].(map[string]any)
		meta, _ := config["metadata"].(map[string]any)
		state := info["state"].(map[string]any)
		fmt.Printf("allow_batched=%v allow_atomic=%v retention=%v generation=%v messages=%v\n",
			config["allow_batched"] == true, config["allow_atomic"] == true, config["retention"], meta["dispatch.stream-generation"], state["messages"])
	case "set-batched":
		config := streamInfo(nc)["config"].(map[string]any)
		config["allow_batched"] = os.Args[2] == "true"
		body, _ := json.Marshal(config)
		msg, err := nc.Request("$JS.API.STREAM.UPDATE."+stream, body, 5*time.Second)
		if err != nil {
			fail(err)
		}
		var reply map[string]any
		_ = json.Unmarshal(msg.Data, &reply)
		if reply["error"] != nil {
			fail(fmt.Errorf("update: %v", reply["error"]))
		}
		fmt.Println("updated")
	case "dump":
		js, err := nc.JetStream()
		if err != nil {
			fail(err)
		}
		sub, err := js.SubscribeSync(os.Args[2], nats.OrderedConsumer(), nats.DeliverAll())
		if err != nil {
			fail(err)
		}
		for {
			msg, err := sub.NextMsg(2 * time.Second)
			if err != nil {
				return
			}
			var env struct {
				SourceEventID string `json:"source_event_id"`
			}
			_ = json.Unmarshal(msg.Data, &env)
			meta, _ := msg.Metadata()
			fmt.Printf("%d %s %s %s\n", meta.Sequence.Stream, msg.Subject, env.SourceEventID, msg.Header.Get(nats.MsgIdHdr))
		}
	}
}

func streamInfo(nc *nats.Conn) map[string]any {
	msg, err := nc.Request("$JS.API.STREAM.INFO."+stream, nil, 5*time.Second)
	if err != nil {
		fail(err)
	}
	var info map[string]any
	if err := json.Unmarshal(msg.Data, &info); err != nil {
		fail(err)
	}
	if info["error"] != nil {
		fail(fmt.Errorf("info: %v", info["error"]))
	}
	return info
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "zzstreamtool:", err)
	os.Exit(1)
}
