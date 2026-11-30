package sub

import (
	"context"
	"strings"
	"time"

	"github.com/chengamki-tech/gateroute/v3/internal/database"
	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/logger"
	"github.com/chengamki-tech/gateroute/v3/internal/web/service/gateway"
)

// gatewayLinkKind marks the exits a gateway bridge serves for a client; they
// travel the external-link path so raw, JSON and Clash all list them.
const gatewayLinkKind = "gateway"

const gatewayLinksTimeout = 5 * time.Second

// gatewayLinkEntries asks the bridge for these clients' exits, only when the
// panel runs gateways; a bridge failure leaves the rest of the subscription intact.
func gatewayLinkEntries(recs []model.ClientRecord, now int64) []externalLinkEntry {
	var gateways int64
	if err := database.GetDB().Model(&model.Gateway{}).Where("enable = ?", true).Count(&gateways).Error; err != nil || gateways == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), gatewayLinksTimeout)
	defer cancel()
	byEmail, err := gateway.NewClient().ClientLinks(ctx)
	if err != nil {
		logger.Warningf("sub: gateway exits left out of a subscription: %v", err)
		return nil
	}
	var out []externalLinkEntry
	for _, rec := range recs {
		links := byEmail[rec.Email]
		if len(links) == 0 {
			continue
		}
		out = append(out, externalLinkEntry{
			Kind:   gatewayLinkKind,
			Value:  strings.Join(links, "\n"),
			Email:  rec.Email,
			Enable: rec.Enable,
			Active: rec.Enable && (rec.ExpiryTime <= 0 || rec.ExpiryTime > now),
		})
	}
	return out
}
