package service

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/model"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/util/json_util"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/xray"
)

const (
	// GatewayOutboundTagPrefix marks the Xray outbounds the panel derives from
	// gateway exits, so routing rules can target a country's exits by tag.
	GatewayOutboundTagPrefix = "gw-"
	// GatewayBalancerTagPrefix marks runtime gateway balancers (gw-lb-<cc>, gw-lb-all).
	GatewayBalancerTagPrefix = "gw-lb-"
	// GatewayAllBalancerTag load-balances across every active gateway exit.
	GatewayAllBalancerTag = "gw-lb-all"
)

func activeGatewayExits() ([]model.Exit, error) {
	var exits []model.Exit
	err := database.GetDB().Model(&model.Exit{}).
		Joins("JOIN gateways ON gateways.id = exits.gateway_id").
		Where("gateways.enable = ? AND exits.status = ? AND exits.relay_port > 0 AND exits.relay_host <> ''",
			true, ExitStatusActive).
		Order("exits.exit_id").Find(&exits).Error
	return exits, err
}

// GatewayOutbounds is one SOCKS5 outbound per active exit of an enabled
// gateway, dialing the bridge's host-local relay (stable across swaps).
func GatewayOutbounds() ([]any, error) {
	outbounds, _, err := GatewayOutboundsInfo()
	return outbounds, err
}

// GatewayOutboundsInfo returns both the gateway Xray outbounds and their tags
// from a single query so config generation and the Xray editor stay aligned.
func GatewayOutboundsInfo() ([]any, []string, error) {
	exits, err := activeGatewayExits()
	if err != nil {
		return nil, nil, err
	}
	outbounds := make([]any, 0, len(exits))
	tags := make([]string, 0, len(exits))
	for _, e := range exits {
		// Lower-cased so a country's bare VPNGate slot ("JP") shares the gw-<cc> prefix.
		tag := GatewayOutboundTagPrefix + strings.ToLower(e.ExitId)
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

// GatewayBalancersInfo derives one round-robin balancer per active gateway
// country (gw-lb-<cc>) plus gw-lb-all, so 3x-ui inbounds can route through gateways.
func GatewayBalancersInfo() ([]any, []string, error) {
	exits, err := activeGatewayExits()
	if err != nil || len(exits) == 0 {
		return nil, nil, err
	}
	seen := make(map[string]struct{})
	countries := make([]string, 0)
	for _, e := range exits {
		cc := strings.ToLower(strings.TrimSpace(e.Country))
		if cc == "" {
			continue
		}
		if _, ok := seen[cc]; !ok {
			seen[cc] = struct{}{}
			countries = append(countries, cc)
		}
	}
	slices.Sort(countries)
	balancers := make([]any, 0, len(countries)+1)
	tags := make([]string, 0, len(countries)+1)
	balancers = append(balancers, map[string]any{
		"tag":      GatewayAllBalancerTag,
		"selector": []string{GatewayOutboundTagPrefix},
		"strategy": map[string]any{"type": "roundRobin"},
	})
	tags = append(tags, GatewayAllBalancerTag)
	for _, cc := range countries {
		tag := GatewayBalancerTagPrefix + cc
		tags = append(tags, tag)
		balancers = append(balancers, map[string]any{
			"tag":      tag,
			"selector": []string{GatewayOutboundTagPrefix + cc},
			"strategy": map[string]any{"type": "roundRobin"},
		})
	}
	return balancers, tags, nil
}

func mergeGatewayBalancers(cfg *xray.Config, extra []any) {
	if cfg == nil || len(extra) == 0 {
		return
	}
	routing := map[string]any{}
	if len(cfg.RouterConfig) > 0 {
		if err := json.Unmarshal(cfg.RouterConfig, &routing); err != nil {
			return
		}
	}
	existing, _ := routing["balancers"].([]any)
	taken := make(map[string]bool, len(existing))
	for _, raw := range existing {
		if m, ok := raw.(map[string]any); ok {
			if tag, _ := m["tag"].(string); tag != "" {
				taken[tag] = true
			}
		}
	}
	added := false
	for _, raw := range extra {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tag, _ := m["tag"].(string)
		if tag == "" || taken[tag] {
			continue
		}
		taken[tag] = true
		existing = append(existing, m)
		added = true
	}
	if !added {
		return
	}
	routing["balancers"] = existing
	if encoded, err := json.MarshalIndent(routing, "", "  "); err == nil {
		cfg.RouterConfig = json_util.RawMessage(encoded)
	}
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
