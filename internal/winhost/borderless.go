package winhost

const (
	htClient      = 1
	htLeft        = 10
	htRight       = 11
	htTop         = 12
	htTopLeft     = 13
	htTopRight    = 14
	htBottom      = 15
	htBottomLeft  = 16
	htBottomRight = 17
)

func borderlessResizeHit(width, height, x, y, edge int) uintptr {
	if x < 0 || x >= width || y < 0 || y >= height {
		return htClient
	}
	left, right := x < edge, x >= width-edge
	switch {
	case y < edge:
		if left {
			return htTopLeft
		}
		if right {
			return htTopRight
		}
		return htTop
	case y >= height-edge:
		if left {
			return htBottomLeft
		}
		if right {
			return htBottomRight
		}
		return htBottom
	case left:
		return htLeft
	case right:
		return htRight
	default:
		return htClient
	}
}

func inBorderlessDragStrip(x, y, width, height, edge, leftInset, stripHeight int) bool {
	return x >= max(edge, leftInset) && x < width-edge &&
		y >= edge && y < min(stripHeight, height-edge)
}

func dragThresholdReached(dx, dy, threshold int) bool {
	return max(dx, -dx, dy, -dy) >= threshold
}
