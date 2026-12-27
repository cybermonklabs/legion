// Package schemanodes names the schema channel.
package schemanodes

// Channel is the schema's channel.
const Channel = "dispatch_block_schema"

// Installer reinstalls the schema.
type Installer struct {
	Wake     <-chan struct{}
	OnSwitch func()
}

// Run runs the installer.
func (i *Installer) Run() {}
