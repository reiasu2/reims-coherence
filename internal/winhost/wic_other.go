//go:build !windows

package winhost

func decodeImageWithWIC([]byte, int, int) ([]byte, bool, error) {
	return nil, false, nil
}
