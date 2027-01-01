//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package mixin

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestRequestLog_LockTimeoutDoesNotBlockRequests(t *testing.T) {
	setupTestAPIHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(xRequestID, r.Header.Get(xRequestID))
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	})
	logPath := useTempRequestLogFile(t)

	// Hold an independent exclusive flock on the log file to simulate another hung process.
	holder, err := os.OpenFile(logPath, os.O_RDWR, 0o644)
	require.NoError(t, err)
	defer holder.Close()
	require.NoError(t, unix.Flock(int(holder.Fd()), unix.LOCK_EX))

	client := NewFromAccessToken("token")

	// 10 concurrent requests should all finish within roughly one lock timeout window,
	// not block indefinitely and not serially wait 10 * requestLogLockTimeout.
	const concurrency = 10
	start := time.Now()
	var wg sync.WaitGroup
	errCh := make(chan error, concurrency)
	for i := range concurrency {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := WithRequestID(context.Background(), fmt.Sprintf("locked-%d", idx))
			var out map[string]bool
			errCh <- client.Get(ctx, "/ok", nil, &out)
		}(i)
	}
	wg.Wait()
	close(errCh)
	elapsed := time.Since(start)

	for err := range errCh {
		require.NoError(t, err)
	}
	require.Less(t, elapsed, 4*requestLogLockTimeout, "concurrent requests must not pile up serially behind a stuck file lock")

	// Disabling the logger must also return quickly even while the external lock is held.
	closeStart := time.Now()
	require.NoError(t, UseRequestLogFile(""))
	require.Less(t, time.Since(closeStart), 2*requestLogLockTimeout)

	// Release external lock, re-enable logger, and verify subsequent requests log normally.
	require.NoError(t, unix.Flock(int(holder.Fd()), unix.LOCK_UN))
	require.NoError(t, UseRequestLogFile(logPath))

	var out map[string]bool
	require.NoError(t, client.Get(WithRequestID(context.Background(), "after-unlock"), "/ok", nil, &out))

	entries := readLogEntries(t, logPath)
	require.Len(t, entries, 1)
	require.Equal(t, "after-unlock", entries[0].RequestID)
}

func TestRequestLog_CreatedFileMode0666(t *testing.T) {
	logPath := useTempRequestLogFile(t)
	info, err := os.Stat(logPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o666), info.Mode().Perm())
}
