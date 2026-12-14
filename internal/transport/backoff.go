package transport

import "time"

const (
	initialBackoff = 1 * time.Second
	maxBackoff     = 30 * time.Second
)

// NextBackoff 返回第 attempt 次（从 0 开始）重连前的等待时间：每次翻倍，封顶 maxBackoff。
func NextBackoff(attempt int) time.Duration {
	delay := initialBackoff
	for range attempt {
		delay *= 2
		if delay >= maxBackoff {
			return maxBackoff
		}
	}

	return delay
}
