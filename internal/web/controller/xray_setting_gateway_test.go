package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/chengamki-tech/gateroute/v3/internal/database"
	"github.com/chengamki-tech/gateroute/v3/internal/database/dbtest"
	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/web/locale"
)

func TestXraySettingListsGatewayOutbounds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dbDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dbDir)
	dbtest.InitDB(t, filepath.Join(dbDir, "x-ui.db"))
	db := database.GetDB()

	gw := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 1, Enable: true, Status: "active"}
	if err := db.Create(gw).Error; err != nil {
		t.Fatalf("seed gateway: %v", err)
	}
	exit := &model.Exit{
		GatewayId: gw.Id, ExitId: "us-ca-san-diego-01", Kind: "socks5",
		Country: "US", Status: "active", RelayHost: "127.0.0.1", RelayPort: 31080,
	}
	if err := db.Create(exit).Error; err != nil {
		t.Fatalf("seed exit: %v", err)
	}

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("I18n", func(_ locale.I18nType, key string, _ ...string) string { return key })
		c.Next()
	})
	NewXraySettingController(engine.Group("/panel/api"))

	req := httptest.NewRequest(http.MethodPost, "/panel/api/xray/", nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	var envelope struct {
		Success bool   `json:"success"`
		Obj     string `json:"obj"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || !envelope.Success {
		t.Fatalf("POST /panel/api/xray/ = %s (%v)", w.Body.String(), err)
	}
	var payload struct {
		GatewayOutbounds []struct {
			Tag      string `json:"tag"`
			Protocol string `json:"protocol"`
		} `json:"gatewayOutbounds"`
		GatewayOutboundTags []string `json:"gatewayOutboundTags"`
		GatewayBalancerTags []string `json:"gatewayBalancerTags"`
	}
	if err := json.Unmarshal([]byte(envelope.Obj), &payload); err != nil {
		t.Fatalf("decode obj: %v", err)
	}
	if len(payload.GatewayOutbounds) != 1 || payload.GatewayOutbounds[0].Tag != "gw-us-ca-san-diego-01" || payload.GatewayOutbounds[0].Protocol != "socks" {
		t.Errorf("gatewayOutbounds = %+v, want gw-us-ca-san-diego-01 socks", payload.GatewayOutbounds)
	}
	if len(payload.GatewayOutboundTags) != 1 || payload.GatewayOutboundTags[0] != "gw-us-ca-san-diego-01" {
		t.Errorf("gatewayOutboundTags = %v, want [gw-us-ca-san-diego-01]", payload.GatewayOutboundTags)
	}
	if len(payload.GatewayBalancerTags) != 2 || payload.GatewayBalancerTags[0] != "gw-lb-all" || payload.GatewayBalancerTags[1] != "gw-lb-us" {
		t.Errorf("gatewayBalancerTags = %v, want [gw-lb-all gw-lb-us]", payload.GatewayBalancerTags)
	}
}
