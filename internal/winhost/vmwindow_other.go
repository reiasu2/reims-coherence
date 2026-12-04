//go:build !windows

package winhost

type VMWindowHider struct{}

func (*VMWindowHider) SetHidden(bool) {}
