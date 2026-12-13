package main

import (
	"errors"
	"fmt"
	"io"
)

// Keep room for SQLite's WAL and normal server writes. Builds also need
// transient space for a checkout, the toolchain and compiler outputs.
const (
	appDiskReserve  int64 = 256 << 20
	appBuildMinimum int64 = 1 << 30
)

var errAppDiskPressure = errors.New("insufficient free disk space for app installation")

func diskPressure(free int64, err error) string {
	switch {
	case err != nil:
		return "unknown"
	case free <= appDiskReserve:
		return "critical"
	case free < appBuildMinimum:
		return "low"
	default:
		return "normal"
	}
}

func (sup *LocalSupervisor) checkSpace(dir string, minimum int64) error {
	probe := sup.diskFree
	if probe == nil {
		probe = runtimeStateDiskFree
	}
	free, err := probe(dir)
	// An unsupported filesystem probe must not disable app installations.
	if err == nil && free < minimum {
		return fmt.Errorf("%w: %d MiB available, need at least %d MiB. Free space and retry", errAppDiskPressure, free>>20, (minimum+(1<<20)-1)>>20)
	}
	return nil
}

// Recheck as a download or extraction grows, including streams with no
// Content-Length. Never count the old running version as reclaimable space.
type appDiskWriter struct {
	sup       *LocalSupervisor
	dir       string
	dst       io.Writer
	remaining int64
}

func (w *appDiskWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		const window = 4 << 20
		w.remaining = max(window, int64(len(p)))
		if err := w.sup.checkSpace(w.dir, appDiskReserve+w.remaining); err != nil {
			return 0, err
		}
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}
