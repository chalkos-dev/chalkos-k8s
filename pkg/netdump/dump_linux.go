// Package netdump reads complete netlink dumps despite transient network changes.
package netdump

import (
	"errors"
	"fmt"
	"time"

	"github.com/vishvananda/netlink"
)

// Complete retries the entire read if the kernel interrupted a dump.
// Wait 10 ms and then 20 ms to let a burst of link changes settle.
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
