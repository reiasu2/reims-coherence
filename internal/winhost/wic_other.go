//go:build !windows

package winhost

func decodeJPEGWithWIC([]byte, int, int) ([]byte, bool, error) {
	return nil, false, nil
}
