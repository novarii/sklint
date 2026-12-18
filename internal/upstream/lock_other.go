//go:build !unix

package upstream

import (
	"fmt"
	"os"
	"time"
)

// lockFile without OS advisory locks: an exclusive-create lock file, taken
// over only when it is clearly abandoned (older than ten minutes).
func lockFile(lock string, wait time.Duration) (func(), error) {
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { os.Remove(lock) }, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		if fi, err := os.Stat(lock); err == nil && time.Since(fi.ModTime()) > 10*time.Minute {
			os.Remove(lock)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is held by another sklint run (remove it if none is running)", lock)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
