package channeltelegram

import (
	"github.com/kinabcd/loam/gateway"
)

type Provider struct{}

func NewProvider() *Provider { return &Provider{} }

func (p *Provider) Type() string { return "telegram" }

func (p *Provider) New(name string, cc gateway.ChannelConfig) (gateway.Channel, error) {
	return NewTelegramChannel(name, cc.Token, cc.AllowedChatIDs)
}

func NewPlugin() *gateway.Plugin {
	return &gateway.Plugin{
		ChannelProviders: func() []gateway.ChannelProvider {
			return []gateway.ChannelProvider{NewProvider()}
		},
	}
}
