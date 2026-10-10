package channelconsole

import (
	"os"

	"github.com/kinabcd/loam/gateway"
)

// Provider is the gateway.ChannelProvider for the "console" channel type.
type Provider struct{}

// NewProvider returns a Provider for the console channel.
func NewProvider() *Provider {
	return &Provider{}
}

// Name is the channel type this provider handles (gateway.json "type").
func (p *Provider) Name() string { return "console" }

// New builds a ConsoleChannel from cc. name (the channel's key in
// gateway.json) becomes the channel's Name.
func (p *Provider) New(name string, cc gateway.ChannelConfig) (gateway.Channel, error) {
	return &ConsoleChannel{name: name, sender: "console", in: os.Stdin, out: os.Stdout}, nil
}

// NewPlugin returns a gateway.Plugin that offers the console channel
// provider, ready to pass straight to gateway.New.
func NewPlugin() *gateway.Plugin {
	return &gateway.Plugin{
		ChannelProviders: func() []gateway.ChannelProvider {
			return []gateway.ChannelProvider{NewProvider()}
		},
	}
}
