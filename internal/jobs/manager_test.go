package jobs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/benerages/pixsheaf/internal/jobproto"
)

var pngHeader = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")

func testLimits() Limits {
	return Limits{
		MaxUploadBytes: 1000, MaxJobBytes: 5000, MaxFiles: 10, MaxOutputBytes: 1000,
		MaxInputPixels: 100, MaxOutputPixels: 200, MaxFrames: 3,
		MaxConcurrency: 1, MaxQueued: 2, MaxJobs: 3, MaxJobsPerClient: 3, MaxStoredBytes: 1 << 20,
		TTL: time.Minute, LeaseTimeout: 10 * time.Second,
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newManager(t *testing.T) (*Manager, *clock, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := New(dir, testLimits())
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	m.now = c.now
	t.Cleanup(func() { _ = m.Close() })
	return m, c, dir
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func claim(t *testing.T, m *Manager) Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	task, err := m.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func okResponse(n int) jobproto.Response {
	return jobproto.Response{
		Output:      &jobproto.ImageInfo{Format: "webp", Width: 1, Height: 1, Pages: 1},
		OutputBytes: int64(n),
	}
}

func TestSingleFileLifecycle(t *testing.T) {
	m, _, dir := newManager(t)
	j, token, err := m.Create([]byte(`{"version":1,"steps":[]}`), 1, Naming{}, "client")
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 43 || len(j.ID) != 22 || j.Status != JobOpen {
		t.Fatalf("token %d chars, id %d chars, status %s", len(token), len(j.ID), j.Status)
	}
	if err := m.Authorize(j.ID, token); err != nil {
		t.Fatal(err)
	}
	// Change the last character to one that surely differs: a fixed "A"
	// matched the real token whenever that already ended in "A".
	last := "A"
	if token[42] == 'A' {
		last = "B"
	}
	for _, bad := range []string{"", token[:42] + last, "x"} {
		if err := m.Authorize(j.ID, bad); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("token %q: err = %v", bad, err)
		}
	}

	f, err := m.AddFile(j.ID, "../../etc/Holiday photo.HEIC", bytes.NewReader(pngHeader), -1)
	if err != nil {
		t.Fatal(err)
	}
	if f.Status != FileQueued || f.InputFormat != "png" || f.InputBytes != int64(len(pngHeader)) {
		t.Errorf("file %+v", f)
	}
	if _, err := m.AddFile(j.ID, "b.png", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrNotOpen) {
		t.Errorf("second upload: err = %v, want ErrNotOpen", err)
	}
	if _, err := m.TakeDownload(j.ID); !errors.Is(err, ErrNotReady) {
		t.Errorf("early download: err = %v, want ErrNotReady", err)
	}

	task := claim(t, m)
	in, _ := io.ReadAll(task.Input)
	_ = task.Input.Close()
	if !bytes.Equal(in, pngHeader) || task.Request.Op != jobproto.OpProcess || task.Request.MaxPixels != 100 ||
		task.Request.MaxFrames != 3 || string(task.Request.Pipeline) != `{"version":1,"steps":[]}` {
		t.Errorf("task %+v", task.Request)
	}
	if got, _ := m.Get(j.ID); got.Status != JobProcessing || got.Files[0].Status != FileProcessing {
		t.Errorf("while processing: %s / %s", got.Status, got.Files[0].Status)
	}

	if err := m.Complete(task.ID, okResponse(5), strings.NewReader("RIFFx")); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(j.ID)
	if got.Status != JobDone || got.Files[0].OutputName != "Holiday photo.webp" || got.Files[0].OutputBytes != 5 {
		t.Errorf("done: %+v", got)
	}
	if n := countFiles(t, dir); n != 1 {
		t.Errorf("%d blobs after processing, want 1 (the output)", n)
	}

	dl, err := m.TakeDownload(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := dl.(*FileDownload)
	if !ok {
		t.Fatalf("download is %T, want *FileDownload", dl)
	}
	body, _ := io.ReadAll(d.File)
	_ = d.File.Close()
	if string(body) != "RIFFx" || d.Name != "Holiday photo.webp" || d.ContentType != "image/webp" || d.Size != 5 {
		t.Errorf("download %q %+v", body, d)
	}
	if _, err := m.TakeDownload(j.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second download: err = %v, want ErrNotFound", err)
	}
	// The result counts against the storage until the download is released.
	if n := countFiles(t, dir); n != 1 || m.Stats().StoredBytes != 5 {
		t.Errorf("%d blobs, %d bytes stored while downloading, want 1 and 5", n, m.Stats().StoredBytes)
	}
	d.Release()
	if n := countFiles(t, dir); n != 0 || m.Stats().StoredBytes != 0 {
		t.Errorf("%d blobs, %d bytes stored after release, want 0", n, m.Stats().StoredBytes)
	}
	if err := m.Complete(task.ID, okResponse(5), strings.NewReader("RIFFx")); !errors.Is(err, ErrUnknownTask) {
		t.Errorf("second result: err = %v, want ErrUnknownTask", err)
	}
}

func TestUploadRejected(t *testing.T) {
	m, _, dir := newManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "x", strings.NewReader("<svg>"), -1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("svg: err = %v", err)
	}
	big := append(bytes.Clone(pngHeader), make([]byte, 1000)...)
	if _, err := m.AddFile(j.ID, "x", bytes.NewReader(big), -1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("big: err = %v", err)
	}
	if _, err := m.AddFile("nope", "x", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown job: err = %v", err)
	}
	if n := countFiles(t, dir); n != 0 {
		t.Errorf("%d blobs left, want 0", n)
	}
	// A rejected upload does not use up the job's slot.
	if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
		t.Errorf("valid upload after rejects: %v", err)
	}
}

func TestQueueAndJobLimits(t *testing.T) {
	m, _, _ := newManager(t)
	for i := range 2 {
		j, _, err := m.Create([]byte(`{}`), 1, Naming{}, "client")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
			t.Fatalf("upload %d: %v", i, err)
		}
	}
	j, _, err := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrBusy) {
		t.Errorf("full queue: err = %v, want ErrBusy", err)
	}
	if _, _, err := m.Create([]byte(`{}`), 1, Naming{}, "client"); !errors.Is(err, ErrTooManyJobs) {
		t.Errorf("fourth job: err = %v, want ErrTooManyJobs", err)
	}
	if _, _, err := m.Create([]byte(`{}`), 11, Naming{}, "client"); err == nil {
		t.Error("expectedFiles above the limit accepted")
	}
}

func TestStorageLimit(t *testing.T) {
	dir := t.TempDir()
	lim := testLimits()
	lim.MaxStoredBytes = 70 // room for two uploads of 29 bytes
	m, err := New(dir, lim)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	a, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	b, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	c, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(a.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	// A declared size that does not fit is refused before reading.
	if _, err := m.AddFile(b.ID, "x", bytes.NewReader(pngHeader), 1000); !errors.Is(err, ErrBusy) {
		t.Errorf("declared size: err = %v, want ErrBusy", err)
	}
	if _, err := m.AddFile(b.ID, "x", bytes.NewReader(pngHeader), int64(len(pngHeader))); err != nil {
		t.Fatal(err)
	}
	// Without a size, the upload fails when it reaches the limit, and its
	// partial blob is removed.
	if _, err := m.AddFile(c.ID, "x", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrBusy) {
		t.Errorf("overflow: err = %v, want ErrBusy", err)
	}
	if n := countFiles(t, dir); n != 2 {
		t.Errorf("%d blobs, want 2", n)
	}
	_ = m.Delete(a.ID)
	_ = m.Delete(b.ID)
	if stored, pending := m.blobs.usage(); stored != 0 || pending != 0 {
		t.Errorf("stored %d, pending %d after deleting everything", stored, pending)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	m, _, _ := newManager(t)
	for range 2 {
		j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
		if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
			t.Fatal(err)
		}
	}
	first := claim(t, m)
	_ = first.Input.Close()
	// MaxConcurrency is 1: the second claim waits until the first is done.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.Claim(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second claim: err = %v, want a timeout", err)
	}
	if err := m.Complete(first.ID, jobproto.Response{Error: &jobproto.Error{Code: "decode_failed", Message: "broken"}}, nil); err != nil {
		t.Fatal(err)
	}
	second := claim(t, m)
	_ = second.Input.Close()
}

func TestLeaseTimeoutAndExpiry(t *testing.T) {
	m, c, dir := newManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	task := claim(t, m)
	_ = task.Input.Close()

	c.t = c.t.Add(11 * time.Second)
	m.Sweep()
	got, _ := m.Get(j.ID)
	if got.Status != JobDone || got.Files[0].Status != FileFailed || got.Files[0].ErrorCode != jobproto.CodeTimeout {
		t.Errorf("after lease timeout: %+v", got)
	}
	if _, err := m.TakeDownload(j.ID); !errors.Is(err, ErrNoResult) {
		t.Errorf("download of a failed file: err = %v, want ErrNoResult", err)
	}
	// A late result is discarded.
	if err := m.Complete(task.ID, okResponse(1), strings.NewReader("x")); !errors.Is(err, ErrUnknownTask) {
		t.Errorf("late result: err = %v", err)
	}

	j2, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j2.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(2 * time.Minute)
	m.Sweep()
	if _, err := m.Get(j2.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired job still there: %v", err)
	}
	if n := countFiles(t, dir); n != 0 {
		t.Errorf("%d blobs after expiry, want 0", n)
	}
}

func TestDeleteDiscardsRunningResult(t *testing.T) {
	m, _, dir := newManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	task := claim(t, m)
	_ = task.Input.Close()
	if err := m.Delete(j.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Complete(task.ID, okResponse(1), strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, dir); n != 0 {
		t.Errorf("%d blobs after delete, want 0", n)
	}
}

func TestInvalidWorkerResult(t *testing.T) {
	m, _, dir := newManager(t)
	for _, tc := range []struct {
		name string
		resp jobproto.Response
		body string
	}{
		{"too big", okResponse(2000), strings.Repeat("x", 2000)},
		{"short body", okResponse(10), "x"},
		{"bad format", jobproto.Response{Output: &jobproto.ImageInfo{Format: "exe", Width: 1, Height: 1, Pages: 1}, OutputBytes: 1}, "x"},
	} {
		j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
		if _, err := m.AddFile(j.ID, "x", bytes.NewReader(pngHeader), -1); err != nil {
			t.Fatal(err)
		}
		task := claim(t, m)
		_ = task.Input.Close()
		if err := m.Complete(task.ID, tc.resp, strings.NewReader(tc.body)); !errors.Is(err, ErrInvalidResult) {
			t.Errorf("%s: err = %v, want ErrInvalidResult", tc.name, err)
		}
		got, _ := m.Get(j.ID)
		if got.Files[0].Status != FileFailed || got.Files[0].ErrorCode != jobproto.CodeInternal {
			t.Errorf("%s: file %+v", tc.name, got.Files[0])
		}
		_ = m.Delete(j.ID)
	}
	if n := countFiles(t, dir); n != 0 {
		t.Errorf("%d blobs left, want 0", n)
	}
}

func TestDisabledFormats(t *testing.T) {
	dir := t.TempDir()
	lim := testLimits()
	lim.DisabledFormats = []string{"heif"}
	m, err := New(dir, lim)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	// Neither the caller's list nor the one Limits returns reaches the
	// manager's own copy.
	lim.DisabledFormats[0] = "png"
	m.Limits().DisabledFormats[0] = "png"
	if !m.FormatDisabled("heif") || m.FormatDisabled("png") {
		t.Fatal("the disabled formats changed through a shared slice")
	}
	j, _, _ := m.Create([]byte(`{}`), 2, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "a.heic", strings.NewReader("\x00\x00\x00\x18ftypheic"), -1); !errors.Is(err, ErrFormatDisabled) {
		t.Errorf("heic: err = %v", err)
	}
	// AVIF shares the HEIF container but is not disabled.
	if _, err := m.AddFile(j.ID, "a.avif", strings.NewReader("\x00\x00\x00\x1cftypavif"), -1); err != nil {
		t.Errorf("avif: %v", err)
	}
	if n := countFiles(t, dir); n != 1 {
		t.Errorf("%d blobs, want 1", n)
	}
	// The worker receives the list, so that it refuses the format too.
	if task := claimTask(t, m); len(task.Request.DisabledFormats) != 1 || task.Request.DisabledFormats[0] != "heif" {
		t.Errorf("request %+v", task.Request)
	}
	if s := m.Stats(); s.Jobs != 1 || s.InFlight != 1 {
		t.Errorf("stats %+v", s)
	}
}

func TestCloseUploads(t *testing.T) {
	m, _, _ := newManager(t)
	j, _, err := m.Create([]byte(`{}`), 3, Naming{}, "client")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	closed, err := m.CloseUploads(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if closed.ExpectedFiles != 1 || closed.Status != JobProcessing {
		t.Fatalf("after CloseUploads: %+v", closed)
	}
	if _, err := m.AddFile(j.ID, "b.png", bytes.NewReader(pngHeader), -1); !errors.Is(err, ErrNotOpen) {
		t.Errorf("upload after CloseUploads: err = %v, want ErrNotOpen", err)
	}
	task := claim(t, m)
	_ = task.Input.Close()
	resp := okResponse(4)
	resp.Image = &jobproto.ImageInfo{Format: "png", Width: 64, Height: 48, Pages: 1}
	if err := m.Complete(task.ID, resp, strings.NewReader("RIFF")); err != nil {
		t.Fatal(err)
	}
	got, err := m.Get(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != JobDone || got.Files[0].InputWidth != 64 || got.Files[0].InputHeight != 48 {
		t.Errorf("done job = %+v", got)
	}
	// Closing again is a no-op.
	again, err := m.CloseUploads(j.ID)
	if err != nil || again.Status != JobDone {
		t.Errorf("second CloseUploads: %+v, %v", again, err)
	}
}

// An upload that was in progress when the job was closed and then fails must
// not leave the job waiting for a file that can no longer arrive.
func TestCloseUploadsWithFailingUpload(t *testing.T) {
	for _, tc := range []struct {
		name     string
		expected int
		fail     func(*io.PipeWriter)
		want     error
	}{
		{"aborted", 3, func(w *io.PipeWriter) { _ = w.CloseWithError(io.ErrUnexpectedEOF) }, io.ErrUnexpectedEOF},
		// Closing does not lower the count here: every expected upload has
		// at least started.
		{"aborted, all started", 2, func(w *io.PipeWriter) { _ = w.CloseWithError(io.ErrUnexpectedEOF) }, io.ErrUnexpectedEOF},
		{"job too large", 3, func(w *io.PipeWriter) { _ = w.Close() }, ErrJobTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lim := testLimits()
			lim.MaxJobBytes = int64(len(pngHeader)) + 10 // fits one upload, not two
			m, _ := limitsManager(t, lim)
			j, _, _ := m.Create([]byte(`{}`), tc.expected, Naming{}, "client")
			if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
				t.Fatal(err)
			}
			pr, pw := io.Pipe()
			failed := make(chan error, 1)
			go func() {
				_, err := m.AddFile(j.ID, "b.png", pr, -1)
				failed <- err
			}()
			// More than SniffLen bytes, so that the upload is being stored.
			if _, err := pw.Write(append(append([]byte{}, pngHeader...), make([]byte, SniffLen)...)); err != nil {
				t.Fatal(err)
			}
			if closed, err := m.CloseUploads(j.ID); err != nil || closed.Status != JobOpen || closed.ExpectedFiles != 2 {
				t.Fatalf("CloseUploads during an upload: %+v, %v", closed, err)
			}
			changed := m.Changes()
			tc.fail(pw)
			if err := <-failed; !errors.Is(err, tc.want) {
				t.Fatalf("upload: err = %v, want %v", err, tc.want)
			}
			select {
			case <-changed:
			default:
				t.Error("the failed upload did not signal the status change")
			}
			if got, _ := m.Get(j.ID); got.Status != JobProcessing || got.ExpectedFiles != 1 {
				t.Errorf("after the failed upload: status %s, expected %d; want processing, 1", got.Status, got.ExpectedFiles)
			}
			finish(t, m, "webp", 1, 1)
			if got, _ := m.Get(j.ID); got.Status != JobDone {
				t.Errorf("after processing: status %s, want done", got.Status)
			}
		})
	}
}

// Without CloseUploads, a failed upload can be retried.
func TestFailedUploadKeepsJobOpen(t *testing.T) {
	m, _, _ := newManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "a.png", strings.NewReader("not an image"), -1); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if got, _ := m.Get(j.ID); got.Status != JobOpen || got.ExpectedFiles != 1 {
		t.Errorf("after a failed upload: %+v, want open with 1 expected file", got)
	}
	if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Errorf("retry: %v", err)
	}
}

func TestCompleteEnforcesStorageLimit(t *testing.T) {
	dir := t.TempDir()
	lim := testLimits()
	lim.MaxStoredBytes = 50 // fits the 29-byte input, not a 60-byte output
	m, err := New(dir, lim)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	task := claim(t, m)
	_ = task.Input.Close()
	if err := m.Complete(task.ID, okResponse(60), strings.NewReader(strings.Repeat("x", 60))); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got, _ := m.Get(j.ID)
	if got.Files[0].Status != FileFailed || got.Files[0].ErrorCode != "too_large" {
		t.Errorf("file = %+v, want failed too_large", got.Files[0])
	}
	if stored, pending := m.blobs.usage(); stored != 0 || pending != 0 || countFiles(t, dir) != 0 {
		t.Errorf("stored=%d pending=%d files=%d", stored, pending, countFiles(t, dir))
	}
}

func TestSweepDoesNotWakeWhenIdle(t *testing.T) {
	m, _, _ := newManager(t)
	ch := m.Changes()
	m.Sweep()
	select {
	case <-ch:
		t.Error("Sweep signaled Changes when nothing expired")
	default:
	}
}

func TestTakeDownloadDeletesAlreadyTakenSingleFileJob(t *testing.T) {
	m, _, _ := newManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	f, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1)
	if err != nil {
		t.Fatal(err)
	}
	task := claim(t, m)
	_ = task.Input.Close()
	if err := m.Complete(task.ID, okResponse(4), strings.NewReader("RIFF")); err != nil {
		t.Fatal(err)
	}
	d, err := m.TakeFile(j.ID, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.File.Close()
	d.Release()
	if _, err := m.TakeDownload(j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TakeDownload: err = %v, want ErrNotFound", err)
	}
	if m.Stats().Jobs != 0 {
		t.Errorf("jobs = %d, want 0 after TakeDownload on already-downloaded 1-file job", m.Stats().Jobs)
	}
}

func TestSnapshotDeduplicatesOutputNames(t *testing.T) {
	m, _ := batchManager(t)
	j, _, _ := m.Create([]byte(`{}`), 2, Naming{}, "c")
	for _, name := range []string{"a/Photo.png", "b/photo.png"} {
		if _, err := m.AddFile(j.ID, name, bytes.NewReader(pngHeader), -1); err != nil {
			t.Fatal(err)
		}
	}
	finish(t, m, "png", 1, 1)
	finish(t, m, "png", 1, 1)
	got, err := m.Get(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Files[0].OutputName != "Photo.png" || got.Files[1].OutputName != "photo (2).png" {
		t.Errorf("snapshot output names = %q, %q", got.Files[0].OutputName, got.Files[1].OutputName)
	}
}

func TestUnknownWorkerCodeBecomesInternal(t *testing.T) {
	m, _, _ := newManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "client")
	if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
	task, err := m.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = task.Input.Close()
	resp := jobproto.Response{Error: &jobproto.Error{Code: "made_up", Message: "?"}}
	if err := m.Complete(task.ID, resp, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(j.ID)
	if f := got.Files[0]; f.Status != FileFailed || f.ErrorCode != jobproto.CodeInternal {
		t.Errorf("file %+v, want failed with %q", f, jobproto.CodeInternal)
	}
	if n := m.Stats().FilesFailed[jobproto.CodeInternal]; n != 1 {
		t.Errorf("internal failures counted %d, want 1", n)
	}
}
