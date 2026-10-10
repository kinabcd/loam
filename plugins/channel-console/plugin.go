package channelconsole

import (
	"os"

	"github.com/kinabcd/loam/gateway"
)

type Provider struct{}

func NewProvider() *Provider {
	return &Provider{}
}

func (p *Provider) Type() string { return "console" }

// New builds a ConsoleChannel named name over the process-wide shared stdin
// scanner, so multiple console channels never compete for the terminal.
func (p *Provider) New(name string, cc gateway.ChannelConfig) (gateway.Channel, error) {
	return &ConsoleChannel{name: name, out: os.Stdout, sc: sharedScanner}, nil
}

func NewPlugin() *gateway.Plugin {
	return &gateway.Plugin{
		ChannelProviders: func() []gateway.ChannelProvider {
			return []gateway.ChannelProvider{NewProvider()}
		},
	}
}
