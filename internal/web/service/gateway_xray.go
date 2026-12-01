package service

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/chengamki-tech/gateroute/v3/internal/database"
	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/logger"
	"github.com/chengamki-tech/gateroute/v3/internal/util/json_util"
	"github.com/chengamki-tech/gateroute/v3/internal/xray"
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

// mergeGatewayRouting derives one routing rule per enabled gateway inbound
// (inboundTag = the inbound's Xray tag, balancerTag = gw-lb-<cc>), inserted
// before the first catch-all rule so admin block rules still win, and drops
// rules for inbounds that no longer exist. The rules are derived at config
// build time, never stored, so they cannot drift from the inbounds. A
// gateway rule is recognized by its gw-lb-* balancerTag (an outboundTag
// form is also dropped, for configs built before the balancerTag fix).
// NOTE: the target MUST be balancerTag, not outboundTag: xray-core only
// attaches a balancer when the rule carries balancerTag; an outboundTag
// naming a balancer makes the dispatcher look for a handler with that tag
// and drop the traffic with "non existing outTag: gw-lb-<cc>".
func mergeGatewayRouting(cfg *xray.Config) {
	if cfg == nil {
		return
	}
	var inbounds []*model.Inbound
	// Disabled gateway inbounds get their rule too: it must exist before the
	// inbound is enabled, and a rule for an inbound the core lacks is inert.
	if err := database.GetDB().Where("remark LIKE ?", GatewayInboundRemarkPrefix+"%").
		Find(&inbounds).Error; err != nil {
		return
	}
	routing := map[string]any{}
	if len(cfg.RouterConfig) > 0 {
		if err := json.Unmarshal(cfg.RouterConfig, &routing); err != nil {
			return
		}
	}
	rules, _ := routing["rules"].([]any)
	kept := make([]any, 0, len(rules))
	for _, raw := range rules {
		if m, ok := raw.(map[string]any); ok {
			if tag, _ := m["balancerTag"].(string); strings.HasPrefix(tag, GatewayBalancerTagPrefix) {
				continue
			}
			if tag, _ := m["outboundTag"].(string); strings.HasPrefix(tag, GatewayBalancerTagPrefix) {
				continue
			}
		}
		kept = append(kept, raw)
	}
	if len(inbounds) == 0 {
		if len(kept) == len(rules) {
			return
		}
		routing["rules"] = kept
	} else {
		insertAt := len(kept)
		for i, raw := range kept {
			if m, ok := raw.(map[string]any); ok && isCatchAllRoutingRule(m) {
				insertAt = i
				break
			}
		}
		// Deterministic order: sort by country so the generated config is stable.
		slices.SortFunc(inbounds, func(a, b *model.Inbound) int {
			return strings.Compare(a.Remark, b.Remark)
		})
		// A rule may only name a balancer that exists: Xray refuses to start on a
		// rule whose balancerTag is unknown, which takes every inbound down. A
		// country has no balancer until one of its exits is active, so its
		// inbound simply has no rule yet (and gets one on the next reconcile).
		balancers := map[string]bool{}
		if list, _ := routing["balancers"].([]any); len(list) > 0 {
			for _, raw := range list {
				if m, ok := raw.(map[string]any); ok {
					if tag, _ := m["tag"].(string); tag != "" {
						balancers[tag] = true
					}
				}
			}
		}
		gatewayRules := make([]any, 0, len(inbounds))
		for _, ib := range inbounds {
			cc, ok := gatewayCountryFromRemark(ib.Remark)
			if !ok || ib.Tag == "" {
				continue
			}
			if !balancers[GatewayBalancerTagPrefix+cc] {
				// Fail closed: with no rule the inbound's traffic would leave the
				// server directly, so it is dropped until an exit is active (the
				// rules are reloaded at runtime, so the balancer rule replaces
				// this one without a restart).
				if drop := blackholeOutboundTag(cfg); drop != "" {
					logger.Warningf("gateway inbound %s has no balancer %s%s yet; dropping its traffic until an exit is active",
						ib.Remark, GatewayBalancerTagPrefix, cc)
					gatewayRules = append(gatewayRules, map[string]any{
						"type":        "field",
						"inboundTag":  []string{ib.Tag},
						"outboundTag": drop,
					})
				} else {
					logger.Warningf("gateway inbound %s has no balancer %s%s yet and the config has no blackhole outbound to drop its traffic",
						ib.Remark, GatewayBalancerTagPrefix, cc)
				}
				continue
			}
			gatewayRules = append(gatewayRules, map[string]any{
				"type":        "field",
				"inboundTag":  []string{ib.Tag},
				"balancerTag": GatewayBalancerTagPrefix + cc,
			})
		}
		if len(gatewayRules) == 0 {
			if len(kept) == len(rules) {
				return
			}
			routing["rules"] = kept
			if encoded, err := json.MarshalIndent(routing, "", "  "); err == nil {
				cfg.RouterConfig = json_util.RawMessage(encoded)
			}
			return
		}
		merged := make([]any, 0, len(kept)+len(gatewayRules))
		merged = append(merged, kept[:insertAt]...)
		merged = append(merged, gatewayRules...)
		merged = append(merged, kept[insertAt:]...)
		routing["rules"] = merged
	}
	if encoded, err := json.MarshalIndent(routing, "", "  "); err == nil {
		cfg.RouterConfig = json_util.RawMessage(encoded)
	}
}

// isCatchAllRoutingRule reports whether a routing rule matches everything
// and sends it to direct/freedom: the final rule a gateway rule must sit
// ahead of, so a gateway inbound is not swallowed by the default route.
func isCatchAllRoutingRule(m map[string]any) bool {
	for _, key := range []string{"domain", "ip", "port", "source", "destination", "protocol", "inboundTag", "user", "attrs", "balancerTag"} {
		switch v := m[key].(type) {
		case []any:
			if len(v) > 0 {
				return false
			}
		case string:
			if v != "" {
				return false
			}
		case []string:
			if len(v) > 0 {
				return false
			}
		}
	}
	tag, _ := m["outboundTag"].(string)
	return tag == "direct" || tag == "freedom" || tag == ""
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

// blackholeOutboundTag returns the tag of the config's blackhole outbound
// (preferring "blocked"), or "" when it has none.
func blackholeOutboundTag(cfg *xray.Config) string {
	var outbounds []map[string]any
	if cfg == nil || json.Unmarshal(cfg.OutboundConfigs, &outbounds) != nil {
		return ""
	}
	found := ""
	for _, o := range outbounds {
		if protocol, _ := o["protocol"].(string); protocol != "blackhole" {
			continue
		}
		tag, _ := o["tag"].(string)
		if tag == "" {
			continue
		}
		if tag == "blocked" {
			return tag
		}
		if found == "" {
			found = tag
		}
	}
	return found
}
