package geoip

import "testing"

func TestRegionCode(t *testing.T) {
	for ip, want := range map[string]string{
		"114.114.114.114":  "CN",
		"223.5.5.5":        "CN",
		"::ffff:223.5.5.5": "CN",
		"43.161.197.31":    "HK",
		"202.175.3.3":      "MO",
		"168.95.1.1":       "TW",
		"8.8.8.8":          "US",
		"203.0.113.8":      "",
		"192.168.1.1":      "",
		"2400:3200::1":     "",
		"":                 "",
	} {
		if got := RegionCode(ip); got != want {
			t.Errorf("RegionCode(%q) = %q, want %q", ip, got, want)
		}
	}
}
