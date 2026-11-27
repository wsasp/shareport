package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"shareportlite/internal/probe"
	"shareportlite/internal/workbench"
	"shareportlite/web"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), terminationSignals()...)
	defer stop()
	if err := platformRun(ctx, stop, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		switch {
		case errors.Is(err, workbench.ErrLegacyProcess):
			os.Exit(2)
		case errors.Is(err, workbench.ErrShutdownTimeout):
			os.Exit(3)
		case errors.Is(err, workbench.ErrUpgradeBackup):
			os.Exit(4)
		}
		if workbench.ReleaseVersion != "development" && interactiveLaunch(os.Args[1:]) {
			showNotice(startupFailureNotice)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	switch command {
	case "serve":
		var options workbench.Options
		flags.IntVar(&options.InterfaceIndex, "lan-interface", 0, "network interface index for the LAN probe")
		flags.StringVar(&options.LANIP, "lan-ip", "", "selected IPv4 address if the interface has more than one")
		flags.IntVar(&options.LANPort, "lan-port", 4176, "visitor HTTP port")
		flags.StringVar(&options.ShareFile, "share-file", "", "local file selected for the download probe")
		flags.StringVar(&options.DataDir, "data-dir", "", "override the user data directory")
		flags.BoolVar(&options.Background, "background", false, "start without opening a browser")
		if err := parse(flags, args); err != nil {
			return err
		}
		if options.InterfaceIndex < 0 || options.LANPort < 1 || options.LANPort > 65535 {
			return errors.New("invalid LAN interface index or port")
		}
		if options.LANIP != "" && options.InterfaceIndex == 0 {
			return errors.New("--lan-ip requires --lan-interface")
		}
		if options.ShareFile != "" {
			if options.Background {
				return errors.New("--background is only available for the workbench")
			}
			return workbench.Run(ctx, options, web.Assets(), openDefaultBrowser, os.Stdout)
		}
		if options.InterfaceIndex != 0 {
			return errors.New("--lan-interface and --lan-ip are only used with the single-file probe (--share-file)")
		}
		options.DesktopReady = startDesktopTray
		return workbench.RunProduction(ctx, options, web.Assets(), openDefaultBrowser, os.Stdout)
	case "reopen", "shutdown", "prepare-install":
		dir := flags.String("data-dir", "", "override the user data directory")
		if err := parse(flags, args); err != nil {
			return err
		}
		if command == "reopen" {
			return workbench.ReopenProfile(ctx, *dir)
		}
		return workbench.StopProfile(ctx, *dir, command == "prepare-install")
	case "version":
		if err := parse(flags, args); err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, workbench.ReleaseVersion)
		return nil
	case "probe-upload":
		dir := flags.String("dir", "", "existing directory on the volume to verify")
		if err := parse(flags, args); err != nil {
			return err
		}
		if *dir == "" {
			return errors.New("probe-upload requires --dir")
		}
		probeCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		result, err := probe.RestartUpload(probeCtx, *dir)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "probe-pdf":
		input := flags.String("input", "", "local PDF to render")
		output := flags.String("output", "", "new PNG file for the first page")
		if err := parse(flags, args); err != nil {
			return err
		}
		if *input == "" || *output == "" {
			return errors.New("probe-pdf requires --input and --output")
		}
		probeCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		result, err := probe.RenderPDF(probeCtx, *input, *output)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "_upload-worker":
		if len(args) != 2 {
			return errors.New("invalid upload worker arguments")
		}
		return probe.ServeUploadWorker(args[0], args[1], os.Stdout)
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}

func parse(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments for %s", flags.Name())
	}
	return nil
}

func interactiveLaunch(args []string) bool {
	return len(args) == 0 || (len(args) == 1 && args[0] == "serve")
}
