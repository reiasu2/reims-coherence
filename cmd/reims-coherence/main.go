package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/reiasu2/reims-coherence/internal/controller"
	"github.com/reiasu2/reims-coherence/internal/sidecar"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
)

func main() {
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
