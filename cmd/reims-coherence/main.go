package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/reiasu2/reims-coherence/internal/controller"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/sidecar"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--launch-shortcut" {
		if err := launchShortcut(os.Args[2:]); err != nil {
			log.Print(err)
			winhost.ShowShortcutLaunchError()
			os.Exit(1)
		}
		return
	}
	var plugin *controller.Controller
	var closeErr error
	server := sidecar.New(os.Stdin, os.Stdout)
	serveErr := server.ServeWithInitialize(func(ctx context.Context, dataDir string) error {
		data, err := store.Open(dataDir)
		if err != nil {
			return fmt.Errorf("open Coherence store: %w", err)
		}
		plugin, err = controller.StartContextWithOptions(ctx, data, winhost.NewManager, controller.Options{Host: server})
		if err != nil {
			return fmt.Errorf("start Coherence: %w", err)
		}
		return nil
	}, func(ctx context.Context, command string, args json.RawMessage) (any, error) {
		return plugin.Invoke(ctx, command, args)
	}, func() {
		if plugin != nil {
			closeErr = plugin.Close()
		}
	})
	if err := errors.Join(serveErr, closeErr); err != nil {
		log.Fatal(err)
	}
}

func launchShortcut(args []string) error {
	flags := flag.NewFlagSet("launch-shortcut", flag.ContinueOnError)
	dataDir := flags.String("data-dir", "", "Coherence data directory")
	var launch protocol.ShortcutLaunch
	flags.StringVar(&launch.BundleID, "bundle-id", "", "macOS application bundle ID")
	flags.StringVar(&launch.Path, "path", "", "macOS application path")
	flags.Func("arg", "macOS application argument (repeatable)", func(value string) error {
		launch.Args = append(launch.Args, value)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	config, err := store.ReadConfig(*dataDir)
	if err != nil {
		return err
	}
	body, err := json.Marshal(launch)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/shortcut/launch", config.Port), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+config.Token)
	client := http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		detail, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		return fmt.Errorf("launch shortcut: %s: %s", resp.Status, detail)
	}
	return nil
}
