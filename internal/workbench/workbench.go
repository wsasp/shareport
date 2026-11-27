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
	"os"
	"path/filepath"
	"time"
)

type Options struct {
	InterfaceIndex int
	LANIP          string
	LANPort        int
	ShareFile      string
	DataDir        string
	Background     bool
	DesktopReady   func(openWorkbench, quit func()) (cleanup func(), err error)
}

func Run(ctx context.Context, opts Options, assets fs.FS, openBrowser func(string) error, output io.Writer) error {
	if _, err := fs.Stat(assets, "index.html"); err != nil {
		return fmt.Errorf("load workbench page: %w", err)
	}

	var file *os.File
	if opts.ShareFile != "" {
		var err error
		file, err = openShareFile(opts.ShareFile)
		if err != nil {
			return fmt.Errorf("open selected file: %w", err)
		}
		defer file.Close()
	}

	app := newPublisher(opts, file, readProbeNetwork)
	local, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen for the workbench: %w", err)
	}

	origin := "http://" + local.Addr().String()
	bootstrap := rand.Text()
	server := &http.Server{
		Handler:           localHandler(origin, bootstrap, assets, app.status),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	defer server.Close()

	localErrors := make(chan error, 1)
	go func() { localErrors <- server.Serve(local) }()

	runCtx, cancel := context.WithCancel(ctx)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		app.run(runCtx)
	}()
	defer func() {
		cancel()
		<-monitorDone
	}()

	fmt.Fprintln(output, "Workbench:", origin)
	if err := openBrowser(origin + "/#bootstrap=" + bootstrap); err != nil {
		return fmt.Errorf("open the default browser: %w", err)
	}

	select {
	case <-ctx.Done():
		return nil
	case err := <-localErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve the workbench: %w", err)
	}
}

func openShareFile(path string) (*os.File, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(absolute))
	if err != nil {
		return nil, err
	}
	defer root.Close()

	file, err := root.Open(filepath.Base(absolute))
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("select a regular file")
	}
	return file, nil
}
