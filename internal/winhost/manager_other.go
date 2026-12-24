//go:build !windows

package winhost

import (
	"errors"

	"github.com/reiasu2/reims-coherence/internal/protocol"
)

type unsupportedManager struct{}

var errUnsupported = errors.New("native window hosting requires Windows")

func NewManager(_ Callbacks) Manager { return unsupportedManager{} }

func (unsupportedManager) OpenWindow(WindowSpec) error          { return errUnsupported }
func (unsupportedManager) UpdateWindow(WindowSpec) error        { return errUnsupported }
func (unsupportedManager) PushFrame(protocol.FramePacket) error { return errUnsupported }
func (unsupportedManager) CloseWindow(uint32) error             { return nil }
func (unsupportedManager) HasWindow(uint32) bool                { return false }
func (unsupportedManager) WindowBounds(uint32) (int, int, int, int, bool) {
	return 0, 0, 0, 0, false
}
func (unsupportedManager) WindowCaptureTarget(uint32) protocol.CaptureTarget {
	return protocol.CaptureTarget{}
}
func (unsupportedManager) OpenWindowIDs() []uint32             { return []uint32{} }
func (unsupportedManager) SetPreferences(protocol.Preferences) {}
func (unsupportedManager) SetCursor(string)                    {}
func (unsupportedManager) BringToFront(uint32) error           { return errUnsupported }
func (unsupportedManager) Close() error                        { return nil }

func (unsupportedManager) PrepareFrame(protocol.FramePacket) (func(bool), error) {
	return nil, errUnsupported
}
