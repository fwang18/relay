package geoip

import (
	_ "embed"
	"net/netip"
	"strings"
	"sync"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
)

//go:embed ip2region_v4.xdb
var ipv4Database []byte

var searcher struct {
	sync.Mutex
	instance *xdb.Searcher
}

// lookup returns the "country|province|city|isp|code" record of a public IPv4
// address. IPv6, private and unparsable addresses have no record.
func lookup(ip string) ([]string, bool) {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, false
	}
	address = address.Unmap()
	if !address.Is4() || !address.IsGlobalUnicast() || address.IsPrivate() {
		return nil, false
	}
	searcher.Lock()
	defer searcher.Unlock()
	if searcher.instance == nil {
		searcher.instance, err = xdb.NewWithBuffer(xdb.IPv4, ipv4Database)
		if err != nil {
			return nil, false
		}
	}
	region, err := searcher.instance.Search(address.String())
	if err != nil {
		return nil, false
	}
	parts := strings.Split(region, "|")
	return parts, len(parts) == 5
}

// RegionCode returns the two-letter region of an address, or "" when unknown.
// "CN" is mainland China only: the database files Hong Kong, Macao and Taiwan
// under CN, so they are told apart by province.
func RegionCode(ip string) string {
	parts, ok := lookup(ip)
	if !ok || len(parts[4]) != 2 {
		return ""
	}
	if parts[4] == "CN" {
		switch {
		case strings.HasPrefix(parts[1], "香港"):
			return "HK"
		case strings.HasPrefix(parts[1], "澳门"):
			return "MO"
		case strings.HasPrefix(parts[1], "台湾"):
			return "TW"
		}
	}
	return parts[4]
}

// IsGuangzhou uses the bundled offline IPv4 database. Unknown and IPv6
// addresses are ineligible for the regional bonus.
func IsGuangzhou(ip string) bool {
	parts, ok := lookup(ip)
	return ok && parts[0] == "中国" && parts[1] == "广东省" && (parts[2] == "广州市" || parts[2] == "广州")
}
