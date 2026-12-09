package jobs

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benerages/pixsheaf/internal/jobproto"
)

// defaultLimits mirror the configuration defaults, with sizes scaled down
// (1 MB becomes 10 bytes) and the per-client limits set as in the API.
func defaultLimits() Limits {
	return Limits{
		MaxUploadBytes: 250, MaxJobBytes: 2500, MaxFiles: 50, MaxOutputBytes: 1000,
		MaxInputPixels: 100, MaxOutputPixels: 200, MaxFrames: 3,
		MaxConcurrency: 2, MaxQueued: 200, MaxJobs: 200, MaxJobsPerClient: 10,
		MaxUploadsPerClient: 3, MaxQueuedPerClient: 50,
		MaxArchiveBytes: 1000, MaxArchiveEntries: 1000, MaxStoredBytes: 3840,
		TTL: time.Minute, LeaseTimeout: 10 * time.Second,
	}
}

func limitsManager(t *testing.T, lim Limits) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := New(dir, lim)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, dir
}

// TestSlowUploadsDoNotBlockOthers: uploads that send their bytes slowly
// hold only what they sent, and one client cannot open more than its
// share of uploads.
func TestSlowUploadsDoNotBlockOthers(t *testing.T) {
	m, _ := limitsManager(t, defaultLimits())
	slow, _, _ := m.Create([]byte(`{}`), 50, Naming{}, "slow")
	var writers []*io.PipeWriter
	var wg sync.WaitGroup
	for range 3 {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		wg.Go(func() { _, _ = m.AddFile(slow.ID, "a.png", pr, 1000) })
		// The sniffed head arrives, then the upload stalls.
		if _, err := pw.Write(append(append([]byte{}, pngHeader...), "pad"...)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.AddFile(slow.ID, "a.png", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrBusy) {
		t.Errorf("fourth upload of one client: err = %v, want ErrBusy", err)
	}
	other, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "other")
	if _, err := m.AddFile(other.ID, "b.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Errorf("upload of another client while three uploads stall: %v", err)
	}
	for _, w := range writers {
		_ = w.Close()
	}
	wg.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.receiving != 0 || len(m.clientUploads) != 0 {
		t.Errorf("receiving %d, client uploads %v after all uploads ended", m.receiving, m.clientUploads)
	}
}

// TestClientQueueLimit: one client fills at most its share of the queue;
// a full batch always fits, a second one waits.
func TestClientQueueLimit(t *testing.T) {
	lim := defaultLimits()
	lim.MaxFiles, lim.MaxQueuedPerClient, lim.MaxQueued = 10, 10, 15
	m, _ := limitsManager(t, lim)
	first, _, _ := m.Create([]byte(`{}`), 10, Naming{}, "greedy")
	for i := range 10 {
		if _, err := m.AddFile(first.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
			t.Fatalf("upload %d of a full batch: %v", i, err)
		}
	}
	second, _, _ := m.Create([]byte(`{}`), 10, Naming{}, "greedy")
	if _, err := m.AddFile(second.ID, "a.png", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrBusy) {
		t.Errorf("upload beyond the client's share: err = %v, want ErrBusy", err)
	}
	other, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "other")
	if _, err := m.AddFile(other.ID, "b.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Errorf("upload of another client: %v", err)
	}
	// Once a file of the greedy client is processed, it may upload again.
	for range 2 {
		finish(t, m, "webp", 1, 1)
	}
	if _, err := m.AddFile(second.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Errorf("upload after processing: %v", err)
	}
}

// TestArchiveEntriesIgnoreClientQueueLimit: the images of an archive are
// queued even beyond the client's share; only further uploads wait.
func TestArchiveEntriesIgnoreClientQueueLimit(t *testing.T) {
	lim := defaultLimits()
	lim.MaxQueuedPerClient = 2
	m, _ := limitsManager(t, lim)
	j, _, _ := m.Create([]byte(`{}`), 2, Naming{}, "c")
	if _, err := m.AddFile(j.ID, "photos.zip", bytes.NewReader(zipHeader), -1); err != nil {
		t.Fatal(err)
	}
	task := claimTask(t, m)
	png := string(pngHeader)
	output := png + png + png
	resp := jobproto.Response{OutputBytes: int64(len(output)), Entries: []jobproto.ArchiveEntry{
		{Name: "1.png", Bytes: int64(len(png))},
		{Name: "2.png", Bytes: int64(len(png))},
		{Name: "3.png", Bytes: int64(len(png))},
	}}
	if err := m.Complete(task.ID, resp, strings.NewReader(output)); err != nil {
		t.Fatal(err)
	}
	if n := m.queue.clientLen("c"); n != 3 {
		t.Fatalf("%d queued entries, want 3", n)
	}
	if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrBusy) {
		t.Errorf("upload while the archive's images wait: err = %v, want ErrBusy", err)
	}
}

// TestFullBatchRunsThrough uploads 50 files with three parallel uploads,
// as the web UI does, and processes them: with the default limits no
// upload is turned away, and the ZIP contains all 50 results.
func TestFullBatchRunsThrough(t *testing.T) {
	m, dir := limitsManager(t, defaultLimits())
	j, _, err := m.Create([]byte(`{}`), 50, Naming{}, "browser")
	if err != nil {
		t.Fatal(err)
	}
	files := make(chan int, 50)
	for i := range 50 {
		files <- i
	}
	close(files)
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range files {
				img := append(append([]byte{}, pngHeader...), strings.Repeat("x", 10)...)
				if _, err := m.AddFile(j.ID, "photo.png", bytes.NewReader(img), int64(len(img))+200); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("%d of 50 uploads failed, first: %v", len(errs), errs[0])
	}
	for range 50 {
		finish(t, m, "webp", 1, 1)
	}
	d, err := m.TakeDownload(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !d.IsArchive() || len(d.Entries) != 50 {
		t.Fatalf("download has %d entries, want 50", len(d.Entries))
	}
	d.Release()
	if n := countFiles(t, dir); n != 0 || m.stored != 0 {
		t.Errorf("%d blobs, %d bytes stored after release", n, m.stored)
	}
}
