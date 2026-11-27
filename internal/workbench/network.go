package workbench

import (
	"errors"
	"net/netip"
)

func chooseNetwork(addresses []string, requested string) (network, error) {
	var eligible []network
	for _, raw := range addresses {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil || prefix.Bits() < 1 {
			continue
		}
		address := prefix.Addr()
		if !address.Is4() || !address.IsGlobalUnicast() || address.IsLinkLocalUnicast() {
			continue
		}
		if requested != "" && requested != address.String() {
			continue
		}
		eligible = append(eligible, network{address: address, subnet: prefix.Masked()})
	}
	switch len(eligible) {
	case 0:
		return network{}, errors.New("所选网卡没有匹配的局域网 IPv4 地址。")
	case 1:
		return eligible[0], nil
	default:
		return network{}, errors.New("所选网卡有多个 IPv4 地址，请用 --lan-ip 明确指定。")
	}
}
