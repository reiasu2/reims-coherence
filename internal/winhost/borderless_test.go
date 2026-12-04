package winhost

import "testing"

func TestBorderlessResizeHit(t *testing.T) {
	for _, tc := range []struct {
		name string
		x, y int
		want uintptr
	}{
		{"left", 4, 50, 10},
		{"right", 195, 50, 11},
		{"top", 100, 4, 12},
		{"top left", 4, 4, 13},
		{"top right", 195, 4, 14},
		{"bottom", 100, 95, 15},
		{"bottom left", 4, 95, 16},
		{"bottom right", 195, 95, 17},
		{"inside top left", 5, 5, 1},
		{"inside bottom right", 194, 94, 1},
		{"outside", 200, 50, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := borderlessResizeHit(200, 100, tc.x, tc.y, 5); got != tc.want {
				t.Errorf("hit = %d, want %d", got, tc.want)
			}
			if got := borderlessResizeHit(200, 100, tc.x, tc.y, 0); got != htClient {
				t.Errorf("maximized hit = %d, want %d", got, htClient)
			}
		})
	}
}

func TestInBorderlessDragStrip(t *testing.T) {
	for _, tc := range []struct {
		name               string
		x, y, height, edge int
		want               bool
	}{
		{"first draggable pixel", 76, 5, 100, 5, true},
		{"last draggable pixel", 194, 35, 100, 5, true},
		{"traffic lights", 75, 20, 100, 5, false},
		{"top resize edge", 76, 4, 100, 5, false},
		{"right resize edge", 195, 20, 100, 5, false},
		{"bottom resize edge in short window", 100, 25, 30, 5, false},
		{"below strip", 100, 36, 100, 5, false},
		{"maximized top right", 199, 0, 100, 0, true},
		{"outside maximized right", 200, 0, 100, 0, false},
		{"outside maximized top", 100, -1, 100, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := inBorderlessDragStrip(tc.x, tc.y, 200, tc.height, tc.edge, 76, 36); got != tc.want {
				t.Errorf("in strip = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDragThresholdReached(t *testing.T) {
	for _, tc := range []struct {
		dx, dy, threshold int
		want              bool
	}{
		{0, 0, 4, false},
		{3, -3, 4, false},
		{4, 0, 4, true},
		{-4, 0, 4, true},
		{0, 4, 4, true},
		{0, -4, 4, true},
		{5, 5, 6, false},
		{-7, 0, 6, true},
	} {
		if got := dragThresholdReached(tc.dx, tc.dy, tc.threshold); got != tc.want {
			t.Errorf("dragThresholdReached(%d, %d, %d) = %v, want %v", tc.dx, tc.dy, tc.threshold, got, tc.want)
		}
	}
}
