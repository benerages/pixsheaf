package httpapi

import (
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
