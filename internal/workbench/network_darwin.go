package workbench

import (
	"context"
	"errors"
	"net"
)

func readProbeNetwork(_ context.Context, index int, requested string) (network, error) {
	adapter, err := net.InterfaceByIndex(index)
	if err != nil || adapter.Flags&net.FlagUp == 0 || adapter.Flags&net.FlagLoopback != 0 {
		return network{}, errors.New("指定网卡不可用。")
	}
	addresses, err := adapter.Addrs()
	if err != nil {
		return network{}, errors.New("无法读取网卡的 IPv4 地址。")
	}
	values := make([]string, 0, len(addresses))
	for _, address := range addresses {
		values = append(values, address.String())
	}
	return chooseNetwork(values, requested)
}
