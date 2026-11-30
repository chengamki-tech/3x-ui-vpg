package sub

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/model"
)

const (
	gwVless = "vless://bf000d23-0752-40b4-affe-68f7707a9661@gw.example.com:20010?encryption=none&security=tls&type=ws&host=gw.example.com&sni=gw.example.com&path=%2Fws#US-CA-San-Diego-01-VLESS"
	gwHy2   = "hysteria2://secret@gw.example.com:20011/?sni=gw.example.com#US-CA-San-Diego-01-Hysteria2"
)

// startGatewayBridge serves the bridge's GET /subscription shape: per client
// email, the base64 of its newline-separated share links.
func startGatewayBridge(t *testing.T, subscriptions map[string][]string) *int {
	t.Helper()
	calls := new(int)
	body := map[string]string{}
	for email, links := range subscriptions {
		body[email] = base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n") + "\n"))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/subscription" || r.Header.Get("Authorization") != "Bearer gw-token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		*calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": body})
	}))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("gw-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_BRIDGE_URL", srv.URL)
	t.Setenv("GATEWAY_BRIDGE_TOKEN_FILE", tokenFile)
	return calls
}

func seedGatewayClient(t *testing.T, email, subID string, enable bool) {
	t.Helper()
	db := database.GetDB()
	if err := db.Create(&model.ClientRecord{Email: email, SubID: subID, UUID: "bf000d23-0752-40b4-affe-68f7707a9661", Enable: enable}).Error; err != nil {
		t.Fatalf("seed client: %v", err)
	}
}

// The bridge serves gateway clients whose panel inbound stays disabled, so their
// panel subscription was empty; it must list the bridge's exits for that client.
func TestSubscriptionServesTheClientsGatewayExits(t *testing.T) {
	initSubDB(t)
	startGatewayBridge(t, map[string][]string{
		"alice@x": {gwVless, gwHy2},
		"bob@x":   {"vless://other@gw.example.com:20012#US-NY-Buffalo-01-VLESS"},
	})
	if err := database.GetDB().Create(&model.Gateway{Country: "US", Sources: "socks5", TargetExits: 1, Enable: true}).Error; err != nil {
		t.Fatalf("seed gateway: %v", err)
	}
	seedGatewayClient(t, "alice@x", "alice-sub", true)
	seedGatewayClient(t, "bob@x", "bob-sub", true)

	links, emails, _, _, err := NewSubService("").getSubs("alice-sub")
	if err != nil {
		t.Fatalf("getSubs: %v", err)
	}
	if !slices.Equal(links, []string{gwVless, gwHy2}) {
		t.Fatalf("links = %q, want alice's two gateway links", links)
	}
	if !slices.Equal(emails, []string{"alice@x", "alice@x"}) {
		t.Errorf("emails = %q, want each link attributed to alice@x", emails)
	}

	jsonOut, _, err := NewSubJsonService("", "", "", "", NewSubService("")).GetJson("alice-sub", "sub.example.com", true)
	if err != nil || !strings.Contains(jsonOut, `"address": "gw.example.com"`) || !strings.Contains(jsonOut, "US-CA-San-Diego-01-VLESS") {
		t.Errorf("GetJson = %.300q, %v; want the gateway exits as outbounds", jsonOut, err)
	}
	// Multiple gateway exits auto-aggregate into a "Gateways" balancer doc in JSON.
	if !strings.Contains(jsonOut, `"remarks": "Gateways"`) || !strings.Contains(jsonOut, `"gw-sub-"`) {
		t.Errorf("GetJson missing auto-aggregated Gateways balancer:\n%s", jsonOut)
	}

	clash, _, err := NewSubClashService(false, "", false, NewSubService("")).GetClash("alice-sub", "sub.example.com")
	if err != nil || !strings.Contains(clash, "US-CA-San-Diego-01-Hysteria2") {
		t.Errorf("GetClash = %q, %v; want the gateway exits as proxies", clash, err)
	}
	if !strings.Contains(clash, "name: Gateways") || !strings.Contains(clash, "type: url-test") {
		t.Errorf("GetClash missing aggregated Gateways url-test group:\n%s", clash)
	}
}

// A SubBalancer with IncludeGateways=true combines accelerated panel inbounds
// and the subscriber's gateway exits into a single Xray balancer config.
func TestSubscriptionBalancerAggregatesInboundsAndGateways(t *testing.T) {
	initSubDB(t)
	startGatewayBridge(t, map[string][]string{"alice@x": {gwVless, gwHy2}})
	if err := database.GetDB().Create(&model.Gateway{Country: "US", Sources: "socks5", TargetExits: 1, Enable: true}).Error; err != nil {
		t.Fatalf("seed gateway: %v", err)
	}
	inb := seedSubInbound(t, "alice-sub", "accel-node", 4801, 1, wsTLSStream)
	if err := database.GetDB().Create(&model.ClientRecord{Email: "alice@x", SubID: "alice-sub", UUID: "bf000d23-0752-40b4-affe-68f7707a9661", Enable: true}).Error; err != nil {
		t.Fatalf("seed gateway client record: %v", err)
	}
	seedSubBalancer(t, &model.SubBalancer{
		Remark: "VIP-Aggregate", Strategy: "leastPing", InboundIds: []int{inb.Id}, IncludeGateways: true, SortOrder: 1, Enabled: true,
	})

	jsonOut, _, err := NewSubJsonService("", "", "", "", NewSubService("")).GetJson("alice-sub", "sub.example.com", true)
	if err != nil {
		t.Fatalf("GetJson: %v", err)
	}
	docs := parseSubJsonDocs(t, jsonOut)
	agg := findDocByRemarks(docs, "VIP-Aggregate")
	if agg == nil {
		t.Fatalf("VIP-Aggregate balancer doc missing:\n%s", jsonOut)
	}
	tags := docOutboundTags(agg)
	if strings.Join(tags, ",") != "bal-1-vless,bal-1-vless-2,bal-1-hysteria,direct,block" {
		t.Fatalf("aggregated outbound tags = %v, want panel inbound + gateway VLESS + gateway Hysteria2", tags)
	}
}

func TestSubscriptionSkipsTheBridgeWithoutGateways(t *testing.T) {
	initSubDB(t)
	calls := startGatewayBridge(t, map[string][]string{"alice@x": {gwVless, gwHy2}})
	seedGatewayClient(t, "alice@x", "alice-sub", true)

	links, _, _, _, err := NewSubService("").getSubs("alice-sub")
	if err != nil {
		t.Fatalf("getSubs: %v", err)
	}
	if len(links) != 0 || *calls != 0 {
		t.Errorf("links = %q after %d bridge calls; a panel without gateways must not ask the bridge", links, *calls)
	}
}
