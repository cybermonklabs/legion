package tsbridge

var Launch = launch

func (b *Bridge) Dir() string { return b.dir }

func (b *Bridge) Stop() error { return b.stop() }
