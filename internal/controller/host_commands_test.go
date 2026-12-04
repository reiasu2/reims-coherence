package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type hostCallFunc func(context.Context, string, any, any) error

func (f hostCallFunc) Call(ctx context.Context, method string, params, result any) error {
	return f(ctx, method, params, result)
}

const runningVM = `{"vm":"qemu:macOS","name":"macOS","driver_id":"qemu","state":"running","authorized":true}`
const stoppedVM = `{"vm":"qemu:other","state":"stopped","authorized":true}`
const unauthorizedVM = `{"vm":"qemu:private","state":"running","authorized":false}`

func TestHostVMListAndStatus(t *testing.T) {
	f := newFixture(t)
	parentDeadline, _ := f.ctx.Deadline()
	calls := 0
	f.hostRPC = hostCallFunc(func(ctx context.Context, method string, params, result any) error {
		calls++
		if method != "host/vm.list" || params != nil {
			t.Fatalf("unexpected host call %s with %v", method, params)
		}
		if !f.mu.TryLock() {
			t.Fatal("VM list called with controller mutex held")
		}
		f.mu.Unlock()
		if deadline, ok := ctx.Deadline(); calls == 2 && (!ok || !deadline.Before(parentDeadline)) {
			t.Fatal("status VM list should have a shorter deadline")
		}
		return json.Unmarshal([]byte(`{"vms":[`+runningVM+`]}`), result)
	})
	want := []HostVM{{VM: "qemu:macOS", Name: "macOS", DriverID: "qemu", State: "running", Authorized: true}}
	for _, command := range []string{"vms-list", "status"} {
		got := f.invoke(command, `{}`)["vms"]
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s vms = %+v, want %+v", command, got, want)
		}
		payload, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(payload) != `[{"vm":"qemu:macOS","name":"macOS","driverId":"qemu","state":"running","authorized":true}]` {
			t.Fatalf("%s vms JSON = %s", command, payload)
		}
	}
	if calls != 2 {
		t.Fatalf("host VM list called %d times, want 2", calls)
	}
}

func TestHostUnavailableAndListFailure(t *testing.T) {
	f := newFixture(t)
	for _, command := range []string{"vms-list", "install-type"} {
		if _, err := f.Invoke(f.ctx, command, nil); !errors.Is(err, errHostUnavailable) {
			t.Fatalf("%s error = %v, want host unavailable", command, err)
		}
	}
	if got := f.invoke("status", `{}`)["vms"]; !reflect.DeepEqual(got, []HostVM{}) {
		t.Fatalf("status vms without host = %#v, want empty array", got)
	}
	hostErr := errors.New("VM inventory unavailable")
	f.hostRPC = hostCallFunc(func(_ context.Context, method string, _, _ any) error {
		if method != "host/vm.list" {
			t.Fatalf("unexpected host call %s", method)
		}
		return hostErr
	})
	for _, command := range []string{"vms-list", "install-type"} {
		if _, err := f.Invoke(f.ctx, command, nil); !errors.Is(err, hostErr) {
			t.Fatalf("%s error = %v, want host error", command, err)
		}
	}
	if got := f.invoke("status", `{}`)["vms"]; !reflect.DeepEqual(got, []HostVM{}) {
		t.Fatalf("status vms after host failure = %#v, want empty array", got)
	}
}

func TestInstallType(t *testing.T) {
	f := newFixture(t)
	defaultText := f.invoke("status", `{}`)["gateway"].(fields)["installCommand"].(string)
	wantDefault := fmt.Sprintf(`curl -fsSL "http://10.0.2.2:%d/install?token=%s" | sh`, f.gateway.Port(), f.store.Config().Token)
	if defaultText != wantDefault {
		t.Fatal("status did not return the current gateway's install command")
	}
	for _, tt := range []struct {
		name, args, inventory, wantVM, wantText, wantErr string
	}{
		{name: "one running VM", args: `{}`, inventory: stoppedVM + `,` + runningVM, wantVM: "qemu:macOS", wantText: defaultText},
		{name: "multiple running VMs", args: `{}`, inventory: runningVM + `,` + unauthorizedVM, wantErr: "specify vm"},
		{name: "no running VM", args: `{}`, inventory: stoppedVM, wantErr: "no_running_vm"},
		{name: "unauthorized VM", args: `{}`, inventory: unauthorizedVM, wantErr: "vm_access_disabled"},
		{name: "explicit VM", args: `{"vm":"qemu:selected","text":"echo hi"}`, wantVM: "qemu:selected", wantText: "echo hi"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			f.hostRPC = hostCallFunc(func(_ context.Context, method string, params, result any) error {
				calls = append(calls, method)
				if !f.mu.TryLock() {
					t.Fatal("host called with controller mutex held")
				}
				f.mu.Unlock()
				switch method {
				case "host/vm.list":
					return json.Unmarshal([]byte(`{"vms":[`+tt.inventory+`]}`), result)
				case "host/console.type":
					payload, err := json.Marshal(params)
					if err != nil {
						return err
					}
					var request map[string]string
					if err := json.Unmarshal(payload, &request); err != nil {
						return err
					}
					if !reflect.DeepEqual(request, map[string]string{"vm": tt.wantVM, "text": tt.wantText}) {
						t.Fatal("host did not receive the expected VM and text")
					}
					return json.Unmarshal([]byte(`{"characters":7}`), result)
				default:
					t.Fatalf("unexpected host call %s", method)
					return nil
				}
			})
			got, err := f.Invoke(f.ctx, "install-type", json.RawMessage(tt.args))
			var wantCalls []string
			if tt.inventory != "" {
				wantCalls = append(wantCalls, "host/vm.list")
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("install-type error = %v, want %q", err, tt.wantErr)
				}
			} else {
				wantCalls = append(wantCalls, "host/console.type")
				want := fields{"typed": true, "vm": tt.wantVM, "characters": 7}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("install-type = %#v, %v, want %#v", got, err, want)
				}
			}
			if !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("host calls = %v, want %v", calls, wantCalls)
			}
		})
	}
}
