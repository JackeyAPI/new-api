package common

import (
	"bytes"
	"io"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

func TestR16CacheBounds(t *testing.T) {
	var c BoundedCache[int, int]
	for i := 0; i < boundedEntries; i++ {
		c.LoadOrStore(i, i)
	}
	v, exists := c.LoadOrStore(0, 123)
	require.True(t, exists)
	require.Zero(t, v)
	c.LoadOrStore(boundedEntries, 7)
	_, ok := c.Load(1)
	require.False(t, ok)
	_, ok = c.Load(0)
	require.True(t, ok)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for n := range boundedEntries {
				c.LoadOrStore(i*boundedEntries+n, n)
			}
		})
	}
	wg.Wait()
	n := 0
	c.entries.Range(func(k, v any) bool { n++; return true })
	require.Equal(t, boundedEntries, n)
}

func TestR16ChunkedLimit(t *testing.T) {
	prev := GetDiskCacheConfig()
	t.Cleanup(func() { SetDiskCacheConfig(prev) })
	cfg := DiskCacheConfig{Enabled: true, ThresholdMB: 1, MaxSizeMB: 16, Path: t.TempDir()}
	SetDiskCacheConfig(cfg)
	const threshold = 1 << 20
	for _, size := range []int{threshold - 1, threshold, threshold + 31} {
		data := bytes.Repeat([]byte("z"), size)
		st, err := CreateBodyStorageFromReader(bytes.NewReader(data), -1, threshold+31)
		require.NoError(t, err)
		require.Equal(t, size >= threshold, st.IsDisk())
		got, err := st.Bytes()
		require.NoError(t, err)
		require.Equal(t, data, got)
		require.NoError(t, st.Close())
	}
	data := bytes.Repeat([]byte("q"), threshold+1)
	_, err := CreateBodyStorageFromReader(bytes.NewReader(data), -1, threshold)
	require.True(t, IsRequestBodyTooLargeError(err))
	for _, size := range []int{3, threshold + 1} {
		_, err = CreateBodyStorageFromReader(io.MultiReader(bytes.NewReader(data[:size]), iotest.ErrReader(io.ErrUnexpectedEOF)), -1, threshold+3)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	}
	cfg.ThresholdMB = 0
	SetDiskCacheConfig(cfg)
	st, err := CreateBodyStorageFromReader(bytes.NewReader(data[:3]), -1, threshold)
	require.NoError(t, err)
	require.True(t, st.IsDisk())
	require.NoError(t, st.Close())
}
