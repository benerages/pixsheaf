package httpapi

import (
	"encoding/json"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/benerages/pixsheaf/internal/api"
	"github.com/benerages/pixsheaf/internal/jobproto"
	"github.com/benerages/pixsheaf/internal/jobs"
)

// A reply after an upload that outlasts the server's WriteTimeout must still
// reach the client: a stored file gets processed, and a refused one has to
// tell the client why, or whether to retry.
func TestUploadReplyAfterLongUpload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits func(*jobs.Limits)
		status int
		code   string
	}{
		{"stored", nil, http.StatusCreated, ""},
		{"queue full", func(l *jobs.Limits) { l.MaxQueued = 0 }, http.StatusServiceUnavailable, "queue_full"},
		{"job too large", func(l *jobs.Limits) { l.MaxJobBytes = 10 }, http.StatusRequestEntityTooLarge, "job_too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAPIWith(t, Options{}, tc.limits)
			srv := httptest.NewUnstartedServer(e.ts.Config.Handler)
			srv.Config.WriteTimeout = 200 * time.Millisecond
			srv.Start()
			t.Cleanup(srv.Close)

			jc, resp := e.create(t, emptyPipeline, 1)
			expect(t, resp, http.StatusCreated, "")

			pr, pw := io.Pipe()
			mw := multipart.NewWriter(pw)
			go func() {
				fw, _ := mw.CreateFormFile("file", "slow.png")
				_, _ = fw.Write(pngHeader[:8])
				time.Sleep(600 * time.Millisecond) // longer than WriteTimeout
				_, _ = fw.Write(pngHeader[8:])
				_ = mw.Close()
				_ = pw.Close()
			}()
			req, _ := http.NewRequest("POST", srv.URL+"/api/v1/jobs/"+jc.Job.Id+"/files", pr)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("Authorization", "Bearer "+jc.Token)
			got, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("upload reply lost: %v", err)
			}
			defer func() { _ = got.Body.Close() }()
			expect(t, got, tc.status, tc.code)
		})
	}
}

// Results can be downloaded once. A HEAD request, which Go's mux routes to
// GET handlers, must not use up that download.
func TestHeadDoesNotConsumeDownload(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(jobID, fileID string) string
	}{
		{"job", func(jobID, _ string) string { return "/api/v1/jobs/" + jobID + "/download" }},
		{"file", func(jobID, fileID string) string { return "/api/v1/jobs/" + jobID + "/files/" + fileID + "/download" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAPI(t, Options{})
			jc, _ := e.create(t, emptyPipeline, 1)
			up := e.upload(t, jc.Job.Id, jc.Token, "a.png", pngHeader)
			expect(t, up, http.StatusCreated, "")
			var f api.JobFile
			if err := json.NewDecoder(up.Body).Decode(&f); err != nil {
				t.Fatal(err)
			}
			e.work(t, jobproto.Response{Output: &jobproto.ImageInfo{Format: "webp", Width: 1, Height: 1, Pages: 1}}, "result")

			path := tc.path(jc.Job.Id, f.Id)
			head := e.do(t, "HEAD", path, jc.Token, "", nil)
			if head.StatusCode != http.StatusMethodNotAllowed || head.Header.Get("Allow") != "GET" {
				t.Errorf("HEAD = %d, Allow %q; want 405, GET", head.StatusCode, head.Header.Get("Allow"))
			}
			get := e.do(t, "GET", path, jc.Token, "", nil)
			body, _ := io.ReadAll(get.Body)
			if get.StatusCode != http.StatusOK || string(body) != "result" {
				t.Errorf("GET after HEAD = %d %q, want the result", get.StatusCode, body)
			}
		})
	}
}

// A ZIP download that fails after the status line must not end like a
// complete response; the client has to see the failure.
func TestArchiveDownloadAbortsOnError(t *testing.T) {
	e := newAPI(t, Options{})
	jc, resp := e.create(t, emptyPipeline, 2)
	expect(t, resp, http.StatusCreated, "")
	for _, name := range []string{"a.png", "b.png"} {
		expect(t, e.upload(t, jc.Job.Id, jc.Token, name, pngHeader), http.StatusCreated, "")
	}
	for range 2 {
		e.work(t, jobproto.Response{Output: &jobproto.ImageInfo{Format: "webp", Width: 1, Height: 1, Pages: 1}}, "result")
	}
	// Remove the stored results so that opening the first entry fails.
	root, err := os.OpenRoot(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			return root.Remove(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest("GET", e.ts.URL+"/api/v1/jobs/"+jc.Job.Id+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+jc.Token)
	got, err := http.DefaultClient.Do(req)
	if err != nil {
		return // aborted before the headers were flushed: also a visible failure
	}
	defer func() { _ = got.Body.Close() }()
	if _, err := io.ReadAll(got.Body); err == nil {
		t.Fatal("truncated archive was delivered as a complete response")
	}
}
