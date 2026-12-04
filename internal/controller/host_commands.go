package controller

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/reiasu2/reims-coherence/internal/bridge"
)

type HostVM struct {
	VM         string `json:"vm"`
	Name       string `json:"name"`
	DriverID   string `json:"driverId"`
	State      string `json:"state"`
	Authorized bool   `json:"authorized"`
}

var errHostUnavailable = errors.New("Reims-Go host RPC is unavailable")

func (c *Controller) hostVMs(ctx context.Context) ([]HostVM, error) {
	if c.hostRPC == nil {
		return nil, errHostUnavailable
	}
	var response struct {
		VMs []struct {
			VM         string `json:"vm"`
			Name       string `json:"name"`
			DriverID   string `json:"driver_id"`
			State      string `json:"state"`
			Authorized bool   `json:"authorized"`
		} `json:"vms"`
	}
	if err := c.hostRPC.Call(ctx, "host/vm.list", nil, &response); err != nil {
		return nil, fmt.Errorf("host/vm.list: %w", err)
	}
	vms := make([]HostVM, len(response.VMs))
	for i, vm := range response.VMs {
		vms[i] = HostVM(vm)
	}
	return vms, nil
}

type installTypeArgs struct {
	VM   string `json:"vm"`
	Text string `json:"text"`
}

func (c *Controller) installType(ctx context.Context, args installTypeArgs) (fields, error) {
	if c.hostRPC == nil {
		return nil, errHostUnavailable
	}
	if args.VM == "" {
		vms, err := c.hostVMs(ctx)
		if err != nil {
			return nil, err
		}
		var running *HostVM
		for i := range vms {
			if vms[i].State != "running" {
				continue
			}
			if running != nil {
				return nil, errors.New("multiple VMs are running; specify vm")
			}
			running = &vms[i]
		}
		if running == nil {
			return nil, errors.New("no_running_vm: no VM is running")
		}
		if !running.Authorized {
			return nil, fmt.Errorf("vm_access_disabled: enable allow_ai_access for VM %q", running.VM)
		}
		args.VM = running.VM
	}
	if args.Text == "" {
		args.Text = installCommand(c.gateway.Port(), c.store.Config().Token)
	}
	var response struct {
		Characters int `json:"characters"`
	}
	if err := c.hostRPC.Call(ctx, "host/console.type", args, &response); err != nil {
		return nil, fmt.Errorf("host/console.type: %w", err)
	}
	return fields{"typed": true, "vm": args.VM, "characters": response.Characters}, nil
}

func installCommand(port int, token string) string {
	return fmt.Sprintf("curl -fsSL \"http://%s:%d/install?token=%s\" | sh", bridge.HostForGuest, port, url.QueryEscape(token))
}
