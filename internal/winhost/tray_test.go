package winhost

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestTrayMenuItems(t *testing.T) {
	state := TrayState{Enabled: true}
	items := state.menuItems()
	if len(items) != 4 || !items[0].disabled || items[0].label != "macOS 应用融合 · 未连接" ||
		items[2].action != trayToggleVM || !items[3].disabled {
		t.Fatalf("disconnected items = %+v", items)
	}
	state.Connected, state.VMWindowHidden = true, true
	state.Windows = []TrayWindow{
		{ID: 1, PID: 10, AppName: "Editor", Title: "Draft", Open: true},
		{ID: 2, PID: 20, AppName: "Finder", Title: "Documents"},
	}
	state.Apps = []TrayApp{
		{Name: "z pinned", BundleID: "pinned", Pinned: true},
		{Name: "A pinned", Path: "/pinned.app", Pinned: true},
	}
	for i := 35; i >= 1; i-- {
		state.Apps = append(state.Apps, TrayApp{Name: fmt.Sprintf("App %02d", i)})
	}
	items = state.menuItems()
	if items[0].label != "macOS 应用融合 · 已连接 (1 个融合窗)" ||
		items[2].label != "● Editor — Draft" || items[2].action != trayFocus ||
		items[2].window != state.Windows[0] || items[3].children[0].action != trayRetract ||
		items[3].children[0].window != state.Windows[0] || items[4].action != trayOpen ||
		items[4].label != "↗ 弹出: Finder — Documents" || items[4].window != state.Windows[1] {
		t.Fatalf("window items = %+v", items)
	}
	launch := items[5].children
	if len(launch) != 31 || launch[0].app != state.Apps[1] || launch[1].app != state.Apps[0] ||
		launch[2].action != 0 || launch[3].label != "App 01" || launch[30].label != "App 28" ||
		launch[30].action != trayLaunch {
		t.Fatalf("launch items = %+v", launch)
	}
	if vm, all := items[len(items)-2], items[len(items)-1]; vm.label != "显示虚拟机主窗口" ||
		vm.action != trayToggleVM || all.action != trayRetractAll || all.disabled {
		t.Fatalf("last items = %+v", items[len(items)-2:])
	}

	for i := uint32(3); i <= 7; i++ {
		state.Windows = append(state.Windows, TrayWindow{ID: i, Title: fmt.Sprint(i)})
	}
	items = state.menuItems()
	if items[4].label != "弹出后台窗口" || len(items[4].children) != 6 ||
		items[4].children[5].window.ID != 7 || items[4].children[5].action != trayOpen {
		t.Fatalf("background submenu = %+v", items[4])
	}
	if !slices.IsSortedFunc(state.Apps[2:], func(a, b TrayApp) int { return strings.Compare(b.Name, a.Name) }) {
		t.Fatal("menu construction reordered snapshot")
	}
}
