package tooling

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

var lockMu sync.Mutex
var locks = map[string]*sync.Mutex{}

// AcquireLock acquires an in-process mutex for the given tool+version,
// plus a Unix advisory file lock (Linux + macOS only) at
// ~/.plate/tools/.lock/<name>-<version>.lock to guard multi-process races.
// Returns an unlock func that releases both locks.
// Cross-platform file locking is deferred to phase 2.
func AcquireLock(name, version string) (unlock func(), err error) {
	key := name + "/" + version

	lockMu.Lock()
	mu, ok := locks[key]
	if !ok {
		mu = &sync.Mutex{}
		locks[key] = mu
	}
	lockMu.Unlock()

	mu.Lock()

	lockDir := filepath.Join(CacheRoot(), ".lock")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	lockPath := filepath.Join(lockDir, fmt.Sprintf("%s-%s.lock", name, version))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		mu.Unlock()
		return nil, fmt.Errorf("acquire file lock: %w", err)
	}

	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck
		f.Close()
		mu.Unlock()
	}, nil
}
