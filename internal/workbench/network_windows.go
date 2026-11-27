package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// The interface index is an integer supplied through the child environment.
// The script only reads Windows network configuration.
const queryNetwork = `
$ErrorActionPreference = 'Stop'
$index = [uint32]$env:SHAREPORT_LITE_INTERFACE_INDEX
$physical = @(Get-NetAdapter -Physical | Where-Object {
  $_.InterfaceIndex -eq $index -and $_.Status -eq 'Up'
})
if ($physical.Count -ne 1) { throw 'Physical interface is unavailable' }
$addresses = @(Get-NetIPAddress -InterfaceIndex $index -AddressFamily IPv4 -AddressState Preferred |
  ForEach-Object { [string]$_.IPAddress + '/' + [string]$_.PrefixLength })
ConvertTo-Json -InputObject $addresses -Compress
`

func readProbeNetwork(ctx context.Context, index int, requested string) (network, error) {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		return network{}, errors.New("无法定位 Windows 网络配置。")
	}
	powershell := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", queryNetwork)
	cmd.Env = append(os.Environ(), "SHAREPORT_LITE_INTERFACE_INDEX="+strconv.Itoa(index))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	data, err := cmd.Output()
	if err != nil {
		return network{}, errors.New("指定网卡不可用，或无法读取其 IPv4 地址。")
	}
	var addresses []string
	if err := json.Unmarshal(data, &addresses); err != nil {
		return network{}, errors.New("无法读取 Windows 网络配置。")
	}
	return chooseNetwork(addresses, requested)
}
