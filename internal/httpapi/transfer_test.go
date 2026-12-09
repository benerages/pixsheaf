package httpapi

import (
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/benerages/pixsheaf/internal/jobproto"
)

// A reply after an upload that outlasts the server's WriteTimeout must still
// reach the client; the file is stored and will be processed.
func TestUploadReplyAfterLongUpload(t *testing.T) {
	e := newAPI(t, Options{})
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
	expect(t, got, http.StatusCreated, "")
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
