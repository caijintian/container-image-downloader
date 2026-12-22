//go:build !linux && !darwin && !freebsd

package server

type diskStats struct {
	TotalBytes uint64
	FreeBytes  uint64
	UsedBytes  uint64
	UsedPct    float64
}

func getDiskStats(path string) (diskStats, error) {
	return diskStats{}, nil
}
