package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/service/geoip"
)

func TestBanlvGatewayPolicy(t *testing.T) {
	base := banlvGatewayConfig{Mode: "all", Regions: "CN", RegionUnknown: "on"}
	with := func(change func(*banlvGatewayConfig)) banlvGatewayConfig {
		cfg := base
		change(&cfg)
		return cfg
	}
	allow := with(func(c *banlvGatewayConfig) { c.AllowUserIDs, c.AllowGroups = "7", "vip" })
	allowlist := allow
	allowlist.Mode = "allowlist"
	off := allow
	off.Mode = "off"
	const mainland, usa, hongKong, unknown = "223.5.5.5", "8.8.8.8", "43.161.197.31", ""
	tests := []struct {
		name  string
		cfg   banlvGatewayConfig
		user  int
		group string
		ip    string
		want  bool
	}{
		{"mainland opens", base, 8, "default", mainland, true},
		{"usa closes", base, 8, "default", usa, false},
		{"hong kong closes", base, 8, "default", hongKong, false},
		{"unknown opens by default", base, 8, "default", unknown, true},
		{"unknown closes when switched off", with(func(c *banlvGatewayConfig) { c.RegionUnknown = "off" }), 8, "default", unknown, false},
		{"empty regions skip the filter", with(func(c *banlvGatewayConfig) { c.Regions = "" }), 8, "default", usa, true},
		{"several regions", with(func(c *banlvGatewayConfig) { c.Regions = "cn, hk" }), 8, "default", hongKong, true},
		{"listed user beats region", allow, 7, "default", usa, true},
		{"listed group beats region", allow, 8, "vip", usa, true},
		{"exclusion beats allow list and region", with(func(c *banlvGatewayConfig) { c.AllowUserIDs, c.ExcludeUserIDs = "7", "7" }), 7, "default", mainland, false},
		{"allowlist closes unlisted mainland user", allowlist, 8, "default", mainland, false},
		{"allowlist opens listed user abroad", allowlist, 7, "default", usa, true},
		{"off closes mainland", off, 8, "default", mainland, false},
		{"off closes listed user", off, 7, "vip", mainland, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := banlvGatewayPolicy(tt.cfg, tt.user, tt.group, geoip.RegionCode(tt.ip))
			if got.Visible != tt.want || got.Enabled != tt.want {
				t.Fatalf("policy=%+v want=%v", got, tt.want)
			}
		})
	}
}
