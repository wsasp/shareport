package workbench

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

type serviceStatus struct {
	Platform           string   `json:"platform,omitempty"`
	State              string   `json:"state"`
	Message            string   `json:"message"`
	VisitorAddress     string   `json:"visitorAddress,omitempty"`
	VisitorAddresses   []string `json:"visitorAddresses,omitempty"`
	PreferredVisitorIP string   `json:"preferredVisitorIP,omitempty"`
	FileName           string   `json:"fileName,omitempty"`
	ShareURL           string   `json:"shareUrl,omitempty"`
}

type network struct {
	address netip.Addr
	subnet  netip.Prefix
}

type publisher struct {
	options Options
	file    *os.File
	token   string
	inspect func(context.Context, int, string) (network, error)

	mu       sync.RWMutex
	current  serviceStatus
	server   *http.Server
	active   network
	finished chan struct{}
}

func newPublisher(opts Options, file *os.File, inspect func(context.Context, int, string) (network, error)) *publisher {
	return &publisher{
		options: opts, file: file, token: rand.Text(), inspect: inspect,
		current: serviceStatus{State: "checking", Message: "正在检查访客网络。"},
	}
}

func (p *publisher) status() serviceStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.current
}

func (p *publisher) update(status serviceStatus) {
	if p.file != nil {
		status.FileName = filepath.Base(p.file.Name())
	}
	p.mu.Lock()
	p.current = status
	p.mu.Unlock()
}

func (p *publisher) run(ctx context.Context) {
	defer p.stop()
	if p.options.InterfaceIndex == 0 || p.file == nil {
		p.update(serviceStatus{State: "disabled", Message: "启动时请指定局域网网卡和验证文件。"})
		return
	}

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		p.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *publisher) refresh(ctx context.Context) {
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	selected, err := p.inspect(checkCtx, p.options.InterfaceIndex, p.options.LANIP)
	cancel()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		p.stop()
		p.update(serviceStatus{State: "paused", Message: err.Error()})
		return
	}
	if p.server != nil && p.active == selected {
		select {
		case <-p.finished:
		default:
			return
		}
	}

	p.stop()
	address := net.JoinHostPort(selected.address.String(), strconv.Itoa(p.options.LANPort))
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		p.update(serviceStatus{State: "paused", Message: "访客端口无法绑定，请检查端口占用和网卡状态。"})
		return
	}

	host := listener.Addr().String()
	server := &http.Server{
		Handler:           visitorHandler(host, p.token, selected.subnet, p.file),
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
	}
	done := make(chan struct{})
	p.active, p.server, p.finished = selected, server, done
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	url := "http://" + host
	status := serviceStatus{
		State: "ready", Message: "同一局域网内的设备可以打开分享链接。",
		VisitorAddress: url, ShareURL: url + "/s/" + p.token,
	}
	p.update(status)
}

func (p *publisher) stop() {
	if p.server != nil {
		_ = p.server.Close()
		p.server = nil
	}
}
