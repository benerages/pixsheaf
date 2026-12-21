package jobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/benerages/pixsheaf/internal/jobproto"
)

var zipHeader = []byte("PK\x03\x04 the rest does not matter to the API")

func archiveManager(t *testing.T) (*Manager, string) {
	t.Helper()
	m, dir := batchManager(t)
	m.lim.MaxArchiveBytes, m.lim.MaxArchiveEntries, m.lim.MaxFiles = 2000, 50, 4
	return m, dir
}

func claimTask(t *testing.T, m *Manager) Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	task, err := m.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = task.Input.Close()
	return task
}

func TestArchiveUpload(t *testing.T) {
	m, dir := archiveManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{Pattern: "{index}-{name}", KeepFolders: true}, "c")
	f, err := m.AddFile(j.ID, "photos.zip", bytes.NewReader(zipHeader), -1)
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != KindArchive || f.InputFormat != FormatZip {
		t.Fatalf("archive file %+v", f)
	}
	task := claimTask(t, m)
	r := task.Request
	if r.Op != jobproto.OpUnzip || r.MaxEntries != 50 || r.MaxFiles != 4 || r.MaxEntryBytes != 1000 || r.MaxTotalBytes != 5000 {
		t.Fatalf("unzip request %+v", r)
	}

	png := string(pngHeader)
	output := png + "not an image" + png
	resp := jobproto.Response{OutputBytes: int64(len(output)), Entries: []jobproto.ArchiveEntry{
		{Name: "a/one.png", Bytes: int64(len(png))},
		{Name: "notes.txt", Bytes: 12},
		{Name: "link.png", Code: "archive_entry_unsupported"},
		{Name: "b/two.png", Bytes: int64(len(png))},
	}}
	if err := m.Complete(task.ID, resp, strings.NewReader(output)); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(j.ID)
	if got.Status != JobProcessing || len(got.Files) != 5 || got.Files[0].Status != FileDone {
		t.Fatalf("job after unpacking %+v", got)
	}
	wantStatus := []string{FileQueued, FileFailed, FileFailed, FileQueued}
	for i, w := range wantStatus {
		g := got.Files[i+1]
		if g.Status != w || g.ArchiveID != got.Files[0].ID || g.Kind != KindImage {
			t.Errorf("entry %d: %+v", i, g)
		}
	}
	if got.Files[2].ErrorCode != jobproto.CodeUnsupportedFormat || got.Files[3].ErrorCode != "archive_entry_unsupported" {
		t.Errorf("skip codes %q %q", got.Files[2].ErrorCode, got.Files[3].ErrorCode)
	}

	finish(t, m, "webp", 1, 1)
	finish(t, m, "webp", 1, 1)
	d := takeArchive(t, m, j.ID)
	// A job with one expected upload that was an archive downloads a ZIP;
	// {index} counts images only.
	if len(d.Entries) != 2 || d.Entries[0].Path != "a/1-one.webp" || d.Entries[1].Path != "b/4-two.webp" {
		t.Errorf("download entries %+v", d.Entries)
	}
	d.Release()
	if n, stored := countFiles(t, dir), m.Stats().StoredBytes; n != 0 || stored != 0 {
		t.Errorf("%d blobs, %d bytes stored after release", n, stored)
	}
}

func TestArchiveRejectedResults(t *testing.T) {
	m, _ := archiveManager(t)
	for name, resp := range map[string]jobproto.Response{
		"sum mismatch":    {OutputBytes: 5, Entries: []jobproto.ArchiveEntry{{Name: "a.png", Bytes: 4}}},
		"too many":        {Entries: []jobproto.ArchiveEntry{{Name: "1", Code: "too_large"}, {Name: "2", Code: "too_large"}, {Name: "3", Code: "too_large"}, {Name: "4", Code: "too_large"}, {Name: "5", Code: "too_large"}}},
		"unknown code":    {Entries: []jobproto.ArchiveEntry{{Name: "a", Code: "whatever"}}},
		"skip with bytes": {OutputBytes: 1, Entries: []jobproto.ArchiveEntry{{Name: "a", Bytes: 1, Code: "too_large"}}},
		"entry too big":   {OutputBytes: 1001, Entries: []jobproto.ArchiveEntry{{Name: "a", Bytes: 1001}}},
	} {
		j, _, err := m.Create([]byte(`{}`), 1, Naming{}, "c-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.AddFile(j.ID, "x.zip", bytes.NewReader(zipHeader), -1); err != nil {
			t.Fatal(err)
		}
		task := claimTask(t, m)
		if err := m.Complete(task.ID, resp, strings.NewReader(strings.Repeat("x", int(resp.OutputBytes)))); err == nil {
			t.Errorf("%s: accepted", name)
		}
		got, _ := m.Get(j.ID)
		if len(got.Files) != 1 || got.Files[0].Status != FileFailed {
			t.Errorf("%s: job %+v", name, got)
		}
		_ = m.Delete(j.ID)
	}
}

func TestArchiveWorkerError(t *testing.T) {
	m, _ := archiveManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "c")
	if _, err := m.AddFile(j.ID, "x.zip", bytes.NewReader(zipHeader), -1); err != nil {
		t.Fatal(err)
	}
	task := claimTask(t, m)
	err := m.Complete(task.ID, jobproto.Response{Error: &jobproto.Error{Code: "too_many_files", Message: "too many"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(j.ID)
	if got.Status != JobDone || got.Files[0].ErrorCode != "too_many_files" {
		t.Errorf("job %+v", got)
	}
}

func TestArchiveSizeLimit(t *testing.T) {
	m, _ := archiveManager(t)
	j, _, _ := m.Create([]byte(`{}`), 1, Naming{}, "c")
	big := append(bytes.Clone(zipHeader), make([]byte, 2000)...)
	if _, err := m.AddFile(j.ID, "x.zip", bytes.NewReader(big), -1); err == nil {
		t.Error("archive above MaxArchiveBytes accepted")
	}
	// An image above MaxUploadBytes but below MaxArchiveBytes is still too large.
	img := append(bytes.Clone(pngHeader), make([]byte, 1500)...)
	if _, err := m.AddFile(j.ID, "x.png", bytes.NewReader(img), -1); err == nil {
		t.Error("image above MaxUploadBytes accepted")
	}
}

func TestArchiveSkipsCountInMetricsAndReChecksJobBytes(t *testing.T) {
	m, dir := archiveManager(t)
	m.lim.MaxJobBytes = 100 // fits archive header (40B) + one PNG (29B), not 4 PNGs
	j, _, _ := m.Create([]byte(`{}`), 2, Naming{}, "c")
	if _, err := m.AddFile(j.ID, "a.zip", bytes.NewReader(zipHeader), -1); err != nil {
		t.Fatal(err)
	}
	task := claimTask(t, m)
	// Another image arrives in the same job while the archive is being unpacked,
	// consuming 29 bytes of MaxJobBytes (remaining: 71 bytes -> 2 PNGs fit, 3rd does not).
	if _, err := m.AddFile(j.ID, "extra.png", bytes.NewReader(pngHeader), -1); err != nil {
		t.Fatal(err)
	}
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
	got, _ := m.Get(j.ID)
	// files: [archive, extra.png, 1.png, 2.png, 3.png (failed too_large)]
	if len(got.Files) != 5 || got.Files[4].Status != FileFailed || got.Files[4].ErrorCode != "too_large" {
		t.Fatalf("expected 3rd archive entry to fail too_large, got %+v", got.Files)
	}
	if m.Stats().FilesFailed["too_large"] != 1 {
		t.Errorf("FilesFailed[too_large] = %d, want 1", m.Stats().FilesFailed["too_large"])
	}
	_ = m.Delete(j.ID)
	if stored, pending := m.blobs.usage(); countFiles(t, dir) != 0 || stored != 0 || pending != 0 {
		t.Errorf("leftover state: files=%d stored=%d pending=%d", countFiles(t, dir), stored, pending)
	}
}

// zipOf returns the worker's answer for an archive of n small images.
func zipOf(n int) (jobproto.Response, io.Reader) {
	resp := jobproto.Response{OutputBytes: int64(n * len(pngHeader))}
	for i := range n {
		resp.Entries = append(resp.Entries, jobproto.ArchiveEntry{Name: fmt.Sprintf("%d.png", i), Bytes: int64(len(pngHeader))})
	}
	return resp, strings.NewReader(strings.Repeat(string(pngHeader), n))
}

func addZip(t *testing.T, m *Manager, jobID string) {
	t.Helper()
	if _, err := m.AddFile(jobID, "photos.zip", bytes.NewReader(zipHeader), -1); err != nil {
		t.Fatal(err)
	}
}

func countImages(j Job) int {
	n := 0
	for _, f := range j.Files {
		if f.Kind == KindImage {
			n++
		}
	}
	return n
}

// The images of an archive and the uploads that the job still expects
// together stay within MaxFiles (4 here).
func TestArchiveLeavesRoomForExpectedUploads(t *testing.T) {
	for _, tc := range []struct {
		entries, images int
		code            string
	}{
		{entries: 1, images: 4},
		{entries: 2, images: 3, code: jobproto.CodeTooManyFiles},
		{entries: 4, images: 3, code: jobproto.CodeTooManyFiles},
	} {
		t.Run(fmt.Sprintf("%d entries", tc.entries), func(t *testing.T) {
			m, dir := archiveManager(t)
			j, _, _ := m.Create([]byte(`{}`), 4, Naming{}, "c")
			addZip(t, m, j.ID)
			task := claimTask(t, m)
			if task.Request.MaxFiles != 1 {
				t.Errorf("the archive may have %d files, want 1", task.Request.MaxFiles)
			}
			// One upload arrives during unpacking, the others afterwards.
			upload := func() {
				t.Helper()
				if _, err := m.AddFile(j.ID, "a.png", bytes.NewReader(pngHeader), -1); err != nil {
					t.Errorf("expected upload: %v", err)
				}
			}
			upload()
			resp, output := zipOf(tc.entries)
			if err := m.Complete(task.ID, resp, output); err != nil {
				t.Fatal(err)
			}
			upload()
			upload()
			got, _ := m.Get(j.ID)
			if n := countImages(got); n != tc.images {
				t.Errorf("%d images, want %d", n, tc.images)
			}
			if got.Files[0].ErrorCode != tc.code {
				t.Errorf("archive error %q, want %q", got.Files[0].ErrorCode, tc.code)
			}
			_ = m.Delete(j.ID)
			if n, stored := countFiles(t, dir), m.Stats().StoredBytes; n != 0 || stored != 0 {
				t.Errorf("%d blobs, %d bytes left", n, stored)
			}
		})
	}
}

// Uploads that will not come anymore need no room.
func TestArchiveUsesRoomOfClosedJob(t *testing.T) {
	m, _ := archiveManager(t)
	j, _, _ := m.Create([]byte(`{}`), 4, Naming{}, "c")
	addZip(t, m, j.ID)
	if _, err := m.CloseUploads(j.ID); err != nil {
		t.Fatal(err)
	}
	task := claimTask(t, m)
	if task.Request.MaxFiles != 4 {
		t.Errorf("the archive may have %d files, want 4", task.Request.MaxFiles)
	}
	resp, output := zipOf(4)
	if err := m.Complete(task.ID, resp, output); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(j.ID); countImages(got) != 4 {
		t.Errorf("%d images, want 4", countImages(got))
	}
}

// Two archives that each fit are unpacked at the same time. The second to
// finish is over the limit, which is not the worker's fault.
func TestArchivesUnpackedTogether(t *testing.T) {
	m, _ := archiveManager(t)
	m.lim.MaxConcurrency = 2
	j, _, _ := m.Create([]byte(`{}`), 2, Naming{}, "c")
	addZip(t, m, j.ID)
	addZip(t, m, j.ID)
	first, second := claimTask(t, m), claimTask(t, m)
	for _, task := range []Task{first, second} {
		if task.Request.MaxFiles != 4 {
			t.Errorf("the archive may have %d files, want 4", task.Request.MaxFiles)
		}
		resp, output := zipOf(3)
		if err := m.Complete(task.ID, resp, output); err != nil {
			t.Errorf("Complete: %v", err)
		}
	}
	got, _ := m.Get(j.ID)
	if n := countImages(got); n != 3 {
		t.Errorf("%d images, want 3", n)
	}
	if got.Files[0].Status != FileDone || got.Files[1].ErrorCode != jobproto.CodeTooManyFiles {
		t.Errorf("archives %+v, %+v; want done and too_many_files", got.Files[0], got.Files[1])
	}
}
