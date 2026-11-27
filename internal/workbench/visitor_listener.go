package workbench

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type visitorServer struct {
	port int

	mu           sync.RWMutex
	current      serviceStatus
	preferenceMu sync.Mutex
}

func newVisitorServer(port int) *visitorServer {
	return &visitorServer{port: port, current: serviceStatus{State: "checking", Message: "正在启动访客服务。"}}
}

func (s *visitorServer) status() serviceStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

func (s *visitorServer) update(status serviceStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status.PreferredVisitorIP = s.current.PreferredVisitorIP
	status.VisitorAddress = selectedVisitorAddress(status)
	s.current = status
}

func addressForIP(addresses []string, ip string) string {
	for _, address := range addresses {
		host, _, err := net.SplitHostPort(strings.TrimPrefix(address, "http://"))
		if err == nil && host == ip {
			return address
		}
	}
	return ""
}

func selectedVisitorAddress(status serviceStatus) string {
	if address := addressForIP(status.VisitorAddresses, status.PreferredVisitorIP); address != "" {
		return address
	}
	if len(status.VisitorAddresses) == 0 {
		return ""
	}
	return status.VisitorAddresses[0]
}

func (s *visitorServer) registerPreference(mux *http.ServeMux, save func(context.Context, string) error) {
	mux.HandleFunc("PUT /api/local/settings/visitor-address", func(w http.ResponseWriter, r *http.Request) {
		var request struct{ IP *string }
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || request.IP == nil || decoder.Decode(new(any)) != io.EOF {
			lifecycleError(w, 400, "请选择访客 IPv4 地址。")
			return
		}
		ip := *request.IP
		if ip != "" {
			address, err := netip.ParseAddr(ip)
			if err != nil || !address.Is4() {
				lifecycleError(w, 400, "请选择访客 IPv4 地址。")
				return
			}
		}
		s.preferenceMu.Lock()
		defer s.preferenceMu.Unlock()
		if ip != "" && addressForIP(s.status().VisitorAddresses, ip) == "" {
			lifecycleError(w, 409, "这个 IP 已不可用，请选择当前可用的地址。")
			return
		}
		if err := save(context.WithoutCancel(r.Context()), ip); err != nil {
			lifecycleError(w, 500, "无法保存访客地址。")
			return
		}
		s.mu.Lock()
		s.current.PreferredVisitorIP = ip
		s.current.VisitorAddress = selectedVisitorAddress(s.current)
		status := s.current
		s.mu.Unlock()
		writeServiceStatus(w, status)
	})
}

func (s *visitorServer) run(ctx context.Context, routes http.Handler) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		listener, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(s.port)))
		if err != nil {
			s.update(serviceStatus{State: "paused", Message: "访客端口无法监听，请检查端口占用。"})
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				continue
			}
		}

		port := listener.Addr().(*net.TCPAddr).Port
		server := &http.Server{Handler: allIPv4Visitor(routes), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = server.Serve(listener)
		}()
		s.refreshAddresses(port)
	serve:
		for {
			select {
			case <-ctx.Done():
				drainHTTP(server)
				<-done
				return
			case <-done:
				_ = server.Close()
				break serve
			case <-ticker.C:
				s.refreshAddresses(port)
			}
		}
	}
}

// The accepted connection gives the actual destination address, even though
// the listener itself is bound to 0.0.0.0.
func allIPv4Visitor(routes http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w)
		local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if !ok {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		host, err := netip.ParseAddrPort(r.Host)
		if err != nil && local.Port == 80 {
			if ip, ipErr := netip.ParseAddr(r.Host); ipErr == nil {
				host, err = netip.AddrPortFrom(ip, 80), nil
			}
		}
		if err != nil || !host.Addr().Is4() || host.Addr() != local.AddrPort().Addr().Unmap() || int(host.Port()) != local.Port {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		routes.ServeHTTP(w, r)
	})
}

func (s *visitorServer) refreshAddresses(port int) {
	interfaces, err := net.Interfaces()
	// A transient enumeration error does not interrupt existing transfers.
	if err != nil && s.status().State == "ready" {
		return
	}
	var addrs []net.Addr
	for _, network := range interfaces {
		if network.Flags&net.FlagUp == 0 || network.Flags&net.FlagLoopback != 0 {
			continue
		}
		if entries, err := network.Addrs(); err == nil {
			addrs = append(addrs, entries...)
		}
	}
	addresses := visitorURLs(addrs, port)
	message := "访客服务监听所有本机 IPv4 地址。"
	if len(addresses) == 1 && addresses[0] == "http://127.0.0.1:"+strconv.Itoa(port) {
		s.update(serviceStatus{State: "paused", Message: "访客端口已监听。连接局域网后即可生成访客链接。"})
		return
	}
	s.update(serviceStatus{State: "ready", Message: message, VisitorAddresses: addresses})
}

func visitorURLs(addrs []net.Addr, port int) []string {
	addresses := []netip.Addr{}
	seen := map[netip.Addr]bool{}
	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			continue
		}
		ip := prefix.Addr()
		if !ip.Is4() || ip.IsLoopback() || (!ip.IsGlobalUnicast() && !ip.IsLinkLocalUnicast()) || seen[ip] {
			continue
		}
		seen[ip] = true
		addresses = append(addresses, ip)
	}
	priority := func(ip netip.Addr) int {
		if ip.IsPrivate() {
			return 0
		}
		if ip.IsLinkLocalUnicast() {
			return 2
		}
		return 1
	}
	slices.SortFunc(addresses, func(a, b netip.Addr) int {
		if difference := priority(a) - priority(b); difference != 0 {
			return difference
		}
		return a.Compare(b)
	})
	if len(addresses) == 0 {
		addresses = append(addresses, netip.MustParseAddr("127.0.0.1"))
	}
	urls := make([]string, 0, len(addresses))
	for _, ip := range addresses {
		urls = append(urls, "http://"+net.JoinHostPort(ip.String(), strconv.Itoa(port)))
	}
	return urls
}
