package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"

	"github.com/reiasu2/reims-coherence/internal/controller"
	"github.com/reiasu2/reims-coherence/internal/sidecar"
	"github.com/reiasu2/reims-coherence/internal/store"
	"github.com/reiasu2/reims-coherence/internal/winhost"
)

type initializeOutput struct {
	output     io.Writer
	initialize func() error
}

// Serve publishes DataDir before writing its initialization response.
func (w initializeOutput) Write(p []byte) (int, error) {
	if err := w.initialize(); err != nil {
		return 0, err
	}
	return w.output.Write(p)
}

func main() {
	var server *sidecar.Server
	var mu sync.Mutex
	var plugin *controller.Controller
	var closed bool
	var closeErr error
	initialize := func() error {
		mu.Lock()
		defer mu.Unlock()
		dataDir := server.DataDir()
		if closed || plugin != nil || dataDir == "" {
			return nil
		}
		data, err := store.Open(dataDir)
		if err != nil {
			return fmt.Errorf("open Coherence store: %w", err)
		}
		plugin, err = controller.Start(data, winhost.NewManager)
		if err != nil {
			return fmt.Errorf("start Coherence: %w", err)
		}
		return nil
	}

	server = sidecar.New(os.Stdin, initializeOutput{output: os.Stdout, initialize: initialize})
	serveErr := server.Serve(func(ctx context.Context, command string, args json.RawMessage) (any, error) {
		mu.Lock()
		current := plugin
		mu.Unlock()
		if current == nil {
			return nil, errors.New("Coherence has not been initialized")
		}
		return current.Invoke(ctx, command, args)
	}, func() {
		mu.Lock()
		closed = true
		current := plugin
		mu.Unlock()
		if current != nil {
			closeErr = current.Close()
		}
	})
	if err := errors.Join(serveErr, closeErr); err != nil {
		log.Fatal(err)
	}
}
