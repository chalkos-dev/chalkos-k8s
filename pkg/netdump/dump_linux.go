// Package netdump reads complete netlink dumps despite transient network changes.
package netdump

import (
	"errors"
	"fmt"
	"time"

	"github.com/vishvananda/netlink"
)

// Complete runs read again if the kernel interrupted a dump. It first waits 10 ms and then 20 ms,
// so that a burst of link changes can settle.
func Complete[T any](read func() ([]T, error)) ([]T, error) {
	const attempts = 3
	for i := 0; ; i++ {
		out, err := read()
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, netlink.ErrDumpInterrupted) {
			return nil, err
		}
		if i+1 == attempts {
			return nil, fmt.Errorf("incomplete network read after %d attempts: %w", attempts, err)
		}
		time.Sleep(10 * time.Millisecond << i)
	}
}
