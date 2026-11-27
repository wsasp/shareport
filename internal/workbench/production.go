package workbench

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"shareportlite/internal/publish"
)

const drainTimeout = 15 * time.Second

type openService func(string, publish.Network) (*publish.Service, error)

func RunProduction(ctx context.Context, opts Options, assets fs.FS, openBrowser func(string) error, output io.Writer) error {
	return runProduction(ctx, opts, assets, openBrowser, output, publish.Open)
}

func runProduction(ctx context.Context, opts Options, assets fs.FS, openBrowser func(string) error, output io.Writer, open openService) error {
	dir, err := profileDirectory(opts.DataDir)
	if err != nil {
		return err
	}
	pipe, opened, err := workbenchPipe(ctx, dir, opts.Background)
	if err != nil || opened {
		return err
	}
	var controlDone chan struct{}
	defer func() {
		_ = pipe.Close()
		if controlDone != nil {
			<-controlDone
		}
	}()

	if err := prepareProfile(ctx, dir); err != nil {
		return err
	}

	lan := newVisitorServer(opts.LANPort)
	service, err := open(dir, publish.Network{
		Address: func() string { return lan.status().VisitorAddress },
	})
	if err != nil {
		writeServiceEvent(dir, "database-open-or-migration", "failed")
		return err
	}
	defer func() {
		if err := service.Close(); err != nil {
			writeServiceEvent(dir, "database-close", "failed")
		}
	}()
	preferredIP, err := service.PreferredVisitorIP(ctx)
	if err != nil {
		return err
	}
	lan.current.PreferredVisitorIP = preferredIP
	if err := markProfileVersion(dir); err != nil {
		writeServiceEvent(dir, "profile-version", "failed")
		return err
	}
	guestAssets, err := fs.Sub(assets, "guest")
	if err != nil {
		writeServiceEvent(dir, "visitor-assets", "failed")
		return err
	}
	visitorRoutes, err := service.Visitor(guestAssets)
	if err != nil {
		writeServiceEvent(dir, "visitor-assets", "failed")
		return err
	}

	loopback, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		writeServiceEvent(dir, "workbench-listen", "failed")
		return err
	}
	defer loopback.Close()
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	background, stopWorkers := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWorkers()

	origin := "http://" + loopback.Addr().String()
	credentials := &launchCredentials{}
	startCommand := startupCommand(opts)
	register := func(mux *http.ServeMux) {
		service.RegisterLocal(mux)
		registerLifecycle(mux, startCommand, stop)
		lan.registerPreference(mux, service.SetPreferredVisitorIP)
	}
	server := &http.Server{
		Handler:           localRoutes(origin, credentials, assets, lan.status, register),
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
	}
	launch := func() error {
		if err := stopping.Err(); err != nil {
			return err
		}
		err := openBrowser(origin + "/#bootstrap=" + credentials.add(rand.Text()))
		if err != nil {
			writeServiceEvent(dir, "open-browser", "failed")
		}
		return err
	}
	var workers sync.WaitGroup
	workers.Go(func() { service.Monitor(background) })
	workers.Go(func() { service.MonitorReceives(background) })
	visitorDone := make(chan struct{})
	go func() { defer close(visitorDone); lan.run(stopping, visitorRoutes) }()
	controlDone = make(chan struct{})
	go func() { defer close(controlDone); handleControl(stopping, pipe, launch, stop) }()
	serverErrors := make(chan error, 1)
	go func() { serverErrors <- server.Serve(loopback) }()

	writeServiceEvent(dir, "start", "ok")
	fmt.Fprintln(output, "Workbench:", origin)
	if opts.DesktopReady != nil && stopping.Err() == nil {
		cleanup, err := opts.DesktopReady(func() { _ = launch() }, stop)
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil {
			writeServiceEvent(dir, "tray-init", "failed")
		}
	}
	if !opts.Background && stopping.Err() == nil {
		if err := launch(); err != nil {
			fmt.Fprintln(output, "无法打开默认浏览器，请检查默认浏览器后再次打开云桥lite。")
		}
	}

	var serveErr error
	select {
	case <-stopping.Done():
	case serveErr = <-serverErrors:
		stop()
	}
	// Both listeners stop accepting connections while active handlers drain.
	// Keep the receive monitor running until the handlers have had time to finish.
	drainHTTP(server)
	<-visitorDone
	stopWorkers()
	workers.Wait()
	writeServiceEvent(dir, "exit", "ok")
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

func drainHTTP(server *http.Server) {
	deadline, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	if server.Shutdown(deadline) != nil {
		_ = server.Close()
	}
}
