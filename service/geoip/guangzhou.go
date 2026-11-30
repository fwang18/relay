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

// IsGuangzhou uses the bundled offline IPv4 database. Unknown and IPv6
// addresses are ineligible for the regional bonus.
func IsGuangzhou(ip string) bool {
	address, err := netip.ParseAddr(ip)
	if err != nil || !address.Is4() || !address.IsGlobalUnicast() || address.IsPrivate() {
		return false
	}
	searcher.Lock()
	defer searcher.Unlock()
	if searcher.instance == nil {
		searcher.instance, err = xdb.NewWithBuffer(xdb.IPv4, ipv4Database)
		if err != nil {
			return false
		}
	}
	region, err := searcher.instance.Search(address.String())
	if err != nil {
		return false
	}
	parts := strings.Split(region, "|")
	return len(parts) >= 3 && parts[0] == "中国" && parts[1] == "广东省" && (parts[2] == "广州市" || parts[2] == "广州")
}
