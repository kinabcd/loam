package channeltelegram

import (
	"github.com/kinabcd/loam/gateway"
)

// Provider is the gateway.ChannelProvider for the "telegram" channel type.
type Provider struct{}

// NewProvider returns a Provider for the telegram channel.
func NewProvider() *Provider { return &Provider{} }

// Name is the channel type this provider handles (gateway.json "type").
func (p *Provider) Name() string { return "telegram" }

// New builds a TelegramChannel from cc. name (the channel's key in
// gateway.json) becomes the channel's Name.
func (p *Provider) New(name string, cc gateway.ChannelConfig) (gateway.Channel, error) {
	return NewTelegramChannel(name, cc.Token, cc.AllowedChatIDs)
}

// NewPlugin returns a gateway.Plugin that offers the telegram channel
// provider, ready to pass straight to gateway.New.
func NewPlugin() *gateway.Plugin {
	return &gateway.Plugin{
		ChannelProviders: func() []gateway.ChannelProvider {
			return []gateway.ChannelProvider{NewProvider()}
		},
	}
}
