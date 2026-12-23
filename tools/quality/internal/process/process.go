package process

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"time"
)

const CleanupWait = 3 * time.Second

const PipeWait = time.Second

const pollInterval = 10 * time.Millisecond

type Command struct {
	*exec.Cmd
	ctx        context.Context
	cleanupErr error
}

func CommandContext(ctx context.Context, name string, args ...string) *Command {
	c := &Command{Cmd: exec.CommandContext(ctx, name, args...), ctx: ctx}
	configure(c)
	c.WaitDelay = PipeWait
	return c
}

func (c *Command) Run() error {
	err := c.Cmd.Run()
	if c.cleanupErr != nil {
		log.Printf("quality: command %s: %v", c.Path, c.cleanupErr)
		return errors.Join(c.ctx.Err(), c.cleanupErr)
	}
	if ctxErr := c.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}
