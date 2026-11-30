package service

import (
	"encoding/json"
	"sync"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/model"
)

// GatewayOutboundTagPrefix marks the Xray outbounds the panel derives from
// gateway exits, so routing rules can target a country's exits by tag.
const GatewayOutboundTagPrefix = "gw-"

// GatewayOutbounds is one SOCKS5 outbound per active exit of an enabled
// gateway, dialing the bridge's host-local relay (stable across swaps).
func GatewayOutbounds() ([]any, error) {
	outbounds, _, err := GatewayOutboundsInfo()
	return outbounds, err
}

// GatewayOutboundsInfo returns both the gateway Xray outbounds and their tags
// from a single query so config generation and the Xray editor stay aligned.
func GatewayOutboundsInfo() ([]any, []string, error) {
	var exits []model.Exit
	err := database.GetDB().Model(&model.Exit{}).
		Joins("JOIN gateways ON gateways.id = exits.gateway_id").
		Where("gateways.enable = ? AND exits.status = ? AND exits.relay_port > 0 AND exits.relay_host <> ''",
			true, ExitStatusActive).
		Order("exits.exit_id").Find(&exits).Error
	if err != nil {
		return nil, nil, err
	}
	outbounds := make([]any, 0, len(exits))
	tags := make([]string, 0, len(exits))
	for _, e := range exits {
		tag := GatewayOutboundTagPrefix + e.ExitId
		tags = append(tags, tag)
		outbounds = append(outbounds, map[string]any{
			"tag":      tag,
			"protocol": "socks",
			"settings": map[string]any{
				"servers": []any{map[string]any{"address": e.RelayHost, "port": e.RelayPort}},
			},
		})
	}
	return outbounds, tags, nil
}

var (
	gatewayOutboundsMu      sync.Mutex
	appliedGatewayOutbounds string
)

// noteGatewayOutboundsChange schedules a hot Xray reconcile when the gateway
// outbounds differ from the last set handed to Xray; swaps keep the same set.
func noteGatewayOutboundsChange() {
	outbounds, err := GatewayOutbounds()
	if err != nil {
		return
	}
	raw, err := json.Marshal(outbounds)
	if err != nil {
		return
	}
	gatewayOutboundsMu.Lock()
	defer gatewayOutboundsMu.Unlock()
	if string(raw) == appliedGatewayOutbounds {
		return
	}
	appliedGatewayOutbounds = string(raw)
	(&XrayService{}).SetToNeedReconcile()
}
