package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiskPressureThresholds(t *testing.T) {
	for _, tc := range []struct {
		bytes int64
		err   error
		want  string
	}{
		{0, nil, "critical"},
		{appDiskReserve, nil, "critical"},
		{appDiskReserve + 1, nil, "low"},
		{appBuildMinimum, nil, "normal"},
		{0, os.ErrPermission, "unknown"},
	} {
		if got := diskPressure(tc.bytes, tc.err); got != tc.want {
			t.Fatalf("%d: %s", tc.bytes, got)
		}
	}
}

func TestDiskPressureRejectsNewBuildButAllowsCachedApp(t *testing.T) {
	sup := NewLocalSupervisor(t.TempDir())
	m, data := artifactFixture(t, []byte("bin"), nil)
	free := appBuildMinimum - 1
	sup.diskFree = func(string) (int64, error) { return free, nil }
	if _, err := sup.BuildFromSourceBinary(m, nil); !errors.Is(err, errAppDiskPressure) {
		t.Fatalf("source build not rejected before clone: %v", err)
	}
	if _, _, err := sup.BuildFromLocalSource(1, m, t.TempDir(), nil, nil, nil); !errors.Is(err, errAppDiskPressure) {
		t.Fatalf("local build not rejected before compilation: %v", err)
	}
	localArtifact(t, m, data)
	bin, err := sup.BuildFromSourceBinary(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	free = 0
	if got, err := sup.BuildFromSourceBinary(m, nil); err != nil || got != bin {
		t.Fatalf("cache hit blocked: %q, %v", got, err)
	}
	if _, err := sup.fetchBinary(m.Name, "2.0", "missing"); !errors.Is(err, errAppDiskPressure) {
		t.Fatalf("empty disk allowed download: %v", err)
	}
}

func TestDiskPressureRechecksStream(t *testing.T) {
	sup := NewLocalSupervisor(t.TempDir())
	free := appBuildMinimum
	sup.diskFree = func(string) (int64, error) { return free, nil }
	w := &appDiskWriter{sup: sup, dir: sup.cacheDir, dst: io.Discard}
	if _, err := w.Write(make([]byte, 4<<20)); err != nil {
		t.Fatal(err)
	}
	free = appDiskReserve
	if n, err := w.Write([]byte("next")); n != 0 || !errors.Is(err, errAppDiskPressure) {
		t.Fatalf("continued writing at reserve: %d %v", n, err)
	}
}

func TestDiskPressureCleansPartialInstalls(t *testing.T) {
	for _, phase := range []string{"binary", "download", "extract"} {
		t.Run(phase, func(t *testing.T) {
			sup := NewLocalSupervisor(t.TempDir())
			m, data := artifactFixture(t, []byte("bin"), nil)
			localArtifact(t, m, data)
			calls := 0
			sup.diskFree = func(path string) (int64, error) {
				calls++
				if phase == "extract" && filepath.Base(filepath.Dir(path)) == "artifacts" || phase != "extract" && calls > 1 {
					return appDiskReserve, nil
				}
				return appBuildMinimum, nil
			}
			dir := filepath.Join(sup.cacheDir, m.Name, m.Version)
			var err error
			if phase == "binary" {
				_, err = sup.fetchBinary(m.Name, m.Version, m.Runtime.Artifacts[localPlatform()].URL)
			} else {
				dir = filepath.Join(dir, "artifacts")
				_, err = sup.BuildFromSourceBinary(m, nil)
			}
			if !errors.Is(err, errAppDiskPressure) {
				t.Fatalf("expected low space, got %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("partial files: %v %v", entries, err)
			}
		})
	}
}

func TestDiskPressureAuditDistinguishesZeroFromUnknown(t *testing.T) {
	audit := &securityAuditLog{opts: securityAuditOptions{LowDiskBytes: appBuildMinimum}}
	if audit.Health().DiskLow {
		t.Fatal("unmeasured disk reported as full")
	}
	audit.diskCheckedAt = time.Now()
	if h := audit.Health(); !h.DiskLow || !h.Degraded {
		t.Fatal("full disk reported as healthy")
	}
	audit.diskFree = appBuildMinimum
	if audit.Health().DiskLow {
		t.Fatal("low space warning did not clear")
	}
}
