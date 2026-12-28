package helper

import "github.com/cybermonklabs/legion/packages/envoy/internal/containerhelper"

type StartArgs struct {
	Release string
	Config  string
	Log     string
}

func (a StartArgs) LogPath() string { return a.Log }

func (a StartArgs) What() string { return "nats-server " + a.Release }

type StartReply struct {
	Container string
	URL       string
	Monitor   string
}

func (r StartReply) StartID() string { return r.Container }

type Starter = containerhelper.Starter[StartArgs, StartReply]

func Run(start Starter) int { return containerhelper.Run("natsimage", start) }
